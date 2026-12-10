// Package sshfs implements the cgofuse file system on top of SFTP.
package sshfs

import (
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path"
	"strings"
	"sync"
	"time"

	"github.com/pkg/sftp"
	"github.com/winfsp/cgofuse/fuse"

	"github.com/winfsp/sshfs-win/internal/opts"
	"github.com/winfsp/sshfs-win/internal/remote"
)

// Options configures the file system.
type Options struct {
	RemoteDir                         string
	Idmap                             opts.IdmapMode
	FollowSymlinks, TransformSymlinks bool
	DirCache                          bool
	DCacheTimeout                     time.Duration
	DelayConnect                      bool // do not connect just to mount
	Logf                              func(string, ...any)
}

// FS is the cgofuse file system.
type FS struct {
	fuse.FileSystemBase

	// CallerIDs returns the uid and gid of the process doing the current
	// operation. Tests may replace it; the default calls fuse.Getcontext.
	CallerIDs func() (uid, gid uint32)

	// OnInit, if not nil, is called when the file system is being mounted.
	OnInit func()

	m       *remote.Manager
	o       Options
	cache   *cache
	handles *handleTable

	baseMu    sync.Mutex
	baseGen   uint64
	base      string
	remoteUID uint32
}

const noFH = ^uint64(0)

// New creates the file system.
func New(m *remote.Manager, o Options) *FS {
	return &FS{
		CallerIDs: func() (uint32, uint32) {
			uid, gid, _ := fuse.Getcontext()
			return uid, gid
		},
		m:       m,
		o:       o,
		cache:   newCache(o.DirCache, o.DCacheTimeout),
		handles: newHandleTable(),
	}
}

func (fs *FS) logf(format string, a ...any) {
	if fs.o.Logf != nil {
		fs.o.Logf(format, a...)
	}
}

// resolveBase returns the remote base directory for generation gen,
// resolving it on the first operation of every new generation.
func (fs *FS) resolveBase(c *sftp.Client, gen uint64) (string, error) {
	fs.baseMu.Lock()
	defer fs.baseMu.Unlock()
	if fs.baseGen == gen && fs.base != "" {
		return fs.base, nil
	}
	fs.cache.setGen(gen)
	var base string
	switch {
	case fs.o.RemoteDir == "":
		p, err := c.RealPath(".")
		if err != nil {
			return "", err
		}
		base = p
	case strings.HasPrefix(fs.o.RemoteDir, "/"):
		base = path.Clean(fs.o.RemoteDir)
	default:
		p, err := c.RealPath(fs.o.RemoteDir)
		if err != nil {
			return "", err
		}
		base = p
	}
	if fs.o.Idmap == opts.IdmapUser {
		fi, err := c.Lstat(base)
		if err != nil {
			return "", err
		}
		if st, ok := fi.Sys().(*sftp.FileStat); ok {
			fs.remoteUID = st.UID
		}
	}
	fs.base, fs.baseGen = base, gen
	fs.logf("remote base directory %s (generation %d)", base, gen)
	return base, nil
}

// do runs fn with the remote path of fusePath.
func (fs *FS) do(fusePath string, fn func(c *sftp.Client, gen uint64, rp string) error) error {
	return fs.m.Do(func(c *sftp.Client, gen uint64) error {
		base, err := fs.resolveBase(c, gen)
		if err != nil {
			return err
		}
		return fn(c, gen, path.Join(base, fusePath))
	})
}

// remotePath returns the remote path of fusePath for cache lookups without
// a round trip; ok is false while the base is unknown.
func (fs *FS) remotePath(fusePath string) (string, bool) {
	fs.baseMu.Lock()
	defer fs.baseMu.Unlock()
	if fs.base == "" || fs.baseGen != fs.m.Gen() {
		return "", false
	}
	return path.Join(fs.base, fusePath), true
}

// CheckRoot verifies that the remote base directory exists and is a
// directory.
func (fs *FS) CheckRoot() error {
	err := fs.do("/", func(c *sftp.Client, gen uint64, rp string) error {
		fi, err := c.Stat(rp)
		if err != nil {
			return err
		}
		if !fi.IsDir() {
			return fmt.Errorf("%s: not a directory", rp)
		}
		return nil
	})
	return err
}

func fillStat(st *fuse.Stat_t, fi os.FileInfo) {
	*st = fuse.Stat_t{}
	fs, ok := fi.Sys().(*sftp.FileStat)
	if !ok {
		return
	}
	st.Mode = fs.Mode
	st.Uid = fs.UID
	st.Gid = fs.GID
	st.Size = int64(fs.Size)
	st.Nlink = 1
	st.Atim = fuse.Timespec{Sec: int64(fs.Atime)}
	st.Mtim = fuse.Timespec{Sec: int64(fs.Mtime)}
	st.Ctim = st.Mtim
	st.Birthtim = st.Mtim
	st.Blksize = 4096
	st.Blocks = (st.Size + 511) / 512
}

// mapIDs applies idmap=user to a stat that is about to be returned.
func (fs *FS) mapIDs(st *fuse.Stat_t) {
	if fs.o.Idmap != opts.IdmapUser {
		return
	}
	fs.baseMu.Lock()
	ruid := fs.remoteUID
	fs.baseMu.Unlock()
	if st.Uid == ruid {
		st.Uid, _ = fs.CallerIDs()
	}
}

func (fs *FS) stat(c *sftp.Client, rp string) (os.FileInfo, error) {
	if fs.o.FollowSymlinks {
		return c.Stat(rp)
	}
	return c.Lstat(rp)
}

// Init is called when the file system is being mounted.
func (fs *FS) Init() {
	if fs.OnInit != nil {
		fs.OnInit()
	}
}

// offlineRoot reports whether p is the root directory and must be answered
// without connecting. While mounting, WinFsp-FUSE calls statfs("/"),
// getattr("/"), readlink("/") and getattr("/."), and the mount fails if one
// of the first two does. With delay_connect that must not depend on the
// server.
func (fs *FS) offlineRoot(p string) bool {
	return fs.o.DelayConnect && (p == "/" || p == "/.") && !fs.m.EverConnected()
}

// defaultStatfs are the numbers upstream uses when the server has none.
var defaultStatfs = fuse.Statfs_t{Bsize: 512, Frsize: 512,
	Blocks: 999999999 * 2, Bfree: 999999999 * 2, Bavail: 999999999 * 2, Namemax: 255}

// Destroy is called when the file system is unmounted.
func (fs *FS) Destroy() {
	fs.m.Close()
}

// Statfs returns file system statistics.
func (fs *FS) Statfs(p string, st *fuse.Statfs_t) int {
	if fs.offlineRoot(p) {
		*st = defaultStatfs
		return 0
	}
	return errno(fs.do("/", func(c *sftp.Client, gen uint64, rp string) error {
		v, err := c.StatVFS(rp)
		if err != nil {
			if isTransportErr(err) {
				return err
			}
			// server without statvfs@openssh.com
			*st = defaultStatfs
			return nil
		}
		*st = fuse.Statfs_t{
			Bsize: v.Bsize, Frsize: v.Frsize, Blocks: v.Blocks, Bfree: v.Bfree, Bavail: v.Bavail,
			Files: v.Files, Ffree: v.Ffree, Favail: v.Favail, Fsid: v.Fsid, Flag: v.Flag, Namemax: v.Namemax,
		}
		return nil
	}))
}

// isTransportErr reports errors that come from the connection rather than
// from an SFTP server reply (the same rule as remote.Manager.Do).
func isTransportErr(err error) bool {
	if errors.Is(err, sftp.ErrSSHFxConnectionLost) || errors.Is(err, sftp.ErrSSHFxNoConnection) ||
		errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, net.ErrClosed) {
		return true
	}
	var ne net.Error
	return errors.As(err, &ne)
}

// Getattr returns file attributes.
func (fs *FS) Getattr(p string, st *fuse.Stat_t, fh uint64) int {
	if fs.offlineRoot(p) {
		now := fuse.Now()
		*st = fuse.Stat_t{Mode: fuse.S_IFDIR | 0o755, Nlink: 2, Blksize: 4096,
			Atim: now, Mtim: now, Ctim: now, Birthtim: now}
		return 0
	}
	if rp, ok := fs.remotePath(p); ok {
		if cached, ok := fs.cache.getAttr(rp); ok {
			*st = cached
			fs.mapIDs(st)
			return 0
		}
	}
	err := fs.do(p, func(c *sftp.Client, gen uint64, rp string) error {
		fi, err := fs.stat(c, rp)
		if err != nil {
			return err
		}
		fillStat(st, fi)
		fs.cache.putAttr(gen, rp, st)
		return nil
	})
	if err == nil {
		fs.mapIDs(st)
	}
	return errno(err)
}

// Opendir opens a directory.
func (fs *FS) Opendir(p string) (int, uint64) { return 0, noFH }

// Releasedir closes a directory.
func (fs *FS) Releasedir(p string, fh uint64) int { return 0 }

// Readdir lists a directory, with attributes (readdir-plus).
func (fs *FS) Readdir(p string, fill func(name string, stat *fuse.Stat_t, ofst int64) bool, ofst int64, fh uint64) int {
	var list []dirent
	cached := false
	if rp, ok := fs.remotePath(p); ok {
		list, cached = fs.cache.getDir(rp)
	}
	if !cached {
		err := fs.do(p, func(c *sftp.Client, gen uint64, rp string) error {
			infos, err := c.ReadDir(rp)
			if err != nil {
				return err
			}
			list = make([]dirent, 0, len(infos))
			for _, fi := range infos {
				if fi.Name() == "." || fi.Name() == ".." {
					continue
				}
				d := dirent{name: fi.Name()}
				fillStat(&d.stat, fi)
				if fs.o.FollowSymlinks && d.stat.Mode&fuse.S_IFMT == fuse.S_IFLNK {
					if tfi, err := c.Stat(path.Join(rp, fi.Name())); err == nil {
						fillStat(&d.stat, tfi)
					}
				}
				list = append(list, d)
			}
			fs.cache.putDir(gen, rp, list)
			return nil
		})
		if err != nil {
			return errno(err)
		}
	}
	fill(".", nil, 0)
	fill("..", nil, 0)
	for i := range list {
		st := list[i].stat
		fs.mapIDs(&st)
		if !fill(list[i].name, &st, 0) {
			break
		}
	}
	return 0
}

// openFlags converts FUSE open flags to os flags.
func openFlags(flags int) int {
	var f int
	switch flags & fuse.O_ACCMODE {
	case fuse.O_WRONLY:
		f = os.O_WRONLY
	case fuse.O_RDWR:
		f = os.O_RDWR
	default:
		f = os.O_RDONLY
	}
	if flags&fuse.O_APPEND != 0 {
		f |= os.O_APPEND
	}
	if flags&fuse.O_CREAT != 0 {
		f |= os.O_CREATE
	}
	if flags&fuse.O_TRUNC != 0 {
		f |= os.O_TRUNC
	}
	if flags&fuse.O_EXCL != 0 {
		f |= os.O_EXCL
	}
	return f
}

func (fs *FS) open(p string, flags int, create bool, mode uint32) (int, uint64) {
	var fh uint64 = noFH
	err := fs.do(p, func(c *sftp.Client, gen uint64, rp string) error {
		of := openFlags(flags)
		if create {
			of |= os.O_CREATE
		}
		f, err := c.OpenFile(rp, of)
		if err != nil {
			return err
		}
		if create {
			fs.cache.invalidateEntry(rp)
			if err := c.Chmod(rp, os.FileMode(mode&07777)); err != nil {
				fs.logf("chmod %s: %v", rp, err)
			}
		} else if of&os.O_TRUNC != 0 {
			fs.cache.invalidateAttr(rp)
		}
		fh = fs.handles.add(&handle{file: f, gen: gen, path: rp})
		return nil
	})
	if err != nil {
		return errno(err), noFH
	}
	return 0, fh
}

// Open opens a file.
func (fs *FS) Open(p string, flags int) (int, uint64) {
	return fs.open(p, flags, false, 0)
}

// Create creates and opens a file.
func (fs *FS) Create(p string, flags int, mode uint32) (int, uint64) {
	return fs.open(p, flags, true, mode)
}

// Mknod creates a regular file; other file types are not supported.
func (fs *FS) Mknod(p string, mode uint32, dev uint64) int {
	if mode&fuse.S_IFMT != fuse.S_IFREG && mode&fuse.S_IFMT != 0 {
		return -fuse.EPERM
	}
	return errno(fs.do(p, func(c *sftp.Client, gen uint64, rp string) error {
		f, err := c.OpenFile(rp, os.O_WRONLY|os.O_CREATE|os.O_EXCL)
		if err != nil {
			return err
		}
		fs.cache.invalidateEntry(rp)
		f.Close()
		return c.Chmod(rp, os.FileMode(mode&07777))
	}))
}

// withHandle runs fn with the open file fh, failing with EIO when fh
// belongs to an earlier connection.
func (fs *FS) withHandle(fh uint64, fn func(c *sftp.Client, h *handle) error) error {
	h := fs.handles.get(fh)
	if h == nil {
		return os.ErrInvalid
	}
	if h.gen != fs.m.Gen() {
		return errStale
	}
	return fs.m.Do(func(c *sftp.Client, gen uint64) error {
		if h.gen != gen {
			return errStale
		}
		return fn(c, h)
	})
}

// Read reads from an open file.
func (fs *FS) Read(p string, buff []byte, ofst int64, fh uint64) int {
	n := 0
	err := fs.withHandle(fh, func(c *sftp.Client, h *handle) error {
		var err error
		n, err = h.file.ReadAt(buff, ofst)
		if err == io.EOF {
			// end of file: a short read, not a lost connection
			return nil
		}
		return err
	})
	if err != nil {
		if errors.Is(err, os.ErrInvalid) {
			return -fuse.EBADF
		}
		return errno(err)
	}
	return n
}

// Write writes to an open file.
func (fs *FS) Write(p string, buff []byte, ofst int64, fh uint64) int {
	n := 0
	err := fs.withHandle(fh, func(c *sftp.Client, h *handle) error {
		var err error
		n, err = h.file.WriteAt(buff, ofst)
		fs.cache.invalidateAttr(h.path)
		return err
	})
	if err != nil {
		if errors.Is(err, os.ErrInvalid) {
			return -fuse.EBADF
		}
		return errno(err)
	}
	return n
}

// Truncate changes the size of a file.
func (fs *FS) Truncate(p string, size int64, fh uint64) int {
	if fh != noFH && fs.handles.get(fh) != nil {
		return errno(fs.withHandle(fh, func(c *sftp.Client, h *handle) error {
			fs.cache.invalidateAttr(h.path)
			return h.file.Truncate(size)
		}))
	}
	return errno(fs.do(p, func(c *sftp.Client, gen uint64, rp string) error {
		fs.cache.invalidateAttr(rp)
		return c.Truncate(rp, size)
	}))
}

// Flush is a no-op: writes go to the server synchronously.
func (fs *FS) Flush(p string, fh uint64) int { return 0 }

// Fsync asks the server to flush the file to stable storage.
func (fs *FS) Fsync(p string, datasync bool, fh uint64) int {
	err := fs.withHandle(fh, func(c *sftp.Client, h *handle) error {
		err := h.file.Sync()
		if fxCode(err) == codeUnsupported {
			return nil
		}
		return err
	})
	if errors.Is(err, os.ErrInvalid) {
		return -fuse.EBADF
	}
	return errno(err)
}

// Release closes an open file. Errors are not reported.
func (fs *FS) Release(p string, fh uint64) int {
	h := fs.handles.remove(fh)
	if h == nil {
		return 0
	}
	fs.cache.invalidateAttr(h.path)
	if h.gen != fs.m.Gen() {
		return 0
	}
	fs.m.Do(func(c *sftp.Client, gen uint64) error {
		if gen != h.gen {
			return nil
		}
		err := h.file.Close()
		if err != nil && !isTransportErr(err) {
			return nil
		}
		return err
	})
	return 0
}

// Mkdir creates a directory.
func (fs *FS) Mkdir(p string, mode uint32) int {
	return errno(fs.do(p, func(c *sftp.Client, gen uint64, rp string) error {
		if err := c.Mkdir(rp); err != nil {
			if fxCode(err) == codeFailure {
				if _, serr := c.Lstat(rp); serr == nil {
					return os.ErrExist
				}
			}
			return err
		}
		fs.cache.invalidateEntry(rp)
		return c.Chmod(rp, os.FileMode(mode&07777))
	}))
}

// Unlink removes a file.
func (fs *FS) Unlink(p string) int {
	isDir := false
	err := fs.do(p, func(c *sftp.Client, gen uint64, rp string) error {
		// sftp.Client.Remove would remove an empty directory.
		st, err := c.Lstat(rp)
		if err != nil {
			return err
		}
		if isDir = st.IsDir(); isDir {
			return nil
		}
		fs.cache.invalidateEntry(rp)
		return c.Remove(rp)
	})
	if err == nil && isDir {
		return -fuse.EISDIR
	}
	return errno(err)
}

// Rmdir removes an empty directory.
func (fs *FS) Rmdir(p string) int {
	err := fs.do(p, func(c *sftp.Client, gen uint64, rp string) error {
		fs.cache.invalidateTree(rp)
		return c.RemoveDirectory(rp)
	})
	if err != nil && fxCode(err) == codeFailure {
		return -fuse.ENOTEMPTY
	}
	return errno(err)
}

// Rename renames a file or directory, replacing an existing target.
func (fs *FS) Rename(oldpath, newpath string) int {
	return errno(fs.do(oldpath, func(c *sftp.Client, gen uint64, oldrp string) error {
		base, _ := fs.resolveBase(c, gen)
		newrp := path.Join(base, newpath)
		fs.cache.invalidateTree(oldrp)
		fs.cache.invalidateTree(newrp)

		err := c.PosixRename(oldrp, newrp)
		if err == nil || fxCode(err) != codeUnsupported {
			return err
		}
		err = c.Rename(oldrp, newrp)
		if err == nil {
			return nil
		}
		if _, serr := c.Lstat(newrp); serr == nil {
			if rerr := c.Remove(newrp); rerr != nil {
				return err
			}
			return c.Rename(oldrp, newrp)
		}
		return err
	}))
}

// Chmod changes permissions.
func (fs *FS) Chmod(p string, mode uint32) int {
	return errno(fs.do(p, func(c *sftp.Client, gen uint64, rp string) error {
		fs.cache.invalidateAttr(rp)
		return c.Chmod(rp, os.FileMode(mode&07777))
	}))
}

// Chown changes ownership; ^uint32(0) leaves a field unchanged.
func (fs *FS) Chown(p string, uid, gid uint32) int {
	if fs.o.Idmap == opts.IdmapUser && uid != ^uint32(0) {
		if cuid, _ := fs.CallerIDs(); uid == cuid {
			fs.baseMu.Lock()
			uid = fs.remoteUID
			fs.baseMu.Unlock()
		}
	}
	return errno(fs.do(p, func(c *sftp.Client, gen uint64, rp string) error {
		fs.cache.invalidateAttr(rp)
		if uid == ^uint32(0) || gid == ^uint32(0) {
			fi, err := c.Lstat(rp)
			if err != nil {
				return err
			}
			st, _ := fi.Sys().(*sftp.FileStat)
			if st != nil {
				if uid == ^uint32(0) {
					uid = st.UID
				}
				if gid == ^uint32(0) {
					gid = st.GID
				}
			}
		}
		return c.Chown(rp, int(uid), int(gid))
	}))
}

// Utimens sets access and modification times.
func (fs *FS) Utimens(p string, tmsp []fuse.Timespec) int {
	return errno(fs.do(p, func(c *sftp.Client, gen uint64, rp string) error {
		fs.cache.invalidateAttr(rp)
		return c.Chtimes(rp, tmsp[0].Time(), tmsp[1].Time())
	}))
}

// Readlink reads a symbolic link.
func (fs *FS) Readlink(p string) (int, string) {
	if fs.offlineRoot(p) {
		return -fuse.EINVAL, "" // a directory
	}
	var target string
	err := fs.do(p, func(c *sftp.Client, gen uint64, rp string) error {
		t, err := c.ReadLink(rp)
		if err != nil {
			return err
		}
		target = t
		if fs.o.TransformSymlinks && strings.HasPrefix(t, "/") {
			base, _ := fs.resolveBase(c, gen)
			if t == base || strings.HasPrefix(t, strings.TrimSuffix(base, "/")+"/") {
				target = relPath(path.Dir(rp), t)
			}
		}
		return nil
	})
	if err != nil {
		return errno(err), ""
	}
	return 0, target
}

// relPath returns the path of target relative to directory dir; both are
// absolute.
func relPath(dir, target string) string {
	split := func(s string) []string {
		var out []string
		for _, e := range strings.Split(s, "/") {
			if e != "" {
				out = append(out, e)
			}
		}
		return out
	}
	d, t := split(path.Clean(dir)), split(path.Clean(target))
	i := 0
	for i < len(d) && i < len(t) && d[i] == t[i] {
		i++
	}
	var parts []string
	for range d[i:] {
		parts = append(parts, "..")
	}
	parts = append(parts, t[i:]...)
	if len(parts) == 0 {
		return "."
	}
	return strings.Join(parts, "/")
}

// Symlink creates a symbolic link newpath pointing to target.
func (fs *FS) Symlink(target, newpath string) int {
	return errno(fs.do(newpath, func(c *sftp.Client, gen uint64, rp string) error {
		fs.cache.invalidateEntry(rp)
		return c.Symlink(target, rp)
	}))
}

// Link creates a hard link.
func (fs *FS) Link(oldpath, newpath string) int {
	return errno(fs.do(oldpath, func(c *sftp.Client, gen uint64, oldrp string) error {
		base, _ := fs.resolveBase(c, gen)
		newrp := path.Join(base, newpath)
		fs.cache.invalidateEntry(newrp)
		fs.cache.invalidateAttr(oldrp)
		return c.Link(oldrp, newrp)
	}))
}
