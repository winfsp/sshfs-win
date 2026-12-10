package sshconn

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"unicode"

	"github.com/kevinburke/ssh_config"

	"github.com/winfsp/sshfs-win/internal/confine"
	"github.com/winfsp/sshfs-win/internal/opts"
	"github.com/winfsp/sshfs-win/internal/pathconv"
)

var defaultMethods = []string{"publickey", "keyboard-interactive", "password"}

// loadSSHConfig reads an ssh config file. A missing file is not an error;
// a file that cannot be parsed is reported through warnf and ignored. If
// confineTo is not empty, the file must be inside that directory.
func loadSSHConfig(file, confineTo string, warnf func(string, ...any)) *ssh_config.Config {
	var data []byte
	var err error
	if confineTo != "" {
		data, err = confine.ReadFile(confineTo, file)
	} else {
		data, err = os.ReadFile(file)
	}
	if errors.Is(err, confine.ErrOutside) {
		if warnf != nil {
			warnf("%s: outside the user's profile, ignored", file)
		}
		return nil
	}
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) && warnf != nil {
			warnf("%s: cannot read the ssh config file: %v", file, err)
		}
		return nil
	}
	if confineTo != "" {
		// The package opens included files by itself while parsing, so
		// they cannot be confined.
		var found bool
		if data, found = removeIncludes(data); found && warnf != nil {
			warnf("%s: Include is not supported here, ignored", file)
		}
	}
	cfg, err := ssh_config.Decode(bytes.NewReader(data))
	if err != nil {
		if warnf != nil {
			warnf("%s: cannot parse the ssh config file, ignoring it: %v", file, err)
		}
		return nil
	}
	return cfg
}

// removeIncludes blanks every line that package ssh_config could take for an
// Include directive. A keyword can only start at the beginning of a line,
// after characters that are not letters.
func removeIncludes(data []byte) (out []byte, found bool) {
	lines := strings.Split(string(data), "\n")
	for i, l := range lines {
		if strings.HasPrefix(strings.TrimLeft(l, " \t\r"), "#") {
			continue
		}
		key := strings.TrimLeftFunc(l, func(r rune) bool { return !unicode.IsLetter(r) })
		if strings.HasPrefix(strings.ToLower(key), "include") {
			lines[i] = ""
			found = true
		}
	}
	return []byte(strings.Join(lines, "\n")), found
}

func unquote(s string) string {
	s = strings.TrimSpace(s)
	if len(s) >= 2 && s[0] == '"' && s[len(s)-1] == '"' {
		return s[1 : len(s)-1]
	}
	return s
}

// Resolve applies the ssh config file and the defaults, turning an
// opts.Config into Params. warnf receives warnings and becomes Params.Warnf.
//
// When cfg.HomeDir is set (svc mode, see package confine) the config file, the
// keys and the known_hosts file must be inside it, except for a key or
// known_hosts file that was given on the command line.
func Resolve(cfg *opts.Config, home, currentUser string, warnf func(string, ...any)) (Params, error) {
	if cfg.HomeDir != "" {
		home = cfg.HomeDir
	}
	p := Params{
		Warnf:          warnf,
		HostKey:        cfg.HostKey,
		Ciphers:        cfg.Ciphers,
		MACs:           cfg.MACs,
		Kex:            cfg.Kex,
		HostKeyAlgos:   cfg.HostKeyAlgos,
		ConnectTimeout: cfg.ConnectTimeout,
		HomeDir:        cfg.HomeDir,
	}

	cfgFile := cfg.SSHConfigFile
	if cfgFile == "" {
		cfgFile = filepath.Join(home, ".ssh", "config")
	}
	sc := loadSSHConfig(cfgFile, cfg.HomeDir, warnf)
	alias := cfg.Host
	get := func(key string) string {
		if sc == nil {
			return ""
		}
		v, _ := sc.Get(alias, key)
		return unquote(v)
	}

	// User
	switch {
	case cfg.User != "":
		p.User = cfg.User
	case get("User") != "":
		p.User = get("User")
	case cfg.DefaultUser != "":
		p.User = cfg.DefaultUser
	default:
		p.User = currentUser
	}

	// Host
	switch {
	case cfg.HostName != "":
		p.Host = cfg.HostName
	case get("HostName") != "":
		p.Host = strings.ReplaceAll(get("HostName"), "%h", alias)
	default:
		p.Host = cfg.Host
	}

	// Port
	switch {
	case cfg.Port != 0:
		p.Port = cfg.Port
	case get("Port") != "":
		n, err := strconv.Atoi(get("Port"))
		if err != nil || n < 1 || n > 65535 {
			return Params{}, fmt.Errorf("%s: invalid Port '%s' for host %s", cfgFile, get("Port"), alias)
		}
		p.Port = n
	default:
		p.Port = 22
	}

	// IdentityFiles
	expand := func(f string) string {
		r := strings.NewReplacer("%d", home, "%u", currentUser, "%r", p.User, "%h", p.Host, "%%", "%")
		return pathconv.ToWindows(r.Replace(unquote(f)), home)
	}
	switch {
	case len(cfg.IdentityFiles) > 0:
		p.IdentityFiles = cfg.IdentityFiles
		p.ExplicitKeys = true
	default:
		p.ConfineKeys = cfg.HomeDir != ""
		var files []string
		if sc != nil {
			all, _ := sc.GetAll(alias, "IdentityFile")
			for _, f := range all {
				files = append(files, expand(f))
			}
		}
		if len(files) > 0 {
			p.IdentityFiles = files
			p.ExplicitKeys = true
		} else {
			for _, k := range []string{"id_rsa", "id_ecdsa", "id_ed25519"} {
				p.IdentityFiles = append(p.IdentityFiles, filepath.Join(home, ".ssh", k))
			}
		}
	}

	// known_hosts; svc mode names the default explicitly
	defaultKnownHosts := filepath.Join(home, ".ssh", "known_hosts")
	p.KnownHostsFile = cfg.KnownHostsFile
	if p.KnownHostsFile == "" {
		p.KnownHostsFile = defaultKnownHosts
	}
	p.ConfineKnownHosts = cfg.HomeDir != "" &&
		strings.EqualFold(filepath.Clean(p.KnownHostsFile), filepath.Clean(defaultKnownHosts))

	// authentication methods
	base := defaultMethods
	if cfg.PreferredAuth != nil {
		base = cfg.PreferredAuth
	}
	off := map[string]bool{
		"password":             cfg.PasswordAuth == opts.No,
		"publickey":            cfg.PubkeyAuth == opts.No,
		"keyboard-interactive": cfg.KbdAuth == opts.No,
	}
	seen := map[string]bool{}
	for _, m := range base {
		m = strings.ToLower(strings.TrimSpace(m))
		if _, known := off[m]; !known || off[m] || seen[m] {
			continue
		}
		seen[m] = true
		p.Methods = append(p.Methods, m)
	}

	return p, nil
}
