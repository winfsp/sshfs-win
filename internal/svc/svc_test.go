package svc

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/winfsp/sshfs-win/internal/opts"
	"github.com/winfsp/sshfs-win/internal/sshconn"
)

func testEnv(creds uint32) Env {
	return Env{
		RegDWORD: func(class, name string) (uint32, bool) {
			switch name {
			case "sshfs.rootdir":
				if strings.HasSuffix(class, "r") {
					return 1, true
				}
				return 0, false
			case "Credentials":
				if strings.Contains(class, ".k") {
					return 0, true
				}
				return creds, true
			}
			return 0, false
		},
		LookupUser: func(name string) (UserInfo, bool) {
			switch strings.ToLower(name) {
			case "bob", "dom+bob":
				return UserInfo{UID: 1001, GID: 513, Home: `C:\Users\bob`, Name: "bob"}, true
			}
			return UserInfo{}, false
		},
		FileExists: func(p string) bool { return p == `C:\Users\bob\.ssh\config` },
		InstallDir: `C:\Program Files\SSHFS-Win`,
	}
}

func remoteOf(args []string) (remote, mount string) {
	for i, a := range args {
		if !strings.HasPrefix(a, "-") && i > 0 && args[i-1] != "-F" {
			return a, args[i+1]
		}
	}
	return "", ""
}

func has(args []string, s string) bool {
	for _, a := range args {
		if a == s {
			return true
		}
	}
	return false
}

func TestBuildArgsFull(t *testing.T) {
	args, err := BuildArgs([]string{`\sshfs\bob@host`, "X:", `DOM\bob`}, testEnv(1))
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"-f", "-orellinks", "-ofstypename=SSHFS", "-oStrictHostKeyChecking=accept-new",
		"-oServerAliveInterval=15", "-oServerAliveCountMax=3", "-oConnectTimeout=10",
		"-oreply_timeout=60", "-oreconnect_delay=5", "-oreconnect",
		"-ouid=1001,gid=513",
		"-opassword_stdin,password_stdout",
		`-oPreferredAuthentications=keyboard-interactive\,password`,
		`-osshfs_win_home=C:\\Users\\bob`,
		`-oUserKnownHostsFile=C:\\Users\\bob\\.ssh\\known_hosts`,
		"-F", `C:\Users\bob\.ssh\config`,
		"-osshfs_win_default_user=bob",
		`--VolumePrefix=\sshfs\bob@host`,
		"bob@host:", "X:",
	}
	if !reflect.DeepEqual(args, want) {
		t.Errorf("got\n%q\nwant\n%q", args, want)
	}
}

func TestBuildArgsParse(t *testing.T) {
	cases := []struct {
		prefix, caller, remote, port string
	}{
		{`\sshfs\alice@host`, "", "alice@host:", ""},
		{`\sshfs.r\alice@host`, "", "alice@host:/", ""},
		{`\sshfs\alice@host!2222\var\log`, "", "alice@host:var/log", "-oPort=2222"},
		{`\sshfs.r\alice@host!2222\var\log`, "", "alice@host:/var/log", "-oPort=2222"},
		{`\sshfs.k\bob=alice@host\x`, "bob", "alice@host:x", ""},
		{`\sshfs.kr\DOM+bob=alice@host`, `DOM\bob`, "alice@host:/", ""},
		{`\sshfs.k\alias`, "bob", "alias:", ""},
		{`\\sshfs\alice@host`, "", "alice@host:", ""},
	}
	for _, c := range cases {
		argv := []string{c.prefix, "X:"}
		if c.caller != "" {
			argv = append(argv, c.caller)
		}
		args, err := BuildArgs(argv, testEnv(1))
		if err != nil {
			t.Errorf("%s: %v", c.prefix, err)
			continue
		}
		remote, mount := remoteOf(args)
		if remote != c.remote || mount != "X:" {
			t.Errorf("%s: remote %q mount %q, want %q", c.prefix, remote, mount, c.remote)
		}
		hasPort := false
		for _, a := range args {
			if strings.HasPrefix(a, "-oPort=") {
				hasPort = true
				if a != c.port {
					t.Errorf("%s: %s", c.prefix, a)
				}
			}
		}
		if hasPort != (c.port != "") {
			t.Errorf("%s: port option mismatch %q", c.prefix, args)
		}
	}
}

func TestBuildArgsKeyAuth(t *testing.T) {
	args, err := BuildArgs([]string{`\sshfs.k\bob@host`, "X:", "bob", "-ovolname=x"}, testEnv(1))
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{"-oPreferredAuthentications=publickey",
		`-osshfs_win_home=C:\\Users\\bob`} {
		if !has(args, s) {
			t.Errorf("missing %s in %q", s, args)
		}
	}
	if args[len(args)-1] != "-ovolname=x" || has(args, "-opassword_stdin,password_stdout") {
		t.Errorf("args %q", args)
	}

	// unknown user: no identity files, install dir known_hosts, uid=-1
	args, err = BuildArgs([]string{`\sshfs.k\carol@host`, "X:", "carol"}, testEnv(0))
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{"-ouid=-1,gid=-1", `-oUserKnownHostsFile=C:\\Program Files\\SSHFS-Win\\etc\\known_hosts`} {
		if !has(args, s) {
			t.Errorf("missing %s in %q", s, args)
		}
	}
	for _, a := range args {
		if strings.HasPrefix(a, "-oIdentityFile") || a == "-F" || strings.HasPrefix(a, "-osshfs_win_") {
			t.Errorf("unexpected %s", a)
		}
	}
}

func TestBuildArgsRejects(t *testing.T) {
	for _, argv := range [][]string{
		{`\sshfs\-ofoo@host`, "X:"},
		{`\sshfs\`, "X:"},
		{`\sshfs\bob=`, "X:"},
		{`\sshfs\u@h!22x`, "X:"},
		{`\sshfs\u@h!0`, "X:"},
		{`\sshfs\u@h!70000`, "X:"},
		{`\sshfs\u@h!`, "X:"},
		{`\sshfs\mallory=u@h`, "X:", `DOM\bob`},
		{`\sshfs\x`},
	} {
		_, err := BuildArgs(argv, testEnv(1))
		var ue *UsageError
		if !errors.As(err, &ue) {
			t.Errorf("%q: %v", argv, err)
		}
	}
	// LOCUSER matches the caller with or without domain, case-insensitively
	for _, argv := range [][]string{
		{`\sshfs\BOB=u@h`, "X:", `DOM\bob`},
		{`\sshfs\dom+bob=u@h`, "X:", `DOM\bob`},
		{`\sshfs\bob=u@h`, "X:", `"DOM\bob"`},
	} {
		if _, err := BuildArgs(argv, testEnv(1)); err != nil {
			t.Errorf("%q: %v", argv, err)
		}
	}
}

func TestBuildArgsLongPrefix(t *testing.T) {
	long := strings.Repeat("d", 5000)
	args, err := BuildArgs([]string{`\sshfs\u@h\` + long, "X:"}, testEnv(1))
	if err != nil {
		t.Fatal(err)
	}
	if r, _ := remoteOf(args); r != "u@h:"+long {
		t.Errorf("remote truncated: %d", len(r))
	}
}

// US-8: the key of an alias in the user's ssh config file is used.
func TestAliasIdentityFile(t *testing.T) {
	home := t.TempDir()
	os.Mkdir(filepath.Join(home, ".ssh"), 0o700)
	os.WriteFile(filepath.Join(home, ".ssh", "config"), []byte("Host alias\n  HostName real\n  User cfguser\n  IdentityFile ~/.ssh/special\n"), 0o600)
	env := testEnv(1)
	env.LookupUser = func(string) (UserInfo, bool) { return UserInfo{UID: 1, GID: 2, Home: home, Name: "bob"}, true }
	env.FileExists = func(string) bool { return true }
	args, err := BuildArgs([]string{`\sshfs.k\alias`, "X:", "bob"}, env)
	if err != nil {
		t.Fatal(err)
	}
	cfg, _, err := opts.Parse(args, `C:\nowhere`)
	if err != nil {
		t.Fatal(err)
	}
	p, err := sshconn.Resolve(cfg, cfg.HomeDir, "SYSTEM", nil)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.HomeDir != home || p.Host != "real" || p.User != "cfguser" ||
		!reflect.DeepEqual(p.IdentityFiles, []string{filepath.Join(home, ".ssh", "special")}) {
		t.Errorf("home %q, params %+v", cfg.HomeDir, p)
	}
}

// Password mode does not try keys, unless the extra options say so.
func TestPasswordModeMethods(t *testing.T) {
	for _, c := range []struct {
		extra []string
		want  []string
	}{
		{nil, []string{"keyboard-interactive", "password"}},
		{[]string{`-oPreferredAuthentications=publickey\,password`}, []string{"publickey", "password"}},
	} {
		args, err := BuildArgs(append([]string{`\sshfs\u@host`, "X:", "bob"}, c.extra...), testEnv(1))
		if err != nil {
			t.Fatal(err)
		}
		cfg, _, err := opts.Parse(args, `C:\nowhere`)
		if err != nil {
			t.Fatal(err)
		}
		cfg.HomeDir = t.TempDir()
		cfg.SSHConfigFile = ""
		p, err := sshconn.Resolve(cfg, cfg.HomeDir, "SYSTEM", nil)
		if err != nil {
			t.Fatal(err)
		}
		if !cfg.PasswordStdin || !cfg.PasswordStdout || len(cfg.FuseArgs) == 0 || !reflect.DeepEqual(p.Methods, c.want) {
			t.Errorf("methods %q, want %q", p.Methods, c.want)
		}
		for _, a := range cfg.FuseArgs {
			if strings.Contains(a, "password") {
				t.Errorf("%q passed to WinFsp-FUSE", a)
			}
		}
	}
}
