// Package app is the sshfs main program shared by sshfs.exe and
// sshfs-win.exe.
package app

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/signal"
	"os/user"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"

	"github.com/winfsp/cgofuse/fuse"
	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
	"golang.org/x/term"

	"github.com/winfsp/sshfs-win/internal/opts"
	"github.com/winfsp/sshfs-win/internal/remote"
	"github.com/winfsp/sshfs-win/internal/sshconn"
	"github.com/winfsp/sshfs-win/internal/sshfs"
)

// Version is set at build time with -ldflags "-X ...app.Version=...".
var Version = "dev"

// Stdio carries the standard streams.
type Stdio struct {
	In         io.Reader
	Out, Err   io.Writer
	IsTerminal func() bool // whether stdin is a console
}

// DefaultStdio returns the process's standard streams.
func DefaultStdio() Stdio {
	return Stdio{
		In:  os.Stdin,
		Out: os.Stdout,
		Err: os.Stderr,
		IsTerminal: func() bool {
			return term.IsTerminal(int(os.Stdin.Fd()))
		},
	}
}

// Home and CurrentUser are replaceable for tests.
var (
	Home = func() string {
		h, err := os.UserHomeDir()
		if err != nil {
			return "."
		}
		return h
	}
	CurrentUser = func() string {
		u, err := user.Current()
		if err != nil {
			return ""
		}
		name := u.Username
		if i := strings.LastIndexByte(name, '\\'); i >= 0 {
			name = name[i+1:]
		}
		return name
	}
)

const winfspPanic = "cgofuse: cannot find winfsp"

// Run runs an sshfs command line and returns the process exit code.
func Run(args []string, stdio Stdio) int {
	errw := stdio.Err
	if errw == nil {
		errw = io.Discard
	}
	printf := func(format string, a ...any) {
		fmt.Fprintf(errw, "sshfs: "+format+"\n", a...)
	}

	home := Home()

	// 1. command line
	cfg, warnings, err := opts.Parse(args, home)
	switch {
	case errors.Is(err, opts.ErrHelp):
		fmt.Fprint(stdio.Out, opts.Usage)
		return 0
	case errors.Is(err, opts.ErrVersion):
		fmt.Fprintf(stdio.Out, "SSHFS-Win version %s\n", Version)
		return 0
	case err != nil:
		printf("%v", err)
		var ue *opts.UsageError
		if errors.As(err, &ue) && !strings.Contains(ue.Msg, "not supported") {
			fmt.Fprintln(errw, "see 'sshfs -h' for usage")
		}
		return 1
	}
	for _, w := range warnings {
		printf("warning: %s", w)
	}

	// 2. ssh parameters
	if cfg.HomeDir != "" {
		home = cfg.HomeDir // svc mode: the local user's, not LocalSystem's
	}
	p, err := sshconn.Resolve(cfg, home, CurrentUser(), func(format string, a ...any) {
		printf(format, a...)
	})
	if err != nil {
		printf("%v", err)
		return 1
	}
	var logf func(string, ...any)
	if cfg.Debug || cfg.Verbose {
		logf = func(format string, a ...any) { printf("debug: "+format, a...) }
	}
	p.Logf = logf

	// 3. password source
	switch {
	case cfg.PasswordStdin:
		pw, err := readLine(stdio.In)
		if err != nil {
			printf("cannot read the password from stdin: %v", err)
			return 1
		}
		p.Password = func() (string, error) { return pw, nil }
	case stdio.IsTerminal != nil && stdio.IsTerminal():
		p.Password = consolePrompt(stdio, fmt.Sprintf("%s@%s's password: ", p.User, p.Host))
	}

	// 4. connection manager
	maxPacket := 0
	for _, n := range []int{cfg.MaxRead, cfg.MaxWrite} {
		if n > 0 && (maxPacket == 0 || n < maxPacket) {
			maxPacket = n
		}
	}
	m := remote.NewManager(func(ctx context.Context, wrap func(net.Conn) net.Conn) (*ssh.Client, error) {
		return sshconn.Dial(ctx, p, wrap)
	}, remote.Options{
		Reconnect:           cfg.Reconnect,
		ReconnectDelay:      cfg.ReconnectDelay,
		ReplyTimeout:        cfg.ReplyTimeout,
		ServerAliveInterval: cfg.ServerAliveInterval,
		ServerAliveCountMax: cfg.ServerAliveCountMax,
		ConnectTimeout:      cfg.ConnectTimeout,
		MaxPacket:           maxPacket,
		Logf:                logf,
	})
	defer m.Close()
	if cfg.PasswordStdout {
		m.OnFirstConnect(func(err error) {
			if err == nil {
				fmt.Fprint(stdio.Out, "OK\n")
			} else {
				fmt.Fprint(stdio.Out, "KO\n")
			}
			if c, ok := stdio.Out.(io.Closer); ok {
				c.Close()
			}
		})
	}

	fs := sshfs.New(m, sshfs.Options{
		RemoteDir:         cfg.RemoteDir,
		Idmap:             cfg.Idmap,
		FollowSymlinks:    cfg.FollowSymlinks,
		TransformSymlinks: cfg.TransformSymlinks,
		DirCache:          cfg.DirCache,
		DCacheTimeout:     cfg.DCacheTimeout,
		DelayConnect:      cfg.DelayConnect,
		Logf:              logf,
	})

	// 5. connect
	if !cfg.DelayConnect {
		if err := m.Connect(); err != nil {
			reportConnectError(printf, p, err)
			return 1
		}
		if !cfg.NoCheckRoot {
			if err := fs.CheckRoot(); err != nil {
				if errors.Is(err, remote.ErrDisconnected) {
					printf("%s:%s: %v", cfg.Host, cfg.RemoteDir, err)
				} else {
					printf("%s:%s: no such directory", cfg.Host, cfg.RemoteDir)
					if logf != nil {
						logf("%v", err)
					}
				}
				return 1
			}
		}
	}

	// 6.-8. mount
	host := fuse.NewFileSystemHost(fs)
	var exitCode atomic.Int32
	if !cfg.Reconnect {
		m.OnLost(func() {
			printf("connection to %s lost, unmounting", p.Host)
			exitCode.Store(1)
			host.Unmount()
		})
	}
	host.SetCapReaddirPlus(true)
	host.SetCapCaseInsensitive(false)

	// Unmounting waits for pending file system operations; close the
	// connection first so that they do not wait for the server.
	fs.OnInit = func() { onConsoleStop(m.Close) }

	sigc := make(chan os.Signal, 1)
	signal.Notify(sigc, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(sigc)
	go func() {
		for range sigc {
			m.Close()
			if !host.Unmount() {
				// not mounted yet (or already gone)
				os.Exit(1)
			}
		}
	}()

	ok, installed := mount(host, cfg.Mountpoint, cfg.FuseArgs)
	if !installed {
		printf("WinFsp is not installed")
		return 1
	}
	if !ok {
		printf("cannot mount %s", cfg.Mountpoint)
		return 1
	}
	return int(exitCode.Load())
}

// mount calls host.Mount, turning cgofuse's "cannot find winfsp" panic into
// installed == false. Other panics propagate.
func mount(host *fuse.FileSystemHost, mountpoint string, args []string) (ok, installed bool) {
	defer func() {
		if r := recover(); r != nil {
			if s, isStr := r.(string); isStr && s == winfspPanic {
				ok, installed = false, false
				return
			}
			panic(r)
		}
	}()
	return host.Mount(mountpoint, args), true
}

func reportConnectError(printf func(string, ...any), p sshconn.Params, err error) {
	switch {
	case errors.Is(err, sshconn.ErrAuth):
		printf("authentication failed for %s@%s", p.User, p.Host)
	case errors.Is(err, sshconn.ErrHostKeyChanged):
		printf("host key for %s has changed", p.Host)
		printf("if the change is expected, remove the old key with: ssh-keygen -R \"%s\" -f \"%s\"",
			knownhosts.Normalize(p.Addr()), p.KnownHostsFile)
	case errors.Is(err, sshconn.ErrHostKeyUnknown):
		printf("host key for %s is not known", p.Host)
	default:
		printf("cannot connect to %s: %v", p.Addr(), err)
	}
}

// readLine reads one line and removes the line ending.
func readLine(r io.Reader) (string, error) {
	if r == nil {
		return "", io.EOF
	}
	line, err := bufio.NewReader(r).ReadString('\n')
	if err != nil && !(errors.Is(err, io.EOF) && line != "") {
		if errors.Is(err, io.EOF) {
			return "", nil
		}
		return "", err
	}
	return strings.TrimRight(line, "\r\n"), nil
}

// consolePrompt asks for the password on the console the first time it is
// needed and remembers it for reconnects.
func consolePrompt(stdio Stdio, prompt string) func() (string, error) {
	var (
		mu  sync.Mutex
		pw  string
		got bool
	)
	return func() (string, error) {
		mu.Lock()
		defer mu.Unlock()
		if got {
			return pw, nil
		}
		f, ok := stdio.In.(*os.File)
		if !ok {
			return "", errors.New("no console")
		}
		fmt.Fprint(stdio.Err, prompt)
		b, err := term.ReadPassword(int(f.Fd()))
		fmt.Fprintln(stdio.Err)
		if err != nil {
			return "", err
		}
		pw, got = string(b), true
		return pw, nil
	}
}
