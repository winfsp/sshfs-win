// Package svc turns the arguments that the WinFsp Launcher passes to
// "sshfs-win svc" into an sshfs command line.
package svc

import (
	"fmt"
	"strconv"
	"strings"
)

// UserInfo describes a local Windows user.
type UserInfo struct {
	UID, GID uint32
	Home     string // profile directory, for example C:\Users\bob
	Name     string // without domain
}

// Env gives BuildArgs access to the system. Tests replace it.
type Env struct {
	// RegDWORD reads a value under HKLM\Software\WinFsp\Services\<class>
	// (32-bit view).
	RegDWORD   func(class, name string) (uint32, bool)
	LookupUser func(name string) (UserInfo, bool)
	FileExists func(path string) bool
	InstallDir string
}

// UsageError is the only error BuildArgs returns. The caller exits with 2.
type UsageError struct{ Msg string }

func (e *UsageError) Error() string { return e.Msg }

func usageErrorf(format string, a ...any) error {
	return &UsageError{Msg: fmt.Sprintf(format, a...)}
}

// Usage is the usage text of sshfs-win.
const Usage = `usage: sshfs-win cmd SSHFS_COMMAND_LINE
    SSHFS_COMMAND_LINE  command line to pass to sshfs

usage: sshfs-win svc PREFIX X: [LOCUSER] [SSHFS_OPTIONS]
    PREFIX              Windows UNC prefix (note single backslash)
                        \sshfs[.SUFFIX]\[LOCUSER=]REMUSER@HOST[!PORT][\PATH]
                        \sshfs[.SUFFIX]\alias[\PATH]
                        sshfs: remote user home dir
                        sshfs.r: remote root dir
                        sshfs.k: remote user home dir with key authentication
                        sshfs.kr: remote root dir with key authentication
    LOCUSER             local user (DOMAIN+USERNAME)
    REMUSER             remote user
    HOST                remote host
    PORT                remote port
    PATH                remote path (relative to remote home or root)
    X:                  mount drive
    SSHFS_OPTIONS       additional options to pass to SSHFS
`

// escape escapes a value for use inside an -o option list.
func escape(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	return strings.ReplaceAll(s, ",", `\,`)
}

func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// BuildArgs turns the svc arguments (argv[0] = PREFIX, argv[1] = X:,
// argv[2] = caller, rest = extra sshfs options) into sshfs arguments.
func BuildArgs(argv []string, env Env) ([]string, error) {
	if len(argv) < 2 {
		return nil, usageErrorf("missing arguments")
	}
	prefix := argv[0]

	// 1. backslashes to slashes, skip leading slashes, take the class name
	p := strings.ReplaceAll(prefix, `\`, "/")
	p = strings.TrimLeft(p, "/")
	cls := p
	rest := ""
	if i := strings.IndexByte(p, '/'); i >= 0 {
		cls, rest = p[:i], p[i+1:]
	}
	rest = strings.TrimLeft(rest, "/")

	root := ""
	if v, ok := env.RegDWORD(cls, "sshfs.rootdir"); ok && v == 1 {
		root = "/"
	}

	// 2. instance name [locuser=]userhost[!port], then PATH
	instance, path := rest, ""
	if i := strings.IndexByte(rest, '/'); i >= 0 {
		instance, path = rest[:i], rest[i+1:]
	}
	// Same as sshfs-win.c: every '=' and '!' becomes a string terminator;
	// the last '=' starts userhost (what preceded it is LOCUSER) and the
	// last '!' starts PORT.
	cstr := func(start int) string {
		end := start
		for end < len(instance) && instance[end] != '=' && instance[end] != '!' {
			end++
		}
		return instance[start:end]
	}
	userStart, locStart, portStart := 0, -1, -1
	for i := 0; i < len(instance); i++ {
		switch instance[i] {
		case '=':
			locStart, userStart = userStart, i+1
		case '!':
			portStart = i + 1
		}
	}
	userhost := cstr(userStart)
	var locuser, port string
	hasLocuser, hasPort := locStart >= 0, portStart >= 0
	if hasLocuser {
		locuser = cstr(locStart)
	}
	if hasPort {
		port = cstr(portStart)
	}

	// 3. userhost must not be empty or look like an option
	if userhost == "" || userhost[0] == '-' {
		return nil, usageErrorf("invalid user@host \"%s\"", userhost)
	}
	// 4. port
	portNum := 0
	if hasPort {
		n, err := strconv.Atoi(port)
		if !isDigits(port) || err != nil || n < 1 || n > 65535 {
			return nil, usageErrorf("invalid port \"%s\"", port)
		}
		portNum = n
	}

	remote := userhost + ":" + root + path

	// 5./6. local user
	var nodom string
	if len(argv) >= 3 {
		caller := argv[2]
		if len(caller) >= 2 && caller[0] == '"' && caller[len(caller)-1] == '"' {
			caller = caller[1 : len(caller)-1]
		}
		if i := strings.LastIndexByte(caller, '\\'); i >= 0 {
			nodom = caller[i+1:]
		}
		caller = strings.ReplaceAll(caller, `\`, "+")
		if hasLocuser &&
			!strings.EqualFold(locuser, caller) &&
			(nodom == "" || !strings.EqualFold(locuser, nodom)) {
			return nil, usageErrorf("local user \"%s\" does not match the requesting user \"%s\"", locuser, caller)
		}
		locuser = caller
		hasLocuser = true
	} else if !hasLocuser {
		if i := strings.IndexByte(userhost, '@'); i >= 0 {
			locuser = userhost[:i]
			hasLocuser = true
		}
	}

	// 7. look the user up
	var user UserInfo
	found := false
	if hasLocuser && locuser != "" {
		user, found = env.LookupUser(locuser)
		if !found && nodom != "" {
			user, found = env.LookupUser(nodom)
		}
	}

	args := []string{
		"-f",
		"-orellinks",
		"-ofstypename=SSHFS",
		"-oStrictHostKeyChecking=accept-new",
		"-oServerAliveInterval=15",
		"-oServerAliveCountMax=3",
		"-oConnectTimeout=10",
		"-oreply_timeout=60",
		"-oreconnect_delay=5",
		"-oreconnect",
	}
	if found {
		args = append(args, fmt.Sprintf("-ouid=%d,gid=%d", user.UID, user.GID))
	} else {
		args = append(args, "-ouid=-1,gid=-1")
	}

	if v, ok := env.RegDWORD(cls, "Credentials"); ok && v == 1 {
		// No keys: a wrong password must not be reported as OK because a
		// key was accepted, and trying keys first could use up the
		// server's MaxAuthTries.
		args = append(args, "-opassword_stdin,password_stdout",
			"-oPreferredAuthentications="+escape("keyboard-interactive,password"))
	} else {
		args = append(args, "-oPreferredAuthentications=publickey")
	}

	if found {
		args = append(args, "-osshfs_win_home="+escape(user.Home))
		args = append(args, "-oUserKnownHostsFile="+escape(joinPath(user.Home, `.ssh\known_hosts`)))
		if cfgFile := joinPath(user.Home, `.ssh\config`); env.FileExists != nil && env.FileExists(cfgFile) {
			args = append(args, "-F", cfgFile)
		}
		args = append(args, "-osshfs_win_default_user="+escape(user.Name))
	} else {
		args = append(args, "-oUserKnownHostsFile="+escape(joinPath(env.InstallDir, `etc\known_hosts`)))
	}

	args = append(args, "--VolumePrefix="+prefix)
	if hasPort {
		args = append(args, "-oPort="+strconv.Itoa(portNum))
	}
	args = append(args, remote, argv[1])
	if len(argv) > 3 {
		args = append(args, argv[3:]...)
	}
	return args, nil
}

func joinPath(dir, rel string) string {
	return strings.TrimRight(dir, `\/`) + `\` + rel
}
