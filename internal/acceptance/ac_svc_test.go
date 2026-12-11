package acceptance

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// svcInstall copies sshfs-win.exe into <tmp>\inst\bin so that the install
// directory (and with it etc\known_hosts) is a throw-away directory.
func svcInstall(t *testing.T) (exe, instDir string) {
	t.Helper()
	instDir = t.TempDir()
	bin := filepath.Join(instDir, "bin")
	os.MkdirAll(bin, 0o755)
	exe = filepath.Join(bin, "sshfs-win.exe")
	src, err := os.Open(sshfsWinExe)
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	dst, err := os.Create(exe)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(dst, src); err != nil {
		t.Fatal(err)
	}
	dst.Close()
	return
}

// A caller that does not exist on this machine: LookupUser fails, so svc mode
// uses uid=-1/gid=-1 and the install directory's known_hosts and never
// touches a real user profile.
const fakeCaller = `NOSUCHDOM\nosuchuser`

// svc mode, run the way the Launcher runs it: pipes for stdin and stdout, a
// new process group. Password mode (service class sshfs, Credentials=1 in the
// registry of the previous installation; read only).
func TestSvc_PasswordMountEndToEnd(t *testing.T) {
	needMount(t)
	s := startServer(t, 1001)
	s.SetPassword("pw")
	exe, inst := svcInstall(t)
	drive := freeDrive(t)
	unc := fmt.Sprintf(`\sshfs\u@127.0.0.1!%d`, s.Port)
	p := startProc(t, exe, "pw\n", nil, "svc", unc, drive, fakeCaller, "-o", "create_file_umask=0117,create_dir_umask=0007,volname=SvcVol")
	waitDrive(t, p, drive)
	m := &mnt{proc: p, Drive: drive, srv: s}

	deadline := time.Now().Add(5 * time.Second)
	for p.Stdout.String() == "" && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
	}
	if got := p.Stdout.String(); got != "OK\n" {
		t.Errorf("stdout = %q, want OK", got)
	}
	// FR-7: accept-new into <install dir>\etc\known_hosts
	kh, err := os.ReadFile(filepath.Join(inst, "etc", "known_hosts"))
	if err != nil || !strings.Contains(string(kh), fmt.Sprintf("[127.0.0.1]:%d ssh-ed25519", s.Port)) {
		t.Errorf("known_hosts in the install directory: %q %v", kh, err)
	}
	// FR-12 / AC-10
	label, fsn, err := volumeInfo(drive + `\`)
	if err != nil || fsn != "FUSE-SSHFS" {
		t.Errorf("fs name %q (%v)", fsn, err)
	}
	t.Logf("svc mount: label %q fs %q drive type %d", label, fsn, driveType(drive+`\`))
	if driveType(drive+`\`) != 4 {
		t.Errorf("drive type %d, want remote", driveType(drive+`\`))
	}
	out, _ := netUse()
	if !strings.Contains(out, drive) || !strings.Contains(out, `\\sshfs\u@127.0.0.1!`+fmt.Sprint(s.Port)) {
		t.Errorf("net use does not list the svc mount:\n%s", out)
	}
	// AC-9 with the GroupReadWrite.reg options, via svc
	if err := os.WriteFile(m.Path("f.txt"), []byte("x"), 0o666); err != nil {
		t.Fatalf("write on the svc mount: %v", err)
	}
	os.Mkdir(m.Path("d"), 0o777)
	time.Sleep(200 * time.Millisecond)
	if i := s.FS.Stat("/home/test/f.txt"); i.Perm != 0o660 {
		t.Errorf("file mode %#o, want 0660", i.Perm)
	}
	if i := s.FS.Stat("/home/test/d"); i.Perm != 0o770 {
		t.Errorf("dir mode %#o, want 0770", i.Perm)
	}
	// reconnect is on by default in svc mode
	s.Restart()
	var werr error
	for try := 0; try < 3; try++ {
		withTimeout(t, 20*time.Second, "write after restart", func() { werr = os.WriteFile(m.Path("g.txt"), []byte("y"), 0o666) })
		if werr == nil {
			break
		}
	}
	if werr != nil {
		t.Errorf("svc mode did not reconnect: %v", werr)
	}
	if p.Stdout.String() != "OK\n" {
		t.Errorf("stdout after reconnect: %q", p.Stdout.String())
	}
	start := time.Now()
	p.CtrlBreak()
	if !p.Wait(5 * time.Second) {
		t.Errorf("svc process still running 5s after Ctrl-Break")
	}
	t.Logf("svc process ended %v after Ctrl-Break", time.Since(start).Round(time.Millisecond))
}

// svc mode with a wrong password: KO, non-zero exit.
func TestSvc_WrongPasswordKO(t *testing.T) {
	needMount(t)
	s := startServer(t, 1001)
	s.SetPassword("pw")
	exe, _ := svcInstall(t)
	p := startProc(t, exe, "wrong\n", nil, "svc", fmt.Sprintf(`\sshfs\u@127.0.0.1!%d`, s.Port), freeDrive(t), fakeCaller)
	if !p.Wait(20 * time.Second) {
		t.Fatalf("still running")
	}
	if p.Stdout.String() != "KO\n" || p.exit == 0 {
		t.Errorf("exit %d stdout %q stderr %q", p.exit, p.Stdout.String(), p.Stderr.String())
	}
	if !strings.Contains(p.Stderr.String(), "authentication failed") {
		t.Errorf("stderr %q", p.Stderr.String())
	}
}

// Revision 6: Credentials=1 does not try keys: with a valid key available
// (the server accepts it) a wrong password still gives KO. The key is placed
// under the isolated home, which sshfs.exe would use by default.
func TestSvc_WrongPasswordWithAcceptedKeyIsKO(t *testing.T) {
	needMount(t)
	s := startServer(t, 1001)
	s.SetPassword("pw")
	h, env := home(t)
	_, pub := keygen(t, filepath.Join(h, ".ssh"), "id_ed25519", "ed25519", "")
	s.Authorize(pub)
	exe, _ := svcInstall(t)
	p := startProc(t, exe, "wrong\n", env, "svc", fmt.Sprintf(`\sshfs\u@127.0.0.1!%d`, s.Port), freeDrive(t), fakeCaller)
	if !p.Wait(20 * time.Second) {
		t.Fatalf("still running (a key login may have succeeded)")
	}
	if p.Stdout.String() != "KO\n" || p.exit == 0 {
		t.Errorf("a wrong password with an accepted key is not KO: exit %d stdout %q stderr %q", p.exit, p.Stdout.String(), p.Stderr.String())
	}
}
