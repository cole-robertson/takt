package filelock

import (
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestLockIsExclusive(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sub", "x.lock")
	var holders, maxHolders atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			unlock, err := Lock(path)
			if err != nil {
				t.Error(err)
				return
			}
			n := holders.Add(1)
			if n > maxHolders.Load() {
				maxHolders.Store(n)
			}
			time.Sleep(20 * time.Millisecond)
			holders.Add(-1)
			unlock()
		}()
	}
	wg.Wait()
	if maxHolders.Load() != 1 {
		t.Fatalf("lock held by %d at once, want 1", maxHolders.Load())
	}
}

func TestTryLockOnlyWhenNobodyHoldsIt(t *testing.T) {
	path := filepath.Join(t.TempDir(), "x.lock")
	a, err := LockShared(path)
	if err != nil {
		t.Fatal(err)
	}
	b, err := LockShared(path)
	if err != nil {
		t.Fatal(err)
	}
	if unlock, ok := TryLock(path); ok {
		unlock()
		t.Fatal("took an exclusive lock while it was held shared")
	}
	a()
	if unlock, ok := TryLock(path); ok {
		unlock()
		t.Fatal("took an exclusive lock while one holder was left")
	}
	b()
	unlock, ok := TryLock(path)
	if !ok {
		t.Fatal("could not take a lock nobody held")
	}
	got := make(chan struct{})
	go func() {
		release, _ := LockShared(path)
		close(got)
		release()
	}()
	select {
	case <-got:
		t.Fatal("a shared lock was taken while it was held exclusively")
	case <-time.After(50 * time.Millisecond):
	}
	unlock()
	<-got
}
