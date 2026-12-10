package acceptance

import (
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"io"
	"os"
	"sync"
	"testing"
	"time"
)

// patternBlock fills b with deterministic pseudo random data for block n.
func patternBlock(b []byte, n uint64) {
	x := n*0x9E3779B97F4A7C15 + 0x1234567
	for i := 0; i+8 <= len(b); i += 8 {
		x ^= x << 13
		x ^= x >> 7
		x ^= x << 17
		binary.LittleEndian.PutUint64(b[i:], x)
	}
}

func bigSize() int64 {
	if os.Getenv("SSHFS_TEST_SMALL") == "1" {
		return 64 << 20
	}
	return 1 << 30
}

// AC-18: a 1 GB file written and read back has the same hash; the server
// holds the same bytes.
func TestAC18_BigFile(t *testing.T) {
	s := startServer(t, 1001)
	m := mount(t, s, "")
	size := bigSize()
	const blk = 1 << 20
	buf := make([]byte, blk)
	want := sha256.New()

	f, err := os.Create(m.Path("big.bin"))
	if err != nil {
		t.Fatal(err)
	}
	t0 := time.Now()
	for n := uint64(0); int64(n)*blk < size; n++ {
		patternBlock(buf, n)
		want.Write(buf)
		if _, err := f.Write(buf); err != nil {
			t.Fatalf("write block %d: %v", n, err)
		}
	}
	if err := f.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	wd := time.Since(t0)
	st, err := os.Stat(m.Path("big.bin"))
	if err != nil || st.Size() != size {
		t.Fatalf("size after write: %v %v", st, err)
	}

	t1 := time.Now()
	r, err := os.Open(m.Path("big.bin"))
	if err != nil {
		t.Fatal(err)
	}
	got := sha256.New()
	if _, err := io.CopyBuffer(got, r, make([]byte, blk)); err != nil {
		t.Fatalf("read back: %v", err)
	}
	r.Close()
	rd := time.Since(t1)
	t.Logf("%d MB: write %v (%.0f MB/s), read %v (%.0f MB/s)", size>>20, wd.Round(time.Millisecond), float64(size>>20)/wd.Seconds(), rd.Round(time.Millisecond), float64(size>>20)/rd.Seconds())
	if fmt.Sprintf("%x", got.Sum(nil)) != fmt.Sprintf("%x", want.Sum(nil)) {
		t.Errorf("hash of the data read back differs")
	}
	// the server side bytes
	s.FS.mu.Lock()
	n, _ := s.FS.walk("/home/test/big.bin", true)
	s.FS.mu.Unlock()
	h := sha256.New()
	io.Copy(h, io.NewSectionReader(n.data, 0, size))
	if fmt.Sprintf("%x", h.Sum(nil)) != fmt.Sprintf("%x", want.Sum(nil)) {
		t.Errorf("hash of the remote file differs")
	}
}

// NFR-4: other operations are not blocked by a big transfer.
func TestAC18_ConcurrentNotBlocked(t *testing.T) {
	s := startServer(t, 1001)
	s.FS.PutFile("/home/test/small.txt", []byte("small"), 0o644, 1001)
	m := mount(t, s, "")
	var wg sync.WaitGroup
	stop := make(chan struct{})
	wg.Add(1)
	go func() {
		defer wg.Done()
		f, err := os.Create(m.Path("stream.bin"))
		if err != nil {
			return
		}
		defer f.Close()
		buf := make([]byte, 1<<20)
		for n := uint64(0); n < 400; n++ {
			select {
			case <-stop:
				return
			default:
			}
			patternBlock(buf, n)
			f.Write(buf)
		}
	}()
	time.Sleep(300 * time.Millisecond)
	var worst time.Duration
	for i := 0; i < 20; i++ {
		d := timed(func() {
			b, err := os.ReadFile(m.Path("small.txt"))
			if err != nil || string(b) != "small" {
				t.Errorf("small read: %q %v", b, err)
			}
			os.Stat(m.Path("small.txt"))
		})
		if d > worst {
			worst = d
		}
		time.Sleep(50 * time.Millisecond)
	}
	close(stop)
	wg.Wait()
	t.Logf("worst latency of a small read while a big write ran: %v", worst.Round(time.Millisecond))
	if worst > 3*time.Second {
		t.Errorf("small operation blocked for %v during a big transfer", worst)
	}
}
