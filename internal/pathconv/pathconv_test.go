package pathconv

import "testing"

func TestToWindows(t *testing.T) {
	old := ExeDir
	ExeDir = func() string { return `C:\Program Files\SSHFS-Win\bin` }
	defer func() { ExeDir = old }()

	home := `C:\Users\bob`
	cases := map[string]string{
		"/cygdrive/c/Users/x/.ssh/id_rsa": `C:\Users\x\.ssh\id_rsa`,
		"/cygdrive/d":                     `D:\`,
		"/cygdrive/d/":                    `D:\`,
		"/dev/null":                       Null,
		"~":                               home,
		"~/.ssh/key":                      `C:\Users\bob\.ssh\key`,
		`~\.ssh\key`:                      `C:\Users\bob\.ssh\key`,
		"/etc/known_hosts":                `C:\Program Files\SSHFS-Win\etc\known_hosts`,
		"C:/a/b":                          `C:\a\b`,
		`C:\a\b`:                          `C:\a\b`,
		"relative/path":                   "relative/path",
		"/home/bob":                       "/home/bob",
		"X:":                              "X:",
		"*":                               "*",
	}
	for in, want := range cases {
		if got := ToWindows(in, home); got != want {
			t.Errorf("ToWindows(%q) = %q, want %q", in, got, want)
		}
	}
}
