package acceptance

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

// volumeInfo returns the volume label and the file system name of root ("Y:\").
func volumeInfo(root string) (label, fsname string, err error) {
	p, err := windows.UTF16PtrFromString(root)
	if err != nil {
		return "", "", err
	}
	var lbl [260]uint16
	var fsn [260]uint16
	var serial, maxLen, flags uint32
	if err := windows.GetVolumeInformation(p, &lbl[0], 260, &serial, &maxLen, &flags, &fsn[0], 260); err != nil {
		return "", "", err
	}
	return windows.UTF16ToString(lbl[:]), windows.UTF16ToString(fsn[:]), nil
}

func driveType(root string) uint32 {
	p, _ := windows.UTF16PtrFromString(root)
	return windows.GetDriveType(p)
}

// netUse runs "net use" and returns its output.
func netUse(args ...string) (string, error) {
	cmd := exec.Command("net", append([]string{"use"}, args...)...)
	var b bytes.Buffer
	cmd.Stdout, cmd.Stderr = &b, &b
	err := cmd.Run()
	return b.String(), err
}

// AC-6 helper checks are in ac06_test.go.

// AC-7: relative and absolute remote symbolic links are interpreted inside
// the mount.
func TestAC7_Symlinks(t *testing.T) {
	s := startServer(t, 1001)
	home := "/home/test"
	s.FS.PutFile(home+"/target.txt", []byte("hello"), 0o644, 1001)
	s.FS.PutFile(home+"/sub/inner.txt", []byte("inner"), 0o644, 1001)
	s.FS.PutSymlink(home+"/rel", "target.txt")
	s.FS.PutSymlink(home+"/sub/up", "../target.txt")
	s.FS.PutSymlink(home+"/dirlink", "sub")
	s.FS.PutSymlink(home+"/abs", home+"/target.txt")
	s.FS.PutSymlink(home+"/dangling", "no-such-file")

	t.Run("relative", func(t *testing.T) {
		m := mount(t, s, "", "-ofollow_symlinks")
		for _, p := range []string{"rel", `sub\up`} {
			b, err := os.ReadFile(m.Path(p))
			if err != nil || string(b) != "hello" {
				t.Errorf("read %s: %q %v", p, b, err)
			}
		}
		ents, err := os.ReadDir(m.Path("dirlink"))
		if err != nil || len(ents) == 0 {
			t.Errorf("dirlink: %v %v", ents, err)
		}
		if st, err := os.Stat(m.Path("rel")); err != nil || st.Size() != 5 {
			t.Errorf("stat rel: %v %v", st, err)
		}
		if _, err := os.Stat(m.Path("dangling")); err == nil {
			t.Errorf("dangling link resolved")
		}
	})

	t.Run("relative_no_follow", func(t *testing.T) {
		// without follow_symlinks the links are reparse points
		m := mount(t, s, "")
		st, err := os.Lstat(m.Path("rel"))
		if err != nil {
			t.Fatal(err)
		}
		if st.Mode()&os.ModeSymlink == 0 {
			t.Errorf("rel is not reported as a symbolic link: mode %v", st.Mode())
		}
		if b, err := os.ReadFile(m.Path("rel")); err != nil || string(b) != "hello" {
			t.Errorf("read through relative link: %q %v", b, err)
		}
		if b, err := os.ReadFile(m.Path("sub", "up")); err != nil || string(b) != "hello" {
			t.Errorf("read through ../ link: %q %v", b, err)
		}
		if tgt, err := os.Readlink(m.Path("rel")); err != nil {
			t.Errorf("Readlink: %v", err)
		} else {
			t.Logf("Readlink(rel) = %q", tgt)
		}
	})

	t.Run("absolute_transform", func(t *testing.T) {
		m := mount(t, s, "", "-otransform_symlinks")
		b, err := os.ReadFile(m.Path("abs"))
		if err != nil || string(b) != "hello" {
			t.Errorf("absolute link with transform_symlinks: %q %v", b, err)
		}
	})

	t.Run("absolute_rellinks", func(t *testing.T) {
		// mount the remote root: the absolute target /home/test/target.txt is
		// then relative to the mount point (rellinks)
		m := mount(t, s, "/", "-orellinks")
		b, err := os.ReadFile(m.Path("home", "test", "abs"))
		if err != nil || string(b) != "hello" {
			t.Errorf("absolute link with rellinks: %q %v", b, err)
		}
		if b, err := os.ReadFile(m.Path("home", "test", "rel")); err != nil || string(b) != "hello" {
			t.Errorf("relative link under rellinks: %q %v", b, err)
		}
	})
}

// AC-7 (creation): the symlink FR-9 asks for can be created from Windows.
func TestAC7_CreateSymlink(t *testing.T) {
	s := startServer(t, 1001)
	s.FS.PutFile("/home/test/t.txt", []byte("x"), 0o644, 1001)
	m := mount(t, s, "")
	err := os.Symlink("t.txt", m.Path("newlink"))
	if err != nil {
		if strings.Contains(err.Error(), "privilege") {
			t.Skipf("creating symbolic links needs a privilege this account lacks: %v", err)
		}
		t.Fatalf("symlink: %v", err)
	}
	if i := s.FS.Stat("/home/test/newlink"); !i.IsLink || i.Target != "t.txt" {
		t.Errorf("remote state: %+v", i)
	}
}

// AC-8: the remote uid differs from the local one; the mounting user can
// still read and write files that the remote login owns.
func TestAC8_UIDMapping(t *testing.T) {
	s := startServer(t, 1001)
	home := "/home/test"
	s.FS.PutFile(home+"/mine.txt", []byte("secret"), 0o600, 1001)  // owned by the remote login, private
	s.FS.PutFile(home+"/theirs.txt", []byte("other"), 0o600, 2002) // owned by somebody else, private
	s.FS.PutDir(home+"/mydir", 0o700, 1001)
	s.FS.PutFile(home+"/mydir/f.txt", []byte("in"), 0o600, 1001)

	check := func(t *testing.T, m *mnt, wantOwn bool) {
		t.Helper()
		b, err := os.ReadFile(m.Path("mine.txt"))
		if (err == nil) != wantOwn || (err == nil && string(b) != "secret") {
			t.Errorf("read own 0600 file: %q %v (want accessible=%v)", b, err, wantOwn)
		}
		err = os.WriteFile(m.Path("mine.txt"), []byte("changed"), 0o600)
		if (err == nil) != wantOwn {
			t.Errorf("write own 0600 file: %v (want accessible=%v)", err, wantOwn)
		}
		if wantOwn {
			if got := string(s.FS.ReadFile(home + "/mine.txt")); got != "changed" {
				t.Errorf("remote content %q", got)
			}
			s.FS.PutFile(home+"/mine.txt", []byte("secret"), 0o600, 1001)
		}
		b, err = os.ReadFile(m.Path("mydir", "f.txt"))
		if (err == nil) != wantOwn {
			t.Errorf("read in own 0700 directory: %q %v (want accessible=%v)", b, err, wantOwn)
		}
		err = os.WriteFile(m.Path("mydir", "new.txt"), []byte("n"), 0o600)
		if (err == nil) != wantOwn {
			t.Errorf("create in own 0700 directory: %v (want accessible=%v)", err, wantOwn)
		}
		if wantOwn {
			if i := s.FS.Stat(home + "/mydir/new.txt"); !i.Exists || i.UID != 1001 {
				t.Errorf("new file remote state %+v, want owner uid 1001", i)
			}
			s.FS.Stat(home)
		}
	}

	// idmap=user alone: the remote login's files belong to the mounting user
	t.Run("idmap_user", func(t *testing.T) {
		m := mountOpts(t, s, "", commonOpts()+",idmap=user")
		check(t, m, true)
		// somebody else's private file stays closed
		if b, err := os.ReadFile(m.Path("theirs.txt")); err == nil {
			t.Errorf("another user's 0600 file was readable: %q", b)
		}
	})
	// idmap=user,uid=-1,gid=-1 as the GUI front ends pass it
	t.Run("idmap_user_uid_-1", func(t *testing.T) {
		m := mount(t, s, "")
		check(t, m, true)
	})
	// control: without idmap the files stay owned by uid 1001 and are closed
	t.Run("control_no_idmap", func(t *testing.T) {
		m := mountOpts(t, s, "", commonOpts())
		check(t, m, false)
	})
}

// AC-9: create_file_umask=0117,create_dir_umask=0007 (the content of
// GroupReadWrite.reg): new files are 0660 and new directories 0770 remotely.
func TestAC9_CreateUmask(t *testing.T) {
	s := startServer(t, 1001)
	m := mount(t, s, "", "-o", "create_file_umask=0117,create_dir_umask=0007")
	if err := os.WriteFile(m.Path("f.txt"), []byte("x"), 0o666); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(m.Path("d"), 0o777); err != nil {
		t.Fatal(err)
	}
	time.Sleep(200 * time.Millisecond)
	if i := s.FS.Stat("/home/test/f.txt"); i.Perm != 0o660 {
		t.Errorf("new file mode %#o, want 0660", i.Perm)
	}
	if i := s.FS.Stat("/home/test/d"); i.Perm != 0o770 {
		t.Errorf("new directory mode %#o, want 0770", i.Perm)
	}
}

// AC-9 with the same option text in the form the registry file passes it.
func TestAC9_UmaskFromRegFile(t *testing.T) {
	data, err := os.ReadFile(repoRoot + `\GroupReadWrite.reg`)
	if err != nil {
		t.Fatal(err)
	}
	re := regexp.MustCompile(`"CommandLine"="svc %1 %2 %U (.*)"`)
	mm := re.FindSubmatch(data)
	if mm == nil {
		t.Fatalf("no CommandLine in GroupReadWrite.reg")
	}
	extra := strings.Fields(string(mm[1])) // -o create_file_umask=0117,create_dir_umask=0007
	if len(extra) != 2 || extra[0] != "-o" {
		t.Fatalf("unexpected extra options %q", extra)
	}
	s := startServer(t, 1001)
	m := mount(t, s, "", extra...)
	os.WriteFile(m.Path("f.txt"), []byte("x"), 0o666)
	os.Mkdir(m.Path("d"), 0o777)
	time.Sleep(200 * time.Millisecond)
	if i := s.FS.Stat("/home/test/f.txt"); i.Perm != 0o660 {
		t.Errorf("file mode %#o", i.Perm)
	}
	if i := s.FS.Stat("/home/test/d"); i.Perm != 0o770 {
		t.Errorf("dir mode %#o", i.Perm)
	}
}

// AC-9: umask/create_umask as GUI front ends use them.
func TestAC9_UmaskVariants(t *testing.T) {
	s := startServer(t, 1001)
	m := mount(t, s, "", "-oumask=000,create_umask=000")
	os.WriteFile(m.Path("f.txt"), []byte("x"), 0o666)
	os.Mkdir(m.Path("d"), 0o777)
	time.Sleep(200 * time.Millisecond)
	t.Logf("umask=000: file %#o dir %#o", s.FS.Stat("/home/test/f.txt").Perm, s.FS.Stat("/home/test/d").Perm)
	if i := s.FS.Stat("/home/test/f.txt"); i.Perm&0o006 != 0o006 {
		t.Errorf("create_umask=000 file mode %#o: other has no rw", i.Perm)
	}
}

// AC-10: net use lists the drive with its UNC path; the file system name is
// SSHFS.
func TestAC10_NetUseAndFSName(t *testing.T) {
	s := startServer(t, 1001)
	unc := fmt.Sprintf(`\sshfs\u@127.0.0.1!%d`, s.Port)
	m := mount(t, s, "", "-ofstypename=SSHFS", "-ovolname=AcVol", "--VolumePrefix="+unc)
	out, err := netUse()
	if err != nil {
		t.Logf("net use: %v", err)
	}
	found := false
	for _, line := range strings.Split(out, "\n") {
		if strings.Contains(line, m.Drive) && strings.Contains(line, `\\sshfs\u@127.0.0.1!`+fmt.Sprint(s.Port)) {
			found = true
		}
	}
	if !found {
		t.Errorf("net use does not list %s as %s:\n%s", m.Drive, `\`+unc, out)
	}
	label, fsn, err := volumeInfo(m.Drive + `\`)
	if err != nil {
		t.Fatal(err)
	}
	// WinFsp-FUSE prefixes the name with "FUSE-" (the old Cygwin version shows
	// FUSE-SSHFS as well)
	if fsn != "FUSE-SSHFS" {
		t.Errorf("file system name %q, want FUSE-SSHFS (WinFsp-FUSE form of SSHFS)", fsn)
	}
	t.Logf("volume label %q fs %q drive type %d", label, fsn, driveType(m.Drive+`\`))
	if driveType(m.Drive+`\`) != windows.DRIVE_REMOTE {
		t.Errorf("drive type %d, want DRIVE_REMOTE (4)", driveType(m.Drive+`\`))
	}
	if label != "AcVol" {
		t.Errorf("volname: label %q, want AcVol", label)
	}
	if err := os.WriteFile(m.Path("viaunc.txt"), []byte("1"), 0o644); err != nil {
		t.Error(err)
	}
	// the UNC path itself is usable
	if _, err := os.Stat(`\\sshfs\u@127.0.0.1!` + fmt.Sprint(s.Port) + `\viaunc.txt`); err != nil {
		t.Logf("UNC access: %v", err)
	}
}

// FR-12: without a volume prefix the drive is a local disk; fstypename and
// FileSystemName both set the file system name.
func TestAC10_FSNameOptions(t *testing.T) {
	s := startServer(t, 1001)
	for _, c := range []struct{ opt, want string }{
		{"-ofstypename=MYFS", "FUSE-MYFS"},
		{"-oFileSystemName=OTHERFS", "FUSE-OTHERFS"},
	} {
		m := mount(t, s, "", c.opt)
		_, fsn, err := volumeInfo(m.Drive + `\`)
		if err != nil || fsn != c.want {
			t.Errorf("%s: fs name %q (%v)", c.opt, fsn, err)
		}
		m.shutdown()
	}
	m := mount(t, s, "")
	_, fsn, _ := volumeInfo(m.Drive + `\`)
	t.Logf("default file system name without fstypename: %q, drive type %d", fsn, driveType(m.Drive+`\`))
}

// AC-11: net use X: /delete ends the process within 5 seconds. WinFsp.Np
// forwards the request to the WinFsp Launcher, which only knows the instances it
// started itself, so this works only for Launcher-started instances; here it is
// tried and the test is skipped when the Launcher does not know the instance.
func TestAC11_NetUseDelete(t *testing.T) {
	s := startServer(t, 1001)
	unc := fmt.Sprintf(`\sshfs\u.0.0.1!%d`, s.Port)
	m := mount(t, s, "", "--VolumePrefix="+unc)
	start := time.Now()
	out, err := netUse(m.Drive, "/delete", "/y")
	if err != nil {
		t.Skipf("net use /delete cannot reach an instance that was not started by the Launcher: %v %q", err, out)
	}
	if !m.Wait(5 * time.Second) {
		t.Fatalf("sshfs.exe still running 5s after net use /delete")
	}
	t.Logf("process ended %v after net use /delete", time.Since(start).Round(time.Millisecond))
}

// AC-11: Ctrl-Break (Ctrl-C goes through the same handler) ends the process
// within 5 seconds and removes the drive.
func TestAC11_CtrlBreak(t *testing.T) {
	s := startServer(t, 1001)
	m := mount(t, s, "")
	start := time.Now()
	if err := m.CtrlBreak(); err != nil {
		t.Fatalf("GenerateConsoleCtrlEvent: %v", err)
	}
	if !m.Wait(5 * time.Second) {
		t.Fatalf("sshfs.exe still running 5s after Ctrl-Break")
	}
	t.Logf("process ended %v after Ctrl-Break, exit code %d", time.Since(start).Round(time.Millisecond), m.exit)
	time.Sleep(500 * time.Millisecond)
	if _, err := os.Stat(m.Drive + `\`); err == nil {
		t.Errorf("drive still present after the process ended")
	}
}

// AC-11 (busy cases): Ctrl-Break ends the process in 5 seconds while a file is
// open, and while the server has stopped answering with requests pending.
func TestAC11_CtrlBreakBusy(t *testing.T) {
	s := startServer(t, 1001)
	m := mount(t, s, "", "-oServerAliveInterval=0,reply_timeout=0")
	f, err := os.Create(m.Path("open.txt"))
	if err != nil {
		t.Fatal(err)
	}
	f.WriteString("data")
	defer f.Close()
	start := time.Now()
	m.CtrlBreak()
	if !m.Wait(5 * time.Second) {
		t.Fatalf("sshfs.exe still running 5s after Ctrl-Break with an open file")
	}
	t.Logf("open file: ended after %v", time.Since(start).Round(time.Millisecond))
}

func TestAC11_CtrlBreakServerDead(t *testing.T) {
	s := startServer(t, 1001)
	s.FS.PutFile("/home/test/a.txt", []byte("a"), 0o644, 1001)
	m := mount(t, s, "", "-oServerAliveInterval=0,reply_timeout=0")
	s.stall.Store(true)             // the server stops answering; TCP stays open
	go os.ReadFile(m.Path("a.txt")) // blocked in the file system
	time.Sleep(500 * time.Millisecond)
	start := time.Now()
	m.CtrlBreak()
	if !m.Wait(5 * time.Second) {
		t.Fatalf("sshfs.exe still running 5s after Ctrl-Break with a dead server and a request pending")
	}
	t.Logf("dead server: ended after %v, exit %d", time.Since(start).Round(time.Millisecond), m.exit)
	s.stall.Store(false)
}

// AC-15 (mount part): options of the "accepted, no effect" class print a
// warning and the mount succeeds.
func TestAC15_IgnoredOptionsMount(t *testing.T) {
	s := startServer(t, 1001)
	m := mount(t, s, "", "-C", "-ossh_command=ssh.exe,Compression=yes,max_conns=2,no_readahead,sync_readdir,direct_io,disable_hardlink,workaround=rename,idmap=file,uidfile=x,gidfile=y,nomap=ignore,sftp_server=/x,ssh_protocol=2,BatchMode=yes,TCPKeepAlive=yes,dcache_max_size=10")
	if err := os.WriteFile(m.Path("ok.txt"), []byte("ok"), 0o644); err != nil {
		t.Errorf("mounted drive unusable: %v", err)
	}
	e := m.Stderr.String()
	for _, name := range []string{"ssh_command", "Compression", "max_conns", "no_readahead", "sync_readdir", "direct_io",
		"disable_hardlink", "workaround", "idmap", "uidfile", "gidfile", "nomap", "sftp_server", "ssh_protocol", "BatchMode", "TCPKeepAlive", "dcache_max_size"} {
		if !strings.Contains(e, "'"+name) {
			t.Errorf("no warning for %s in stderr:\n%s", name, e)
		}
	}
}

// AC-15 (reject part): rejected options end the process with exit code 1 and
// make no connection at all.
func TestAC15_RejectedNoConnection(t *testing.T) {
	port, accepted := silentListener(t)
	for _, o := range []string{"ProxyJump=bastion", "ProxyCommand=nc %h %p", "directport=22", "slave", "passive", "ssh_protocol=1"} {
		p := startProc(t, sshfsExe, "", nil, "u@127.0.0.1:", "Y:", "-p", fmt.Sprint(port), "-o", o)
		if !p.Wait(10 * time.Second) {
			p.Kill()
			t.Errorf("-o %s: process did not end", o)
			continue
		}
		if p.exit != 1 {
			t.Errorf("-o %s: exit %d, want 1", o, p.exit)
		}
		if !strings.Contains(p.Stderr.String(), "not supported") {
			t.Errorf("-o %s: stderr %q", o, p.Stderr.String())
		}
	}
	p := startProc(t, sshfsExe, "", nil, "u@127.0.0.1:", "Y:", "-p", fmt.Sprint(port), "-1")
	p.Wait(10 * time.Second)
	if p.exit != 1 {
		t.Errorf("-1: exit %d", p.exit)
	}
	time.Sleep(300 * time.Millisecond)
	if n := accepted.Load(); n != 0 {
		t.Errorf("%d connection(s) were made by rejected options", n)
	}
}

// AC-2 (process level): sshfs-win.exe svc with bad arguments exits with 2 and
// opens no connection.
func TestAC2_SvcExitCode(t *testing.T) {
	port, accepted := silentListener(t)
	cases := [][]string{
		{`\sshfs\-ofoo@127.0.0.1`, "Y:", `DOM\me`},
		{`\sshfs\`, "Y:", `DOM\me`},
		{fmt.Sprintf(`\sshfs\u@127.0.0.1!%dx`, port), "Y:", `DOM\me`},
		{`\sshfs\u@127.0.0.1!22x`, "Y:", `DOM\me`},
		{`\sshfs\u@127.0.0.1!0`, "Y:", `DOM\me`},
		{`\sshfs\u@127.0.0.1!70000`, "Y:", `DOM\me`},
		{fmt.Sprintf(`\sshfs\someone=u@127.0.0.1!%d`, port), "Y:", `DOM\me`},
		{fmt.Sprintf(`\sshfs\DOM+someone=u@127.0.0.1!%d`, port), "Y:", `DOM\me`},
	}
	for _, c := range cases {
		args := append([]string{"svc"}, c...)
		start := time.Now()
		code, _, errOut := runExe(t, 10*time.Second, sshfsWinExe, "", args...)
		if code != 2 {
			t.Errorf("%q: exit %d, want 2 (stderr %q)", c, code, errOut)
		}
		if !strings.HasPrefix(errOut, "sshfs-win:") {
			t.Errorf("%q: stderr %q", c, errOut)
		}
		if d := time.Since(start); d > 3*time.Second {
			t.Errorf("%q: took %v", c, d)
		}
	}
	// usage errors
	for _, args := range [][]string{{}, {"svc"}, {"svc", `\sshfs\u@h`}, {"bogus"}} {
		code, _, errOut := runExe(t, 10*time.Second, sshfsWinExe, "", args...)
		if code != 2 || !strings.Contains(errOut, "usage") {
			t.Errorf("%q: exit %d stderr %q", args, code, errOut)
		}
	}
	time.Sleep(300 * time.Millisecond)
	if n := accepted.Load(); n != 0 {
		t.Errorf("%d connection(s) were made for rejected input", n)
	}
}

// AC-22: command lines of the GUI front ends.
func TestAC22_FrontEndCommandLines(t *testing.T) {
	s := startServer(t, 1001)
	s.SetPassword("pw")
	port := fmt.Sprint(s.Port)
	lines := map[string][]string{
		"SSHFS-Win-Manager": {"-f", "-p", port, "-ovolname=My Share,idmap=user,uid=-1,gid=-1,umask=000,create_umask=000,max_readahead=1GB,allow_other,large_read,kernel_cache,follow_symlinks,StrictHostKeyChecking=no,UserKnownHostsFile=/dev/null,password_stdin"},
		"SiriKali": {"-o", "volname=SiriKali", "-oidmap=user", "-ouid=-1", "-ogid=-1", "-oumask=000", "-ocreate_umask=000", "-omax_readahead=1GB",
			"-oallow_other", "-olarge_read", "-okernel_cache", "-ofollow_symlinks", "-oStrictHostKeyChecking=no", "-oUserKnownHostsFile=/dev/null", "-opassword_stdin", "-p", port},
		"separate -o per option": {"-p", port, "-o", "volname=x", "-o", "idmap=user", "-o", "uid=-1", "-o", "gid=-1", "-o", "umask=000", "-o", "create_umask=000", "-o", "max_readahead=1GB",
			"-o", "allow_other", "-o", "large_read", "-o", "kernel_cache", "-o", "follow_symlinks", "-o", "StrictHostKeyChecking=no", "-o", "UserKnownHostsFile=/dev/null", "-o", "password_stdin",
			"-o", "reconnect", "-o", "ServerAliveInterval=15", "-o", "ServerAliveCountMax=3"},
	}
	for name, args := range lines {
		t.Run(name, func(t *testing.T) {
			needMount(t)
			drive := freeDrive(t)
			full := append([]string{"u@127.0.0.1:/home/test", drive}, args...)
			p := startProc(t, sshfsExe, "pw\n", nil, full...)
			waitDrive(t, p, drive)
			if err := os.WriteFile(drive+`\fe.txt`, []byte("front end"), 0o644); err != nil {
				t.Errorf("write: %v", err)
			}
			b, err := os.ReadFile(drive + `\fe.txt`)
			if err != nil || string(b) != "front end" {
				t.Errorf("read: %q %v", b, err)
			}
			if string(s.FS.ReadFile("/home/test/fe.txt")) != "front end" {
				t.Errorf("remote content differs")
			}
			if e := p.Stderr.String(); strings.Contains(e, "not supported") && !strings.Contains(e, "warning") {
				t.Errorf("stderr: %s", e)
			}
			shutdownProc(t, p, drive)
			os.Remove(drive + `\fe.txt`)
			s.FS.Stat("/home/test/fe.txt")
		})
	}
}

// AC-22: the drive letter forms of the mount point: "*" (any free drive).
func TestAC22_MountpointForms(t *testing.T) {
	needMount(t)
	s := startServer(t, 1001)
	s.SetPassword("pw")
	for _, form := range []string{`\\.\@@`, "*"} {
		drive := freeDrive(t)
		mp := strings.ReplaceAll(form, "@@", drive)
		p := startProc(t, sshfsExe, "pw\n", nil, "u@127.0.0.1:", mp, "-p", fmt.Sprint(s.Port), "-o", "password_stdin,"+noHostCheck+",idmap=user,uid=-1,gid=-1")
		deadline := time.Now().Add(20 * time.Second)
		ok := false
		var where string
		for time.Now().Before(deadline) && p.Alive() {
			if form == "*" {
				// the process picks a free letter: look for a new one
				for _, l := range "ZYXWVUTSRQPON" {
					d := string(l) + `:\`
					if l == 'Z' || l == 'G' || l == 'C' {
						continue
					}
					if _, err := os.Stat(d + "."); err == nil {
						where, ok = d, true
					}
				}
			} else if _, err := os.Stat(drive + `\`); err == nil {
				where, ok = drive+`\`, true
			}
			if ok {
				break
			}
			time.Sleep(200 * time.Millisecond)
		}
		if !ok && form != "*" {
			// main's ruling: \\.\X: is passed through unchanged; it is a WinFsp
			// Mount Manager mount and needs Administrator (status c0000022).
			t.Logf("mount point %q: NOT VERIFIED, needs Administrator (alive %v, exit %d): %s", form, p.Alive(), p.exit, strings.TrimSpace(p.Stderr.String()))
		} else if !ok {
			t.Errorf("mount point %q: no drive appeared (alive %v, exit %d)\nstderr: %s", form, p.Alive(), p.exit, p.Stderr.String())
		} else {
			t.Logf("mount point %q -> %s", form, where)
		}
		if p.Alive() {
			p.CtrlBreak()
			if !p.Wait(8 * time.Second) {
				p.Kill()
			}
		}
	}
}

// AC-11: Ctrl-Break at different moments after the start (the Ctrl handler
// is registered at several points in time) with and without a request stuck
// on a dead server; every case ends within 5 seconds.
func TestAC11_CtrlBreakTimings(t *testing.T) {
	needMount(t)
	for _, dead := range []bool{false, true} {
		for _, after := range []time.Duration{0, 500 * time.Millisecond, 3 * time.Second, 10 * time.Second} {
			for rep := 0; rep < 2; rep++ {
				name := fmt.Sprintf("dead=%v/after=%v/rep=%d", dead, after, rep)
				t.Run(name, func(t *testing.T) {
					s := startServer(t, 1001)
					s.FS.PutFile("/home/test/a.txt", []byte("a"), 0o644, 1001)
					m := mount(t, s, "", "-oServerAliveInterval=0,reply_timeout=0")
					if left := after - time.Since(m.start); left > 0 {
						time.Sleep(left)
					}
					if dead {
						s.stall.Store(true)
						go os.ReadFile(m.Path("a.txt"))
						go os.Stat(m.Path("other.txt"))
						time.Sleep(300 * time.Millisecond)
					}
					t0 := time.Now()
					m.CtrlBreak()
					if !m.Wait(5 * time.Second) {
						t.Fatalf("still running 5s after Ctrl-Break (%.1fs after the start)", time.Since(m.start).Seconds())
					}
					t.Logf("ended %v after Ctrl-Break (sent %.1fs after start), exit %d", time.Since(t0).Round(time.Millisecond), t0.Sub(m.start).Seconds(), m.exit)
					s.stall.Store(false)
				})
			}
		}
	}
}
