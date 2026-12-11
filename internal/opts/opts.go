// Package opts parses the sshfs command line: the positional arguments, the
// short flags and the -o option lists.
package opts

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/winfsp/sshfs-win/internal/pathconv"
)

// HostKeyMode is the StrictHostKeyChecking setting.
type HostKeyMode int

const (
	HostKeyAcceptNew HostKeyMode = iota // default
	HostKeyYes
	HostKeyNo
)

// IdmapMode is the idmap setting.
type IdmapMode int

const (
	IdmapNone IdmapMode = iota // default
	IdmapUser
)

// Tri is an optional boolean.
type Tri int

const (
	Unset Tri = iota
	Yes
	No
)

// Config is the result of parsing an sshfs command line.
type Config struct {
	// remote
	User, Host  string
	HostName    string // -oHostName; "" = not specified
	Port        int    // 0 = not specified
	RemoteDir   string // "" = home directory; relative or absolute
	DefaultUser string // internal option sshfs_win_default_user, lowest priority
	HomeDir     string // internal option sshfs_win_home; "" = the process's home
	Mountpoint  string

	// ssh
	SSHConfigFile                     string   // -F; "" = ~/.ssh/config
	IdentityFiles                     []string // Windows paths; accumulates
	KnownHostsFile                    string   // "" = ~/.ssh/known_hosts; pathconv.Null = neither read nor write
	HostKey                           HostKeyMode
	PreferredAuth                     []string // nil = publickey, keyboard-interactive, password
	PasswordAuth, PubkeyAuth, KbdAuth Tri
	Ciphers, MACs, Kex, HostKeyAlgos  []string
	PasswordStdin, PasswordStdout     bool

	// reliability (zero = off)
	ServerAliveInterval     time.Duration
	ServerAliveCountMax     int // default 3
	ConnectTimeout          time.Duration
	ReplyTimeout            time.Duration
	ReconnectDelay          time.Duration
	Reconnect, DelayConnect bool

	// file system
	NoCheckRoot, SyncWrite            bool
	Idmap                             IdmapMode
	FollowSymlinks, TransformSymlinks bool
	DirCache                          bool          // default true
	DCacheTimeout                     time.Duration // default 20s
	MaxRead, MaxWrite                 int           // 0 = package default

	Debug, Verbose bool
	FuseArgs       []string // passed to host.Mount
}

var (
	// ErrHelp is returned by Parse for -h and --help.
	ErrHelp = errors.New("help requested")
	// ErrVersion is returned by Parse for -V and --version.
	ErrVersion = errors.New("version requested")
)

// UsageError reports a bad command line, including rejected options.
type UsageError struct{ Msg string }

func (e *UsageError) Error() string { return e.Msg }

func usageErrorf(format string, a ...any) error {
	return &UsageError{Msg: fmt.Sprintf(format, a...)}
}

// Usage is the help text printed for -h.
const Usage = `usage: sshfs [user@]host:[dir] mountpoint [options]

    mountpoint is a drive (X:), * (any free drive), \\.\X: or a
    non-existent directory.

general options:
    -h   --help            print help
    -V   --version         print version
    -f                     foreground operation (always on; accepted)
    -s                     single-threaded operation (accepted, ignored)
    -p PORT                equivalent to '-o Port=PORT'
    -C                     equivalent to '-o Compression=yes' (ignored)
    -F ssh_configfile      specifies alternative ssh configuration file
    -o opt,[opt...]        mount options
    -d   --debug           print debugging information
    -v   --verbose         print verbose information

SSHFS options:
    -o reconnect           reconnect to server
    -o reconnect_delay=N   after a failed connect, fail requests at once
                           for N seconds instead of retrying
    -o reply_timeout=N     drop the connection if the server sends nothing
                           for N seconds while requests are pending
    -o delay_connect       delay connection to server
    -o sshfs_sync          synchronous writes
    -o dir_cache=BOOL      enable caching of directory contents (default: yes)
    -o dcache_timeout=N    cache timeout in seconds (default: 20)
    -o idmap=TYPE          user/group ID mapping: none (default), user
    -o transform_symlinks  transform absolute symlinks to relative
    -o follow_symlinks     follow symlinks on the server
    -o no_check_root       don't check for existence of 'dir' on server
    -o password_stdin      read password from stdin
    -o password_stdout     report the result of the first connection
                           (OK or KO) on stdout
    -o max_read=N          maximum read request size
    -o max_write=N         maximum write request size
    -o SSHOPT=VAL          ssh options: Port, User, HostName, IdentityFile,
                           UserKnownHostsFile, StrictHostKeyChecking,
                           PreferredAuthentications, PasswordAuthentication,
                           PubkeyAuthentication, KbdInteractiveAuthentication,
                           Ciphers, MACs, KexAlgorithms, HostKeyAlgorithms,
                           ServerAliveInterval, ServerAliveCountMax,
                           ConnectTimeout, LogLevel

Other options are passed to WinFsp-FUSE (for example uid=, gid=, umask=,
create_umask=, volname=, VolumePrefix=, FileSystemName=, rellinks).
`

func newConfig() *Config {
	return &Config{
		HostKey:             HostKeyAcceptNew,
		ServerAliveCountMax: 3,
		DirCache:            true,
		DCacheTimeout:       20 * time.Second,
	}
}

// Parse parses an sshfs command line (without the program name). It does no
// I/O. warnings are the messages for options that are accepted but have no
// effect.
func Parse(args []string, home string) (cfg *Config, warnings []string, err error) {
	cfg = newConfig()
	p := &parser{cfg: cfg, home: home}
	var positional []string
	help, version := false, false

	for i := 0; i < len(args); i++ {
		a := args[i]
		// next returns the value of a flag that takes one: either the rest
		// of this argument or the next argument.
		next := func(flag string) (string, error) {
			if len(a) > len(flag) {
				return a[len(flag):], nil
			}
			if i+1 >= len(args) {
				return "", usageErrorf("missing argument after '%s'", flag)
			}
			i++
			return args[i], nil
		}
		switch {
		case a == "--":
			positional = append(positional, args[i+1:]...)
			i = len(args)
		case a == "-h" || a == "--help":
			help = true
		case a == "-V" || a == "--version":
			version = true
		case a == "-f" || a == "-s":
			// always foreground; single-threaded mode is not needed
		case a == "-d" || a == "--debug":
			err = p.option("debug")
		case a == "-v" || a == "--verbose":
			err = p.option("verbose")
		case a == "-C":
			err = p.option("Compression=yes")
		case a == "-1":
			err = usageErrorf("option '-1' is not supported")
		case strings.HasPrefix(a, "-o"):
			var v string
			if v, err = next("-o"); err == nil {
				err = p.optionList(v)
			}
		case strings.HasPrefix(a, "-p"):
			var v string
			if v, err = next("-p"); err == nil {
				err = p.option("Port=" + v)
			}
		case strings.HasPrefix(a, "-F"):
			var v string
			if v, err = next("-F"); err == nil {
				cfg.SSHConfigFile = pathconv.ToWindows(unquote(v), home)
			}
		case strings.HasPrefix(a, "-") && len(a) > 1:
			// --VolumePrefix=... and anything else for WinFsp-FUSE
			cfg.FuseArgs = append(cfg.FuseArgs, a)
		default:
			positional = append(positional, a)
		}
		if err != nil {
			return nil, nil, err
		}
	}

	if help {
		return nil, nil, ErrHelp
	}
	if version {
		return nil, nil, ErrVersion
	}

	if len(positional) > 2 {
		return nil, nil, usageErrorf("invalid argument '%s'", positional[2])
	}
	if len(positional) < 1 {
		return nil, nil, usageErrorf("no remote filesystem specified")
	}
	if err := parseRemote(cfg, positional[0]); err != nil {
		return nil, nil, err
	}
	if cfg.User == "" {
		cfg.User = p.optUser
	}
	if len(positional) < 2 {
		return nil, nil, usageErrorf("no mountpoint specified")
	}
	cfg.Mountpoint = pathconv.ToWindows(positional[1], home)

	return cfg, p.warnings, nil
}

// parseRemote parses [user@]host:[dir]. The host part ends at the first colon
// that is not inside square brackets; the user is everything before the last
// '@' of the host part.
func parseRemote(cfg *Config, s string) error {
	colon := -1
	inBracket := false
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '[':
			inBracket = true
		case ']':
			inBracket = false
		case ':':
			if !inBracket {
				colon = i
			}
		}
		if colon >= 0 {
			break
		}
	}
	if colon < 0 {
		return usageErrorf("invalid remote '%s': expected [user@]host:[dir]", s)
	}
	userhost, dir := s[:colon], s[colon+1:]
	host := userhost
	if at := strings.LastIndexByte(userhost, '@'); at >= 0 {
		cfg.User = userhost[:at]
		host = userhost[at+1:]
	}
	if strings.HasPrefix(host, "[") && strings.HasSuffix(host, "]") {
		host = host[1 : len(host)-1]
	}
	if host == "" {
		return usageErrorf("invalid remote '%s': missing host", s)
	}
	cfg.Host = host
	cfg.RemoteDir = dir
	return nil
}

// splitOptions splits an -o list at unescaped commas. "\," becomes "," and
// "\\" becomes "\"; any other backslash is kept as is, so Windows paths work
// unescaped.
func splitOptions(s string) []string {
	var out []string
	var cur strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == '\\' && i+1 < len(s) && (s[i+1] == ',' || s[i+1] == '\\'):
			cur.WriteByte(s[i+1])
			i++
		case c == ',':
			out = append(out, cur.String())
			cur.Reset()
		default:
			cur.WriteByte(c)
		}
	}
	out = append(out, cur.String())
	return out
}

// escape is the inverse of splitOptions for a single option.
func escape(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	return strings.ReplaceAll(s, ",", `\,`)
}

// unquote removes one pair of surrounding double quotes.
func unquote(s string) string {
	if len(s) >= 2 && s[0] == '"' && s[len(s)-1] == '"' {
		return s[1 : len(s)-1]
	}
	return s
}

type parser struct {
	cfg      *Config
	home     string
	optUser  string // -oUser; the user@ of the remote takes precedence
	warnings []string
}

func (p *parser) optionList(list string) error {
	for _, o := range splitOptions(list) {
		if o == "" {
			continue
		}
		if err := p.option(o); err != nil {
			return err
		}
	}
	return nil
}

// option handles one already unescaped option.
func (p *parser) option(o string) error {
	if discarded[o] {
		return nil
	}
	name, value, hasValue := strings.Cut(o, "=")
	e := lookup(name, hasValue)
	if e == nil {
		p.cfg.FuseArgs = append(p.cfg.FuseArgs, "-o"+escape(o))
		return nil
	}
	switch e.kind {
	case kindRejected:
		return usageErrorf("option '%s' is not supported", name)
	case kindIgnored:
		p.warnings = append(p.warnings, fmt.Sprintf("option '%s' is not supported and has no effect", name))
		return nil
	}
	if e.flag {
		if hasValue {
			return usageErrorf("option '%s' does not take a value", name)
		}
	} else if !hasValue {
		return usageErrorf("option '%s' requires a value", name)
	}
	return e.set(p, name, value)
}

func (p *parser) warn(format string, a ...any) {
	p.warnings = append(p.warnings, fmt.Sprintf(format, a...))
}

func parseUint(name, v string) (int, error) {
	n, err := strconv.ParseUint(strings.TrimSpace(v), 10, 31)
	if err != nil {
		return 0, usageErrorf("option '%s': invalid number '%s'", name, v)
	}
	return int(n), nil
}

func parseSeconds(name, v string) (time.Duration, error) {
	n, err := parseUint(name, v)
	if err != nil {
		return 0, err
	}
	return time.Duration(n) * time.Second, nil
}

func parseYesNo(name, v string) (bool, error) {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "yes", "true", "on":
		return true, nil
	case "no", "false", "off":
		return false, nil
	}
	return false, usageErrorf("option '%s': invalid value '%s' (expected yes or no)", name, v)
}

func parseTri(name, v string) (Tri, error) {
	b, err := parseYesNo(name, v)
	if err != nil {
		return Unset, err
	}
	if b {
		return Yes, nil
	}
	return No, nil
}

// parseList parses an OpenSSH algorithm list. A list may come as one value
// with spaces or (when the comma was escaped) commas.
func parseList(v string) []string {
	var out []string
	for _, f := range strings.FieldsFunc(v, func(r rune) bool { return r == ',' || r == ' ' }) {
		out = append(out, f)
	}
	return out
}
