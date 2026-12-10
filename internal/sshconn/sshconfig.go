package sshconn

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/kevinburke/ssh_config"

	"github.com/winfsp/sshfs-win/internal/opts"
	"github.com/winfsp/sshfs-win/internal/pathconv"
)

var defaultMethods = []string{"publickey", "keyboard-interactive", "password"}

// loadSSHConfig reads an ssh config file. A missing file is not an error;
// a file that cannot be parsed is reported through warnf and ignored.
func loadSSHConfig(file string, warnf func(string, ...any)) *ssh_config.Config {
	data, err := os.ReadFile(file)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) && warnf != nil {
			warnf("%s: cannot read the ssh config file: %v", file, err)
		}
		return nil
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

func unquote(s string) string {
	s = strings.TrimSpace(s)
	if len(s) >= 2 && s[0] == '"' && s[len(s)-1] == '"' {
		return s[1 : len(s)-1]
	}
	return s
}

// Resolve applies the ssh config file and the defaults, turning an
// opts.Config into Params. warnf receives warnings and becomes Params.Warnf.
func Resolve(cfg *opts.Config, home, currentUser string, warnf func(string, ...any)) (Params, error) {
	p := Params{
		Warnf:          warnf,
		HostKey:        cfg.HostKey,
		Ciphers:        cfg.Ciphers,
		MACs:           cfg.MACs,
		Kex:            cfg.Kex,
		HostKeyAlgos:   cfg.HostKeyAlgos,
		ConnectTimeout: cfg.ConnectTimeout,
	}

	cfgFile := cfg.SSHConfigFile
	if cfgFile == "" {
		cfgFile = filepath.Join(home, ".ssh", "config")
	}
	sc := loadSSHConfig(cfgFile, warnf)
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

	// known_hosts
	p.KnownHostsFile = cfg.KnownHostsFile
	if p.KnownHostsFile == "" {
		p.KnownHostsFile = filepath.Join(home, ".ssh", "known_hosts")
	}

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
