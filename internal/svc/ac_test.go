package svc

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/winfsp/sshfs-win/internal/opts"
)

// acEnv is a fake system: one local user "loc" (domain DOM) with a profile.
func acEnv() Env {
	return Env{
		RegDWORD: func(class, name string) (uint32, bool) {
			switch name {
			case "sshfs.rootdir":
				if class == "sshfs.r" || class == "sshfs.kr" {
					return 1, true
				}
			case "Credentials":
				if class == "sshfs" || class == "sshfs.r" {
					return 1, true
				}
				if class == "sshfs.k" || class == "sshfs.kr" {
					return 0, true
				}
			}
			return 0, false
		},
		LookupUser: func(name string) (UserInfo, bool) {
			switch strings.ToLower(name) {
			case "loc", "dom+loc":
				return UserInfo{UID: 197609, GID: 197121, Home: `C:\Users\loc`, Name: "loc"}, true
			}
			return UserInfo{}, false
		},
		FileExists: func(string) bool { return false },
		InstallDir: `C:\Program Files\SSHFS-Win`,
	}
}

// parsed runs BuildArgs and feeds the result to opts.Parse, the way the
// process does.
func parsed(t *testing.T, argv ...string) (*opts.Config, []string) {
	t.Helper()
	args, err := BuildArgs(argv, acEnv())
	if err != nil {
		t.Fatalf("BuildArgs(%q): %v", argv, err)
	}
	cfg, _, err := opts.Parse(args, `C:\Users\loc`)
	if err != nil {
		t.Fatalf("opts.Parse(%q): %v", args, err)
	}
	return cfg, args
}

// AC-1: the four UNC prefixes with LOCUSER=, !PORT and \PATH in every
// combination give the right host, user, port and remote path.
func TestAC1_UNCCombinations(t *testing.T) {
	type variant struct{ loc, instance, port, path string }
	classes := []struct {
		name string
		root bool
	}{{"sshfs", false}, {"sshfs.r", true}, {"sshfs.k", false}, {"sshfs.kr", true}}
	var locs = []string{"", "loc="}
	var ports = []string{"", "!2222", "!1", "!65535"}
	var paths = []string{"", `\a`, `\var\log`, `\a b\c d`, `\x\`, `\ünï\日本語`}

	for _, cl := range classes {
		for _, loc := range locs {
			for _, port := range ports {
				for _, p := range paths {
					prefix := `\` + cl.name + `\` + loc + "rem@example.org" + port + p
					argv := []string{prefix, "X:"}
					if loc != "" {
						argv = append(argv, `DOM\loc`)
					}
					cfg, args := parsed(t, argv...)
					wantPort := 0
					if port != "" {
						fmt.Sscanf(port, "!%d", &wantPort)
					}
					wantDir := strings.ReplaceAll(strings.TrimPrefix(p, `\`), `\`, "/")
					if cl.root {
						wantDir = "/" + wantDir
					}
					if cfg.Host != "example.org" || cfg.User != "rem" || cfg.Port != wantPort || cfg.RemoteDir != wantDir || cfg.Mountpoint != "X:" {
						t.Errorf("%s: host=%q user=%q port=%d dir=%q mount=%q; want example.org rem %d %q X:\nargs: %q",
							prefix, cfg.Host, cfg.User, cfg.Port, cfg.RemoteDir, cfg.Mountpoint, wantPort, wantDir, args)
					}
					// the volume prefix is the prefix as given
					found := false
					for _, a := range cfg.FuseArgs {
						if a == "--VolumePrefix="+prefix {
							found = true
						}
					}
					if !found {
						t.Errorf("%s: VolumePrefix missing in %q", prefix, cfg.FuseArgs)
					}
				}
			}
		}
	}
}

// AC-1 (alias form of README): \sshfs.k\alias and \sshfs.k\alias\path.
func TestAC1_Alias(t *testing.T) {
	cfg, _ := parsed(t, `\sshfs.k\myalias`, "X:", `DOM\loc`)
	if cfg.Host != "myalias" || cfg.User != "loc" && cfg.User != "" || cfg.RemoteDir != "" {
		t.Errorf("%+v", cfg)
	}
	cfg, _ = parsed(t, `\sshfs.kr\myalias\etc`, "X:", `DOM\loc`)
	if cfg.Host != "myalias" || cfg.RemoteDir != "/etc" {
		t.Errorf("%+v", cfg)
	}
	// the default user for an alias is the local user (sshfs_win_default_user)
	if cfg.DefaultUser != "loc" {
		t.Errorf("DefaultUser = %q", cfg.DefaultUser)
	}
}

// AC-1: sshfs.rootdir and the authentication options follow the registry.
func TestAC1_RegistryDrivenOptions(t *testing.T) {
	a, _ := BuildArgs([]string{`\sshfs.kr\u@h\p`, "X:", `DOM\loc`}, acEnv())
	joined := strings.Join(a, "\x00")
	if !strings.Contains(joined, "u@h:/p") {
		t.Errorf("rootdir not honoured: %q", a)
	}
	if strings.Contains(joined, "password_stdin") || !strings.Contains(joined, "-oPreferredAuthentications=publickey") {
		t.Errorf("key class must not take password: %q", a)
	}
	a, _ = BuildArgs([]string{`\sshfs\u@h\p`, "X:", `DOM\loc`}, acEnv())
	joined = strings.Join(a, "\x00")
	if !strings.Contains(joined, "u@h:p") || !strings.Contains(joined, "-opassword_stdin,password_stdout") {
		t.Errorf("password class: %q", a)
	}
	// The mandatory defaults of the Launcher service
	for _, want := range []string{"-f", "-orellinks", "-ofstypename=SSHFS", "-oStrictHostKeyChecking=accept-new",
		"-oServerAliveInterval=15", "-oServerAliveCountMax=3", "-oConnectTimeout=10", "-oreply_timeout=60",
		"-oreconnect_delay=5", "-oreconnect"} {
		found := false
		for _, x := range a {
			if x == want {
				found = true
			}
		}
		if !found {
			t.Errorf("default %s missing", want)
		}
	}
}

// AC-1/FR-19: extra options after %U come last and survive Parse
// (GroupReadWrite.reg and ServerAliveInterval.reg command lines).
func TestAC1_RegExtraOptions(t *testing.T) {
	cfg, args := parsed(t, `\sshfs\u@h`, "X:", `DOM\loc`, "-o", "create_file_umask=0117,create_dir_umask=0007")
	if args[len(args)-2] != "-o" {
		t.Errorf("extra options not last: %q", args)
	}
	hasFile, hasDir := false, false
	for _, a := range cfg.FuseArgs {
		if a == "-ocreate_file_umask=0117" {
			hasFile = true
		}
		if a == "-ocreate_dir_umask=0007" {
			hasDir = true
		}
	}
	if !hasFile || !hasDir {
		t.Errorf("umask options not forwarded to FUSE: %q", cfg.FuseArgs)
	}
	cfg, _ = parsed(t, `\sshfs\u@h`, "X:", `DOM\loc`, "-o", "ServerAliveInterval=30")
	if cfg.ServerAliveInterval.Seconds() != 30 {
		t.Errorf("ServerAliveInterval = %v (extra option must override the default 15)", cfg.ServerAliveInterval)
	}
}

// AC-1: no argument may be truncated, whatever its length.
func TestAC1_NoTruncation(t *testing.T) {
	for _, n := range []int{255, 256, 1023, 1024, 4096, 20000} {
		host := strings.Repeat("h", n)
		user := strings.Repeat("u", n)
		path := strings.Repeat("p", n)
		cfg, _ := parsed(t, `\sshfs\`+user+"@"+host+`\`+path, "X:", `DOM\loc`)
		if cfg.User != user || cfg.Host != host || cfg.RemoteDir != path {
			t.Errorf("n=%d: truncated (user %d host %d dir %d)", n, len(cfg.User), len(cfg.Host), len(cfg.RemoteDir))
		}
	}
	long := strings.Repeat("l", 3000)
	cfg, _ := parsed(t, `\sshfs\`+long+`=u@h`, "X:", long)
	if cfg.Host != "h" {
		t.Errorf("long LOCUSER: %+v", cfg)
	}
}

// AC-2: every one of these must be rejected with a *UsageError (exit code 2
// in sshfs-win.exe) before anything else happens.
func TestAC2_Rejected(t *testing.T) {
	cases := [][]string{
		{`\sshfs\-ofoo@host`, "X:"},
		{`\sshfs\-oProxyCommand=evil@host`, "X:", `DOM\loc`}, // LOCUSER is a different user
		{`\sshfs\-ofoo@host`, "X:", `DOM\loc`},
		{`\sshfs\-`, "X:"},
		{`\sshfs\`, "X:"},
		{`\sshfs`, "X:"},
		{`\sshfs\\`, "X:"},
		{`\sshfs\!22`, "X:"},
		{`\sshfs\loc=`, "X:", `DOM\loc`},
		{`\sshfs\u@h!22x`, "X:"},
		{`\sshfs\u@h!x22`, "X:"},
		{`\sshfs\u@h!0`, "X:"},
		{`\sshfs\u@h!00`, "X:"},
		{`\sshfs\u@h!65536`, "X:"},
		{`\sshfs\u@h!70000`, "X:"},
		{`\sshfs\u@h!99999999999999999999`, "X:"},
		{`\sshfs\u@h!-1`, "X:"},
		{`\sshfs\u@h!+22`, "X:"},
		{`\sshfs\u@h! 22`, "X:"},
		{`\sshfs\u@h!0x16`, "X:"},
		{`\sshfs\u@h!`, "X:"},
		{`\sshfs\u@h!22\path`, "X:", "bad", "-o", "x"}, // placeholder, replaced below
	}
	// the last placeholder is a valid one; remove it
	cases = cases[:len(cases)-1]
	for _, argv := range cases {
		_, err := BuildArgs(argv, acEnv())
		var ue *UsageError
		if !errors.As(err, &ue) {
			t.Errorf("%q: want *UsageError, got %v", argv, err)
		}
	}
	// LOCUSER different from the caller
	for _, argv := range [][]string{
		{`\sshfs\other=u@h`, "X:", `DOM\loc`},
		{`\sshfs\DOM+other=u@h`, "X:", `DOM\loc`},
		{`\sshfs\OTHERDOM+loc=u@h`, "X:", `DOM\loc`},
		{`\sshfs\lo=u@h`, "X:", `DOM\loc`},
		{`\sshfs\loc2=u@h`, "X:", `DOM\loc`},
		{`\sshfs\ loc=u@h`, "X:", `DOM\loc`},
		{`\sshfs\other=u@h`, "X:", `"DOM\loc"`},
		{`\sshfs\other=u@h`, "X:", `loc`},
	} {
		_, err := BuildArgs(argv, acEnv())
		var ue *UsageError
		if !errors.As(err, &ue) {
			t.Errorf("%q: LOCUSER mismatch accepted (%v)", argv, err)
		}
	}
	// and the same names are accepted when they do match
	for _, argv := range [][]string{
		{`\sshfs\loc=u@h`, "X:", `DOM\loc`},
		{`\sshfs\LOC=u@h`, "X:", `dom\Loc`},
		{`\sshfs\DOM+loc=u@h`, "X:", `DOM\loc`},
		{`\sshfs\loc=u@h`, "X:", `"DOM\loc"`},
		{`\sshfs\loc=u@h`, "X:", `loc`},
		{`\sshfs\u@h!65535`, "X:", `DOM\loc`},
		{`\sshfs\u@h!1`, "X:", `DOM\loc`},
	} {
		if _, err := BuildArgs(argv, acEnv()); err != nil {
			t.Errorf("%q: %v", argv, err)
		}
	}
}

// AC-2/NFR-3: nothing in the UNC path becomes an option. The remote operand
// of the generated command line always starts with the user@host given and
// opts.Parse keeps it as the remote, whatever the path says.
func TestAC2_NoOptionInjection(t *testing.T) {
	evil := []string{`\sshfs\u@h\-oProxyCommand=calc`, `\sshfs\u@h\--help`, `\sshfs\u@h!22\-o\x`, `\sshfs.r\u@h\-V`}
	for _, p := range evil {
		cfg, args := parsed(t, p, "X:", `DOM\loc`)
		if cfg.Host != "h" || cfg.User != "u" {
			t.Errorf("%s: %+v", p, cfg)
		}
		if !strings.HasPrefix(cfg.RemoteDir, "-") && !strings.HasPrefix(cfg.RemoteDir, "/-") {
			t.Errorf("%s: dir %q", p, cfg.RemoteDir)
		}
		// no ProxyCommand etc. may be created
		for _, a := range args {
			if strings.Contains(a, "ProxyCommand") && !strings.HasPrefix(a, "u@h:") && !strings.HasPrefix(a, "--VolumePrefix=") {
				t.Errorf("%s: option leaked: %q", p, a)
			}
		}
	}
}
