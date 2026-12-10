// Package acceptance holds the acceptance tests of docs/requirements.md
// section 5 that need a running SSH server and, for some, a real WinFsp
// mount. Tests that mount a drive run only when SSHFS_TEST_MOUNT=1.
package acceptance

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

var isolatedHome string

func hasEnv(env []string, name string) bool {
	for _, e := range env {
		if strings.HasPrefix(strings.ToUpper(e), name+"=") {
			return true
		}
	}
	return false
}

var (
	binDir      string // directory with the freshly built sshfs.exe and sshfs-win.exe
	sshfsExe    string
	sshfsWinExe string
	repoRoot    string
)

func TestMain(m *testing.M) {
	_, file, _, _ := runtime.Caller(0)
	repoRoot = filepath.Clean(filepath.Join(filepath.Dir(file), "..", ".."))
	dir, err := os.MkdirTemp("", "sshfs-acc-bin-")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	binDir = dir
	isolatedHome, _ = os.MkdirTemp("", "sshfs-acc-home-")
	goBin := filepath.Join(runtime.GOROOT(), "bin", "go.exe")
	for _, name := range []string{"sshfs", "sshfs-win"} {
		out := filepath.Join(dir, name+".exe")
		cmd := exec.Command(goBin, "build", "-o", out, "./cmd/"+name)
		cmd.Dir = repoRoot
		cmd.Env = append(os.Environ(), "CGO_ENABLED=0")
		if b, err := cmd.CombinedOutput(); err != nil {
			fmt.Fprintf(os.Stderr, "build %s: %v\n%s", name, err, b)
			os.Exit(1)
		}
	}
	sshfsExe = filepath.Join(dir, "sshfs.exe")
	sshfsWinExe = filepath.Join(dir, "sshfs-win.exe")
	code := m.Run()
	os.RemoveAll(dir)
	os.RemoveAll(isolatedHome)
	os.Exit(code)
}

func needMount(t *testing.T) {
	t.Helper()
	if os.Getenv("SSHFS_TEST_MOUNT") != "1" {
		t.Skip("set SSHFS_TEST_MOUNT=1 to run tests that mount a drive")
	}
	if _, err := os.Stat(`C:\Program Files (x86)\WinFsp\bin\winfsp-x64.dll`); err != nil {
		t.Skip("WinFsp is not installed")
	}
}

// syncBuf is a bytes.Buffer safe for concurrent use.
type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuf) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuf) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// proc is a running child process.
type proc struct {
	t      *testing.T
	cmd    *exec.Cmd
	Stdout *syncBuf
	Stderr *syncBuf
	done   chan struct{}
	exit   int
	start  time.Time
}

// startProc starts exe in a new process group. stdin is written and closed.
func startProc(t *testing.T, exe, stdin string, env []string, args ...string) *proc {
	t.Helper()
	cmd := exec.Command(exe, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_NEW_PROCESS_GROUP}
	p := &proc{t: t, cmd: cmd, Stdout: &syncBuf{}, Stderr: &syncBuf{}, done: make(chan struct{}), start: time.Now()}
	cmd.Stdout, cmd.Stderr = p.Stdout, p.Stderr
	if !hasEnv(env, "USERPROFILE") {
		// never read or write the real user profile (.ssh)
		env = append(append([]string(nil), env...), "USERPROFILE="+isolatedHome, "HOME="+isolatedHome)
	}
	cmd.Env = append(os.Environ(), env...)
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	go func() {
		io.WriteString(in, stdin)
		in.Close()
	}()
	go func() {
		err := cmd.Wait()
		p.exit = cmd.ProcessState.ExitCode()
		_ = err
		close(p.done)
	}()
	t.Cleanup(p.Kill)
	return p
}

// Wait waits for the process to end; false on timeout.
func (p *proc) Wait(d time.Duration) bool {
	select {
	case <-p.done:
		return true
	case <-time.After(d):
		return false
	}
}

func (p *proc) Alive() bool {
	select {
	case <-p.done:
		return false
	default:
		return true
	}
}

// Kill terminates this process (only this one).
func (p *proc) Kill() {
	if p.Alive() {
		p.cmd.Process.Kill()
		p.Wait(10 * time.Second)
	}
}

// CtrlBreak sends CTRL_BREAK_EVENT to the process group of the child.
func (p *proc) CtrlBreak() error {
	return windows.GenerateConsoleCtrlEvent(windows.CTRL_BREAK_EVENT, uint32(p.cmd.Process.Pid))
}

// runExe runs exe to completion (or kills it after timeout).
func runExe(t *testing.T, timeout time.Duration, exe, stdin string, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	p := startProc(t, exe, stdin, nil, args...)
	if !p.Wait(timeout) {
		p.Kill()
		t.Fatalf("%s %v did not end in %v\nstdout: %s\nstderr: %s", filepath.Base(exe), args, timeout, p.Stdout.String(), p.Stderr.String())
	}
	return p.exit, p.Stdout.String(), p.Stderr.String()
}

// freeDrive returns an unused drive letter such as "Y:". It never returns
// Z:, G: or C: (in use on the test machine).
var driveNext int

func freeDrive(t *testing.T) string {
	t.Helper()
	mask, err := windows.GetLogicalDrives()
	if err != nil {
		t.Fatal(err)
	}
	// rotate through the letters: a letter that was just unmounted may still be
	// defined for a moment (STATUS_OBJECT_NAME_COLLISION)
	letters := "YXWVUTSRQPON"
	for i := 0; i < len(letters); i++ {
		l := rune(letters[(driveNext+i)%len(letters)])
		if mask&(1<<uint(l-'A')) == 0 {
			driveNext = (driveNext + i + 1) % len(letters)
			return string(l) + ":"
		}
	}
	t.Fatal("no free drive letter")
	return ""
}

// mnt is a mounted sshfs.exe.
type mnt struct {
	*proc
	Drive string
	srv   *server
}

func (m *mnt) Path(parts ...string) string {
	return m.Drive + `\` + strings.Join(parts, `\`)
}

// commonOpts are the options every test mount uses unless noted.
func commonOpts() string {
	return "password_stdin,StrictHostKeyChecking=no,UserKnownHostsFile=/dev/null,PreferredAuthentications=password"
}

// mount starts sshfs.exe with the given extra arguments after the standard
// ones and waits until the drive is usable. The password is "pw". Remote is
// "u@127.0.0.1:" plus dir.
func mount(t *testing.T, s *server, dir string, extra ...string) *mnt {
	t.Helper()
	return mountOpts(t, s, dir, commonOpts()+",idmap=user,uid=-1,gid=-1", extra...)
}

// mountOpts is mount with an explicit base option list.
func mountOpts(t *testing.T, s *server, dir, base string, extra ...string) *mnt {
	t.Helper()
	needMount(t)
	s.SetPassword("pw")
	return mountSpec(t, s, spec{Dir: dir, Opts: base, Stdin: "pw\n", Args: extra})
}

// spec describes one sshfs.exe invocation.
type spec struct {
	User  string // default "u"
	Dir   string
	Opts  string // the -o list
	Stdin string
	Env   []string
	Args  []string // extra arguments after the standard ones
	Port  int      // default: the server port
}

// args returns the sshfs.exe command line for drive.
func (sp spec) args(s *server, drive string) []string {
	user := sp.User
	if user == "" {
		user = "u"
	}
	port := sp.Port
	if port == 0 {
		port = s.Port
	}
	a := []string{user + "@" + s.Host + ":" + sp.Dir, drive, "-p", fmt.Sprint(port)}
	if sp.Opts != "" {
		a = append(a, "-o", sp.Opts)
	}
	return append(a, sp.Args...)
}

// mountSpec mounts and waits for the drive; the test fails when sshfs.exe ends
// or the drive does not appear.
func mountSpec(t *testing.T, s *server, sp spec) *mnt {
	t.Helper()
	needMount(t)
	drive := freeDrive(t)
	args := sp.args(s, drive)
	p := startProc(t, sshfsExe, sp.Stdin, sp.Env, args...)
	m := &mnt{proc: p, Drive: drive, srv: s}
	t.Cleanup(func() { m.shutdown() })
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		if !p.Alive() {
			t.Fatalf("sshfs.exe ended early (exit %d)\nargs: %v\nstdout: %s\nstderr: %s", p.exit, args, p.Stdout.String(), p.Stderr.String())
		}
		if _, err := os.Stat(drive + `\`); err == nil {
			return m
		}
		time.Sleep(100 * time.Millisecond)
	}
	p.Kill()
	t.Fatalf("drive %s did not appear\nstderr: %s", drive, p.Stderr.String())
	return nil
}

// runFailing runs sshfs.exe expecting that it ends by itself (a failed
// connection) within timeout and never shows the drive.
func runFailing(t *testing.T, s *server, sp spec, timeout time.Duration) (code int, stdout, stderr string) {
	t.Helper()
	drive := freeDrive(t)
	args := sp.args(s, drive)
	p := startProc(t, sshfsExe, sp.Stdin, sp.Env, args...)
	if !p.Wait(timeout) {
		p.Kill()
		t.Fatalf("sshfs.exe did not end within %v\nargs: %v\nstdout: %s\nstderr: %s", timeout, args, p.Stdout.String(), p.Stderr.String())
	}
	if _, err := os.Stat(drive + `\`); err == nil {
		t.Errorf("drive %s appeared although the connection failed", drive)
	}
	return p.exit, p.Stdout.String(), p.Stderr.String()
}

// shutdown unmounts: Ctrl-Break first, kill as the last resort.
func (m *mnt) shutdown() {
	if m.Alive() {
		m.CtrlBreak()
		if !m.Wait(8 * time.Second) {
			m.t.Logf("sshfs.exe did not exit after Ctrl-Break; killing PID %d", m.cmd.Process.Pid)
			m.Kill()
		}
	}
	// wait for the drive letter to disappear
	for i := 0; i < 50; i++ {
		if _, err := os.Stat(m.Drive + `\`); err != nil {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	m.t.Logf("drive %s still present after shutdown", m.Drive)
}

// withTimeout runs f and fails the test if it does not return in d. The
// goroutine is left behind in that case (it is blocked in a file system call).
func withTimeout(t *testing.T, d time.Duration, what string, f func()) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), d)
	defer cancel()
	done := make(chan struct{})
	go func() { defer close(done); f() }()
	select {
	case <-done:
	case <-ctx.Done():
		t.Fatalf("%s did not return within %v", what, d)
	}
}

// psQuery runs a PowerShell snippet and returns its output.
func psQuery(t *testing.T, script string) string {
	t.Helper()
	out, err := exec.Command("powershell", "-NoProfile", "-NonInteractive", "-Command", script).Output()
	if err != nil {
		t.Fatalf("powershell: %v", err)
	}
	return string(out)
}
