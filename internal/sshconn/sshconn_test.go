package sshconn

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/winfsp/sshfs-win/internal/opts"
)

// testServer accepts SSH connections with password "secret" for any user.
func testServer(t *testing.T, hostKey ssh.Signer) (host string, port int) {
	t.Helper()
	cfg := &ssh.ServerConfig{
		PasswordCallback: func(c ssh.ConnMetadata, pw []byte) (*ssh.Permissions, error) {
			if string(pw) == "secret" {
				return nil, nil
			}
			return nil, errors.New("bad password")
		},
	}
	cfg.AddHostKey(hostKey)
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
				sc, chans, reqs, err := ssh.NewServerConn(c, cfg)
				if err != nil {
					c.Close()
					return
				}
				go ssh.DiscardRequests(reqs)
				for ch := range chans {
					ch.Reject(ssh.Prohibited, "no")
				}
				sc.Close()
			}()
		}
	}()
	a := l.Addr().(*net.TCPAddr)
	return "127.0.0.1", a.Port
}

func newSigner(t *testing.T) ssh.Signer {
	_, priv, _ := ed25519.GenerateKey(rand.Reader)
	s, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func params(host string, port int, kh, pw string) Params {
	return Params{
		Host: host, Port: port, User: "u",
		Password:       func() (string, error) { return pw, nil },
		KnownHostsFile: kh,
		Methods:        defaultMethods,
		ConnectTimeout: 5 * time.Second,
	}
}

func TestDialHostKeys(t *testing.T) {
	key := newSigner(t)
	host, port := testServer(t, key)
	kh := filepath.Join(t.TempDir(), "sub", "known_hosts")

	c, err := Dial(context.Background(), params(host, port, kh, "secret"), nil)
	if err != nil {
		t.Fatal(err)
	}
	c.Close()
	data, _ := os.ReadFile(kh)
	if !strings.HasPrefix(string(data), "[127.0.0.1]:"+strconv.Itoa(port)+" ssh-ed25519 ") {
		t.Fatalf("known_hosts = %q", data)
	}

	// same key again: accepted, file unchanged
	c, err = Dial(context.Background(), params(host, port, kh, "secret"), nil)
	if err != nil {
		t.Fatal(err)
	}
	c.Close()
	data2, _ := os.ReadFile(kh)
	if string(data2) != string(data) {
		t.Errorf("known_hosts changed: %q", data2)
	}

	// wrong password
	_, err = Dial(context.Background(), params(host, port, kh, "nope"), nil)
	if !errors.Is(err, ErrAuth) {
		t.Errorf("wrong password: %v", err)
	}

	// changed key
	host2, port2 := testServer(t, newSigner(t))
	p := params(host2, port2, kh, "secret")
	os.WriteFile(kh, []byte(strings.Replace(string(data), strconv.Itoa(port), strconv.Itoa(port2), 1)), 0o600)
	if _, err = Dial(context.Background(), p, nil); !errors.Is(err, ErrHostKeyChanged) {
		t.Errorf("changed key: %v", err)
	}

	// unknown host in strict mode
	p = params(host2, port2, filepath.Join(t.TempDir(), "kh"), "secret")
	p.HostKey = opts.HostKeyYes
	if _, err = Dial(context.Background(), p, nil); !errors.Is(err, ErrHostKeyUnknown) {
		t.Errorf("strict: %v", err)
	}
}

func TestResolve(t *testing.T) {
	home := t.TempDir()
	os.MkdirAll(filepath.Join(home, ".ssh"), 0o700)
	os.WriteFile(filepath.Join(home, ".ssh", "config"), []byte(
		"Host alias\n  HostName real.example\n  User cfguser\n  Port 2200\n  IdentityFile ~/.ssh/special\n"), 0o600)

	cfg, _, err := opts.Parse([]string{"alias:", "X:"}, home)
	if err != nil {
		t.Fatal(err)
	}
	p, err := Resolve(cfg, home, "me", nil)
	if err != nil {
		t.Fatal(err)
	}
	if p.Host != "real.example" || p.User != "cfguser" || p.Port != 2200 || !p.ExplicitKeys ||
		len(p.IdentityFiles) != 1 || p.IdentityFiles[0] != filepath.Join(home, ".ssh", "special") {
		t.Errorf("got %+v", p)
	}

	cfg, _, _ = opts.Parse([]string{"-p", "2222", "other:", "X:", "-oPasswordAuthentication=no"}, home)
	p, _ = Resolve(cfg, home, "me", nil)
	if p.Host != "other" || p.User != "me" || p.Port != 2222 || p.ExplicitKeys || len(p.IdentityFiles) != 3 {
		t.Errorf("got %+v", p)
	}
	if strings.Join(p.Methods, ",") != "publickey,keyboard-interactive" {
		t.Errorf("methods %q", p.Methods)
	}

	cfg, _, _ = opts.Parse([]string{"-p", "2222", "alias:", "X:"}, home)
	p, _ = Resolve(cfg, home, "me", nil)
	if p.Port != 2222 {
		t.Errorf("-p did not override config Port: %d", p.Port)
	}
}
