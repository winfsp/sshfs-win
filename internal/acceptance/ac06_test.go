package acceptance

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// AC-6: create, write, read back, rename (also over an existing file),
// truncate and delete files and directories on the mounted drive; the result
// matches the remote state.
func TestAC6_FileOperationsOnMount(t *testing.T) {
	s := startServer(t, 1001)
	m := mount(t, s, "")
	home := "/home/test"

	// create + write + read back
	data := bytes.Repeat([]byte("0123456789abcdef"), 5000) // 80000 bytes, several SFTP packets
	if err := os.WriteFile(m.Path("a.bin"), data, 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	got, err := os.ReadFile(m.Path("a.bin"))
	if err != nil || !bytes.Equal(got, data) {
		t.Fatalf("read back: err=%v len=%d", err, len(got))
	}
	if r := s.FS.ReadFile(home + "/a.bin"); !bytes.Equal(r, data) {
		t.Fatalf("remote content differs: len=%d", len(r))
	}

	// append through a second handle
	f, err := os.OpenFile(m.Path("a.bin"), os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		t.Fatal(err)
	}
	f.WriteString("TAIL")
	f.Close()
	if r := s.FS.ReadFile(home + "/a.bin"); !bytes.HasSuffix(r, []byte("TAIL")) || len(r) != len(data)+4 {
		t.Fatalf("append: remote len %d", len(r))
	}

	// mkdir, nested file, listing
	if err := os.Mkdir(m.Path("d"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(m.Path("d", "x.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	ents, err := os.ReadDir(m.Path("d"))
	if err != nil || len(ents) != 1 || ents[0].Name() != "x.txt" {
		t.Fatalf("ReadDir d: %v %v", ents, err)
	}
	if i := s.FS.Stat(home + "/d"); !i.IsDir {
		t.Fatalf("remote d: %+v", i)
	}

	// rename without overwrite
	if err := os.Rename(m.Path("d", "x.txt"), m.Path("d", "y.txt")); err != nil {
		t.Fatalf("rename: %v", err)
	}
	if n := s.FS.Names(home + "/d"); len(n) != 1 || n[0] != "y.txt" {
		t.Fatalf("remote names after rename: %v", n)
	}
	// rename over an existing file
	os.WriteFile(m.Path("victim.txt"), []byte("old content"), 0o644)
	os.WriteFile(m.Path("new.txt"), []byte("new"), 0o644)
	if err := os.Rename(m.Path("new.txt"), m.Path("victim.txt")); err != nil {
		t.Fatalf("rename over existing: %v", err)
	}
	if r := s.FS.ReadFile(home + "/victim.txt"); string(r) != "new" {
		t.Fatalf("overwrite result %q", r)
	}
	if s.FS.Stat(home + "/new.txt").Exists {
		t.Fatal("source of rename still exists")
	}
	// rename a directory
	if err := os.Rename(m.Path("d"), m.Path("d2")); err != nil {
		t.Fatalf("rename dir: %v", err)
	}
	if !s.FS.Stat(home+"/d2/y.txt").Exists || s.FS.Stat(home+"/d").Exists {
		t.Fatalf("remote after dir rename: %v", s.FS.Names(home))
	}

	// truncate (shrink, grow) by path and by handle
	if err := os.Truncate(m.Path("a.bin"), 100); err != nil {
		t.Fatalf("truncate: %v", err)
	}
	if r := s.FS.ReadFile(home + "/a.bin"); !bytes.Equal(r, data[:100]) {
		t.Fatalf("truncate shrink: len %d", len(r))
	}
	f, err = os.OpenFile(m.Path("a.bin"), os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(4096); err != nil {
		t.Fatalf("handle truncate (grow): %v", err)
	}
	f.Close()
	if i := s.FS.Stat(home + "/a.bin"); i.Size != 4096 {
		t.Fatalf("remote size after grow: %d", i.Size)
	}
	// O_TRUNC on open
	f, err = os.OpenFile(m.Path("a.bin"), os.O_WRONLY|os.O_TRUNC, 0)
	if err != nil {
		t.Fatal(err)
	}
	f.WriteString("hi")
	f.Close()
	if r := s.FS.ReadFile(home + "/a.bin"); string(r) != "hi" {
		t.Fatalf("O_TRUNC: %q", r)
	}

	// attribute round trip
	st, err := os.Stat(m.Path("a.bin"))
	if err != nil || st.Size() != 2 || st.IsDir() {
		t.Fatalf("stat: %v %v", st, err)
	}
	mt := time.Date(2020, 1, 2, 3, 4, 5, 0, time.UTC)
	if err := os.Chtimes(m.Path("a.bin"), mt, mt); err != nil {
		t.Fatalf("chtimes: %v", err)
	}
	time.Sleep(100 * time.Millisecond)
	st, _ = os.Stat(m.Path("a.bin"))
	if d := st.ModTime().Sub(mt); d < -2*time.Second || d > 2*time.Second {
		t.Errorf("mtime after Chtimes: %v", st.ModTime())
	}

	// delete a non-empty directory fails, empty works
	if err := os.Remove(m.Path("d2")); err == nil {
		t.Error("removing a non-empty directory succeeded")
	}
	if !s.FS.Stat(home + "/d2/y.txt").Exists {
		t.Error("non-empty directory contents lost")
	}
	if err := os.Remove(m.Path("d2", "y.txt")); err != nil {
		t.Fatalf("delete file: %v", err)
	}
	if err := os.Remove(m.Path("d2")); err != nil {
		t.Fatalf("rmdir: %v", err)
	}
	if err := os.Remove(m.Path("victim.txt")); err != nil {
		t.Fatal(err)
	}
	if s.FS.Stat(home+"/d2").Exists || s.FS.Stat(home+"/victim.txt").Exists {
		t.Fatalf("remote still has deleted entries: %v", s.FS.Names(home))
	}
	if _, err := os.Stat(m.Path("victim.txt")); !os.IsNotExist(err) {
		t.Errorf("deleted file still visible: %v", err)
	}

	// directory listing equals the remote
	ents, _ = os.ReadDir(m.Drive + `\`)
	var local []string
	for _, e := range ents {
		local = append(local, e.Name())
	}
	remote := s.FS.Names(home)
	if filepath.Join(local...) != filepath.Join(remote...) {
		t.Errorf("listing mismatch: local %v remote %v", local, remote)
	}
}
