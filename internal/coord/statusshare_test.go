package coord

import (
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"takt.now/takt/internal/model"
)

// A full queue asks for the status far more often than a small coordinator
// can work it out: those who ask at once share one, and nobody gets one that
// was begun before they asked.
func TestThoseWhoAskForTheStatusAtOnceShareOne(t *testing.T) {
	var s sharedStatus
	var works, changes atomic.Int32
	begun, goOn := make(chan struct{}, 100), make(chan struct{})
	work := func() (model.StatusSummary, error) {
		works.Add(1)
		seen := changes.Load()
		begun <- struct{}{}
		<-goOn
		return model.StatusSummary{DedupeHits: int(seen)}, nil
	}

	first := make(chan int, 1)
	go func() {
		st, _ := s.get(0, work)
		first <- st.DedupeHits
	}()
	<-begun

	changes.Add(1) // what everyone below did before they asked
	var wg sync.WaitGroup
	for range 50 {
		wg.Go(func() {
			if st, err := s.get(0, work); err != nil || st.DedupeHits != 1 {
				t.Errorf("a status from before the change: %d, %v", st.DedupeHits, err)
			}
		})
	}
	for { // until one of them is in line, and time for the rest to join it
		s.mu.Lock()
		waiting := s.next != nil
		s.mu.Unlock()
		if waiting {
			break
		}
		time.Sleep(time.Millisecond)
	}
	time.Sleep(200 * time.Millisecond)
	close(goOn)
	wg.Wait()
	if got := <-first; got != 0 {
		t.Errorf("the first one shows %d", got)
	}
	if n := works.Load(); n > 5 {
		t.Errorf("worked out %d times for 51 who asked", n)
	}
}

// One that fails as it is worked out leaves nobody waiting.
func TestAStatusThatPanicsLeavesNobodyHanging(t *testing.T) {
	var s sharedStatus
	func() {
		defer func() { _ = recover() }()
		_, _ = s.get(0, func() (model.StatusSummary, error) { panic("boom") })
	}()
	if st, err := s.get(0, func() (model.StatusSummary, error) { return model.StatusSummary{DedupeHits: 7}, nil }); err != nil || st.DedupeHits != 7 {
		t.Fatalf("after a panic: %+v, %v", st.DedupeHits, err)
	}
}

// Commands that wait take a status a few seconds old, so a full queue of
// them costs one; takt status still shows what happened a moment ago.
func TestWaitersTakeTheLastStatusAndTaktStatusANewOne(t *testing.T) {
	var s sharedStatus
	works := 0
	work := func() (model.StatusSummary, error) {
		works++
		return model.StatusSummary{DedupeHits: works}, nil
	}
	for range 100 {
		if st, _ := s.get(time.Minute, work); st.DedupeHits != 1 {
			t.Fatalf("a waiter got status %d", st.DedupeHits)
		}
	}
	if st, _ := s.get(0, work); st.DedupeHits != 2 {
		t.Fatalf("takt status got status %d, want a new one", st.DedupeHits)
	}
	if st, _ := s.get(time.Minute, work); st.DedupeHits != 2 {
		t.Fatalf("a waiter got status %d, want the last", st.DedupeHits)
	}
	time.Sleep(20 * time.Millisecond)
	if st, _ := s.get(10*time.Millisecond, work); st.DedupeHits != 3 {
		t.Fatalf("one too old was handed out: %d", st.DedupeHits)
	}
}

func TestARequestSaysHowOldAStatusMayBe(t *testing.T) {
	for query, want := range map[string]time.Duration{"": 0, "?max_age=10s": 10 * time.Second, "?max_age=9h": maxStatusAge, "?max_age=-5s": 0, "?max_age=soon": 0} {
		if got := statusAge(httptest.NewRequest("GET", "/status"+query, nil)); got != want {
			t.Errorf("%q: %v, want %v", query, got, want)
		}
	}
}
