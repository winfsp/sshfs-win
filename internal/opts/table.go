package opts

import (
	"path/filepath"
	"strings"

	"github.com/winfsp/sshfs-win/internal/pathconv"
)

type kind int

const (
	kindImplemented kind = iota
	kindIgnored
	kindRejected
)

type entry struct {
	kind kind
	ssh  bool // ssh option: name compared case-insensitively
	flag bool // takes no value
	set  func(p *parser, name, value string) error
}

// discarded options are dropped silently, as upstream does with
// FUSE_OPT_KEY_DISCARD. They are matched against the whole option string,
// case-sensitively.
var discarded = map[string]bool{
	"writeback_cache=no": true,
	"unreliable_append":  true,
	"auto":               true,
	"noauto":             true,
	"user":               true,
	"nouser":             true,
	"users":              true,
	"_netdev":            true,
}

// sshfsTable holds the sshfs options; names are case-sensitive.
var sshfsTable = map[string]*entry{
	// implemented
	"password_stdin":     flagOpt(func(c *Config) { c.PasswordStdin = true }),
	"password_stdout":    flagOpt(func(c *Config) { c.PasswordStdout = true }),
	"reconnect":          flagOpt(func(c *Config) { c.Reconnect = true }),
	"delay_connect":      flagOpt(func(c *Config) { c.DelayConnect = true }),
	"no_check_root":      flagOpt(func(c *Config) { c.NoCheckRoot = true }),
	"sshfs_sync":         flagOpt(func(c *Config) { c.SyncWrite = true }),
	"follow_symlinks":    flagOpt(func(c *Config) { c.FollowSymlinks = true }),
	"transform_symlinks": flagOpt(func(c *Config) { c.TransformSymlinks = true }),
	"sshfs_debug":        flagOpt(func(c *Config) { c.Debug = true }),
	"sshfs_verbose":      flagOpt(func(c *Config) { c.Verbose = true }),
	"verbose":            flagOpt(func(c *Config) { c.Verbose = true }),
	"debug": flagOpt(func(c *Config) {
		c.Debug = true
		c.FuseArgs = append(c.FuseArgs, "-d")
	}),
	"reconnect_delay": valueOpt(func(p *parser, name, v string) (err error) {
		p.cfg.ReconnectDelay, err = parseSeconds(name, v)
		return
	}),
	"reply_timeout": valueOpt(func(p *parser, name, v string) (err error) {
		p.cfg.ReplyTimeout, err = parseSeconds(name, v)
		return
	}),
	"dcache_timeout": valueOpt(func(p *parser, name, v string) (err error) {
		p.cfg.DCacheTimeout, err = parseSeconds(name, v)
		return
	}),
	"max_read": valueOpt(func(p *parser, name, v string) (err error) {
		p.cfg.MaxRead, err = parseUint(name, v)
		return
	}),
	"max_write": valueOpt(func(p *parser, name, v string) (err error) {
		p.cfg.MaxWrite, err = parseUint(name, v)
		return
	}),
	"dir_cache": valueOpt(setDirCache),
	"cache":     valueOpt(setDirCache),
	"idmap": valueOpt(func(p *parser, name, v string) error {
		switch v {
		case "none":
			p.cfg.Idmap = IdmapNone
		case "user":
			p.cfg.Idmap = IdmapUser
		case "file":
			p.warn("option 'idmap=file' is not supported and has no effect")
		default:
			return usageErrorf("option '%s': invalid value '%s'", name, v)
		}
		return nil
	}),
	"ssh_protocol": valueOpt(func(p *parser, name, v string) error {
		switch v {
		case "2":
			p.warn("option '%s' is not supported and has no effect", name)
		case "1":
			return usageErrorf("option '%s=1' is not supported", name)
		default:
			return usageErrorf("option '%s': invalid value '%s'", name, v)
		}
		return nil
	}),
	"sshfs_win_home": valueOpt(func(p *parser, name, v string) error {
		// Never fall back to the process's home because of a bad value:
		// this option also restricts which files may be used.
		if !filepath.IsAbs(v) {
			return usageErrorf("option '%s': '%s' is not an absolute path", name, v)
		}
		p.cfg.HomeDir = v
		return nil
	}),
	"sshfs_win_default_user": valueOpt(func(p *parser, name, v string) error {
		p.cfg.DefaultUser = v
		return nil
	}),

	// ignored
	"ssh_command":               ignored,
	"max_conns":                 ignored,
	"no_readahead":              ignored,
	"sync_readdir":              ignored,
	"direct_io":                 ignored,
	"disable_hardlink":          ignored,
	"workaround":                ignored,
	"uidfile":                   ignored,
	"gidfile":                   ignored,
	"nomap":                     ignored,
	"sftp_server":               ignored,
	"dcache_max_size":           ignored,
	"dcache_stat_timeout":       ignored,
	"dcache_link_timeout":       ignored,
	"dcache_dir_timeout":        ignored,
	"dcache_clean_interval":     ignored,
	"dcache_min_clean_interval": ignored,

	// rejected
	"directport": rejected,
	"slave":      rejected,
	"passive":    rejected,
}

// sshTable holds the ssh options, keyed by lower-case name.
var sshTable = map[string]*entry{}

var sshImplemented = map[string]func(p *parser, name, v string) error{
	"Port": func(p *parser, name, v string) error {
		n, err := parseUint(name, v)
		if err != nil || n < 1 || n > 65535 {
			return usageErrorf("invalid port '%s'", v)
		}
		p.cfg.Port = n
		return nil
	},
	"User": func(p *parser, name, v string) error {
		p.optUser = v
		return nil
	},
	"HostName": func(p *parser, name, v string) error {
		p.cfg.HostName = v
		return nil
	},
	"IdentityFile": func(p *parser, name, v string) error {
		p.cfg.IdentityFiles = append(p.cfg.IdentityFiles, pathconv.ToWindows(unquote(v), p.home))
		return nil
	},
	"UserKnownHostsFile": func(p *parser, name, v string) error {
		p.cfg.KnownHostsFile = pathconv.ToWindows(unquote(v), p.home)
		return nil
	},
	"StrictHostKeyChecking": func(p *parser, name, v string) error {
		switch strings.ToLower(v) {
		case "accept-new":
			p.cfg.HostKey = HostKeyAcceptNew
		case "yes":
			p.cfg.HostKey = HostKeyYes
		case "ask":
			p.cfg.HostKey = HostKeyYes
			p.warn("StrictHostKeyChecking=ask is treated as yes")
		case "no", "off":
			p.cfg.HostKey = HostKeyNo
		default:
			return usageErrorf("option '%s': invalid value '%s'", name, v)
		}
		return nil
	},
	"PreferredAuthentications": func(p *parser, name, v string) error {
		p.cfg.PreferredAuth = parseList(v)
		return nil
	},
	"PasswordAuthentication": func(p *parser, name, v string) (err error) {
		p.cfg.PasswordAuth, err = parseTri(name, v)
		return
	},
	"PubkeyAuthentication": func(p *parser, name, v string) (err error) {
		p.cfg.PubkeyAuth, err = parseTri(name, v)
		return
	},
	"KbdInteractiveAuthentication": func(p *parser, name, v string) (err error) {
		p.cfg.KbdAuth, err = parseTri(name, v)
		return
	},
	"Ciphers": func(p *parser, name, v string) error {
		p.cfg.Ciphers = parseList(v)
		return nil
	},
	"MACs": func(p *parser, name, v string) error {
		p.cfg.MACs = parseList(v)
		return nil
	},
	"KexAlgorithms": func(p *parser, name, v string) error {
		p.cfg.Kex = parseList(v)
		return nil
	},
	"HostKeyAlgorithms": func(p *parser, name, v string) error {
		p.cfg.HostKeyAlgos = parseList(v)
		return nil
	},
	"LogLevel": func(p *parser, name, v string) error {
		switch strings.ToUpper(v) {
		case "DEBUG", "DEBUG1", "DEBUG2", "DEBUG3":
			p.cfg.Debug = true
		case "VERBOSE":
			p.cfg.Verbose = true
		case "QUIET", "FATAL", "ERROR", "INFO":
		default:
			return usageErrorf("option '%s': invalid value '%s'", name, v)
		}
		return nil
	},
	"ServerAliveInterval": func(p *parser, name, v string) (err error) {
		p.cfg.ServerAliveInterval, err = parseSeconds(name, v)
		return
	},
	"ServerAliveCountMax": func(p *parser, name, v string) (err error) {
		p.cfg.ServerAliveCountMax, err = parseUint(name, v)
		return
	},
	"ConnectTimeout": func(p *parser, name, v string) (err error) {
		p.cfg.ConnectTimeout, err = parseSeconds(name, v)
		return
	},
}

// sshIgnored are the OpenSSH option names that upstream sshfs passes to ssh
// (its ssh_opts[] array) and that this implementation neither implements nor
// rejects.
var sshIgnored = []string{
	"AddressFamily",
	"BatchMode",
	"BindAddress",
	"BindInterface",
	"CertificateFile",
	"ChallengeResponseAuthentication",
	"CheckHostIP",
	"Cipher",
	"Compression",
	"CompressionLevel",
	"ConnectionAttempts",
	"ControlMaster",
	"ControlPath",
	"ControlPersist",
	"FingerprintHash",
	"GlobalKnownHostsFile",
	"GSSAPIAuthentication",
	"GSSAPIDelegateCredentials",
	"HostbasedAuthentication",
	"HostbasedKeyTypes",
	"HostKeyAlias",
	"IdentitiesOnly",
	"IdentityAgent",
	"IPQoS",
	"KbdInteractiveDevices",
	"LocalCommand",
	"NoHostAuthenticationForLocalhost",
	"NumberOfPasswordPrompts",
	"PermitLocalCommand",
	"PKCS11Provider",
	"ProxyUseFdpass",
	"PubkeyAcceptedKeyTypes",
	"RekeyLimit",
	"RevokedHostKeys",
	"RhostsRSAAuthentication",
	"RSAAuthentication",
	"SmartcardDevice",
	"TCPKeepAlive",
	"UpdateHostKeys",
	"UsePrivilegedPort",
	"VerifyHostKeyDNS",
	"VisualHostKey",
}

var sshRejected = []string{"ProxyCommand", "ProxyJump"}

var (
	ignored  = &entry{kind: kindIgnored}
	rejected = &entry{kind: kindRejected}
)

func init() {
	for name, set := range sshImplemented {
		sshTable[strings.ToLower(name)] = &entry{kind: kindImplemented, ssh: true, set: set}
	}
	for _, name := range sshIgnored {
		sshTable[strings.ToLower(name)] = &entry{kind: kindIgnored, ssh: true}
	}
	for _, name := range sshRejected {
		sshTable[strings.ToLower(name)] = &entry{kind: kindRejected, ssh: true}
	}
}

func flagOpt(f func(c *Config)) *entry {
	return &entry{kind: kindImplemented, flag: true, set: func(p *parser, _, _ string) error {
		f(p.cfg)
		return nil
	}}
}

func valueOpt(f func(p *parser, name, v string) error) *entry {
	return &entry{kind: kindImplemented, set: f}
}

func setDirCache(p *parser, name, v string) (err error) {
	p.cfg.DirCache, err = parseYesNo(name, v)
	return
}

// lookup finds the table entry for an option name: sshfs options first
// (case-sensitive), then ssh options (case-insensitive). nil means the option
// goes to WinFsp-FUSE.
func lookup(name string, hasValue bool) *entry {
	if e, ok := sshfsTable[name]; ok {
		// A no-value sshfs flag never matches "name=value" when an ssh
		// option of the same name exists.
		if !(e.flag && hasValue && sshTable[strings.ToLower(name)] != nil) {
			return e
		}
	}
	return sshTable[strings.ToLower(name)]
}
