package store

import (
	"fmt"
	"maps"
	"slices"
	"sync"
	"time"
)

// The results of a sequence that cannot be written, on a full disk for example,
// stay in memory and are tried again: by a goroutine, before the next sequence,
// and at the closing. No sequence starts meanwhile, which bounds that memory.
const (
	retryDelay    = 500 * time.Millisecond
	maxRetryDelay = 30 * time.Second
)

type pending struct {
	trying sync.Mutex // held while the results are written

	mu   sync.Mutex
	all  map[int64]*Recording // by sequence
	why  map[int64]error
	wake chan struct{}

	ending chan struct{}
	ended  chan struct{} // the goroutine is over
}

func newPending() *pending {
	return &pending{
		all: map[int64]*Recording{}, why: map[int64]error{},
		wake: make(chan struct{}, 1), ending: make(chan struct{}), ended: make(chan struct{}),
	}
}

// keep holds results until they can be written.
func (s *Store) keep(r *Recording, why error) {
	// The journal takes less room: what it lacks may still fit, and would survive
	// a crash.
	r.write()
	p := s.pending
	p.mu.Lock()
	p.all[r.sequence], p.why[r.sequence] = r, why
	p.mu.Unlock()
	select {
	case p.wake <- struct{}{}:
	default:
	}
}

// Unwritten returns the sequences that are over and whose results wait to be
// written.
func (s *Store) Unwritten() []int64 {
	s.pending.mu.Lock()
	defer s.pending.mu.Unlock()
	return slices.Sorted(maps.Keys(s.pending.all))
}

// whyUnwritten returns why the results of a sequence are not written, or nil.
func (s *Store) whyUnwritten(id int64) error {
	s.pending.mu.Lock()
	defer s.pending.mu.Unlock()
	return s.pending.why[id]
}

// WritePending writes what waits, of the sequences and of the browser, as much as
// it can. It returns why something still cannot be written.
func (s *Store) WritePending() error {
	if err := s.writeResults(); err != nil {
		return err
	}
	if err := s.browser.flush(); err != nil {
		return fmt.Errorf("the traffic of the browser cannot be written: %w", err)
	}
	return nil
}

func (s *Store) writeResults() (err error) {
	p := s.pending
	p.trying.Lock()
	defer p.trying.Unlock()
	for _, id := range s.Unwritten() {
		p.mu.Lock()
		r := p.all[id]
		p.mu.Unlock()
		why := s.update(r.finish)
		p.mu.Lock()
		if why == nil {
			delete(p.all, id)
			delete(p.why, id)
		} else {
			p.why[id] = why
			one := fmt.Errorf("the results of sequence s%d cannot be written: %w", id, why)
			if err == nil {
				err = one
			} else {
				err = fmt.Errorf("%w; %w", err, one)
			}
		}
		p.mu.Unlock()
	}
	return err
}

func (s *Store) retry() {
	p := s.pending
	defer close(p.ended)
	for {
		select {
		case <-p.wake:
		case <-p.ending:
			return
		}
		for delay := retryDelay; len(s.Unwritten()) > 0; delay = min(2*delay, maxRetryDelay) {
			select {
			case <-time.After(delay):
				s.writeResults()
			case <-p.ending:
				return
			}
		}
	}
}

// lastRetry ends the goroutine and tries a last time.
func (s *Store) lastRetry() error {
	p := s.pending
	close(p.ending)
	<-p.ended
	err := s.writeResults()
	if err == nil {
		return nil
	}
	for _, id := range s.Unwritten() {
		p.all[id].write()
	}
	return fmt.Errorf("%w; the next opening of the project shows what its journal has", err)
}
