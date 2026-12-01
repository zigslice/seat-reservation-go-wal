package seats

import (
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func TestConcurrentConflictReplay(t *testing.T) {
	path := filepath.Join(t.TempDir(), "test.wal")
	s, e := Open(270, path)
	if e != nil {
		t.Fatal(e)
	}
	var wg sync.WaitGroup
	var successes int
	for i := 1; i <= 1000; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			s.Mu.Lock()
			defer s.Mu.Unlock()
			if s.Lock(1, uint64(i), "") == 200 {
				successes++
			}
		}(i)
	}
	wg.Wait()
	if successes != 1 || len(s.Free) != 269 {
		t.Fatalf("successes=%d free=%d", successes, len(s.Free))
	}
	owner := s.Owners[1]
	if s.Lock(1, owner, "") != 200 || s.Lock(0, 2, "") != 404 {
		t.Fatal("idempotence or invalid seat")
	}
	s.Lock(2, ^uint64(0), "")
	if s.Lock(2, ^uint64(0), "") != 200 || s.Lock(2, ^uint64(0), "other") != 409 {
		t.Fatal("empty string owner")
	}
	s.Lock(3, ^uint64(0)-1, "")
	if s.Lock(3, ^uint64(0)-1, "") != 409 {
		t.Fatal("anonymous retry must conflict")
	}
	before := s.Audit()
	if e = s.Close(); e != nil {
		t.Fatal(e)
	}
	f, _ := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0600)
	f.Write([]byte{1, 2, 3})
	f.Close()
	s, e = Open(270, path)
	if e != nil {
		t.Fatal(e)
	}
	defer s.Close()
	if s.Owners[1] != owner || s.Audit()["bitmap_sha256"] != before["bitmap_sha256"] {
		t.Fatal("replay mismatch")
	}
	if _, e = Open(270, path); e == nil {
		t.Fatal("journal must be exclusive")
	}
	if s.Lock(1, owner, "") != 200 || s.Lock(2, ^uint64(0), "") != 200 {
		t.Fatal("replayed owners")
	}
	for i := 0; i < 270; i++ {
		ids := s.Sample(64)
		for _, id := range ids {
			if s.Owners[id] != 0 {
				t.Fatal("sample returned occupied seat")
			}
		}
	}
}
func TestDenseIndexExhaustion(t *testing.T) {
	s, _ := Open(10000, "")
	for len(s.Free) > 0 {
		ids := s.Sample(1)
		id := ids[0]
		if s.Lock(id, uint64(id), "") != 200 {
			t.Fatal("lock")
		}
		for pos, id := range s.Free {
			if int(s.Pos[id]) != pos {
				t.Fatal("index corruption")
			}
		}
	}
	if len(s.Sample(32)) != 0 {
		t.Fatal("exhausted sample")
	}
}

// Slow stable-storage synchronization must not pause independent seat changes.
func TestSyncDoesNotHoldSeatMutex(t *testing.T) {
	path := filepath.Join(t.TempDir(), "concurrent.wal")
	s, e := Open(10, path)
	if e != nil {
		t.Fatal(e)
	}
	entered, release := make(chan struct{}), make(chan struct{})
	realSync := s.syncFile
	s.syncFile = func() error { close(entered); <-release; return realSync() }
	flushed := make(chan error, 1)
	go func() { flushed <- s.Flush(true) }()
	<-entered
	locked := make(chan int, 1)
	go func() { s.Mu.Lock(); code := s.Lock(1, 123, ""); s.Mu.Unlock(); locked <- code }()
	select {
	case code := <-locked:
		if code != 200 {
			t.Fatal(code)
		}
	case <-time.After(time.Second):
		close(release)
		t.Fatal("seat mutation blocked behind fsync")
	}
	close(release)
	if e = <-flushed; e != nil {
		t.Fatal(e)
	}
	s.syncFile = realSync
	if e = s.Close(); e != nil {
		t.Fatal(e)
	}
	s, e = Open(10, path)
	if e != nil {
		t.Fatal(e)
	}
	defer s.Close()
	if s.Owners[1] != 123 {
		t.Fatal("concurrent mutation did not persist")
	}
}
