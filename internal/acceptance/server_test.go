package acceptance

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"
)

// server is the SSH + SFTP server that the acceptance tests talk to. It runs
// inside the test process and serves a memFS.
type server struct {
	t    *testing.T
	FS   *memFS
	Addr string
	Port int
	Host string // 127.0.0.1

	mu          sync.Mutex
	l           net.Listener
	hostKey     ssh.Signer
	password    string // accepted password; "" with passwordOn false = off
	passwordOn  bool
	kbdOn       bool // keyboard-interactive (with the same password)
	authorized  []ssh.PublicKey
	conns       map[net.Conn]struct{}
	counts      map[string]int
	hook        func(method string) error
	pwAttempts  []string
	authedUsers []string

	trace    []string
	stall    atomic.Bool  // stop sending anything to the clients, TCP stays open
	accepted atomic.Int64 // TCP connections accepted
	sessions atomic.Int64 // completed SSH handshakes
}

func newSigner(t testing.TB) ssh.Signer {
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	s, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// startServer starts a server whose login uid is uid.
func startServer(t *testing.T, uid uint32) *server {
	t.Helper()
	s := &server{
		t:       t,
		Host:    "127.0.0.1",
		hostKey: newSigner(t),
		conns:   map[net.Conn]struct{}{},
		counts:  map[string]int{},
		FS:      newMemFS(t.TempDir(), uid, 100, "/home/test"),
	}
	s.listen(0)
	t.Cleanup(func() {
		s.Stop()
		time.Sleep(100 * time.Millisecond)
		s.FS.CloseAll()
	})
	return s
}

func (s *server) listen(port int) {
	var l net.Listener
	var err error
	for i := 0; i < 50; i++ {
		l, err = net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port))
		if err == nil {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if err != nil {
		s.t.Fatalf("listen: %v", err)
	}
	s.mu.Lock()
	s.l = l
	s.Addr = l.Addr().String()
	s.Port = l.Addr().(*net.TCPAddr).Port
	s.mu.Unlock()
	go s.acceptLoop(l)
}

// Stop closes the listener and every connection (the server "goes down").
func (s *server) Stop() {
	s.mu.Lock()
	l := s.l
	s.l = nil
	conns := s.conns
	s.conns = map[net.Conn]struct{}{}
	s.mu.Unlock()
	if l != nil {
		l.Close()
	}
	for c := range conns {
		c.Close()
	}
}

// Restart brings the server up again on the same port.
func (s *server) Restart() {
	s.Stop()
	s.stall.Store(false)
	s.listen(s.Port)
}

// DropConns closes the established connections but keeps listening.
func (s *server) DropConns() {
	s.mu.Lock()
	conns := s.conns
	s.conns = map[net.Conn]struct{}{}
	s.mu.Unlock()
	for c := range conns {
		c.Close()
	}
}

func (s *server) SetPassword(pw string) {
	s.mu.Lock()
	s.password, s.passwordOn = pw, true
	s.mu.Unlock()
}

func (s *server) EnableKeyboardInteractive(pw string) {
	s.mu.Lock()
	s.password, s.kbdOn = pw, true
	s.mu.Unlock()
}

func (s *server) SetHostKey(k ssh.Signer) {
	s.mu.Lock()
	s.hostKey = k
	s.mu.Unlock()
}

func (s *server) HostKey() ssh.Signer {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.hostKey
}

func (s *server) Authorize(k ssh.PublicKey) {
	s.mu.Lock()
	s.authorized = append(s.authorized, k)
	s.mu.Unlock()
}

// SetHook installs a function called before every SFTP request.
func (s *server) SetHook(f func(method string) error) {
	s.mu.Lock()
	s.hook = f
	s.mu.Unlock()
}

func (s *server) traceLine(l string) {
	s.mu.Lock()
	s.trace = append(s.trace, l)
	s.mu.Unlock()
}

// Trace returns the recorded SFTP requests.
func (s *server) Trace() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.trace...)
}

func (s *server) count(method string) {
	s.mu.Lock()
	s.counts[method]++
	s.mu.Unlock()
}

// Counts returns a copy of the SFTP request counters.
func (s *server) Counts() map[string]int {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := map[string]int{}
	for k, v := range s.counts {
		out[k] = v
	}
	return out
}

func (s *server) ResetCounts() {
	s.mu.Lock()
	s.counts = map[string]int{}
	s.mu.Unlock()
}

// Total returns the number of SFTP requests counted so far.
func (s *server) Total() int {
	n := 0
	for _, v := range s.Counts() {
		n += v
	}
	return n
}

func (s *server) Summary() string {
	c := s.Counts()
	var keys []string
	for k := range c {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	for _, k := range keys {
		fmt.Fprintf(&b, "%s=%d ", k, c[k])
	}
	return b.String()
}

func (s *server) config() *ssh.ServerConfig {
	s.mu.Lock()
	defer s.mu.Unlock()
	cfg := &ssh.ServerConfig{}
	pw := s.password
	if s.passwordOn {
		cfg.PasswordCallback = func(c ssh.ConnMetadata, p []byte) (*ssh.Permissions, error) {
			s.mu.Lock()
			s.pwAttempts = append(s.pwAttempts, string(p))
			s.mu.Unlock()
			if string(p) == pw {
				return nil, nil
			}
			return nil, errors.New("bad password")
		}
	}
	if s.kbdOn {
		cfg.KeyboardInteractiveCallback = func(c ssh.ConnMetadata, ch ssh.KeyboardInteractiveChallenge) (*ssh.Permissions, error) {
			ans, err := ch("", "", []string{"Password: "}, []bool{false})
			if err != nil {
				return nil, err
			}
			if len(ans) == 1 && ans[0] == pw {
				return nil, nil
			}
			return nil, errors.New("bad password")
		}
	}
	if len(s.authorized) > 0 {
		keys := append([]ssh.PublicKey(nil), s.authorized...)
		cfg.PublicKeyCallback = func(c ssh.ConnMetadata, k ssh.PublicKey) (*ssh.Permissions, error) {
			for _, a := range keys {
				if bytes.Equal(a.Marshal(), k.Marshal()) {
					return nil, nil
				}
			}
			return nil, errors.New("unauthorized key")
		}
	}
	cfg.AddHostKey(s.hostKey)
	return cfg
}

type stallConn struct {
	net.Conn
	s *server
}

func (c stallConn) Write(b []byte) (int, error) {
	for c.s.stall.Load() {
		time.Sleep(20 * time.Millisecond)
		if c.s.isClosed(c.Conn) {
			return 0, net.ErrClosed
		}
	}
	return c.Conn.Write(b)
}

func (s *server) isClosed(c net.Conn) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.conns[c]
	return !ok
}

func (s *server) acceptLoop(l net.Listener) {
	for {
		c, err := l.Accept()
		if err != nil {
			return
		}
		s.accepted.Add(1)
		s.mu.Lock()
		s.conns[c] = struct{}{}
		s.mu.Unlock()
		go s.serve(c)
	}
}

func (s *server) serve(c net.Conn) {
	cfg := s.config()
	sc, chans, reqs, err := ssh.NewServerConn(stallConn{c, s}, cfg)
	if err != nil {
		c.Close()
		return
	}
	s.sessions.Add(1)
	s.mu.Lock()
	s.authedUsers = append(s.authedUsers, sc.User())
	s.mu.Unlock()
	go ssh.DiscardRequests(reqs)
	for nc := range chans {
		if nc.ChannelType() != "session" {
			nc.Reject(ssh.UnknownChannelType, "no")
			continue
		}
		ch, creqs, err := nc.Accept()
		if err != nil {
			continue
		}
		go func() {
			for r := range creqs {
				ok := r.Type == "subsystem" && len(r.Payload) > 4 && string(r.Payload[4:]) == "sftp"
				r.Reply(ok, nil)
				if ok {
					h := &handlers{m: s.FS, cnt: s.count, trace: s.traceLine}
					h.hook = func(method string) error {
						s.mu.Lock()
						f := s.hook
						s.mu.Unlock()
						if f != nil {
							return f(method)
						}
						return nil
					}
					srv := sftp.NewRequestServer(newOpenUpgrader(ch), sftp.Handlers{FileGet: h, FilePut: h, FileCmd: h, FileList: h},
						sftp.WithStartDirectory(s.FS.home))
					go func() { srv.Serve(); srv.Close() }()
				}
			}
		}()
	}
}

// AuthedUsers returns the user names of the completed logins.
func (s *server) AuthedUsers() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.authedUsers...)
}

// PasswordAttempts returns the passwords the clients tried.
func (s *server) PasswordAttempts() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.pwAttempts...)
}

// silentListener accepts TCP connections and never answers: a server that is
// reachable but dead, so that a connection attempt only ends by its timeout.
func silentListener(t *testing.T) (port int, accepted *atomic.Int64) {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	accepted = new(atomic.Int64)
	var mu sync.Mutex
	var conns []net.Conn
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			accepted.Add(1)
			mu.Lock()
			conns = append(conns, c)
			mu.Unlock()
		}
	}()
	t.Cleanup(func() {
		l.Close()
		mu.Lock()
		for _, c := range conns {
			c.Close()
		}
		mu.Unlock()
	})
	return l.Addr().(*net.TCPAddr).Port, accepted
}

// countingListener accepts nothing but counts connection attempts; used to
// prove that no connection was made.
func countingListener(t *testing.T) (port int, accepted *atomic.Int64) {
	return silentListener(t)
}

// openUpgrader sits between the SSH channel and the SFTP request server. The
// request server treats a read request on a write-only handle as a write of
// garbage, which no real SFTP server does, so every SSH_FXP_OPEN gets the
// READ flag added (a write-only open becomes read-write).
type openUpgrader struct {
	ssh.Channel
	pr *io.PipeReader
}

func newOpenUpgrader(ch ssh.Channel) *openUpgrader {
	pr, pw := io.Pipe()
	u := &openUpgrader{Channel: ch, pr: pr}
	go func() {
		defer pw.Close()
		var hdr [4]byte
		for {
			if _, err := io.ReadFull(ch, hdr[:]); err != nil {
				return
			}
			n := binary.BigEndian.Uint32(hdr[:])
			if n > 1<<20 {
				return
			}
			body := make([]byte, n)
			if _, err := io.ReadFull(ch, body); err != nil {
				return
			}
			// type(1) id(4) filename(4+len) pflags(4)
			if n >= 13 && body[0] == 3 {
				l := binary.BigEndian.Uint32(body[5:9])
				if uint64(9)+uint64(l)+4 <= uint64(n) {
					off := 9 + int(l)
					fl := binary.BigEndian.Uint32(body[off:])
					binary.BigEndian.PutUint32(body[off:], fl|1)
				}
			}
			pw.Write(hdr[:])
			if _, err := pw.Write(body); err != nil {
				return
			}
		}
	}()
	return u
}

func (u *openUpgrader) Read(b []byte) (int, error) { return u.pr.Read(b) }
func (u *openUpgrader) Close() error {
	u.pr.Close()
	return u.Channel.Close()
}

// BlackHole takes the server down and puts a listener on the same port that
// accepts TCP connections and never answers: the host is reachable but
// connection attempts only end by their timeout. It returns a function that
// ends the black hole (the real server is restarted by Restart afterwards).
func (s *server) BlackHole() (end func()) {
	s.Stop()
	s.stall.Store(false)
	var l net.Listener
	var err error
	for i := 0; i < 50; i++ {
		l, err = net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", s.Port))
		if err == nil {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if err != nil {
		s.t.Fatalf("black hole listen: %v", err)
	}
	var mu sync.Mutex
	var conns []net.Conn
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			s.accepted.Add(1)
			mu.Lock()
			conns = append(conns, c)
			mu.Unlock()
		}
	}()
	return func() {
		l.Close()
		mu.Lock()
		for _, c := range conns {
			c.Close()
		}
		mu.Unlock()
	}
}
