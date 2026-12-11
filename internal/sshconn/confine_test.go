package sshconn

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"

	"github.com/winfsp/sshfs-win/internal/opts"
)

// profiles creates the profile directories of the user and of somebody else.
func profiles(t *testing.T) (home, other string) {
	t.Helper()
	dir := t.TempDir()
	home, other = filepath.Join(dir, "bob"), filepath.Join(dir, "bobby")
	for _, d := range []string{home, other} {
		if err := os.MkdirAll(filepath.Join(d, ".ssh"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	return home, other
}

func junction(t *testing.T, link, target string) {
	t.Helper()
	if out, err := exec.Command("cmd", "/c", "mklink", "/J", link, target).CombinedOutput(); err != nil {
		t.Fatalf("mklink: %v: %s", err, out)
	}
}

func write(t *testing.T, file, data string) {
	t.Helper()
	if err := os.WriteFile(file, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
}

func writeKey(t *testing.T, file string) {
	t.Helper()
	_, priv, _ := ed25519.GenerateKey(rand.Reader)
	block, err := ssh.MarshalPrivateKey(priv, "")
	if err != nil {
		t.Fatal(err)
	}
	write(t, file, string(pem.EncodeToMemory(block)))
}

// svcResolve resolves "alias:" the way svc mode does.
func svcResolve(t *testing.T, home string, extra ...string) (Params, *[]string) {
	t.Helper()
	esc := strings.NewReplacer(`\`, `\\`, ",", `\,`).Replace
	args := append([]string{"-osshfs_win_home=" + esc(home),
		"-oUserKnownHostsFile=" + esc(filepath.Join(home, ".ssh", "known_hosts")), "alias:", "X:"}, extra...)
	cfg, _, err := opts.Parse(args, `C:\nowhere`)
	if err != nil {
		t.Fatal(err)
	}
	var warnings []string
	p, err := Resolve(cfg, cfg.HomeDir, "SYSTEM", func(f string, a ...any) {
		warnings = append(warnings, fmt.Sprintf(f, a...))
	})
	if err != nil {
		t.Fatal(err)
	}
	return p, &warnings
}

func warned(warnings []string, s string) bool {
	for _, w := range warnings {
		if strings.Contains(w, s) {
			return true
		}
	}
	return false
}

func TestConfineAliasKey(t *testing.T) {
	home, _ := profiles(t)
	writeKey(t, filepath.Join(home, ".ssh", "special"))
	write(t, filepath.Join(home, ".ssh", "config"), "Host alias\n  HostName real\n  IdentityFile ~/.ssh/special\n")
	p, warnings := svcResolve(t, home)
	if p.Host != "real" || len(p.IdentityFiles) != 1 || !p.ConfineKeys || !p.ConfineKnownHosts {
		t.Fatalf("%+v", p)
	}
	if n := len(loadSigners(&p)); n != 1 || len(*warnings) != 0 {
		t.Errorf("signers %d, warnings %q", n, *warnings)
	}
}

func TestConfineDefaultKeys(t *testing.T) {
	home, _ := profiles(t)
	writeKey(t, filepath.Join(home, ".ssh", "id_ed25519"))
	p, warnings := svcResolve(t, home)
	if n := len(loadSigners(&p)); n != 1 || len(*warnings) != 0 {
		t.Errorf("signers %d, warnings %q", n, *warnings)
	}
}

func TestConfineKeyOutside(t *testing.T) {
	home, other := profiles(t)
	key := filepath.Join(other, ".ssh", "id_rsa")
	writeKey(t, key)
	for _, path := range []string{
		key,
		filepath.ToSlash(key),
		"~/../bobby/.ssh/id_rsa", // also a prefix of the name "bob"
		`\\?\` + key,
		`\\127.0.0.1\share\id_rsa`,
		`\\.\pipe\x`,
		"id_rsa",
	} {
		write(t, filepath.Join(home, ".ssh", "config"), "Host alias\n  IdentityFile "+path+"\n")
		p, warnings := svcResolve(t, home)
		if n := len(loadSigners(&p)); n != 0 || !warned(*warnings, "outside the user's profile, ignored") {
			t.Errorf("%s: signers %d, warnings %q", path, n, *warnings)
		}
	}
}

func TestConfineKeyJunction(t *testing.T) {
	home, other := profiles(t)
	writeKey(t, filepath.Join(other, ".ssh", "id_rsa"))
	junction(t, filepath.Join(home, "link"), filepath.Join(other, ".ssh"))
	write(t, filepath.Join(home, ".ssh", "config"), "Host alias\n  IdentityFile ~/link/id_rsa\n")
	p, warnings := svcResolve(t, home)
	if n := len(loadSigners(&p)); n != 0 || !warned(*warnings, "outside the user's profile, ignored") {
		t.Errorf("signers %d, warnings %q", n, *warnings)
	}
}

// .ssh itself is a junction: the config, the default keys and known_hosts
// must all be refused, and nothing may be created in the target.
func TestConfineSSHDirJunction(t *testing.T) {
	home, other := profiles(t)
	target := filepath.Join(other, ".ssh")
	writeKey(t, filepath.Join(target, "id_rsa"))
	write(t, filepath.Join(target, "config"), "Host alias\n  HostName stolen\n")
	if err := os.Remove(filepath.Join(home, ".ssh")); err != nil {
		t.Fatal(err)
	}
	junction(t, filepath.Join(home, ".ssh"), target)

	p, warnings := svcResolve(t, home)
	if p.Host != "alias" || !warned(*warnings, "config: outside") {
		t.Errorf("host %q, warnings %q", p.Host, *warnings)
	}
	if n := len(loadSigners(&p)); n != 0 {
		t.Errorf("%d keys loaded", n)
	}

	host, port := testServer(t, newSigner(t))
	p.Host, p.Port = host, port
	p.Password = func() (string, error) { return "secret", nil }
	if c, err := Dial(context.Background(), p, nil); err == nil {
		c.Close()
		t.Error("connected")
	} else if !strings.Contains(err.Error(), "outside the user's profile") {
		t.Errorf("error %v", err)
	}
	// the write path must refuse by itself, in case the link appears later
	if err := appendKnownHost(home, p.KnownHostsFile, "h:22", newSigner(t).PublicKey()); err == nil {
		t.Error("appendKnownHost followed the junction")
	}
	if _, err := os.Stat(filepath.Join(target, "known_hosts")); !os.IsNotExist(err) {
		t.Errorf("known_hosts created in the target: %v", err)
	}
}

func TestConfineKnownHosts(t *testing.T) {
	home, _ := profiles(t)
	os.Remove(filepath.Join(home, ".ssh")) // it gets created
	p, _ := svcResolve(t, home)
	host, port := testServer(t, newSigner(t))
	p.Host, p.Port = host, port
	p.Password = func() (string, error) { return "secret", nil }
	for i := 0; i < 2; i++ {
		c, err := Dial(context.Background(), p, nil)
		if err != nil {
			t.Fatal(err)
		}
		c.Close()
	}
	data, _ := os.ReadFile(p.KnownHostsFile)
	if strings.Count(string(data), "\n") != 1 {
		t.Errorf("known_hosts = %q", data)
	}
	// a different key for the same host
	write(t, p.KnownHostsFile, strings.Replace(string(data), strings.Fields(string(data))[2],
		strings.Fields(string(ssh.MarshalAuthorizedKey(newSigner(t).PublicKey())))[1], 1))
	if c, err := Dial(context.Background(), p, nil); err == nil {
		c.Close()
		t.Error("changed host key accepted")
	} else if !strings.Contains(err.Error(), ErrHostKeyChanged.Error()) {
		t.Errorf("error %v", err)
	}
}

// Files that the administrator names on the command line are not confined.
func TestConfineExplicitOptions(t *testing.T) {
	home, other := profiles(t)
	key := filepath.Join(other, ".ssh", "admin")
	writeKey(t, key)
	p, warnings := svcResolve(t, home, "-oIdentityFile="+filepath.ToSlash(key), "-oUserKnownHostsFile="+filepath.ToSlash(filepath.Join(other, "kh")))
	if n := len(loadSigners(&p)); n != 1 || p.ConfineKnownHosts || len(*warnings) != 0 {
		t.Errorf("signers %d, %+v, warnings %q", n, p, *warnings)
	}
}

func TestConfineInclude(t *testing.T) {
	home, other := profiles(t)
	inc := filepath.ToSlash(filepath.Join(other, "inc"))
	write(t, inc, "Host alias\n  HostName included\n")
	for _, line := range []string{"Include %s", "\t include %s", "INCLUDE=%s", "\rInclude %s"} {
		write(t, filepath.Join(home, ".ssh", "config"), fmt.Sprintf(line, inc)+"\nHost alias\n  User u\n")
		p, warnings := svcResolve(t, home)
		if p.Host != "alias" || p.User != "u" || !warned(*warnings, "Include is not supported") {
			t.Errorf("%q: host %q user %q warnings %q", line, p.Host, p.User, *warnings)
		}
	}
	write(t, filepath.Join(home, ".ssh", "config"), "# Include x\nHost alias\n  User u\n")
	if p, warnings := svcResolve(t, home); p.User != "u" || len(*warnings) != 0 {
		t.Errorf("comment: user %q warnings %q", p.User, *warnings)
	}
}
