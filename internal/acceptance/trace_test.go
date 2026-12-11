package acceptance

import (
	"context"
	"fmt"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/winfsp/cgofuse/fuse"
	"golang.org/x/crypto/ssh"

	"github.com/winfsp/sshfs-win/internal/opts"
	"github.com/winfsp/sshfs-win/internal/remote"
	"github.com/winfsp/sshfs-win/internal/sshconn"
	"github.com/winfsp/sshfs-win/internal/sshfs"
)

// tracedFS logs the FUSE calls that matter for debugging.
type tracedFS struct {
	*sshfs.FS
	mu  sync.Mutex
	log []string
}

func (f *tracedFS) add(format string, a ...any) {
	f.mu.Lock()
	f.log = append(f.log, fmt.Sprintf(format, a...))
	f.mu.Unlock()
}

func (f *tracedFS) Lines() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.log...)
}

func (f *tracedFS) Open(p string, flags int) (int, uint64) {
	e, fh := f.FS.Open(p, flags)
	f.add("Open %s flags=%#x -> %d fh=%d", p, flags, e, fh)
	return e, fh
}
func (f *tracedFS) Create(p string, flags int, mode uint32) (int, uint64) {
	e, fh := f.FS.Create(p, flags, mode)
	f.add("Create %s flags=%#x mode=%#o -> %d fh=%d", p, flags, mode, e, fh)
	return e, fh
}
func (f *tracedFS) Read(p string, b []byte, off int64, fh uint64) int {
	n := f.FS.Read(p, b, off, fh)
	head := []byte{}
	if n > 8 {
		head = b[:8]
	}
	f.add("Read %s off=%d len=%d -> %d head=%v", p, off, len(b), n, head)
	return n
}
func (f *tracedFS) Write(p string, b []byte, off int64, fh uint64) int {
	n := f.FS.Write(p, b, off, fh)
	f.add("Write %s off=%d len=%d -> %d", p, off, len(b), n)
	return n
}
func (f *tracedFS) Truncate(p string, size int64, fh uint64) int {
	e := f.FS.Truncate(p, size, fh)
	f.add("Truncate %s size=%d -> %d", p, size, e)
	return e
}
func (f *tracedFS) Release(p string, fh uint64) int {
	e := f.FS.Release(p, fh)
	f.add("Release %s fh=%d", p, fh)
	return e
}

// inprocMount mounts the file system inside the test process (same wiring as
// app.Run) with a tracing wrapper. It returns the wrapper and an unmount
// function.
func inprocMount(t *testing.T, s *server, drive string, args ...string) (*tracedFS, func()) {
	t.Helper()
	needMount(t)
	s.SetPassword("pw")
	full := append([]string{"u@" + s.Host + ":", drive, "-p", fmt.Sprint(s.Port), "-o", commonOpts() + ",idmap=user,uid=-1,gid=-1"}, args...)
	cfg, _, err := opts.Parse(full, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	p, err := sshconn.Resolve(cfg, t.TempDir(), "me", nil)
	if err != nil {
		t.Fatal(err)
	}
	p.Password = func() (string, error) { return "pw", nil }
	m := remote.NewManager(func(ctx context.Context, wrap func(net.Conn) net.Conn) (*ssh.Client, error) {
		return sshconn.Dial(ctx, p, wrap)
	}, remote.Options{Reconnect: cfg.Reconnect, ConnectTimeout: 10 * time.Second})
	if err := m.Connect(); err != nil {
		t.Fatal(err)
	}
	fs := &tracedFS{FS: sshfs.New(m, sshfs.Options{DirCache: cfg.DirCache, DCacheTimeout: cfg.DCacheTimeout, Idmap: cfg.Idmap})}
	host := fuse.NewFileSystemHost(fs)
	host.SetCapReaddirPlus(true)
	done := make(chan struct{})
	go func() { host.Mount(cfg.Mountpoint, cfg.FuseArgs); close(done) }()
	unmount := func() {
		host.Unmount()
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			t.Log("in-process mount did not end")
		}
	}
	t.Cleanup(unmount)
	return fs, unmount
}
