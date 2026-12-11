// Package sshconn dials SSH servers: TCP connection, host key verification
// and user authentication.
package sshconn

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/winfsp/sshfs-win/internal/confine"
	"github.com/winfsp/sshfs-win/internal/opts"
)

// Params is everything Dial needs.
type Params struct {
	Host                             string // HostName from ssh config already applied
	Port                             int
	User                             string
	Password                         func() (string, error) // nil = no password source
	IdentityFiles                    []string
	ExplicitKeys                     bool // IdentityFiles were given by the user
	KnownHostsFile                   string
	HomeDir                          string // svc mode: the local user's profile
	ConfineKeys                      bool   // IdentityFiles must be inside HomeDir
	ConfineKnownHosts                bool   // KnownHostsFile must be inside HomeDir
	HostKey                          opts.HostKeyMode
	Methods                          []string // tried in order
	Ciphers, MACs, Kex, HostKeyAlgos []string
	ConnectTimeout                   time.Duration
	Logf                             func(format string, a ...any) // debug output
	Warnf                            func(format string, a ...any) // always shown
}

var (
	ErrAuth           = errors.New("authentication failed")
	ErrHostKeyChanged = errors.New("host key has changed")
	ErrHostKeyUnknown = errors.New("host key is not known")
)

func (p *Params) logf(format string, a ...any) {
	if p.Logf != nil {
		p.Logf(format, a...)
	}
}

func (p *Params) warnf(format string, a ...any) {
	if p.Warnf != nil {
		p.Warnf(format, a...)
	}
}

// Addr returns "host:port".
func (p *Params) Addr() string {
	return net.JoinHostPort(p.Host, strconv.Itoa(p.Port))
}

// Dial establishes an SSH connection. wrap, if not nil, wraps the underlying
// TCP connection so that the caller can watch it and close it.
func Dial(ctx context.Context, p Params, wrap func(net.Conn) net.Conn) (*ssh.Client, error) {
	addr := p.Addr()
	hostKeyCallback, hostKeyAlgos, err := hostKeySetup(p, addr)
	if err != nil {
		return nil, err
	}

	supported := ssh.SupportedAlgorithms()
	config := &ssh.ClientConfig{
		User:              p.User,
		Auth:              authMethods(&p),
		HostKeyCallback:   hostKeyCallback,
		HostKeyAlgorithms: expandAlgos(hostKeyAlgos, supported.HostKeys),
	}
	config.Ciphers = expandAlgos(p.Ciphers, supported.Ciphers)
	config.MACs = expandAlgos(p.MACs, supported.MACs)
	config.KeyExchanges = expandAlgos(p.Kex, supported.KeyExchanges)

	start := time.Now()
	var deadline time.Time
	if p.ConnectTimeout > 0 {
		deadline = start.Add(p.ConnectTimeout)
	}
	p.logf("connecting to %s", addr)
	d := net.Dialer{Deadline: deadline}
	conn, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		return nil, err
	}
	if wrap != nil {
		conn = wrap(conn)
	}
	if !deadline.IsZero() {
		conn.SetDeadline(deadline)
	}
	stop := context.AfterFunc(ctx, func() { conn.Close() })

	c, chans, reqs, err := ssh.NewClientConn(conn, addr, config)
	if !stop() {
		// ctx was cancelled and the connection closed
		if err == nil {
			c.Close()
		}
		conn.Close()
		if err == nil || ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, classify(err)
	}
	if err != nil {
		conn.Close()
		if !deadline.IsZero() && time.Now().After(deadline) && !isAuthOrHostKey(err) {
			return nil, fmt.Errorf("connection timed out after %v: %w", p.ConnectTimeout, err)
		}
		return nil, classify(err)
	}
	conn.SetDeadline(time.Time{})
	p.logf("connected to %s as %s in %v", addr, p.User, time.Since(start).Round(time.Millisecond))
	return ssh.NewClient(c, chans, reqs), nil
}

func isAuthOrHostKey(err error) bool {
	return errors.Is(err, ErrHostKeyChanged) || errors.Is(err, ErrHostKeyUnknown) ||
		strings.Contains(err.Error(), "ssh: unable to authenticate")
}

func classify(err error) error {
	if errors.Is(err, ErrHostKeyChanged) || errors.Is(err, ErrHostKeyUnknown) {
		return err
	}
	if strings.Contains(err.Error(), "ssh: unable to authenticate") {
		return fmt.Errorf("%w: %v", ErrAuth, err)
	}
	return err
}

// expandAlgos applies an OpenSSH style algorithm list: a plain list
// replaces the defaults, "+a,b" appends, "-a,b" removes and "^a,b" puts
// them first. nil means the package default.
func expandAlgos(list, defaults []string) []string {
	if len(list) == 0 {
		return nil
	}
	first := list[0]
	if first == "" || !strings.ContainsAny(first[:1], "+-^") {
		return list
	}
	op := first[0]
	items := append([]string{first[1:]}, list[1:]...)
	switch op {
	case '+':
		return append(append([]string{}, defaults...), items...)
	case '^':
		return append(append([]string{}, items...), defaults...)
	default: // '-'
		drop := map[string]bool{}
		for _, a := range items {
			drop[a] = true
		}
		var out []string
		for _, a := range defaults {
			if !drop[a] {
				out = append(out, a)
			}
		}
		return out
	}
}

func authMethods(p *Params) []ssh.AuthMethod {
	var methods []ssh.AuthMethod
	for _, m := range p.Methods {
		switch m {
		case "publickey":
			if signers := loadSigners(p); len(signers) > 0 {
				methods = append(methods, ssh.PublicKeys(signers...))
			}
		case "password":
			if p.Password != nil {
				methods = append(methods, ssh.PasswordCallback(p.Password))
			}
		case "keyboard-interactive":
			if p.Password != nil {
				pw := p.Password
				methods = append(methods, ssh.KeyboardInteractive(
					func(name, instruction string, questions []string, echos []bool) ([]string, error) {
						if len(questions) == 0 {
							return nil, nil
						}
						s, err := pw()
						if err != nil {
							return nil, err
						}
						answers := make([]string, len(questions))
						for i := range answers {
							answers[i] = s
						}
						return answers, nil
					}))
			}
		}
	}
	return methods
}

func loadSigners(p *Params) []ssh.Signer {
	var signers []ssh.Signer
	for _, file := range p.IdentityFiles {
		var data []byte
		var err error
		if p.ConfineKeys {
			data, err = confine.ReadFile(p.HomeDir, file)
		} else {
			data, err = os.ReadFile(file)
		}
		if errors.Is(err, confine.ErrOutside) {
			p.warnf("%s: outside the user's profile, ignored", file)
			continue
		}
		if err != nil {
			if p.ExplicitKeys {
				p.warnf("%s: identity file not accessible: %v", file, err)
			} else {
				p.logf("%s: %v", file, err)
			}
			continue
		}
		signer, err := ssh.ParsePrivateKey(data)
		if err != nil {
			var pm *ssh.PassphraseMissingError
			if errors.As(err, &pm) {
				p.warnf("%s: passphrase-protected keys are not supported", file)
			} else {
				p.warnf("%s: cannot load the private key: %v", file, err)
			}
			continue
		}
		p.logf("%s: loaded %s key", file, signer.PublicKey().Type())
		signers = append(signers, signer)
	}
	return signers
}
