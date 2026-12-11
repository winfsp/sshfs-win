package acceptance

import (
	"bytes"
	"testing"
	"time"

	"github.com/winfsp/cgofuse/fuse"
)

// Known gap 1: the connection breaks while a big Read is in flight. The
// result must be an error (or the complete data), never a short count that
// looks like end of file.
func TestGap_ReadInterruptedIsNotShortRead(t *testing.T) {
	s := startServer(t, 1001)
	data := bytes.Repeat([]byte("0123456789abcdef"), 1<<20) // 16 MB
	s.FS.PutFile("/home/test/big.bin", data, 0o644, 1001)
	st := newStack(t, s, true, "-oreconnect")
	e, fh := st.FS.Open("/big.bin", fuse.O_RDONLY)
	if e != 0 {
		t.Fatal(e)
	}
	bad := 0
	for round := 0; round < 20; round++ {
		buf := make([]byte, 8<<20)
		res := make(chan int, 1)
		go func() { res <- st.FS.Read("/big.bin", buf, 0, fh) }()
		time.Sleep(time.Duration(round%5) * time.Millisecond)
		s.DropConns()
		n := <-res
		if n >= 0 && n < len(buf) {
			bad++
			t.Logf("round %d: Read returned %d of %d bytes with no error (file is %d bytes)", round, n, len(buf), len(data))
		}
		// reopen for the next round (the handle is stale after a drop)
		st.FS.Release("/big.bin", fh)
		for try := 0; try < 50; try++ {
			if e, fh = st.FS.Open("/big.bin", fuse.O_RDONLY); e == 0 {
				break
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
	if bad > 0 {
		t.Errorf("%d of 20 interrupted reads returned a short count without an error", bad)
	}
}

// Known gap 2: unlink must not remove a directory.
func TestGap_UnlinkOnDirectory(t *testing.T) {
	s := startServer(t, 1001)
	s.FS.PutDir("/home/test/emptydir", 0o755, 1001)
	st := newStack(t, s, true, "-oreconnect")
	e := st.FS.Unlink("/emptydir")
	exists := s.FS.Stat("/home/test/emptydir").Exists
	t.Logf("Unlink on an empty directory -> %d, directory still exists: %v", e, exists)
	if e == 0 || !exists {
		t.Errorf("Unlink removed a directory (errno %d, exists=%v)", e, exists)
	}
}

// Known gap 4: "." and ".." in a listing carry no attributes; the listing
// itself must still be complete.
func TestGap_ReaddirDots(t *testing.T) {
	s := startServer(t, 1001)
	s.FS.PutFile("/home/test/a.txt", []byte("a"), 0o644, 1001)
	st := newStack(t, s, true, "-oreconnect")
	var names []string
	st.FS.Readdir("/", func(name string, stat *fuse.Stat_t, _ int64) bool {
		names = append(names, name)
		return true
	}, 0, ^uint64(0))
	if len(names) != 3 || names[0] != "." || names[1] != ".." {
		t.Errorf("listing %v", names)
	}
}
