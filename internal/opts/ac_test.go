package opts

import (
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"
)

const acHome = `C:\Users\tester`

func acParse(t *testing.T, args ...string) (*Config, []string) {
	t.Helper()
	cfg, warn, err := Parse(args, acHome)
	if err != nil {
		t.Fatalf("Parse(%q): %v", args, err)
	}
	return cfg, warn
}

// AC-20: the command lines of the requirement parse to the right host, path,
// mount point and options.
func TestAC20_CommandLines(t *testing.T) {
	type want struct {
		user, host, dir, mount string
		port                   int
	}
	cases := []struct {
		args []string
		want want
	}{
		{[]string{"user@host:", "X:"}, want{"user", "host", "", "X:", 0}},
		{[]string{"user@host:dir", "X:"}, want{"user", "host", "dir", "X:", 0}},
		{[]string{"user@host:dir/sub dir", "X:"}, want{"user", "host", "dir/sub dir", "X:", 0}},
		{[]string{"user@host:/dir", "X:"}, want{"user", "host", "/dir", "X:", 0}},
		{[]string{"user@host:/", "X:"}, want{"user", "host", "/", "X:", 0}},
		{[]string{"[::1]:/dir", "X:"}, want{"", "::1", "/dir", "X:", 0}},
		{[]string{"u@[2001:db8::1]:", "X:"}, want{"u", "2001:db8::1", "", "X:", 0}},
		{[]string{"u@[::1]:rel", "X:"}, want{"u", "::1", "rel", "X:", 0}},
		{[]string{"-p", "2222", "user@host:/dir", "X:"}, want{"user", "host", "/dir", "X:", 2222}},
		{[]string{"-p2222", "user@host:/dir", "X:"}, want{"user", "host", "/dir", "X:", 2222}},
		{[]string{"user@host:/dir", "X:", "-p", "2222"}, want{"user", "host", "/dir", "X:", 2222}},
		{[]string{"user@host:/dir", `\\.\X:`}, want{"user", "host", "/dir", `\\.\X:`, 0}},
		{[]string{"user@host:/dir", "*"}, want{"user", "host", "/dir", "*", 0}},
		{[]string{"user@host:/dir", `C:\mnt\empty`}, want{"user", "host", "/dir", `C:\mnt\empty`, 0}},
		{[]string{"user@host:/dir", "C:/mnt/empty"}, want{"user", "host", "/dir", `C:\mnt\empty`, 0}},
		{[]string{"user@host:/dir", "-f", "-s", "X:"}, want{"user", "host", "/dir", "X:", 0}},
	}
	for _, c := range cases {
		cfg, _ := acParse(t, c.args...)
		got := want{cfg.User, cfg.Host, cfg.RemoteDir, cfg.Mountpoint, cfg.Port}
		if got != c.want {
			t.Errorf("%q: got %+v want %+v", c.args, got, c.want)
		}
	}
}

// AC-20: -o a,b=c -o d, escapes with \, and the interplay with FUSE options.
func TestAC20_Options(t *testing.T) {
	cfg, _ := acParse(t, "u@h:", "X:", "-o", "a,b=c", "-o", "d")
	if !reflect.DeepEqual(cfg.FuseArgs, []string{"-oa", "-ob=c", "-od"}) {
		t.Errorf("FuseArgs = %q", cfg.FuseArgs)
	}
	// -oa,b=c attached form
	cfg, _ = acParse(t, "u@h:", "X:", "-oa,b=c", "-od")
	if !reflect.DeepEqual(cfg.FuseArgs, []string{"-oa", "-ob=c", "-od"}) {
		t.Errorf("attached FuseArgs = %q", cfg.FuseArgs)
	}
	// escaped comma stays inside the value; FUSE gets it escaped again
	cfg, _ = acParse(t, "u@h:", "X:", `-ovolname=my\,disk,allow_other`)
	if !reflect.DeepEqual(cfg.FuseArgs, []string{`-ovolname=my\,disk`, "-oallow_other"}) {
		t.Errorf("escaped comma: %q", cfg.FuseArgs)
	}
	// an escaped comma inside an sshfs-handled option value
	cfg, _ = acParse(t, "u@h:", "X:", `-oCiphers=aes128-ctr\,aes256-ctr`)
	if !reflect.DeepEqual(cfg.Ciphers, []string{"aes128-ctr", "aes256-ctr"}) {
		t.Errorf("Ciphers = %q", cfg.Ciphers)
	}
	// backslash escape
	cfg, _ = acParse(t, "u@h:", "X:", `-ovolname=a\\b`)
	if !reflect.DeepEqual(cfg.FuseArgs, []string{`-ovolname=a\\b`}) {
		t.Errorf(`\\ : %q`, cfg.FuseArgs)
	}
	// repeated options: last wins, IdentityFile accumulates
	cfg, _ = acParse(t, "u@h:", "X:", "-oServerAliveInterval=5", "-oServerAliveInterval=7", "-oIdentityFile=C:/a", "-oIdentityFile=C:/b")
	if cfg.ServerAliveInterval != 7*time.Second || !reflect.DeepEqual(cfg.IdentityFiles, []string{`C:\a`, `C:\b`}) {
		t.Errorf("repeat: %v %q", cfg.ServerAliveInterval, cfg.IdentityFiles)
	}
	// option names: ssh ones case-insensitive, sshfs ones case-sensitive
	cfg, _ = acParse(t, "u@h:", "X:", "-oserveraliveinterval=9", "-oRECONNECT")
	if cfg.ServerAliveInterval != 9*time.Second {
		t.Errorf("ssh option case: %v", cfg.ServerAliveInterval)
	}
	if cfg.Reconnect {
		t.Errorf("sshfs option name must be case-sensitive; RECONNECT went to sshfs")
	}
	// -p equals Port, -d equals debug, -C accepted
	cfg, warn := acParse(t, "u@h:", "X:", "-d", "-C", "-p", "99")
	if !cfg.Debug || cfg.Port != 99 || len(warn) != 1 {
		t.Errorf("-d/-C/-p: %+v %q", cfg, warn)
	}
	// -F
	cfg, _ = acParse(t, "-F", "/cygdrive/d/cfg", "u@h:", "X:")
	if cfg.SSHConfigFile != `D:\cfg` {
		t.Errorf("-F = %q", cfg.SSHConfigFile)
	}
	// ConnectTimeout and friends are seconds
	cfg, _ = acParse(t, "u@h:", "X:", "-oConnectTimeout=3,reply_timeout=4,reconnect_delay=5,ServerAliveCountMax=6,dcache_timeout=7")
	if cfg.ConnectTimeout != 3*time.Second || cfg.ReplyTimeout != 4*time.Second || cfg.ReconnectDelay != 5*time.Second ||
		cfg.ServerAliveCountMax != 6 || cfg.DCacheTimeout != 7*time.Second {
		t.Errorf("%+v", cfg)
	}
	// dir_cache=no / cache=no
	for _, o := range []string{"-odir_cache=no", "-ocache=no"} {
		cfg, _ = acParse(t, "u@h:", "X:", o)
		if cfg.DirCache {
			t.Errorf("%s did not disable the cache", o)
		}
	}
	// help and version
	if _, _, err := Parse([]string{"-h"}, acHome); !errors.Is(err, ErrHelp) {
		t.Errorf("-h: %v", err)
	}
	if _, _, err := Parse([]string{"--help"}, acHome); !errors.Is(err, ErrHelp) {
		t.Errorf("--help: %v", err)
	}
	if _, _, err := Parse([]string{"-V"}, acHome); !errors.Is(err, ErrVersion) {
		t.Errorf("-V: %v", err)
	}
	if _, _, err := Parse([]string{"--version"}, acHome); !errors.Is(err, ErrVersion) {
		t.Errorf("--version: %v", err)
	}
	// -v is accepted
	cfg, _ = acParse(t, "-v", "u@h:", "X:")
	if !cfg.Verbose {
		t.Error("-v")
	}
}

// AC-20: malformed command lines fail with a UsageError.
func TestAC20_Malformed(t *testing.T) {
	for _, args := range [][]string{
		{},
		{"u@h"},
		{"u@h", "X:"},
		{"u@h:"},
		{"u@h:", "X:", "Y:"},
		{"@:", "X:"},
		{":/x", "X:"},
		{"u@h:", "X:", "-o"},
		{"u@h:", "X:", "-p"},
		{"u@h:", "X:", "-p", "abc"},
		{"u@h:", "X:", "-p", "0"},
		{"u@h:", "X:", "-p", "65536"},
		{"u@h:", "X:", "-oPort=0"},
		{"u@h:", "X:", "-oConnectTimeout=abc"},
		{"u@h:", "X:", "-oServerAliveInterval=-1"},
		{"u@h:", "X:", "-oStrictHostKeyChecking=maybe"},
		{"u@h:", "X:", "-oidmap=bogus"},
	} {
		_, _, err := Parse(args, acHome)
		var ue *UsageError
		if !errors.As(err, &ue) {
			t.Errorf("Parse(%q) = %v, want UsageError", args, err)
		}
	}
}

// AC-21: Cygwin style paths in options map to Windows paths.
func TestAC21_PathOptions(t *testing.T) {
	cfg, _ := acParse(t, "u@h:", "X:",
		"-oIdentityFile=/cygdrive/c/Users/x/.ssh/id_rsa",
		"-oUserKnownHostsFile=/dev/null",
		"-oIdentityFile=~/.ssh/key",
		"-oIdentityFile=C:/Users/y/id",
		`-oIdentityFile=D:\keys\k`,
		`-oIdentityFile="C:/with space/k"`)
	want := []string{
		`C:\Users\x\.ssh\id_rsa`,
		`C:\Users\tester\.ssh\key`,
		`C:\Users\y\id`,
		`D:\keys\k`,
		`C:\with space\k`,
	}
	if !reflect.DeepEqual(cfg.IdentityFiles, want) {
		t.Errorf("IdentityFiles\n got %q\nwant %q", cfg.IdentityFiles, want)
	}
	if cfg.KnownHostsFile != "NUL" {
		t.Errorf("KnownHostsFile = %q, want NUL", cfg.KnownHostsFile)
	}
	for _, c := range [][2]string{
		{"/cygdrive/c", `C:\`},
		{"/cygdrive/d/a/b/", `D:\a\b\`},
		{"/cygdrive/E/x", `E:\x`},
		{"~", acHome},
		{"~/", acHome},
		{`~\x`, `C:\Users\tester\x`},
		{"relative/path", "relative/path"},
		{"/cygdrive/cc/x", "/cygdrive/cc/x"}, // not a drive letter
	} {
		cfg, _ = acParse(t, "u@h:", "X:", "-oUserKnownHostsFile="+c[0])
		if cfg.KnownHostsFile != c[1] {
			t.Errorf("UserKnownHostsFile=%s -> %q, want %q", c[0], cfg.KnownHostsFile, c[1])
		}
	}
	cfg, _ = acParse(t, "-F", "~/.ssh/cfg2", "u@h:", "/cygdrive/x/mnt")
	if cfg.SSHConfigFile != `C:\Users\tester\.ssh\cfg2` || cfg.Mountpoint != `X:\mnt` {
		t.Errorf("-F %q, mountpoint %q", cfg.SSHConfigFile, cfg.Mountpoint)
	}
}

// AC-15: each option of the "accepted, no effect" class yields exactly one
// warning, no error, and is not forwarded to WinFsp-FUSE.
func TestAC15_IgnoredOptions(t *testing.T) {
	ignored := []string{
		"ssh_command=ssh", "ssh_command=/usr/bin/ssh.exe", "Compression=yes", "max_conns=4", "no_readahead", "sync_readdir",
		"direct_io", "disable_hardlink", "workaround=rename", "workaround=none", "idmap=file", "uidfile=/etc/passwd",
		"gidfile=/etc/group", "nomap=ignore", "sftp_server=/usr/lib/sftp-server", "ssh_protocol=2",
		// "other OpenSSH option names that upstream sshfs forwards to ssh"
		"AddressFamily=inet", "BatchMode=yes", "BindAddress=1.2.3.4", "BindInterface=eth0", "CertificateFile=x",
		"ChallengeResponseAuthentication=no", "CheckHostIP=no", "Cipher=3des", "CompressionLevel=6",
		"ConnectionAttempts=2", "ControlMaster=auto", "ControlPath=x", "ControlPersist=no", "FingerprintHash=sha256",
		"GlobalKnownHostsFile=x", "GSSAPIAuthentication=no", "GSSAPIDelegateCredentials=no", "HostbasedAuthentication=no",
		"HostbasedKeyTypes=x", "HostKeyAlias=a", "IdentitiesOnly=yes", "IdentityAgent=none", "IPQoS=lowdelay",
		"KbdInteractiveDevices=x", "LocalCommand=x", "NoHostAuthenticationForLocalhost=yes", "NumberOfPasswordPrompts=1",
		"PermitLocalCommand=no", "PKCS11Provider=x", "ProxyUseFdpass=no", "PubkeyAcceptedKeyTypes=ssh-rsa",
		"RekeyLimit=1G", "RevokedHostKeys=x", "RhostsRSAAuthentication=no", "RSAAuthentication=no", "SmartcardDevice=x",
		"TCPKeepAlive=yes", "UpdateHostKeys=yes", "UsePrivilegedPort=no", "VerifyHostKeyDNS=no",
	}
	for _, o := range ignored {
		cfg, warn, err := Parse([]string{"u@h:", "X:", "-o" + o}, acHome)
		if err != nil {
			t.Errorf("-o%s: %v", o, err)
			continue
		}
		if len(warn) != 1 {
			t.Errorf("-o%s: %d warnings %q, want 1", o, len(warn), warn)
		}
		if len(cfg.FuseArgs) != 0 {
			t.Errorf("-o%s: forwarded to FUSE: %q", o, cfg.FuseArgs)
		}
		// ssh option names are case-insensitive
		if i := strings.IndexByte(o, '='); i > 0 {
			lo := strings.ToLower(o[:i]) + o[i:]
			if _, w2, err := Parse([]string{"u@h:", "X:", "-o" + lo}, acHome); err != nil || (len(w2) != 1 && !strings.HasPrefix(o, "ssh_command") && !strings.HasPrefix(o, "max_conns") && !strings.HasPrefix(o, "workaround") && !strings.HasPrefix(o, "idmap") && !strings.HasPrefix(o, "uidfile") && !strings.HasPrefix(o, "gidfile") && !strings.HasPrefix(o, "nomap") && !strings.HasPrefix(o, "sftp_server") && !strings.HasPrefix(o, "ssh_protocol")) {
				t.Errorf("-o%s: %v %q", lo, err, w2)
			}
		}
	}
	// -C
	if _, w, err := Parse([]string{"u@h:", "X:", "-C"}, acHome); err != nil || len(w) != 1 {
		t.Errorf("-C: %v %q", err, w)
	}
	// warning text names the option
	_, w, _ := Parse([]string{"u@h:", "X:", "-ossh_command=foo"}, acHome)
	if len(w) != 1 || !strings.Contains(w[0], "ssh_command") {
		t.Errorf("warning text: %q", w)
	}
	// the silently dropped upstream options (FUSE_OPT_KEY_DISCARD) do not warn
	for _, o := range []string{"auto", "noauto", "user", "nouser", "users", "_netdev", "writeback_cache=no", "unreliable_append"} {
		cfg, w, err := Parse([]string{"u@h:", "X:", "-o" + o}, acHome)
		if err != nil || len(w) != 0 || len(cfg.FuseArgs) != 0 {
			t.Errorf("-o%s: %v %q %q", o, err, w, cfg.FuseArgs)
		}
	}
}

// AC-15: each option of the "rejected" class is a UsageError that says so.
func TestAC15_RejectedOptions(t *testing.T) {
	for _, o := range []string{
		"ProxyJump=bastion", "proxyjump=bastion", "PROXYJUMP=bastion", "ProxyCommand=nc %h %p", "proxycommand=x",
		"directport=2222", "slave", "passive", "ssh_protocol=1",
	} {
		_, _, err := Parse([]string{"u@h:", "X:", "-o" + o}, acHome)
		var ue *UsageError
		if !errors.As(err, &ue) {
			t.Errorf("-o%s: %v, want a UsageError", o, err)
			continue
		}
		if !strings.Contains(ue.Msg, "not supported") {
			t.Errorf("-o%s: message %q does not say 'not supported'", o, ue.Msg)
		}
	}
	// also after other options, in a list, and as "-1"
	for _, args := range [][]string{
		{"u@h:", "X:", "-oreconnect,ProxyJump=x"},
		{"u@h:", "X:", "-o", "ProxyJump=x", "-oreconnect"},
		{"-oProxyCommand=x", "u@h:", "X:"},
		{"u@h:", "X:", "-1"},
	} {
		if _, _, err := Parse(args, acHome); err == nil {
			t.Errorf("Parse(%q) accepted", args)
		}
	}
}

// FR-18: everything else is passed to WinFsp-FUSE unchanged.
func TestAC15_FusePassThrough(t *testing.T) {
	cfg, warn := acParse(t, "u@h:", "X:",
		"-ovolname=Disk,idmap=user,uid=-1,gid=-1,umask=000,create_umask=000,max_readahead=1GB,allow_other,large_read,kernel_cache,follow_symlinks,StrictHostKeyChecking=no,UserKnownHostsFile=/dev/null,password_stdin",
		"--VolumePrefix=\\sshfs\\u@h", "-ofstypename=SSHFS", "-oFileSystemName=SSHFS", "-orellinks")
	if len(warn) != 0 {
		t.Errorf("warnings %q", warn)
	}
	want := []string{"-ovolname=Disk", "-ouid=-1", "-ogid=-1", "-oumask=000", "-ocreate_umask=000", "-omax_readahead=1GB",
		"-oallow_other", "-olarge_read", "-okernel_cache", `--VolumePrefix=\sshfs\u@h`, "-ofstypename=SSHFS", "-oFileSystemName=SSHFS", "-orellinks"}
	if !reflect.DeepEqual(cfg.FuseArgs, want) {
		t.Errorf("FuseArgs\n got %q\nwant %q", cfg.FuseArgs, want)
	}
	if cfg.Idmap != IdmapUser || !cfg.FollowSymlinks || cfg.HostKey != HostKeyNo || !cfg.PasswordStdin || cfg.KnownHostsFile != "NUL" {
		t.Errorf("handled options: %+v", cfg)
	}
}
