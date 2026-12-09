// Package pathconv converts the Cygwin and POSIX style paths that SSHFS-Win
// users and GUI front ends are used to into Windows paths.
package pathconv

import (
	"os"
	"path/filepath"
	"strings"
)

// Null is the Windows null device. ToWindows maps /dev/null to it.
const Null = "NUL"

// ExeDir returns the directory of the running executable. The /etc/... mapping
// uses it; tests may replace it.
var ExeDir = func() string {
	exe, err := os.Executable()
	if err != nil {
		return "."
	}
	return filepath.Dir(exe)
}

// ToWindows converts a Cygwin or POSIX style path into a Windows path.
//
//	/cygdrive/c/a/b  -> C:\a\b
//	/dev/null        -> NUL
//	~ or ~/a         -> home or home\a
//	/etc/known_hosts -> <exe dir>\..\etc\known_hosts
//	C:/a/b           -> C:\a\b
//	anything else    -> unchanged
func ToWindows(p, home string) string {
	switch {
	case p == "/dev/null":
		return Null
	case p == "~":
		return home
	case strings.HasPrefix(p, "~/") || strings.HasPrefix(p, `~\`):
		return joinRest(home, p[2:])
	case strings.HasPrefix(p, "/cygdrive/"):
		rest := p[len("/cygdrive/"):]
		if len(rest) >= 1 && isLetter(rest[0]) && (len(rest) == 1 || rest[1] == '/') {
			drive := strings.ToUpper(rest[:1]) + `:\`
			if len(rest) <= 2 {
				return drive
			}
			return drive + slashes(rest[2:])
		}
		return p
	case strings.HasPrefix(p, "/etc/"):
		root := filepath.Dir(ExeDir())
		return joinRest(filepath.Join(root, "etc"), p[len("/etc/"):])
	case len(p) >= 2 && isLetter(p[0]) && p[1] == ':':
		return slashes(p)
	}
	return p
}

func joinRest(base, rest string) string {
	rest = strings.TrimLeft(slashes(rest), `\`)
	if rest == "" {
		return base
	}
	return strings.TrimRight(base, `\/`) + `\` + rest
}

func slashes(s string) string {
	return strings.ReplaceAll(s, "/", `\`)
}

func isLetter(c byte) bool {
	return ('a' <= c && c <= 'z') || ('A' <= c && c <= 'Z')
}
