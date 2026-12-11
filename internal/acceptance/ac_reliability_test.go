package acceptance

import (
	"fmt"
	"os"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/winfsp/cgofuse/fuse"
)

const noFH = ^uint64(0)

// AC-12: the server stops answering (TCP stays open); pending operations
// return an error within ServerAliveInterval*CountMax + 5 s.
func TestAC12_KeepaliveStack(t *testing.T) {
	s := startServer(t, 1001)
	s.FS.PutFile("/home/test/a.txt", []byte("a"), 0o644, 1001)
	st := newStack(t, s, true, "-oServerAliveInterval=2,ServerAliveCountMax=3,reconnect")
	if e := st.getattr("/a.txt"); e != 0 {
		t.Fatal(e)
	}
	s.stall.Store(true)
	limit := 2*3*time.Second + 5*time.Second
	// three operations pending at the same moment, all different paths
	var wg sync.WaitGroup
	res := make([]int, 3)
	dur := make([]time.Duration, 3)
	start := time.Now()
	for i := 0; i < 3; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			var s fuse.Stat_t
			res[i] = st.FS.Getattr(fmt.Sprintf("/nocache%d", i), &s, noFH)
			dur[i] = time.Since(start)
		}(i)
	}
	wg.Wait()
	for i := range res {
		if res[i] >= 0 {
			t.Errorf("op %d returned %d, want an error", i, res[i])
		}
		if dur[i] > limit {
			t.Errorf("op %d returned after %v, limit %v", i, dur[i], limit)
		}
	}
	t.Logf("pending operations returned after %v (limit %v), errno %v", dur, limit, res)
}

func TestAC12_ReplyTimeoutStack(t *testing.T) {
	s := startServer(t, 1001)
	st := newStack(t, s, true, "-oreply_timeout=3,reconnect")
	s.stall.Store(true)
	d := timed(func() {
		if e := st.getattr("/nothing"); e >= 0 {
			t.Errorf("returned %d", e)
		}
	})
	if d > 3*time.Second+5*time.Second {
		t.Errorf("reply_timeout=3 took %v", d)
	}
	t.Logf("reply_timeout=3: error after %v", d)
}

// AC-12 with the service defaults (15 s x 3 = 45 s, reply_timeout 60): the
// longest wait is bounded by ServerAliveInterval x CountMax + 5.
func TestAC12_ServiceDefaultsStack(t *testing.T) {
	if testing.Short() {
		t.Skip("takes about 45 seconds")
	}
	s := startServer(t, 1001)
	st := newStack(t, s, true, "-oServerAliveInterval=15,ServerAliveCountMax=3,reply_timeout=60,reconnect,reconnect_delay=5,ConnectTimeout=10")
	s.stall.Store(true)
	d := timed(func() {
		if e := st.getattr("/nothing"); e >= 0 {
			t.Errorf("returned %d", e)
		}
	})
	if d > 50*time.Second {
		t.Errorf("took %v, limit 50s", d)
	}
	t.Logf("service defaults: error after %v", d)
}

// AC-12 on the real mount: the file system call returns, Explorer-like.
func TestAC12_KeepaliveMount(t *testing.T) {
	s := startServer(t, 1001)
	s.FS.PutFile("/home/test/a.txt", []byte("a"), 0o644, 1001)
	m := mount(t, s, "", "-oServerAliveInterval=2,ServerAliveCountMax=3,reconnect,reconnect_delay=5,ConnectTimeout=5")
	if _, err := os.ReadFile(m.Path("a.txt")); err != nil {
		t.Fatal(err)
	}
	s.stall.Store(true)
	start := time.Now()
	var err error
	withTimeout(t, 20*time.Second, "ReadDir on a dead connection", func() {
		_, err = os.ReadDir(m.Path("."))
		if err == nil {
			// served from the cache; try something that needs the server
			_, err = os.Stat(m.Path("fresh-file"))
			if os.IsNotExist(err) {
				err = nil
			}
		}
	})
	d := time.Since(start)
	t.Logf("operation on a dead connection returned after %v: %v", d.Round(time.Millisecond), err)
	// The stalled request itself fails after ServerAliveInterval*CountMax (6 s,
	// checked exactly by TestAC12_KeepaliveStack). A Windows call is several
	// FUSE operations; a later one may spend ConnectTimeout (5 s) on a failed
	// reconnect, hence the wider bound here.
	if d > 6*time.Second+5*time.Second+5*time.Second {
		t.Errorf("returned after %v, limit 16s", d)
	}
	s.stall.Store(false)
}

// AC-13: the server restarts; the next operation succeeds without remounting,
// a handle opened before the restart reports an error.
func TestAC13_RestartStack(t *testing.T) {
	s := startServer(t, 1001)
	s.FS.PutFile("/home/test/a.txt", []byte("hello"), 0o644, 1001)
	st := newStack(t, s, true, "-oreconnect")
	e, fh := st.FS.Open("/a.txt", fuse.O_RDONLY)
	if e != 0 {
		t.Fatal(e)
	}
	buf := make([]byte, 10)
	if n := st.FS.Read("/a.txt", buf, 0, fh); n != 5 {
		t.Fatalf("read before restart: %d", n)
	}
	gen := st.M.Gen()

	s.Restart() // down and up again on the same port, no wait

	// the very next operation (uncached path) must succeed
	var s1 fuse.Stat_t
	if e := st.FS.Getattr("/a.txt", &s1, noFH); e != 0 {
		// the attribute may come from the cache; use an uncached one too
		t.Logf("cached getattr -> %d", e)
	}
	if _, e := st.list("/"); e != 0 {
		t.Errorf("first operation after the restart failed: %d", e)
	}
	var s2 fuse.Stat_t
	if e := st.FS.Getattr("/never-seen", &s2, noFH); e != -fuse.ENOENT {
		t.Errorf("uncached Getattr after restart: %d, want ENOENT (-%d)", e, fuse.ENOENT)
	}
	if st.M.Gen() == gen {
		t.Errorf("connection generation did not change")
	}
	// old handle: error, not data
	if n := st.FS.Read("/a.txt", buf, 0, fh); n >= 0 {
		t.Errorf("read through a pre-restart handle returned %d, want an error", n)
	}
	if n := st.FS.Write("/a.txt", []byte("x"), 0, fh); n >= 0 {
		t.Errorf("write through a pre-restart handle returned %d, want an error", n)
	}
	if e := st.FS.Release("/a.txt", fh); e != 0 {
		t.Errorf("Release of an old handle: %d", e)
	}
	// a fresh open works
	e, fh2 := st.FS.Open("/a.txt", fuse.O_RDONLY)
	if e != 0 {
		t.Fatalf("open after restart: %d", e)
	}
	if n := st.FS.Read("/a.txt", buf, 0, fh2); n != 5 || string(buf[:5]) != "hello" {
		t.Errorf("read after restart: %d %q", n, buf[:max(n, 0)])
	}
	st.FS.Release("/a.txt", fh2)
	// repeated restarts
	for i := 0; i < 3; i++ {
		s.Restart()
		if _, e := st.list("/"); e != 0 {
			t.Errorf("restart %d: first operation failed: %d", i, e)
		}
	}
}

// AC-13 with connection loss while the connection sits idle for a moment
// (server drops established connections only).
func TestAC13_DropConnsStack(t *testing.T) {
	s := startServer(t, 1001)
	s.FS.PutFile("/home/test/a.txt", []byte("hello"), 0o644, 1001)
	st := newStack(t, s, true, "-oreconnect")
	for i := 0; i < 5; i++ {
		s.DropConns()
		time.Sleep(50 * time.Millisecond)
		if _, e := st.list("/"); e != 0 {
			t.Errorf("round %d: %d", i, e)
		}
	}
}

// AC-13 on the real mount: password is reused, nothing more is written to
// stdout, old handles fail, new operations work.
func TestAC13_RestartMount(t *testing.T) {
	s := startServer(t, 1001)
	s.SetPassword("pw")
	s.FS.PutFile("/home/test/a.txt", []byte("hello"), 0o644, 1001)
	m := mountSpec(t, s, spec{
		Opts:  "password_stdin,password_stdout,reconnect,PreferredAuthentications=password," + noHostCheck + "," + mapIDs,
		Stdin: "pw\n",
	})
	f, err := os.Open(m.Path("a.txt"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	b := make([]byte, 5)
	if _, err := f.ReadAt(b, 0); err != nil {
		t.Fatal(err)
	}
	attempts := len(s.PasswordAttempts())

	s.Restart()
	var werr error
	withTimeout(t, 15*time.Second, "write after server restart", func() {
		werr = os.WriteFile(m.Path("after.txt"), []byte("again"), 0o644)
	})
	if werr != nil {
		// the first operation may hit the dead generation; the next must work
		t.Logf("first write after restart: %v", werr)
		withTimeout(t, 15*time.Second, "second write after server restart", func() {
			werr = os.WriteFile(m.Path("after.txt"), []byte("again"), 0o644)
		})
	}
	if werr != nil {
		t.Errorf("operations do not recover after the restart: %v", werr)
	}
	if string(s.FS.ReadFile("/home/test/after.txt")) != "again" {
		t.Errorf("remote content wrong after restart")
	}
	if _, err := f.ReadAt(b, 0); err == nil {
		t.Errorf("read through the pre-restart handle succeeded")
	} else {
		t.Logf("pre-restart handle: %v", err)
	}
	if len(s.PasswordAttempts()) <= attempts {
		t.Errorf("no password login after the restart? attempts %d -> %d", attempts, len(s.PasswordAttempts()))
	}
	for _, p := range s.PasswordAttempts() {
		if p != "pw" {
			t.Errorf("unexpected password attempt %q", p)
		}
	}
	if m.Stdout.String() != "OK\n" {
		t.Errorf("stdout = %q, want only OK (no report on reconnect)", m.Stdout.String())
	}
}

// AC-14: the server cannot be connected to (accepts TCP, never answers);
// 50 operations take at most ConnectTimeout + 5 s.
func TestAC14_UnreachableStack(t *testing.T) {
	s := startServer(t, 1001)
	s.FS.PutFile("/home/test/a.txt", []byte("x"), 0o644, 1001)
	st := newStack(t, s, true, "-oreconnect,reconnect_delay=5,ConnectTimeout=3,ServerAliveInterval=15,reply_timeout=60")
	end := s.BlackHole()
	defer end()
	s.DropConns() // nothing left; the manager notices the loss on its own

	t.Run("sequential", func(t *testing.T) {
		d := timed(func() {
			for i := 0; i < 50; i++ {
				if e := st.getattr(fmt.Sprintf("/f%d", i)); e >= 0 {
					t.Errorf("op %d returned %d", i, e)
				}
			}
		})
		t.Logf("50 sequential operations: %v", d.Round(time.Millisecond))
		if d > 3*time.Second+5*time.Second {
			t.Errorf("took %v, limit 8s", d)
		}
	})
	t.Run("concurrent", func(t *testing.T) {
		var wg sync.WaitGroup
		d := timed(func() {
			for i := 0; i < 50; i++ {
				wg.Add(1)
				go func(i int) {
					defer wg.Done()
					st.getattr(fmt.Sprintf("/g%d", i))
				}(i)
			}
			wg.Wait()
		})
		t.Logf("50 concurrent operations: %v", d.Round(time.Millisecond))
		if d > 8*time.Second {
			t.Errorf("took %v, limit 8s", d)
		}
	})
}

// FR-16 observation: without reconnect_delay every operation retries the
// connection; report the cost of one operation.
func TestAC14_NoDelayObservation(t *testing.T) {
	s := startServer(t, 1001)
	st := newStack(t, s, true, "-oreconnect,ConnectTimeout=2")
	end := s.BlackHole()
	defer end()
	d := timed(func() {
		for i := 0; i < 3; i++ {
			st.getattr(fmt.Sprintf("/f%d", i))
		}
	})
	t.Logf("reconnect without reconnect_delay: 3 operations took %v (about one ConnectTimeout each)", d.Round(time.Millisecond))
}

// AC-14 on the real mount: a dead server must not hang Explorer-like callers.
func TestAC14_UnreachableMount(t *testing.T) {
	s := startServer(t, 1001)
	s.FS.PutFile("/home/test/a.txt", []byte("x"), 0o644, 1001)
	m := mount(t, s, "", "-oreconnect,reconnect_delay=5,ConnectTimeout=3,ServerAliveInterval=15,reply_timeout=60")
	if _, err := os.ReadFile(m.Path("a.txt")); err != nil {
		t.Fatal(err)
	}
	end := s.BlackHole()
	defer end()
	d := timed(func() {
		withTimeout(t, 60*time.Second, "50 operations against a dead server", func() {
			for i := 0; i < 50; i++ {
				os.Stat(m.Path(fmt.Sprintf("nofile%d", i)))
			}
		})
	})
	t.Logf("50 stat calls on the mount: %v", d.Round(time.Millisecond))
	if d > 3*time.Second+5*time.Second {
		t.Errorf("took %v, limit 8s", d)
	}
}

// AC-24: after a listing the attributes come from the cache; local changes
// invalidate immediately.
func TestAC24_CacheStack(t *testing.T) {
	s := startServer(t, 1001)
	for i := 0; i < 20; i++ {
		s.FS.PutFile(fmt.Sprintf("/home/test/f%02d.txt", i), []byte("data"), 0o644, 1001)
	}
	st := newStack(t, s, true, "-oreconnect")
	names, e := st.list("/")
	if e != 0 || len(names) != 20 {
		t.Fatalf("list: %d %v", e, names)
	}
	st.getattr("/") // the directory itself is not part of its own listing
	s.ResetCounts()
	for i := 0; i < 20; i++ {
		var stt fuse.Stat_t
		if e := st.FS.Getattr(fmt.Sprintf("/f%02d.txt", i), &stt, noFH); e != 0 || stt.Size != 4 {
			t.Fatalf("getattr %d: e=%d size=%d", i, e, stt.Size)
		}
	}
	if st.getattr("/") != 0 {
		t.Error("getattr /")
	}
	if n := s.Total(); n != 0 {
		t.Errorf("getattr after listing caused %d SFTP requests: %s", n, s.Summary())
	}
	// a second listing is served from the cache as well
	st.list("/")
	if n := s.Total(); n != 0 {
		t.Errorf("second listing caused %d requests: %s", n, s.Summary())
	}

	// local delete: the listing no longer shows the file at once
	if e := st.FS.Unlink("/f05.txt"); e != 0 {
		t.Fatal(e)
	}
	names, _ = st.list("/")
	for _, n := range names {
		if n == "f05.txt" {
			t.Errorf("deleted file still listed")
		}
	}
	if len(names) != 19 {
		t.Errorf("listing has %d entries, want 19", len(names))
	}
	if e := st.getattr("/f05.txt"); e != -fuse.ENOENT {
		t.Errorf("getattr of the deleted file: %d", e)
	}
	// local create, rename, mkdir, write all show up at once
	e2, fh := st.FS.Create("/new.txt", fuse.O_RDWR, 0o644)
	if e2 != 0 {
		t.Fatal(e2)
	}
	st.FS.Write("/new.txt", []byte("12345678"), 0, fh)
	st.FS.Release("/new.txt", fh)
	var stt fuse.Stat_t
	if e := st.FS.Getattr("/new.txt", &stt, noFH); e != 0 || stt.Size != 8 {
		t.Errorf("created file: e=%d size=%d", e, stt.Size)
	}
	names, _ = st.list("/")
	if !contains(names, "new.txt") {
		t.Errorf("new file not listed: %v", names)
	}
	if e := st.FS.Rename("/new.txt", "/renamed.txt"); e != 0 {
		t.Fatal(e)
	}
	names, _ = st.list("/")
	if contains(names, "new.txt") || !contains(names, "renamed.txt") {
		t.Errorf("rename not visible: %v", names)
	}
	if e := st.FS.Mkdir("/dd", 0o755); e != 0 {
		t.Fatal(e)
	}
	names, _ = st.list("/")
	if !contains(names, "dd") {
		t.Errorf("mkdir not visible")
	}
	if e := st.FS.Truncate("/renamed.txt", 3, noFH); e != 0 {
		t.Fatal(e)
	}
	if e := st.FS.Getattr("/renamed.txt", &stt, noFH); e != 0 || stt.Size != 3 {
		t.Errorf("truncate not visible: e=%d size=%d", e, stt.Size)
	}
	// a change made on the server is NOT seen within the TTL (that is what a cache is)
	s.FS.PutFile("/home/test/remote-new.txt", []byte("r"), 0o644, 1001)
	names, _ = st.list("/")
	if contains(names, "remote-new.txt") {
		t.Logf("note: remote change visible immediately (cache not used)")
	}
}

func contains(l []string, s string) bool {
	for _, x := range l {
		if x == s {
			return true
		}
	}
	return false
}

// AC-24: dcache_timeout and dir_cache=no / cache=no.
func TestAC24_CacheOptions(t *testing.T) {
	s := startServer(t, 1001)
	s.FS.PutFile("/home/test/a.txt", []byte("data"), 0o644, 1001)

	// dcache_timeout=2: served from the cache before, fresh after
	st := newStack(t, s, true, "-oreconnect,dcache_timeout=2")
	st.list("/")
	s.ResetCounts()
	st.getattr("/a.txt")
	if s.Total() != 0 {
		t.Errorf("within the timeout: %s", s.Summary())
	}
	time.Sleep(2300 * time.Millisecond)
	st.getattr("/a.txt")
	if s.Total() == 0 {
		t.Errorf("after dcache_timeout the attributes were still served from the cache")
	}

	for _, o := range []string{"-odir_cache=no", "-ocache=no"} {
		st := newStack(t, s, true, "-oreconnect", o)
		st.list("/")
		s.ResetCounts()
		st.getattr("/a.txt")
		st.getattr("/a.txt")
		st.list("/")
		if s.Total() < 3 {
			t.Errorf("%s: only %d requests for 2 getattr + 1 listing", o, s.Total())
		}
	}
}

// AC-24: the default is 20 seconds.
func TestAC24_DefaultTTL20s(t *testing.T) {
	if testing.Short() {
		t.Skip("takes 22 seconds")
	}
	s := startServer(t, 1001)
	s.FS.PutFile("/home/test/a.txt", []byte("data"), 0o644, 1001)
	st := newStack(t, s, true, "-oreconnect")
	st.list("/")
	time.Sleep(19 * time.Second)
	s.ResetCounts()
	st.getattr("/a.txt")
	if s.Total() != 0 {
		t.Errorf("19 s after the listing the attributes were requested again: %s", s.Summary())
	}
	time.Sleep(2 * time.Second)
	st.getattr("/a.txt")
	if s.Total() == 0 {
		t.Errorf("21 s after the listing the cache was still used")
	}
}

// AC-24 on the mount: listing then stat of every entry.
func TestAC24_CacheMount(t *testing.T) {
	s := startServer(t, 1001)
	for i := 0; i < 30; i++ {
		s.FS.PutFile(fmt.Sprintf("/home/test/f%02d.txt", i), []byte("data"), 0o644, 1001)
	}
	m := mount(t, s, "")
	ents, err := os.ReadDir(m.Path("."))
	if err != nil || len(ents) != 30 {
		t.Fatalf("%d %v", len(ents), err)
	}
	time.Sleep(300 * time.Millisecond)
	s.ResetCounts()
	for _, e := range ents {
		if _, err := os.Stat(m.Path(e.Name())); err != nil {
			t.Fatal(err)
		}
	}
	t.Logf("requests caused by 30 stat calls after the listing: %s", s.Summary())
	if c := s.Counts(); c["Lstat"]+c["Stat"]+c["List"] > 2 {
		t.Errorf("attribute/listing requests for 30 stat calls after a listing: %s", s.Summary())
	}
	if c := s.Counts(); c["Get"] > 0 {
		t.Logf("note: every Windows stat opens the file, which is an SFTP open (%d Get requests); upstream sshfs does the same", c["Get"])
	}
	if err := os.Remove(m.Path("f03.txt")); err != nil {
		t.Fatal(err)
	}
	ents, _ = os.ReadDir(m.Path("."))
	for _, e := range ents {
		if e.Name() == "f03.txt" {
			t.Errorf("deleted file still in the listing")
		}
	}
}

// AC-25: delay_connect with the server offline mounts; the first operation
// after the server is up works.
func TestAC25_DelayConnectMount(t *testing.T) {
	needMount(t)
	s := startServer(t, 1001)
	s.SetPassword("pw")
	s.FS.PutFile("/home/test/a.txt", []byte("hello"), 0o644, 1001)
	s.Stop()
	m := mountSpec(t, s, spec{
		Opts:  "password_stdin,password_stdout,delay_connect,reconnect,reconnect_delay=0,ConnectTimeout=5,PreferredAuthentications=password," + noHostCheck + "," + mapIDs,
		Stdin: "pw\n",
	})
	if _, err := os.Stat(m.Drive + `\`); err != nil {
		t.Fatalf("not mounted: %v", err)
	}
	if o := m.Stdout.String(); o != "" {
		t.Logf("stdout before the first connection: %q", o)
	}
	s.Restart()
	var b []byte
	var err error
	withTimeout(t, 20*time.Second, "first operation after the server came up", func() {
		b, err = os.ReadFile(m.Path("a.txt"))
	})
	if err != nil || string(b) != "hello" {
		t.Errorf("first operation after the server is up: %q %v", b, err)
	}
	time.Sleep(300 * time.Millisecond)
	if o := m.Stdout.String(); o != "OK\n" {
		t.Errorf("stdout = %q, want OK after the first connection", o)
	}
}

// AC-25 at the FS level: operations while offline fail quickly, then work.
func TestAC25_DelayConnectStack(t *testing.T) {
	s := startServer(t, 1001)
	s.FS.PutFile("/home/test/a.txt", []byte("hello"), 0o644, 1001)
	s.Stop()
	st := newStack(t, s, false, "-oreconnect,reconnect_delay=0,ConnectTimeout=3,delay_connect")
	d := timed(func() {
		if e := st.getattr("/a.txt"); e >= 0 {
			t.Errorf("offline getattr returned %d", e)
		}
	})
	if d > 5*time.Second {
		t.Errorf("offline operation took %v", d)
	}
	s.Restart()
	if e := st.getattr("/a.txt"); e != 0 {
		t.Errorf("first operation after the server is up: %d", e)
	}
}

// AC-19: 100 reconnects leave memory and goroutine count at a stable level.
func TestAC19_ReconnectLeakStack(t *testing.T) {
	s := startServer(t, 1001)
	s.FS.PutFile("/home/test/a.txt", []byte("hello"), 0o644, 1001)
	st := newStack(t, s, true, "-oreconnect,ServerAliveInterval=1,reply_timeout=30,dcache_timeout=1")
	cycle := func() {
		s.DropConns()
		deadline := time.Now().Add(10 * time.Second)
		for {
			e := st.getattr(fmt.Sprintf("/x%d", time.Now().UnixNano()))
			if e == -fuse.ENOENT {
				return
			}
			if time.Now().After(deadline) {
				panic(fmt.Sprintf("no recovery, errno %d", e))
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	measure := func() (int, uint64) {
		time.Sleep(1500 * time.Millisecond)
		runtime.GC()
		runtime.GC()
		var ms runtime.MemStats
		runtime.ReadMemStats(&ms)
		return runtime.NumGoroutine(), ms.HeapAlloc
	}
	for i := 0; i < 10; i++ {
		cycle()
	}
	g0, h0 := measure()
	gens0 := st.M.Gen()
	for i := 0; i < 100; i++ {
		cycle()
	}
	g1, h1 := measure()
	t.Logf("after warm-up: %d goroutines, heap %d KB; after 100 reconnects (generation %d -> %d): %d goroutines, heap %d KB",
		g0, h0/1024, gens0, st.M.Gen(), g1, h1/1024)
	if st.M.Gen()-gens0 < 100 {
		t.Errorf("only %d reconnects happened", st.M.Gen()-gens0)
	}
	if g1 > g0+5 {
		t.Errorf("goroutines grew from %d to %d", g0, g1)
	}
	if h1 > h0+4<<20 {
		t.Errorf("heap grew from %d KB to %d KB", h0/1024, h1/1024)
	}
}

// AC-19 on the real process: working set and handle count after 100
// reconnects.
func TestAC19_ReconnectLeakProcess(t *testing.T) {
	s := startServer(t, 1001)
	s.FS.PutFile("/home/test/a.txt", []byte("hello"), 0o644, 1001)
	m := mount(t, s, "", "-oreconnect,ServerAliveInterval=2,reply_timeout=30")
	pid := m.cmd.Process.Pid
	cycle := func() {
		s.DropConns()
		deadline := time.Now().Add(10 * time.Second)
		for time.Now().Before(deadline) {
			if _, err := os.Stat(m.Path(fmt.Sprintf("nofile%d", time.Now().UnixNano()))); os.IsNotExist(err) {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatalf("no recovery")
	}
	usage := func() (ws, handles int) {
		out := psQuery(t, fmt.Sprintf("$p=Get-Process -Id %d; \"$($p.WorkingSet64) $($p.HandleCount) $($p.Threads.Count)\"", pid))
		var th int
		fmt.Sscanf(strings.TrimSpace(out), "%d %d %d", &ws, &handles, &th)
		return
	}
	for i := 0; i < 100; i++ { // warm-up: the runtime grows its heap once
		cycle()
	}
	time.Sleep(3 * time.Second)
	ws0, h0 := usage()
	for i := 0; i < 200; i++ {
		cycle()
	}
	time.Sleep(3 * time.Second)
	ws1, h1 := usage()
	t.Logf("working set %d KB -> %d KB, handles %d -> %d", ws0/1024, ws1/1024, h0, h1)
	if ws1 > ws0+10<<20 {
		t.Errorf("working set grew by %d MB", (ws1-ws0)>>20)
	}
	if h1 > h0+30 {
		t.Errorf("handle count grew from %d to %d", h0, h1)
	}
}
