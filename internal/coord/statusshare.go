package coord

import (
	"errors"
	"net/http"
	"sync"
	"time"

	"takt.now/takt/internal/model"
)

// sharedStatus works out one status at a time, lets those who ask meanwhile
// share the next, and keeps the last for those who take one a few seconds
// old. Every takt run and takt wait that waits asks for it every few seconds
// and every open panel each second: worked out for each of them, a full
// queue kept a small coordinator busy with nothing else. A status took most
// of a minute, and jobs waited beside a machine with room.
type sharedStatus struct {
	working sync.Mutex // held while one is worked out
	mu      sync.Mutex
	next    *statusRound // the one that hasn't started yet, if anyone waits for it
	last    *statusRound // the one that started last, done or not
}

type statusRound struct {
	began time.Time // set before it is last
	done  chan struct{}
	st    model.StatusSummary
	err   error
}

// get returns a status that shows the fleet as it was at most maxAge before
// the call. With 0 its work starts after the call, so it shows what the
// caller did before. Callers share its slices: they only read them.
func (s *sharedStatus) get(maxAge time.Duration, work func() (model.StatusSummary, error)) (model.StatusSummary, error) {
	s.mu.Lock()
	if last := s.last; last != nil && maxAge > 0 && time.Since(last.began) <= maxAge {
		s.mu.Unlock()
		<-last.done
		return last.st, last.err
	}
	round := s.next
	first := round == nil
	if first {
		round = &statusRound{done: make(chan struct{}), err: errors.New("working out the status failed")}
		s.next = round
	}
	s.mu.Unlock()
	if !first {
		<-round.done
		return round.st, round.err
	}
	s.working.Lock()
	defer s.working.Unlock()
	defer close(round.done) // those who share it never hang, whatever happens here
	s.mu.Lock()
	round.began = time.Now()
	s.next, s.last = nil, round // who asks from now on may know more than this one will show
	s.mu.Unlock()
	round.st, round.err = work()
	return round.st, round.err
}

// panelStatusAge is how old the status an open panel gets each second may
// be: however many are open, it is worked out about once a second.
const panelStatusAge = time.Second

// maxStatusAge bounds what a request may ask for.
const maxStatusAge = 30 * time.Second

// statusAge is the age a request takes a status at (?max_age=10s). Without
// one, as takt status asks, it is worked out anew.
func statusAge(r *http.Request) time.Duration {
	d, err := time.ParseDuration(r.URL.Query().Get("max_age"))
	if err != nil {
		return 0
	}
	return min(max(d, 0), maxStatusAge)
}
