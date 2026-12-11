package acceptance

import (
	"context"
	"fmt"
	"net"
	"sort"
	"testing"
	"time"

	"github.com/winfsp/cgofuse/fuse"
	"golang.org/x/crypto/ssh"

	"github.com/winfsp/sshfs-win/internal/opts"
	"github.com/winfsp/sshfs-win/internal/remote"
	"github.com/winfsp/sshfs-win/internal/sshconn"
	"github.com/winfsp/sshfs-win/internal/sshfs"
)

// stack is the production wiring of app.Run without the mount: Parse ->
// Resolve -> Dial -> Manager -> FS. Tests call the FUSE methods directly.
type stack struct {
	FS  *sshfs.FS
	M   *remote.Manager
	Cfg *opts.Config
}

// newStack connects to s with the standard test options plus extra. When
// connect is false the first connection is left to the first operation
// (delay_connect behaviour of app.Run).
func newStack(t *testing.T, s *server, connect bool, extra ...string) *stack {
	t.Helper()
	s.SetPassword("pw")
	args := append([]string{"u@" + s.Host + ":", "X:", "-p", fmt.Sprint(s.Port), "-o", "PreferredAuthentications=password," + noHostCheck}, extra...)
	cfg, _, err := opts.Parse(args, t.TempDir())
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
	}, remote.Options{
		Reconnect: cfg.Reconnect, ReconnectDelay: cfg.ReconnectDelay, ReplyTimeout: cfg.ReplyTimeout,
		ServerAliveInterval: cfg.ServerAliveInterval, ServerAliveCountMax: cfg.ServerAliveCountMax,
		ConnectTimeout: cfg.ConnectTimeout,
	})
	fs := sshfs.New(m, sshfs.Options{
		RemoteDir: cfg.RemoteDir, Idmap: cfg.Idmap, FollowSymlinks: cfg.FollowSymlinks, TransformSymlinks: cfg.TransformSymlinks,
		DirCache: cfg.DirCache, DCacheTimeout: cfg.DCacheTimeout,
	})
	fs.CallerIDs = func() (uint32, uint32) { return 1000, 1000 }
	if connect {
		if err := m.Connect(); err != nil {
			t.Fatalf("connect: %v", err)
		}
		if err := fs.CheckRoot(); err != nil {
			t.Fatalf("CheckRoot: %v", err)
		}
	}
	t.Cleanup(func() { fs.Destroy() })
	return &stack{FS: fs, M: m, Cfg: cfg}
}

func (st *stack) list(p string) ([]string, int) {
	var names []string
	e := st.FS.Readdir(p, func(name string, _ *fuse.Stat_t, _ int64) bool {
		if name != "." && name != ".." {
			names = append(names, name)
		}
		return true
	}, 0, ^uint64(0))
	sort.Strings(names)
	return names, e
}

func (st *stack) getattr(p string) int {
	var s fuse.Stat_t
	return st.FS.Getattr(p, &s, ^uint64(0))
}

// timed runs f and returns how long it took.
func timed(f func()) time.Duration {
	t0 := time.Now()
	f()
	return time.Since(t0)
}
