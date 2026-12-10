package sshconn

import (
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"

	"github.com/winfsp/sshfs-win/internal/confine"
	"github.com/winfsp/sshfs-win/internal/opts"
	"github.com/winfsp/sshfs-win/internal/pathconv"
)

// hostKeySetup returns the host key callback for p and the host key
// algorithms to offer. addr is the "host:port" passed to the handshake.
func hostKeySetup(p Params, addr string) (ssh.HostKeyCallback, []string, error) {
	algos := p.HostKeyAlgos

	if p.HostKey == opts.HostKeyNo {
		return ssh.InsecureIgnoreHostKey(), algos, nil
	}

	if p.KnownHostsFile == pathconv.Null {
		mode := p.HostKey
		return func(string, net.Addr, ssh.PublicKey) error {
			if mode == opts.HostKeyYes {
				return ErrHostKeyUnknown
			}
			return nil
		}, algos, nil
	}

	var known ssh.HostKeyCallback
	if p.ConfineKnownHosts {
		var err error
		known, err = confinedKnownHosts(p.HomeDir, p.KnownHostsFile)
		if err != nil {
			return nil, nil, fmt.Errorf("cannot read %s: %w", p.KnownHostsFile, err)
		}
	} else if st, err := os.Stat(p.KnownHostsFile); err == nil && st.Size() > 0 {
		known, err = knownhosts.New(p.KnownHostsFile)
		if err != nil {
			return nil, nil, fmt.Errorf("cannot read %s: %w", p.KnownHostsFile, err)
		}
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, nil, fmt.Errorf("cannot read %s: %w", p.KnownHostsFile, err)
	}

	if known != nil && len(algos) == 0 {
		algos = knownKeyAlgorithms(known, addr)
	}

	file, mode, warnf := p.KnownHostsFile, p.HostKey, p.Warnf
	home := ""
	if p.ConfineKnownHosts {
		home = p.HomeDir
	}
	cb := func(hostname string, remote net.Addr, key ssh.PublicKey) error {
		if known != nil {
			err := known(hostname, remote, key)
			if err == nil {
				return nil
			}
			var ke *knownhosts.KeyError
			var re *knownhosts.RevokedError
			switch {
			case errors.As(err, &ke) && len(ke.Want) > 0:
				return ErrHostKeyChanged
			case errors.As(err, &re):
				return ErrHostKeyChanged
			case !errors.As(err, &ke):
				return err
			}
		}
		// unknown host
		if mode == opts.HostKeyYes {
			return ErrHostKeyUnknown
		}
		err := appendKnownHost(home, file, hostname, key)
		if errors.Is(err, confine.ErrOutside) {
			return fmt.Errorf("%s: %w", file, err)
		}
		if err != nil && warnf != nil {
			warnf("cannot add the host key to %s: %v", file, err)
		}
		return nil
	}
	return cb, algos, nil
}

// knownKeyAlgorithms returns the host key algorithms of the keys recorded
// for addr, so that the server does not pick a key type we have no record
// of (which would look like a changed key). nil if the host is unknown.
func knownKeyAlgorithms(known ssh.HostKeyCallback, addr string) []string {
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil
	}
	probe, err := ssh.NewPublicKey(pub)
	if err != nil {
		return nil
	}
	fake := &net.TCPAddr{IP: net.IPv4zero, Port: 22}
	var ke *knownhosts.KeyError
	if err := known(addr, fake, probe); !errors.As(err, &ke) || len(ke.Want) == 0 {
		return nil
	}
	var out []string
	seen := map[string]bool{}
	add := func(a string) {
		if !seen[a] {
			seen[a] = true
			out = append(out, a)
		}
	}
	for _, k := range ke.Want {
		switch t := k.Key.Type(); t {
		case ssh.KeyAlgoRSA:
			add(ssh.KeyAlgoRSASHA512)
			add(ssh.KeyAlgoRSASHA256)
			add(ssh.KeyAlgoRSA)
		default:
			add(t)
		}
	}
	return out
}

// confinedKnownHosts loads a known_hosts file that must be inside home. nil
// if there is none.
func confinedKnownHosts(home, file string) (ssh.HostKeyCallback, error) {
	data, err := confine.ReadFile(home, file)
	if errors.Is(err, os.ErrNotExist) || (err == nil && len(data) == 0) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	// Package knownhosts only reads files by name, and opening the user's
	// file by name again would defeat the check. Give it a private copy.
	tmp, err := os.CreateTemp("", "sshfs-known-hosts-")
	if err != nil {
		return nil, err
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.Write(data)
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return nil, err
	}
	return knownhosts.New(tmp.Name())
}

// appendKnownHost records a host key. If home is not empty, file must be
// inside it.
func appendKnownHost(home, file, hostname string, key ssh.PublicKey) error {
	var f *os.File
	var err error
	if home != "" {
		f, err = confine.OpenAppend(home, file)
	} else {
		if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
			return err
		}
		f, err = os.OpenFile(file, os.O_RDWR|os.O_CREATE|os.O_APPEND, 0o600)
	}
	if err != nil {
		return err
	}
	defer f.Close()
	line := knownhosts.Line([]string{knownhosts.Normalize(hostname)}, key) + "\n"
	// make sure the new entry starts on its own line
	if st, err := f.Stat(); err == nil && st.Size() > 0 {
		last := make([]byte, 1)
		if _, err := f.ReadAt(last, st.Size()-1); err == nil && last[0] != '\n' {
			line = "\n" + line
		}
	}
	_, err = f.WriteString(line)
	return err
}
