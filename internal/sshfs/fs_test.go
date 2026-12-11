package sshfs

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"net"
	"os"
	"path/filepath"
	"sort"
	"testing"
	"time"

	"github.com/pkg/sftp"
	"github.com/winfsp/cgofuse/fuse"
	"golang.org/x/crypto/ssh"

	"github.com/winfsp/sshfs-win/internal/remote"
)

// newTestFS starts an in-process SFTP server rooted at a temporary directory
// and returns a file system on it.
func newTestFS(t *testing.T) (*FS, string) {
	t.Helper()
	dir := t.TempDir()
	_, priv, _ := ed25519.GenerateKey(rand.Reader)
	signer, _ := ssh.NewSignerFromKey(priv)
	scfg := &ssh.ServerConfig{NoClientAuth: true}
	scfg.AddHostKey(signer)
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go func() {
				_, chans, reqs, err := ssh.NewServerConn(c, scfg)
				if err != nil {
					return
				}
				go ssh.DiscardRequests(reqs)
				for nc := range chans {
					ch, creqs, err := nc.Accept()
					if err != nil {
						continue
					}
					go func() {
						for r := range creqs {
							r.Reply(r.Type == "subsystem", nil)
							if r.Type == "subsystem" {
								srv, _ := sftp.NewServer(ch, sftp.WithServerWorkingDirectory(dir))
								go func() { srv.Serve(); ch.Close() }()
							}
						}
					}()
				}
			}()
		}
	}()
	addr := l.Addr().String()
	dial := func(ctx context.Context, wrap func(net.Conn) net.Conn) (*ssh.Client, error) {
		var d net.Dialer
		nc, err := d.DialContext(ctx, "tcp", addr)
		if err != nil {
			return nil, err
		}
		nc = wrap(nc)
		c, chans, reqs, err := ssh.NewClientConn(nc, addr, &ssh.ClientConfig{User: "u", HostKeyCallback: ssh.InsecureIgnoreHostKey()})
		if err != nil {
			return nil, err
		}
		return ssh.NewClient(c, chans, reqs), nil
	}
	m := remote.NewManager(dial, remote.Options{Reconnect: true, ConnectTimeout: 5 * time.Second})
	if err := m.Connect(); err != nil {
		t.Fatal(err)
	}
	fs := New(m, Options{DirCache: true, DCacheTimeout: 20 * time.Second})
	fs.CallerIDs = func() (uint32, uint32) { return 1000, 1000 }
	t.Cleanup(fs.Destroy)
	if err := fs.CheckRoot(); err != nil {
		t.Fatal(err)
	}
	return fs, dir
}

func list(t *testing.T, fs *FS, p string) []string {
	var names []string
	if e := fs.Readdir(p, func(name string, st *fuse.Stat_t, ofst int64) bool {
		if name != "." && name != ".." {
			names = append(names, name)
		}
		return true
	}, 0, noFH); e != 0 {
		t.Fatalf("Readdir %s: %d", p, e)
	}
	sort.Strings(names)
	return names
}

func TestFileOperations(t *testing.T) {
	fs, dir := newTestFS(t)

	e, fh := fs.Create("/a.txt", fuse.O_RDWR, 0o640)
	if e != 0 {
		t.Fatalf("Create: %d", e)
	}
	if n := fs.Write("/a.txt", []byte("hello world"), 0, fh); n != 11 {
		t.Fatalf("Write: %d", n)
	}
	buf := make([]byte, 100)
	if n := fs.Read("/a.txt", buf, 6, fh); n != 5 || string(buf[:5]) != "world" {
		t.Fatalf("Read: %d %q", n, buf[:max(n, 0)])
	}
	if n := fs.Read("/a.txt", buf, 100, fh); n != 0 {
		t.Fatalf("Read past EOF: %d", n)
	}
	if e := fs.Truncate("/a.txt", 5, fh); e != 0 {
		t.Fatalf("Truncate: %d", e)
	}
	fs.Release("/a.txt", fh)

	var st fuse.Stat_t
	if e := fs.Getattr("/a.txt", &st, noFH); e != 0 || st.Size != 5 || st.Mode&fuse.S_IFMT != fuse.S_IFREG {
		t.Fatalf("Getattr: %d %+v", e, st)
	}

	if e := fs.Mkdir("/d", 0o755); e != 0 {
		t.Fatalf("Mkdir: %d", e)
	}
	if got := list(t, fs, "/"); len(got) != 2 || got[0] != "a.txt" || got[1] != "d" {
		t.Fatalf("Readdir: %q", got)
	}

	// rename over an existing file
	e, fh = fs.Create("/d/b.txt", fuse.O_WRONLY, 0o644)
	if e != 0 {
		t.Fatal(e)
	}
	fs.Release("/d/b.txt", fh)
	if e := fs.Rename("/a.txt", "/d/b.txt"); e != 0 {
		t.Fatalf("Rename: %d", e)
	}
	data, _ := os.ReadFile(filepath.Join(dir, "d", "b.txt"))
	if string(data) != "hello" {
		t.Fatalf("renamed content %q", data)
	}
	// the cache must not show the old name
	if got := list(t, fs, "/"); len(got) != 1 || got[0] != "d" {
		t.Fatalf("Readdir after rename: %q", got)
	}
	if e := fs.Getattr("/a.txt", &st, noFH); e != -fuse.ENOENT {
		t.Fatalf("Getattr of renamed file: %d", e)
	}

	if e := fs.Rmdir("/d"); e != -fuse.ENOTEMPTY && e != -fuse.EPERM {
		t.Fatalf("Rmdir non-empty: %d", e)
	}
	if e := fs.Unlink("/d/b.txt"); e != 0 {
		t.Fatalf("Unlink: %d", e)
	}
	if got := list(t, fs, "/d"); len(got) != 0 {
		t.Fatalf("Readdir after unlink: %q", got)
	}
	if e := fs.Unlink("/d"); e != -fuse.EISDIR {
		t.Fatalf("Unlink of a directory: %d", e)
	}
	if e := fs.Rmdir("/d"); e != 0 {
		t.Fatalf("Rmdir: %d", e)
	}
	if _, err := os.Stat(filepath.Join(dir, "d")); !os.IsNotExist(err) {
		t.Fatalf("directory still exists: %v", err)
	}
}

func TestStaleHandle(t *testing.T) {
	fs, _ := newTestFS(t)
	e, fh := fs.Create("/x", fuse.O_RDWR, 0o644)
	if e != 0 {
		t.Fatal(e)
	}
	fs.handles.get(fh).gen-- // pretend it was opened on an earlier connection
	if n := fs.Read("/x", make([]byte, 1), 0, fh); n != -fuse.EIO {
		t.Fatalf("Read on stale handle: %d", n)
	}
	fs.Release("/x", fh)
	if fs.handles.len() != 0 {
		t.Fatal("handle not released")
	}
}

func TestRelPath(t *testing.T) {
	cases := [][3]string{
		{"/home/u/a", "/home/u/b/c", "../b/c"},
		{"/home/u", "/home/u/x", "x"},
		{"/home/u/a/b", "/home/u", "../.."},
	}
	for _, c := range cases {
		if got := relPath(c[0], c[1]); got != c[2] {
			t.Errorf("relPath(%q, %q) = %q, want %q", c[0], c[1], got, c[2])
		}
	}
}

// delay_connect: what WinFsp-FUSE asks while mounting must not connect.
func TestDelayConnectOfflineRoot(t *testing.T) {
	dials := 0
	m := remote.NewManager(func(context.Context, func(net.Conn) net.Conn) (*ssh.Client, error) {
		dials++
		return nil, errors.New("offline")
	}, remote.Options{Reconnect: true})
	first := 0
	m.OnFirstConnect(func(error) { first++ })
	fs := New(m, Options{DelayConnect: true})
	defer fs.Destroy()

	var sv fuse.Statfs_t
	if e := fs.Statfs("/", &sv); e != 0 || sv.Frsize != 512 || sv.Namemax != 255 {
		t.Errorf("Statfs: %d %+v", e, sv)
	}
	for _, p := range []string{"/", "/."} {
		var st fuse.Stat_t
		if e := fs.Getattr(p, &st, noFH); e != 0 || st.Mode&fuse.S_IFMT != fuse.S_IFDIR {
			t.Errorf("Getattr %s: %d %+v", p, e, st)
		}
	}
	if e, _ := fs.Readlink("/"); e != -fuse.EINVAL {
		t.Errorf("Readlink: %d", e)
	}
	if dials != 0 || first != 0 {
		t.Errorf("connected while mounting: %d dials", dials)
	}
	var st fuse.Stat_t
	if e := fs.Getattr("/x", &st, noFH); e != -fuse.EIO || dials != 1 || first != 1 {
		t.Errorf("Getattr /x: %d, %d dials, reported %d times", e, dials, first)
	}
}
