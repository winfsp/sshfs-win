package remote

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"
)

// sftpServer is an in-process SSH server with an SFTP subsystem over the
// real file system. stall makes it stop answering without closing TCP.
type sftpServer struct {
	addr  string
	stall atomic.Bool
	mu    sync.Mutex
	conns []net.Conn
}

func newSFTPServer(t *testing.T) *sftpServer {
	t.Helper()
	_, priv, _ := ed25519.GenerateKey(rand.Reader)
	signer, _ := ssh.NewSignerFromKey(priv)
	cfg := &ssh.ServerConfig{NoClientAuth: true}
	cfg.AddHostKey(signer)
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	s := &sftpServer{addr: l.Addr().String()}
	t.Cleanup(func() { l.Close(); s.dropAll() })
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			s.mu.Lock()
			s.conns = append(s.conns, c)
			s.mu.Unlock()
			go s.serve(c, cfg)
		}
	}()
	return s
}

type stallConn struct {
	net.Conn
	s *sftpServer
}

func (c stallConn) Write(b []byte) (int, error) {
	for c.s.stall.Load() {
		time.Sleep(20 * time.Millisecond)
	}
	return c.Conn.Write(b)
}

func (s *sftpServer) serve(c net.Conn, cfg *ssh.ServerConfig) {
	_, chans, reqs, err := ssh.NewServerConn(stallConn{c, s}, cfg)
	if err != nil {
		c.Close()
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
				ok := r.Type == "subsystem" && string(r.Payload[4:]) == "sftp"
				r.Reply(ok, nil)
				if ok {
					srv, _ := sftp.NewServer(ch)
					go func() { srv.Serve(); ch.Close() }()
				}
			}
		}()
	}
}

func (s *sftpServer) dropAll() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, c := range s.conns {
		c.Close()
	}
	s.conns = nil
}

func (s *sftpServer) dial(ctx context.Context, wrap func(net.Conn) net.Conn) (*ssh.Client, error) {
	var d net.Dialer
	nc, err := d.DialContext(ctx, "tcp", s.addr)
	if err != nil {
		return nil, err
	}
	nc = wrap(nc)
	c, chans, reqs, err := ssh.NewClientConn(nc, s.addr, &ssh.ClientConfig{
		User: "u", HostKeyCallback: ssh.InsecureIgnoreHostKey(),
	})
	if err != nil {
		nc.Close()
		return nil, err
	}
	return ssh.NewClient(c, chans, reqs), nil
}

func stat(m *Manager) error {
	return m.Do(func(c *sftp.Client, gen uint64) error {
		_, err := c.Stat(".")
		return err
	})
}

func TestReconnect(t *testing.T) {
	s := newSFTPServer(t)
	m := NewManager(s.dial, Options{Reconnect: true, ConnectTimeout: 5 * time.Second})
	defer m.Close()
	var first error = errors.New("not called")
	m.OnFirstConnect(func(err error) { first = err })
	if err := m.Connect(); err != nil {
		t.Fatal(err)
	}
	if first != nil {
		t.Fatalf("OnFirstConnect: %v", first)
	}
	if err := stat(m); err != nil {
		t.Fatal(err)
	}
	g := m.Gen()
	s.dropAll()
	// the next operations reconnect
	deadline := time.Now().Add(5 * time.Second)
	for stat(m) != nil || m.Gen() == g {
		if time.Now().After(deadline) {
			t.Fatal("no reconnect")
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func TestNoReconnectCallsOnLost(t *testing.T) {
	s := newSFTPServer(t)
	m := NewManager(s.dial, Options{})
	defer m.Close()
	lost := make(chan struct{})
	m.OnLost(func() { close(lost) })
	if err := m.Connect(); err != nil {
		t.Fatal(err)
	}
	s.dropAll()
	select {
	case <-lost:
	case <-time.After(5 * time.Second):
		t.Fatal("OnLost not called")
	}
	if err := stat(m); !errors.Is(err, ErrDisconnected) {
		t.Fatalf("got %v", err)
	}
}

func TestReconnectDelayFailsFast(t *testing.T) {
	var calls atomic.Int32
	dial := func(ctx context.Context, wrap func(net.Conn) net.Conn) (*ssh.Client, error) {
		calls.Add(1)
		time.Sleep(200 * time.Millisecond)
		return nil, errors.New("unreachable")
	}
	m := NewManager(dial, Options{Reconnect: true, ReconnectDelay: 5 * time.Second})
	defer m.Close()
	start := time.Now()
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); stat(m) }()
	}
	wg.Wait()
	if calls.Load() != 1 {
		t.Errorf("dial called %d times", calls.Load())
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Errorf("took %v", d)
	}
}

func TestReplyTimeoutAndKeepalive(t *testing.T) {
	for _, o := range []Options{
		{Reconnect: true, ReplyTimeout: 2 * time.Second},
		{Reconnect: true, ServerAliveInterval: time.Second, ServerAliveCountMax: 2},
	} {
		s := newSFTPServer(t)
		m := NewManager(s.dial, o)
		if err := m.Connect(); err != nil {
			t.Fatal(err)
		}
		s.stall.Store(true)
		start := time.Now()
		err := stat(m)
		if !errors.Is(err, ErrDisconnected) {
			t.Errorf("%+v: got %v", o, err)
		}
		if d := time.Since(start); d > 5*time.Second {
			t.Errorf("%+v: took %v", o, d)
		}
		s.stall.Store(false)
		m.Close()
	}
}

// Close must end operations that wait for a server that does not answer, and
// connection attempts.
func TestCloseUnblocks(t *testing.T) {
	s := newSFTPServer(t)
	m := NewManager(s.dial, Options{Reconnect: true})
	if err := m.Connect(); err != nil {
		t.Fatal(err)
	}
	s.stall.Store(true)
	defer s.stall.Store(false)
	dialing := NewManager(func(ctx context.Context, wrap func(net.Conn) net.Conn) (*ssh.Client, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	}, Options{Reconnect: true})
	for _, m := range []*Manager{m, dialing} {
		done := make(chan error, 1)
		go func() { done <- stat(m) }()
		time.Sleep(200 * time.Millisecond)
		m.Close()
		select {
		case err := <-done:
			if !errors.Is(err, ErrDisconnected) {
				t.Errorf("got %v", err)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("still blocked after Close")
		}
	}
}
