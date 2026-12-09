package opts

import (
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"
)

const home = `C:\Users\bob`

func mustParse(t *testing.T, args ...string) (*Config, []string) {
	t.Helper()
	cfg, warn, err := Parse(args, home)
	if err != nil {
		t.Fatalf("Parse(%q): %v", args, err)
	}
	return cfg, warn
}

func TestRemote(t *testing.T) {
	cases := []struct {
		arg, user, host, dir string
	}{
		{"user@host:", "user", "host", ""},
		{"user@host:dir", "user", "host", "dir"},
		{"user@host:/dir", "user", "host", "/dir"},
		{"[::1]:/dir", "", "::1", "/dir"},
		{"u@[fe80::1]:x", "u", "fe80::1", "x"},
		{"a@b@host:/p@q:r", "a@b", "host", "/p@q:r"},
		{"alias:", "", "alias", ""},
	}
	for _, c := range cases {
		cfg, _ := mustParse(t, c.arg, "X:")
		if cfg.User != c.user || cfg.Host != c.host || cfg.RemoteDir != c.dir || cfg.Mountpoint != "X:" {
			t.Errorf("%q: got user=%q host=%q dir=%q", c.arg, cfg.User, cfg.Host, cfg.RemoteDir)
		}
	}
}

func TestUsageErrors(t *testing.T) {
	for _, args := range [][]string{
		{"hostonly", "X:"},
		{"h:", "X:", "extra"},
		{"h:"},
		{},
		{":dir", "X:"},
		{"h:", "X:", "-o"},
		{"h:", "X:", "-p", "0"},
		{"h:", "X:", "-p", "70000"},
		{"h:", "X:", "-oreconnect=1"},
		{"h:", "X:", "-oreply_timeout"},
	} {
		_, _, err := Parse(args, home)
		var ue *UsageError
		if !errors.As(err, &ue) {
			t.Errorf("Parse(%q) = %v, want UsageError", args, err)
		}
	}
}

func TestHelpVersion(t *testing.T) {
	if _, _, err := Parse([]string{"-h"}, home); err != ErrHelp {
		t.Errorf("-h: %v", err)
	}
	if _, _, err := Parse([]string{"--version"}, home); err != ErrVersion {
		t.Errorf("--version: %v", err)
	}
}

func TestOptions(t *testing.T) {
	cfg, warn := mustParse(t, "-p", "2222", "-o", "reconnect,ServerAliveInterval=15", "-oreply_timeout=60,volname=a\\,b",
		"-o", "IdentityFile=/cygdrive/c/k1", "-oidentityfile=~/.ssh/k2", "-oUserKnownHostsFile=/dev/null",
		"-ouid=-1,gid=-1", "--VolumePrefix=\\sshfs\\u@h", "u@h:/d", "X:", "-d", "-C")
	if cfg.Port != 2222 || !cfg.Reconnect || cfg.ServerAliveInterval != 15*time.Second || cfg.ReplyTimeout != 60*time.Second {
		t.Errorf("bad cfg %+v", cfg)
	}
	if !reflect.DeepEqual(cfg.IdentityFiles, []string{`C:\k1`, `C:\Users\bob\.ssh\k2`}) {
		t.Errorf("IdentityFiles = %q", cfg.IdentityFiles)
	}
	if cfg.KnownHostsFile != "NUL" {
		t.Errorf("KnownHostsFile = %q", cfg.KnownHostsFile)
	}
	wantFuse := []string{`-ovolname=a\,b`, "-ouid=-1", "-ogid=-1", `--VolumePrefix=\sshfs\u@h`, "-d"}
	if !reflect.DeepEqual(cfg.FuseArgs, wantFuse) {
		t.Errorf("FuseArgs = %q, want %q", cfg.FuseArgs, wantFuse)
	}
	if !cfg.Debug || len(warn) != 1 || !strings.Contains(warn[0], "Compression") {
		t.Errorf("Debug=%v warnings=%q", cfg.Debug, warn)
	}
}

func TestDefaults(t *testing.T) {
	cfg, _ := mustParse(t, "h:", "X:")
	if cfg.HostKey != HostKeyAcceptNew || cfg.ServerAliveCountMax != 3 || !cfg.DirCache || cfg.DCacheTimeout != 20*time.Second {
		t.Errorf("bad defaults %+v", cfg)
	}
}

func TestUserPriority(t *testing.T) {
	cfg, _ := mustParse(t, "-oUser=a", "b@h:", "X:")
	if cfg.User != "b" {
		t.Errorf("User = %q", cfg.User)
	}
	cfg, _ = mustParse(t, "-oUser=a", "h:", "X:", "-oHostName=real")
	if cfg.User != "a" || cfg.HostName != "real" || cfg.Host != "h" {
		t.Errorf("User=%q HostName=%q", cfg.User, cfg.HostName)
	}
}

func TestClassification(t *testing.T) {
	for _, o := range []string{"ProxyJump=x", "proxycommand=x", "directport=22", "slave", "passive", "ssh_protocol=1"} {
		_, _, err := Parse([]string{"h:", "X:", "-o" + o}, home)
		var ue *UsageError
		if !errors.As(err, &ue) || !strings.Contains(ue.Msg, "not supported") {
			t.Errorf("%s: %v", o, err)
		}
	}
	if _, _, err := Parse([]string{"h:", "X:", "-1"}, home); err == nil {
		t.Errorf("-1 accepted")
	}
	for _, o := range []string{"ssh_command=x", "max_conns=2", "idmap=file", "ssh_protocol=2", "Compression=yes", "dcache_max_size=1", "PubkeyAcceptedKeyTypes=x", "BatchMode=yes"} {
		cfg, warn := mustParse(t, "h:", "X:", "-o"+o)
		if len(warn) != 1 || len(cfg.FuseArgs) != 0 {
			t.Errorf("%s: warn=%q fuse=%q", o, warn, cfg.FuseArgs)
		}
	}
	for _, o := range []string{"auto", "user", "_netdev", "writeback_cache=no"} {
		cfg, warn := mustParse(t, "h:", "X:", "-o"+o)
		if len(warn) != 0 || len(cfg.FuseArgs) != 0 {
			t.Errorf("%s: warn=%q fuse=%q", o, warn, cfg.FuseArgs)
		}
	}
	cfg, _ := mustParse(t, "h:", "X:", "-oallow_other,large_read,kernel_cache,max_readahead=1GB,umask=000")
	if len(cfg.FuseArgs) != 5 {
		t.Errorf("FuseArgs = %q", cfg.FuseArgs)
	}
	cfg, _ = mustParse(t, "h:", "X:", "-oStrictHostKeyChecking=no,PasswordAuthentication=no,idmap=user,password_stdin")
	if cfg.HostKey != HostKeyNo || cfg.PasswordAuth != No || cfg.Idmap != IdmapUser || !cfg.PasswordStdin {
		t.Errorf("bad cfg %+v", cfg)
	}
}

func TestSplitOptions(t *testing.T) {
	got := splitOptions(`a,b=c\,d,e=f\\g,h=C:\x`)
	want := []string{"a", "b=c,d", `e=f\g`, `h=C:\x`}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %q want %q", got, want)
	}
}
