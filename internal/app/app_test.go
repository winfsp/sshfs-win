package app

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"net"
	"strconv"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"
)

func run(t *testing.T, stdin string, args ...string) (code int, out, errOut string) {
	t.Helper()
	var o, e bytes.Buffer
	code = Run(args, Stdio{In: strings.NewReader(stdin), Out: &o, Err: &e, IsTerminal: func() bool { return false }})
	return code, o.String(), e.String()
}

func TestRunExitCodes(t *testing.T) {
	Home = func() string { return t.TempDir() }
	if code, out, _ := run(t, "", "-h"); code != 0 || !strings.Contains(out, "usage") {
		t.Errorf("-h: %d %q", code, out)
	}
	if code, out, _ := run(t, "", "-V"); code != 0 || !strings.Contains(out, "version") {
		t.Errorf("-V: %d %q", code, out)
	}
	if code, _, e := run(t, "", "nohost", "X:"); code != 1 || !strings.HasPrefix(e, "sshfs: ") {
		t.Errorf("usage error: %d %q", code, e)
	}
	if code, _, e := run(t, "", "h:", "X:", "-oProxyJump=x"); code != 1 || !strings.Contains(e, "sshfs: option 'ProxyJump' is not supported") {
		t.Errorf("rejected: %d %q", code, e)
	}
}

func TestRunWrongPassword(t *testing.T) {
	Home = func() string { return t.TempDir() }
	_, priv, _ := ed25519.GenerateKey(rand.Reader)
	signer, _ := ssh.NewSignerFromKey(priv)
	cfg := &ssh.ServerConfig{PasswordCallback: func(ssh.ConnMetadata, []byte) (*ssh.Permissions, error) {
		return nil, errors.New("no")
	}}
	cfg.AddHostKey(signer)
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go ssh.NewServerConn(c, cfg)
		}
	}()
	port := strconv.Itoa(l.Addr().(*net.TCPAddr).Port)
	code, out, e := run(t, "topsecret-pw\r\n", "-p", port, "-opassword_stdin,password_stdout",
		"-oStrictHostKeyChecking=no", "-oPreferredAuthentications=password", "-d", "bob@127.0.0.1:", "X:")
	if code != 1 || out != "KO\n" {
		t.Errorf("code %d out %q", code, out)
	}
	if !strings.Contains(e, "authentication failed for bob@127.0.0.1") || strings.Contains(e, "topsecret-pw") {
		t.Errorf("stderr %q", e)
	}
}
