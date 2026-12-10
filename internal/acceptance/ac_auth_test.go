package acceptance

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
)

// noHostCheck turns host key checking off for tests that are not about it.
const noHostCheck = "StrictHostKeyChecking=no,UserKnownHostsFile=/dev/null"

// mapIDs lets the mounting user write to the (remote-uid-owned) files.
const mapIDs = "idmap=user,uid=-1,gid=-1"

func keygenExe(t *testing.T) string {
	t.Helper()
	for _, p := range []string{`C:\Windows\System32\OpenSSH\ssh-keygen.exe`, `C:\Program Files\Git\usr\bin\ssh-keygen.exe`} {
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	if p, err := exec.LookPath("ssh-keygen"); err == nil {
		return p
	}
	t.Skip("ssh-keygen not found")
	return ""
}

// keygen creates a key pair with OpenSSH's ssh-keygen and returns the path of
// the private key and the public key.
func keygen(t *testing.T, dir, name, typ, pass string) (string, ssh.PublicKey) {
	t.Helper()
	os.MkdirAll(dir, 0o700)
	priv := filepath.Join(dir, name)
	args := []string{"-q", "-t", typ, "-N", pass, "-f", priv, "-C", "acceptance"}
	switch typ {
	case "rsa":
		args = append(args, "-b", "2048")
	case "ecdsa":
		args = append(args, "-b", "256")
	}
	if out, err := exec.Command(keygenExe(t), args...).CombinedOutput(); err != nil {
		t.Fatalf("ssh-keygen: %v\n%s", err, out)
	}
	pubBytes, err := os.ReadFile(priv + ".pub")
	if err != nil {
		t.Fatal(err)
	}
	pub, _, _, _, err := ssh.ParseAuthorizedKey(pubBytes)
	if err != nil {
		t.Fatal(err)
	}
	return priv, pub
}

func home(t *testing.T) (dir string, env []string) {
	d := t.TempDir()
	os.MkdirAll(filepath.Join(d, ".ssh"), 0o700)
	return d, []string{"USERPROFILE=" + d, "HOME=" + d}
}

// AC-3: right password from stdin: OK on stdout, the drive appears.
func TestAC3_PasswordOK(t *testing.T) {
	s := startServer(t, 1001)
	s.SetPassword("s3cret")
	for _, stdin := range []string{"s3cret\n", "s3cret\r\n", "s3cret"} {
		m := mountSpec(t, s, spec{
			Opts:  "password_stdin,password_stdout,PreferredAuthentications=password," + noHostCheck + "," + mapIDs,
			Stdin: stdin,
		})
		deadline := time.Now().Add(5 * time.Second)
		for m.Stdout.String() == "" && time.Now().Before(deadline) {
			time.Sleep(50 * time.Millisecond)
		}
		if got := m.Stdout.String(); got != "OK\n" {
			t.Errorf("stdin %q: stdout = %q, want \"OK\\n\"", stdin, got)
		}
		if err := os.WriteFile(m.Path("probe.txt"), []byte("x"), 0o644); err != nil {
			t.Errorf("mounted drive not usable: %v", err)
		}
		m.shutdown()
		if got := m.Stdout.String(); got != "OK\n" {
			t.Errorf("stdin %q: stdout after unmount = %q (nothing may follow OK)", stdin, got)
		}
		if strings.Contains(m.Stderr.String(), "s3cret") {
			t.Errorf("password in stderr: %s", m.Stderr.String())
		}
	}
}

// AC-3: wrong password: KO on stdout, non-zero exit, no drive.
func TestAC3_PasswordWrong(t *testing.T) {
	s := startServer(t, 1001)
	s.SetPassword("s3cret")
	start := time.Now()
	code, out, errOut := runFailing(t, s, spec{
		Opts:  "password_stdin,password_stdout,PreferredAuthentications=password," + noHostCheck,
		Stdin: "wrong\n",
	}, 20*time.Second)
	if out != "KO\n" {
		t.Errorf("stdout = %q, want \"KO\\n\"", out)
	}
	if code == 0 {
		t.Errorf("exit code 0 after a failed login")
	}
	if !strings.Contains(errOut, "authentication failed") {
		t.Errorf("stderr lacks 'authentication failed': %q", errOut)
	}
	if strings.Contains(errOut, "wrong") && !strings.Contains(errOut, "authentication failed for") {
		t.Errorf("password leaked: %q", errOut)
	}
	t.Logf("wrong password ended after %v with exit %d, stderr %q", time.Since(start).Round(time.Millisecond), code, errOut)
}

// AC-3 / FR-5: a server that only offers keyboard-interactive is answered
// with the same password.
func TestAC3_KeyboardInteractive(t *testing.T) {
	s := startServer(t, 1001)
	s.EnableKeyboardInteractive("kbdpw")
	m := mountSpec(t, s, spec{
		Opts:  "password_stdin,password_stdout," + noHostCheck,
		Stdin: "kbdpw\n",
	})
	deadline := time.Now().Add(5 * time.Second)
	for m.Stdout.String() == "" && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
	}
	if m.Stdout.String() != "OK\n" {
		t.Errorf("stdout = %q", m.Stdout.String())
	}
	m.shutdown()
	// wrong answer
	code, out, _ := runFailing(t, s, spec{Opts: "password_stdin,password_stdout," + noHostCheck, Stdin: "nope\n"}, 20*time.Second)
	if out != "KO\n" || code == 0 {
		t.Errorf("wrong kbd-interactive answer: code=%d out=%q", code, out)
	}
}

// FR-5: without password_stdin and without a console there is no password
// source: the login fails instead of hanging.
func TestAC3_NoPasswordSource(t *testing.T) {
	s := startServer(t, 1001)
	s.SetPassword("pw")
	code, _, errOut := runFailing(t, s, spec{Opts: "PreferredAuthentications=password," + noHostCheck, Stdin: ""}, 20*time.Second)
	if code == 0 || !strings.Contains(errOut, "authentication failed") {
		t.Errorf("code=%d stderr=%q", code, errOut)
	}
}

func authedHas(s *server, user string) bool {
	for _, u := range s.AuthedUsers() {
		if u == user {
			return true
		}
	}
	return false
}

// AC-4: key pairs without passphrase log in: rsa, ed25519 (and ecdsa), given
// by IdentityFile.
func TestAC4_IdentityFile(t *testing.T) {
	for _, typ := range []string{"rsa", "ed25519", "ecdsa"} {
		t.Run(typ, func(t *testing.T) {
			s := startServer(t, 1001)
			h, env := home(t)
			priv, pub := keygen(t, filepath.Join(h, "keys"), "k_"+typ, typ, "")
			s.Authorize(pub)
			m := mountSpec(t, s, spec{
				Opts: "IdentityFile=" + filepath.ToSlash(priv) + ",PreferredAuthentications=publickey," + noHostCheck + "," + mapIDs,
				Env:  env,
			})
			if !authedHas(s, "u") {
				t.Errorf("server saw no login: %v", s.AuthedUsers())
			}
			if err := os.WriteFile(m.Path("k.txt"), []byte(typ), 0o644); err != nil {
				t.Errorf("write: %v", err)
			}
			if string(s.FS.ReadFile("/home/test/k.txt")) != typ {
				t.Errorf("remote content wrong")
			}
		})
	}
}

// AC-4 / FR-6: without IdentityFile the keys id_rsa, id_ecdsa, id_ed25519 in
// the user's .ssh are tried.
func TestAC4_DefaultKeys(t *testing.T) {
	for _, typ := range []string{"rsa", "ecdsa", "ed25519"} {
		t.Run(typ, func(t *testing.T) {
			s := startServer(t, 1001)
			h, env := home(t)
			// all three exist; only the one of this subtest is authorized
			var want ssh.PublicKey
			for _, ty := range []string{"rsa", "ecdsa", "ed25519"} {
				_, pub := keygen(t, filepath.Join(h, ".ssh"), "id_"+ty, ty, "")
				if ty == typ {
					want = pub
				}
			}
			s.Authorize(want)
			mountSpec(t, s, spec{Opts: "PreferredAuthentications=publickey," + noHostCheck, Env: env})
			if !authedHas(s, "u") {
				t.Errorf("no login with the default %s key", typ)
			}
		})
	}
}

// AC-4: a passphrase-protected key gives a clear error and no login.
func TestAC4_Passphrase(t *testing.T) {
	s := startServer(t, 1001)
	h, env := home(t)
	priv, pub := keygen(t, filepath.Join(h, ".ssh"), "id_ed25519", "ed25519", "topsecretphrase")
	s.Authorize(pub)
	code, out, errOut := runFailing(t, s, spec{
		Opts:  "password_stdout,PreferredAuthentications=publickey," + noHostCheck,
		Env:   env,
		Stdin: "",
	}, 20*time.Second)
	if code == 0 {
		t.Errorf("exit 0 with an unusable key")
	}
	if !strings.Contains(errOut, "passphrase") || !strings.Contains(errOut, "id_ed25519") {
		t.Errorf("stderr does not explain the passphrase problem: %q", errOut)
	}
	if strings.Contains(errOut, "topsecretphrase") || strings.Contains(out, "topsecretphrase") {
		t.Errorf("passphrase leaked")
	}
	if out != "KO\n" {
		t.Errorf("stdout = %q", out)
	}
	_ = priv
	if len(s.AuthedUsers()) != 0 {
		t.Errorf("a login happened: %v", s.AuthedUsers())
	}
	// with an explicit IdentityFile the same
	code, _, errOut = runFailing(t, s, spec{
		Opts: "IdentityFile=" + filepath.ToSlash(priv) + ",PreferredAuthentications=publickey," + noHostCheck, Env: env,
	}, 20*time.Second)
	if code == 0 || !strings.Contains(errOut, "passphrase") {
		t.Errorf("explicit key: code=%d stderr=%q", code, errOut)
	}
}

// AC-4: a protected key is skipped and a later usable key still works.
func TestAC4_PassphraseKeyThenGoodKey(t *testing.T) {
	s := startServer(t, 1001)
	h, env := home(t)
	_, _ = keygen(t, filepath.Join(h, ".ssh"), "id_rsa", "rsa", "phrase")
	_, pub := keygen(t, filepath.Join(h, ".ssh"), "id_ed25519", "ed25519", "")
	s.Authorize(pub)
	m := mountSpec(t, s, spec{Opts: "PreferredAuthentications=publickey," + noHostCheck, Env: env})
	if !strings.Contains(m.Stderr.String(), "passphrase") {
		t.Errorf("no warning about the protected key: %q", m.Stderr.String())
	}
}

// AC-5: the first connection adds a known_hosts entry; the same server is
// accepted again without touching the file.
func TestAC5_AcceptNewAndChanged(t *testing.T) {
	s := startServer(t, 1001)
	s.SetPassword("pw")
	kh := filepath.Join(t.TempDir(), "sub", "known_hosts")
	base := "password_stdin,password_stdout,PreferredAuthentications=password,UserKnownHostsFile=" + filepath.ToSlash(kh)

	m := mountSpec(t, s, spec{Opts: base, Stdin: "pw\n"})
	data, err := os.ReadFile(kh)
	if err != nil {
		t.Fatalf("known_hosts not created: %v", err)
	}
	line := strings.TrimSpace(string(data))
	if strings.Count(line, "\n") != 0 || !strings.HasPrefix(line, fmt.Sprintf("[127.0.0.1]:%d ssh-ed25519 ", s.Port)) {
		t.Errorf("known_hosts content: %q", data)
	}
	m.shutdown()

	// second connection: accepted, file unchanged
	m = mountSpec(t, s, spec{Opts: base, Stdin: "pw\n"})
	data2, _ := os.ReadFile(kh)
	if string(data2) != string(data) {
		t.Errorf("known_hosts changed on the second connection: %q", data2)
	}
	m.shutdown()

	// another host key on the same address: refused
	s.SetHostKey(newSigner(t))
	code, out, errOut := runFailing(t, s, spec{Opts: base, Stdin: "pw\n"}, 20*time.Second)
	if code == 0 {
		t.Errorf("connection accepted with a changed host key")
	}
	if !strings.Contains(errOut, "host key for 127.0.0.1 has changed") {
		t.Errorf("stderr lacks the changed-key message: %q", errOut)
	}
	if !strings.Contains(errOut, "ssh-keygen -R") {
		t.Errorf("stderr lacks the ssh-keygen -R hint: %q", errOut)
	}
	if out != "KO\n" {
		t.Errorf("stdout = %q, want KO", out)
	}
	if len(s.PasswordAttempts()) > 2 {
		t.Errorf("the password was sent to the impostor: %v", s.PasswordAttempts())
	}
	data3, _ := os.ReadFile(kh)
	if string(data3) != string(data) {
		t.Errorf("known_hosts modified after a mismatch: %q", data3)
	}
}

// AC-5: StrictHostKeyChecking=yes refuses an unknown host without writing.
func TestAC5_StrictYes(t *testing.T) {
	s := startServer(t, 1001)
	s.SetPassword("pw")
	kh := filepath.Join(t.TempDir(), "known_hosts")
	code, _, errOut := runFailing(t, s, spec{
		Opts:  "password_stdin,StrictHostKeyChecking=yes,PreferredAuthentications=password,UserKnownHostsFile=" + filepath.ToSlash(kh),
		Stdin: "pw\n",
	}, 20*time.Second)
	if code == 0 || !strings.Contains(errOut, "is not known") {
		t.Errorf("code=%d stderr=%q", code, errOut)
	}
	if _, err := os.Stat(kh); err == nil {
		t.Errorf("known_hosts written in yes mode")
	}
	if len(s.PasswordAttempts()) != 0 {
		t.Errorf("password sent to an unverified host")
	}
}

// AC-5: StrictHostKeyChecking=no accepts a changed key and never writes.
func TestAC5_NoChecking(t *testing.T) {
	s := startServer(t, 1001)
	s.SetPassword("pw")
	kh := filepath.Join(t.TempDir(), "known_hosts")
	os.WriteFile(kh, []byte(knownhosts.Line([]string{fmt.Sprintf("[127.0.0.1]:%d", s.Port)}, newSigner(t).PublicKey())+"\n"), 0o600)
	before, _ := os.ReadFile(kh)
	m := mountSpec(t, s, spec{
		Opts:  "password_stdin,StrictHostKeyChecking=no,PreferredAuthentications=password,UserKnownHostsFile=" + filepath.ToSlash(kh),
		Stdin: "pw\n",
	})
	after, _ := os.ReadFile(kh)
	if !bytes.Equal(before, after) {
		t.Errorf("known_hosts modified with StrictHostKeyChecking=no")
	}
	m.shutdown()
}

// AC-5: a known_hosts file made by OpenSSH (hashed host names) is honoured:
// the right key is accepted, a wrong one is refused.
func TestAC5_HashedKnownHosts(t *testing.T) {
	kg := keygenExe(t)
	s := startServer(t, 1001)
	s.SetPassword("pw")
	dir := t.TempDir()
	kh := filepath.Join(dir, "known_hosts")
	// a plain entry, an unrelated entry first, and hash them with OpenSSH
	plain := knownhosts.Line([]string{fmt.Sprintf("[127.0.0.1]:%d", s.Port)}, s.HostKey().PublicKey())
	other := knownhosts.Line([]string{"[10.9.9.9]:22"}, newSigner(t).PublicKey())
	os.WriteFile(kh, []byte(other+"\n"+plain+"\n"), 0o600)
	if out, err := exec.Command(kg, "-H", "-f", kh).CombinedOutput(); err != nil {
		t.Fatalf("ssh-keygen -H: %v\n%s", err, out)
	}
	hashed, _ := os.ReadFile(kh)
	if !strings.Contains(string(hashed), "|1|") || strings.Contains(string(hashed), "127.0.0.1") {
		t.Fatalf("known_hosts is not hashed: %q", hashed)
	}
	opt := "password_stdin,PreferredAuthentications=password,UserKnownHostsFile=" + filepath.ToSlash(kh)
	m := mountSpec(t, s, spec{Opts: opt, Stdin: "pw\n"})
	after, _ := os.ReadFile(kh)
	if !bytes.Equal(hashed, after) {
		t.Errorf("a known host was added again: %q", after)
	}
	m.shutdown()

	// the same file with a different server key: must be refused
	s.SetHostKey(newSigner(t))
	code, _, errOut := runFailing(t, s, spec{Opts: opt, Stdin: "pw\n"}, 20*time.Second)
	if code == 0 || !strings.Contains(errOut, "has changed") {
		t.Errorf("changed key with hashed known_hosts: code=%d stderr=%q", code, errOut)
	}
}

// AC-17: with -d and a password on stdin, no output contains the password.
func TestAC17_NoPasswordInOutput(t *testing.T) {
	const pw = "Zx9!very-Secret-PW-42"
	s := startServer(t, 1001)
	s.SetPassword(pw)
	h, env := home(t)
	priv, pub := keygen(t, filepath.Join(h, ".ssh"), "id_ed25519", "ed25519", "")
	privData, _ := os.ReadFile(priv)
	body := ""
	for _, l := range strings.Split(string(privData), "\n") {
		if l != "" && !strings.HasPrefix(l, "-----") {
			body += l
		}
	}
	_ = pub

	check := func(label string, outputs ...string) {
		for _, o := range outputs {
			if strings.Contains(o, pw) || strings.Contains(o, base64.StdEncoding.EncodeToString([]byte(pw))) {
				t.Errorf("%s: the password appears in the output:\n%s", label, o)
			}
			if len(body) > 40 && strings.Contains(o, body[20:60]) {
				t.Errorf("%s: private key material in the output", label)
			}
		}
	}
	// success, debug on (-d and the sshfs_debug / LogLevel variants)
	for _, dbg := range [][]string{{"-d"}, {"-o", "sshfs_debug,sshfs_verbose"}, {"-v", "-o", "LogLevel=DEBUG3"}} {
		m := mountSpec(t, s, spec{
			Opts:  "password_stdin,password_stdout,IdentityFile=" + filepath.ToSlash(priv) + "," + noHostCheck,
			Stdin: pw + "\n", Env: env, Args: dbg,
		})
		os.WriteFile(m.Path("a"), []byte("x"), 0o644)
		m.shutdown()
		check(fmt.Sprint("success ", dbg), m.Stdout.String(), m.Stderr.String())
		if len(m.Stderr.String()) < 20 {
			t.Errorf("debug option %v produced almost no output: %q", dbg, m.Stderr.String())
		}
	}
	// failure (wrong password echoed?), debug on
	s.SetPassword("other")
	code, out, errOut := runFailing(t, s, spec{
		Opts:  "password_stdin,password_stdout,PreferredAuthentications=password," + noHostCheck,
		Stdin: pw + "\n", Env: env, Args: []string{"-d"},
	}, 20*time.Second)
	_ = code
	check("failure", out, errOut)
	// the password is not on the command line either (it can only come from stdin)
	h2 := sha256.Sum256([]byte(pw))
	_ = h2
}

// AC-23: ~/.ssh/config defines Host alias; "alias:" connects with the
// HostName, User, Port and IdentityFile of the entry; -p wins over Port.
func TestAC23_SSHConfig(t *testing.T) {
	s := startServer(t, 1001)
	h, env := home(t)
	_, pub := keygen(t, filepath.Join(h, "keys"), "special", "ed25519", "")
	s.Authorize(pub)
	keyPath := filepath.ToSlash(filepath.Join(h, "keys", "special"))
	cfg := fmt.Sprintf("Host other\n  HostName 192.0.2.1\n  User wrong\n  Port 1\n\nHost alias\n  HostName 127.0.0.1\n  User cfguser\n  Port %d\n  IdentityFile %s\n  ProxyCommand ignored-keyword-here\n  ServerAliveInterval 5\n", s.Port, keyPath)
	os.WriteFile(filepath.Join(h, ".ssh", "config"), []byte(cfg), 0o600)

	// default config, alias as host, no -p, no user
	drive := freeDrive(t)
	p := startProc(t, sshfsExe, "", env, "alias:", drive, "-o", "PreferredAuthentications=publickey,"+noHostCheck)
	waitDrive(t, p, drive)
	if got := s.AuthedUsers(); len(got) == 0 || got[len(got)-1] != "cfguser" {
		t.Errorf("login users %v, want cfguser", got)
	}
	shutdownProc(t, p, drive)

	// -F with another file; -p wins over the config's Port
	cfg2 := filepath.Join(h, "other_config")
	os.WriteFile(cfg2, []byte(fmt.Sprintf("Host a2\n  HostName 127.0.0.1\n  User u2\n  Port 1\n  IdentityFile %s\n", keyPath)), 0o600)
	drive = freeDrive(t)
	p = startProc(t, sshfsExe, "", env, "-F", cfg2, "-p", fmt.Sprint(s.Port), "a2:", drive, "-o", "PreferredAuthentications=publickey,"+noHostCheck)
	waitDrive(t, p, drive)
	if got := s.AuthedUsers(); got[len(got)-1] != "u2" {
		t.Errorf("-F: login users %v", got)
	}
	shutdownProc(t, p, drive)

	// the reverse: config Port is right, -p is wrong -> must fail (proves -p wins)
	cfg3 := filepath.Join(h, "cfg3")
	os.WriteFile(cfg3, []byte(fmt.Sprintf("Host a3\n  HostName 127.0.0.1\n  Port %d\n  IdentityFile %s\n", s.Port, keyPath)), 0o600)
	drive = freeDrive(t)
	p = startProc(t, sshfsExe, "", env, "-F", cfg3, "-p", "1", "a3:", drive, "-o", "ConnectTimeout=3,PreferredAuthentications=publickey,"+noHostCheck)
	if !p.Wait(20*time.Second) || p.exit == 0 {
		t.Errorf("-p 1 did not override the config Port (exit %d, alive %v)\nstderr: %s", p.exit, p.Alive(), p.Stderr.String())
	}
	if !strings.Contains(p.Stderr.String(), "127.0.0.1:1") {
		t.Errorf("stderr should mention 127.0.0.1:1: %q", p.Stderr.String())
	}
	// user@ on the command line wins over the config User
	drive = freeDrive(t)
	p = startProc(t, sshfsExe, "", env, "-F", cfg2, "-p", fmt.Sprint(s.Port), "cli@a2:", drive, "-o", "PreferredAuthentications=publickey,"+noHostCheck)
	waitDrive(t, p, drive)
	if got := s.AuthedUsers(); got[len(got)-1] != "cli" {
		t.Errorf("user@ on the command line: %v", got)
	}
	shutdownProc(t, p, drive)
}

// waitDrive waits until drive shows up (or p ends).
func waitDrive(t *testing.T, p *proc, drive string) {
	t.Helper()
	needMount(t)
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		if !p.Alive() {
			t.Fatalf("sshfs.exe ended early (exit %d)\nstdout: %s\nstderr: %s", p.exit, p.Stdout.String(), p.Stderr.String())
		}
		if _, err := os.Stat(drive + `\`); err == nil {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	p.Kill()
	t.Fatalf("drive %s did not appear\nstderr: %s", drive, p.Stderr.String())
}

func shutdownProc(t *testing.T, p *proc, drive string) {
	m := &mnt{proc: p, Drive: drive}
	m.shutdown()
}
