package acceptance

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/pkg/sftp"
)

// memFS is the remote file system of the test server: a tree of nodes with
// POSIX style ownership, permissions and symbolic links. File contents live
// in temporary files so that very large files do not need memory.
type memFS struct {
	mu       sync.Mutex
	root     *mnode
	tmp      string
	nextFile int
	files    []*os.File
	uid, gid uint32 // owner of everything created through SFTP
	home     string
}

type mnode struct {
	mode   os.FileMode // permission bits plus ModeDir / ModeSymlink
	uid    uint32
	gid    uint32
	mtime  time.Time
	data   *os.File
	target string
	kids   map[string]*mnode
}

func (n *mnode) isDir() bool  { return n.mode&os.ModeDir != 0 }
func (n *mnode) isLink() bool { return n.mode&os.ModeSymlink != 0 }

var errNotDir = errors.New("not a directory")

func newMemFS(tmp string, uid, gid uint32, home string) *memFS {
	m := &memFS{tmp: tmp, uid: uid, gid: gid, home: home}
	m.root = &mnode{mode: os.ModeDir | 0o755, uid: uid, gid: gid, mtime: time.Now(), kids: map[string]*mnode{}}
	m.mkdirAll(home, 0o755)
	return m
}

func splitPath(p string) []string {
	c := path.Clean("/" + p)
	if c == "/" {
		return nil
	}
	return strings.Split(c[1:], "/")
}

func (m *memFS) walk(p string, follow bool) (*mnode, error) { return m.walkN(p, follow, 0) }

func (m *memFS) walkN(p string, follow bool, depth int) (*mnode, error) {
	if depth > 16 {
		return nil, errors.New("too many levels of symbolic links")
	}
	parts := splitPath(p)
	cur := m.root
	for i, name := range parts {
		if !cur.isDir() {
			return nil, errNotDir
		}
		next, ok := cur.kids[name]
		if !ok {
			return nil, os.ErrNotExist
		}
		last := i == len(parts)-1
		if next.isLink() && (!last || follow) {
			tgt := next.target
			if !path.IsAbs(tgt) {
				tgt = path.Join("/"+strings.Join(parts[:i], "/"), tgt)
			}
			return m.walkN(path.Join(tgt, strings.Join(parts[i+1:], "/")), follow, depth+1)
		}
		cur = next
	}
	return cur, nil
}

// parent returns the directory node that holds p and the base name.
func (m *memFS) parent(p string) (*mnode, string, error) {
	d, err := m.walk(path.Dir(path.Clean("/"+p)), true)
	if err != nil {
		return nil, "", err
	}
	if !d.isDir() {
		return nil, "", errNotDir
	}
	return d, path.Base(path.Clean("/" + p)), nil
}

func (m *memFS) mkdirAll(p string, perm os.FileMode) {
	cur := m.root
	for _, name := range splitPath(p) {
		next, ok := cur.kids[name]
		if !ok {
			next = &mnode{mode: os.ModeDir | perm, uid: m.uid, gid: m.gid, mtime: time.Now(), kids: map[string]*mnode{}}
			cur.kids[name] = next
		}
		cur = next
	}
}

func (m *memFS) newFile(perm os.FileMode, uid, gid uint32) (*mnode, error) {
	m.nextFile++
	f, err := os.OpenFile(filepath.Join(m.tmp, "f"+itoa(m.nextFile)), os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, err
	}
	m.files = append(m.files, f)
	return &mnode{mode: perm, uid: uid, gid: gid, mtime: time.Now(), data: f}, nil
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b []byte
	for n > 0 {
		b = append([]byte{byte('0' + n%10)}, b...)
		n /= 10
	}
	return string(b)
}

// --- direct access for tests (server side view) ---

// PutFile creates or replaces a regular file.
func (m *memFS) PutFile(p string, data []byte, perm os.FileMode, uid uint32) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.mkdirAll(path.Dir(p), 0o755)
	d, name, err := m.parent(p)
	if err != nil {
		panic(err)
	}
	n, err := m.newFile(perm, uid, m.gid)
	if err != nil {
		panic(err)
	}
	n.data.WriteAt(data, 0)
	d.kids[name] = n
}

// PutDir creates a directory with the given owner.
func (m *memFS) PutDir(p string, perm os.FileMode, uid uint32) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.mkdirAll(p, perm)
	n, _ := m.walk(p, true)
	n.mode = os.ModeDir | perm
	n.uid = uid
}

// PutSymlink creates a symbolic link at p pointing to target.
func (m *memFS) PutSymlink(p, target string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.mkdirAll(path.Dir(p), 0o755)
	d, name, err := m.parent(p)
	if err != nil {
		panic(err)
	}
	d.kids[name] = &mnode{mode: os.ModeSymlink | 0o777, uid: m.uid, gid: m.gid, mtime: time.Now(), target: target}
}

// Info describes a path on the server.
type Info struct {
	Exists bool
	IsDir  bool
	IsLink bool
	Perm   os.FileMode
	UID    uint32
	GID    uint32
	Size   int64
	Target string
}

// Stat returns the server side state of p (no symlink following at the end).
func (m *memFS) Stat(p string) Info {
	m.mu.Lock()
	defer m.mu.Unlock()
	n, err := m.walk(p, false)
	if err != nil {
		return Info{}
	}
	return Info{Exists: true, IsDir: n.isDir(), IsLink: n.isLink(), Perm: n.mode.Perm(), UID: n.uid, GID: n.gid, Size: n.size(), Target: n.target}
}

// ReadFile returns the content of a regular file, nil when it does not exist.
func (m *memFS) ReadFile(p string) []byte {
	m.mu.Lock()
	n, err := m.walk(p, true)
	m.mu.Unlock()
	if err != nil || n.data == nil {
		return nil
	}
	b := make([]byte, n.size())
	n.data.ReadAt(b, 0)
	return b
}

// Names returns the sorted entry names of a directory.
func (m *memFS) Names(p string) []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	n, err := m.walk(p, true)
	if err != nil || !n.isDir() {
		return nil
	}
	var out []string
	for k := range n.kids {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func (n *mnode) size() int64 {
	if n.data == nil {
		if n.isLink() {
			return int64(len(n.target))
		}
		return 4096
	}
	st, err := n.data.Stat()
	if err != nil {
		return 0
	}
	return st.Size()
}

// --- sftp handlers ---

type finfo struct {
	name  string
	size  int64
	mode  os.FileMode
	mtime time.Time
	uid   uint32
	gid   uint32
}

func (f *finfo) Name() string       { return f.name }
func (f *finfo) Size() int64        { return f.size }
func (f *finfo) Mode() os.FileMode  { return f.mode }
func (f *finfo) ModTime() time.Time { return f.mtime }
func (f *finfo) IsDir() bool        { return f.mode.IsDir() }
func (f *finfo) Sys() any           { return nil }
func (f *finfo) Uid() uint32        { return f.uid }
func (f *finfo) Gid() uint32        { return f.gid }

func (n *mnode) info(name string) *finfo {
	return &finfo{name: name, size: n.size(), mode: n.mode, mtime: n.mtime, uid: n.uid, gid: n.gid}
}

type lister []*finfo

func (l lister) ListAt(ls []os.FileInfo, offset int64) (int, error) {
	if offset >= int64(len(l)) {
		return 0, io.EOF
	}
	n := 0
	for i := int(offset); i < len(l) && n < len(ls); i++ {
		ls[n] = l[i]
		n++
	}
	if offset+int64(n) >= int64(len(l)) {
		return n, io.EOF
	}
	return n, nil
}

// fileRW adapts an *os.File.
type fileRW struct {
	f        *os.File
	append   bool
	canRead  bool
	canWrite bool
	trace    func(string)
}

func (f fileRW) ReadAt(b []byte, off int64) (int, error) {
	if !f.canRead {
		return 0, sftp.ErrSSHFxFailure // like OpenSSH: the handle was opened write-only
	}
	return f.f.ReadAt(b, off)
}

func (f fileRW) WriteAt(b []byte, off int64) (int, error) {
	if !f.canWrite {
		return 0, sftp.ErrSSHFxFailure
	}
	if f.append {
		// like OpenSSH: with O_APPEND the offset is ignored
		if st, err := f.f.Stat(); err == nil {
			off = st.Size()
		}
	}
	if f.trace != nil {
		f.trace(fmt.Sprintf("WriteAt off=%d len=%d", off, len(b)))
	}
	return f.f.WriteAt(b, off)
}

type handlers struct {
	m     *memFS
	hook  func(method string) error // called before every request; may block or fail
	cnt   func(method string)
	trace func(line string)
}

func (h *handlers) pre(r *sftp.Request) error {
	if h.cnt != nil {
		h.cnt(r.Method)
	}
	if h.trace != nil {
		h.trace(fmt.Sprintf("%s %s -> %s flags=%#x", r.Method, r.Filepath, r.Target, r.Flags))
	}
	if h.hook != nil {
		return h.hook(r.Method)
	}
	return nil
}

func (h *handlers) open(r *sftp.Request) (fileRW, error) {
	if err := h.pre(r); err != nil {
		return fileRW{}, err
	}
	fl := r.Pflags()
	m := h.m
	m.mu.Lock()
	defer m.mu.Unlock()
	n, err := m.walk(r.Filepath, true)
	switch {
	case err == nil:
		if fl.Creat && fl.Excl {
			return fileRW{}, sftp.ErrSSHFxFailure
		}
		if n.isDir() {
			return fileRW{}, sftp.ErrSSHFxFailure
		}
		if fl.Trunc {
			n.data.Truncate(0)
			n.mtime = time.Now()
		}
	case errors.Is(err, os.ErrNotExist) && fl.Creat:
		d, name, perr := m.parent(r.Filepath)
		if perr != nil {
			return fileRW{}, perr
		}
		n, err = m.newFile(0o644, m.uid, m.gid)
		if err != nil {
			return fileRW{}, err
		}
		d.kids[name] = n
		d.mtime = time.Now()
	default:
		return fileRW{}, err
	}
	return fileRW{f: n.data, append: fl.Append, trace: h.trace,
		canRead: fl.Read, canWrite: fl.Write || fl.Append}, nil
}

func (h *handlers) Fileread(r *sftp.Request) (io.ReaderAt, error) {
	rw, err := h.open(r)
	if err != nil {
		return nil, err
	}
	return rw, nil
}

func (h *handlers) Filewrite(r *sftp.Request) (io.WriterAt, error) {
	rw, err := h.open(r)
	if err != nil {
		return nil, err
	}
	return rw, nil
}

func (h *handlers) OpenFile(r *sftp.Request) (sftp.WriterAtReaderAt, error) {
	rw, err := h.open(r)
	if err != nil {
		return nil, err
	}
	return rw, nil
}

func (h *handlers) Filecmd(r *sftp.Request) error {
	if err := h.pre(r); err != nil {
		return err
	}
	m := h.m
	m.mu.Lock()
	defer m.mu.Unlock()
	switch r.Method {
	case "Setstat":
		n, err := m.walk(r.Filepath, true)
		if err != nil {
			return err
		}
		fl, a := r.AttrFlags(), r.Attributes()
		if fl.Size {
			if n.data == nil {
				return sftp.ErrSSHFxFailure
			}
			if err := n.data.Truncate(int64(a.Size)); err != nil {
				return err
			}
		}
		if fl.Permissions {
			n.mode = n.mode&^0o7777 | os.FileMode(a.Mode&0o777)
		}
		if fl.UidGid {
			n.uid, n.gid = a.UID, a.GID
		}
		if fl.Acmodtime {
			n.mtime = time.Unix(int64(a.Mtime), 0)
		}
		return nil
	case "Rename", "PosixRename":
		return h.rename(r.Filepath, r.Target, r.Method == "PosixRename")
	case "Rmdir":
		n, err := m.walk(r.Filepath, false)
		if err != nil {
			return err
		}
		if !n.isDir() || len(n.kids) > 0 {
			return sftp.ErrSSHFxFailure
		}
		d, name, _ := m.parent(r.Filepath)
		delete(d.kids, name)
		d.mtime = time.Now()
		return nil
	case "Remove":
		n, err := m.walk(r.Filepath, false)
		if err != nil {
			return err
		}
		if n.isDir() {
			return sftp.ErrSSHFxFailure
		}
		d, name, _ := m.parent(r.Filepath)
		delete(d.kids, name)
		d.mtime = time.Now()
		return nil
	case "Mkdir":
		d, name, err := m.parent(r.Filepath)
		if err != nil {
			return err
		}
		if _, ok := d.kids[name]; ok {
			return sftp.ErrSSHFxFailure
		}
		d.kids[name] = &mnode{mode: os.ModeDir | 0o755, uid: m.uid, gid: m.gid, mtime: time.Now(), kids: map[string]*mnode{}}
		d.mtime = time.Now()
		return nil
	case "Symlink":
		// Filepath is the target, Target is the link path
		d, name, err := m.parent(r.Target)
		if err != nil {
			return err
		}
		if _, ok := d.kids[name]; ok {
			return sftp.ErrSSHFxFailure
		}
		d.kids[name] = &mnode{mode: os.ModeSymlink | 0o777, uid: m.uid, gid: m.gid, mtime: time.Now(), target: r.Filepath}
		return nil
	case "Link":
		return sftp.ErrSSHFxOpUnsupported
	}
	return sftp.ErrSSHFxOpUnsupported
}

// rename implements both SSH_FXP_RENAME (fails when the target exists) and
// posix-rename (replaces it).
func (h *handlers) rename(from, to string, posix bool) error {
	m := h.m
	n, err := m.walk(from, false)
	if err != nil {
		return err
	}
	sd, sname, _ := m.parent(from)
	dd, dname, err := m.parent(to)
	if err != nil {
		return err
	}
	if old, ok := dd.kids[dname]; ok {
		if !posix {
			return sftp.ErrSSHFxFailure
		}
		if old.isDir() && len(old.kids) > 0 {
			return sftp.ErrSSHFxFailure
		}
	}
	delete(sd.kids, sname)
	dd.kids[dname] = n
	return nil
}

func (h *handlers) Filelist(r *sftp.Request) (sftp.ListerAt, error) {
	if err := h.pre(r); err != nil {
		return nil, err
	}
	m := h.m
	m.mu.Lock()
	defer m.mu.Unlock()
	switch r.Method {
	case "List":
		n, err := m.walk(r.Filepath, true)
		if err != nil {
			return nil, err
		}
		if !n.isDir() {
			return nil, errNotDir
		}
		l := lister{n.info("."), n.info("..")}
		var names []string
		for k := range n.kids {
			names = append(names, k)
		}
		sort.Strings(names)
		for _, k := range names {
			l = append(l, n.kids[k].info(k))
		}
		return l, nil
	default: // Stat
		n, err := m.walk(r.Filepath, true)
		if err != nil {
			return nil, err
		}
		return lister{n.info(path.Base(r.Filepath))}, nil
	}
}

func (h *handlers) Lstat(r *sftp.Request) (sftp.ListerAt, error) {
	if err := h.pre(r); err != nil {
		return nil, err
	}
	h.m.mu.Lock()
	defer h.m.mu.Unlock()
	n, err := h.m.walk(r.Filepath, false)
	if err != nil {
		return nil, err
	}
	return lister{n.info(path.Base(r.Filepath))}, nil
}

func (h *handlers) Readlink(p string) (string, error) {
	if h.cnt != nil {
		h.cnt("Readlink")
	}
	h.m.mu.Lock()
	defer h.m.mu.Unlock()
	n, err := h.m.walk(p, false)
	if err != nil {
		return "", err
	}
	if !n.isLink() {
		return "", sftp.ErrSSHFxFailure
	}
	return n.target, nil
}

func (h *handlers) StatVFS(r *sftp.Request) (*sftp.StatVFS, error) {
	if err := h.pre(r); err != nil {
		return nil, err
	}
	return &sftp.StatVFS{Bsize: 4096, Frsize: 4096, Blocks: 1 << 20, Bfree: 1 << 19, Bavail: 1 << 19, Files: 1000, Ffree: 900, Favail: 900, Namemax: 255}, nil
}

func (h *handlers) PosixRename(r *sftp.Request) error {
	if err := h.pre(r); err != nil {
		return err
	}
	h.m.mu.Lock()
	defer h.m.mu.Unlock()
	return h.rename(r.Filepath, r.Target, true)
}

// CloseAll closes the backing files of the whole tree (end of the test).
func (m *memFS) CloseAll() {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, f := range m.files {
		f.Close()
	}
	var rec func(n *mnode)
	rec = func(n *mnode) {
		if n.data != nil {
			n.data.Close()
		}
		for _, k := range n.kids {
			rec(k)
		}
	}
	rec(m.root)
}
