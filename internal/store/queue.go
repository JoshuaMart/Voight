package store

import (
	"database/sql"
	"errors"
	"fmt"
	"sync"
	"time"

	"modernc.org/sqlite"
)

const (
	// maxQueued is how much of the browser's traffic waits in memory while the disk
	// takes nothing. Past it, the traffic goes on and is not recorded.
	maxQueued = 64 << 20
	// maxBatch bounds what is written at once, so that the other changes do not
	// wait for long.
	maxBatch      = 8 << 20
	maxBatchCount = 256
	// eventCost is what an event takes beside its bytes.
	eventCost = 512
	// maxHold is how long the browser waits for a record: past it, the disk is too
	// slow and the page goes on.
	maxHold = time.Second
)

var errSlowDisk = errors.New("the disk does not follow the browser")

// A queue writes what the live proxy sees, in its order. While the disk is full,
// it keeps what it can and lets the browser go on.
type queue struct {
	store *Store
	limit int // maxQueued

	flushing sync.Mutex // held while events are written

	mu       sync.Mutex
	events   []event
	size     int
	added    uint64        // how many events ever came
	written  uint64        // how many of them are done
	progress chan struct{} // closed when written or failing change
	failing  error         // why nothing can be written for now
	since    time.Time     // when that started
	missed   Gap

	wake   chan struct{}
	ending chan struct{}
	ended  chan struct{}
}

// An event is a change that a connection of the browser made. It may run more
// than once.
type event struct {
	size  int
	apply func(*sql.Tx) error
	// lost is called when the change is impossible, whatever the disk.
	lost func(error)
}

// A Gap is a time during which exchanges of the browser were not recorded.
type Gap struct {
	From, To  time.Time // To is zero while it lasts
	Exchanges int
	Reason    string
}

func newQueue(s *Store) *queue {
	return &queue{
		store: s, limit: maxQueued, progress: make(chan struct{}),
		wake: make(chan struct{}, 1), ending: make(chan struct{}), ended: make(chan struct{}),
	}
}

// add takes an event and returns its number. It refuses it when too much waits
// already, unless force is set.
func (q *queue) add(e event, force bool) (number uint64, taken bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if !force && q.size+e.size > q.limit {
		return 0, false
	}
	q.events = append(q.events, e)
	q.size += e.size + eventCost
	q.added++
	select {
	case q.wake <- struct{}{}:
	default:
	}
	return q.added, true
}

// wait returns once an event is written, or when nothing tells that it will be
// soon: what it recorded goes on all the same.
func (q *queue) wait(number uint64) {
	var timer <-chan time.Time
	for {
		q.mu.Lock()
		over, progress := q.written >= number || q.failing != nil, q.progress
		q.mu.Unlock()
		if over {
			return
		}
		if timer == nil {
			timer = time.After(maxHold)
		}
		select {
		case <-progress:
		case <-timer:
			return
		case <-q.ended:
			return
		}
	}
}

// miss counts an exchange that is not recorded.
func (q *queue) miss(reason error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.missed.Exchanges == 0 {
		if q.failing != nil {
			reason = q.failing
		}
		q.missed.From, q.missed.Reason = time.Now(), reason.Error()
	}
	q.missed.Exchanges++
}

// healthy reports whether what comes next can be recorded.
func (q *queue) healthy() bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.failing == nil && q.size < q.limit/2
}

func (q *queue) run() {
	defer close(q.ended)
	for {
		select {
		case <-q.wake:
		case <-q.ending:
			return
		}
		for delay := retryDelay; q.flush() != nil; delay = min(2*delay, maxRetryDelay) {
			select {
			case <-time.After(delay):
			case <-q.ending:
				return
			}
		}
	}
}

// flush writes all that waits, or returns why it cannot.
func (q *queue) flush() error {
	q.flushing.Lock()
	defer q.flushing.Unlock()
	for {
		q.mu.Lock()
		if len(q.events) == 0 && q.missed.Exchanges > 0 {
			gap := q.missed
			gap.To, q.missed = time.Now(), Gap{}
			q.events = append(q.events, event{apply: gap.insert, lost: func(error) {}})
			q.size += eventCost
			q.added++
		}
		batch, size := []event(nil), 0
		for _, e := range q.events {
			if len(batch) == maxBatchCount || len(batch) > 0 && size+e.size > maxBatch {
				break
			}
			batch, size = append(batch, e), size+e.size
		}
		q.mu.Unlock()
		if len(batch) == 0 {
			return nil
		}
		n, err := q.write(batch)
		q.mu.Lock()
		for _, e := range batch[:n] {
			q.size -= e.size + eventCost
		}
		clear(q.events[:n])
		q.events = q.events[n:]
		q.written += uint64(n)
		if err != nil && q.failing == nil {
			q.since = time.Now()
		}
		q.failing = err
		close(q.progress)
		q.progress = make(chan struct{})
		q.mu.Unlock()
		if err != nil {
			return err
		}
	}
}

// write makes the changes of some events and returns how many are done. A change
// that is impossible is given up, and does not hold back the others.
func (q *queue) write(batch []event) (int, error) {
	err := q.store.change(q.store.browserJobs, func(tx *sql.Tx) error {
		for _, e := range batch {
			if err := e.apply(tx); err != nil {
				return err
			}
		}
		return nil
	})
	if err == nil {
		return len(batch), nil
	}
	if isDiskError(err) {
		return 0, err
	}
	for i, e := range batch {
		if err := q.store.change(q.store.browserJobs, e.apply); isDiskError(err) {
			return i, err
		} else if err != nil {
			e.lost(err)
		}
	}
	return len(batch), nil
}

// isDiskError tells a disk that may take the change later from a change that is
// wrong.
func isDiskError(err error) bool {
	if errors.Is(err, errClosed) {
		return true
	}
	var known *sqlite.Error
	if !errors.As(err, &known) {
		return false
	}
	switch known.Code() & 0xff {
	case 5, 6, 7, 8, 10, 13, 14: // busy, locked, no memory, read only, input or output, full, cannot open
		return true
	}
	return false
}

// close writes what waits a last time, and says what is lost.
func (q *queue) close() error {
	close(q.ending)
	<-q.ended
	err := q.flush()
	if err == nil {
		return nil
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	return fmt.Errorf("the last traffic of the browser cannot be written, %d changes and %d exchanges are lost: %w", len(q.events), q.missed.Exchanges, err)
}

func (g Gap) insert(tx *sql.Tx) error {
	_, err := insert(tx, "INSERT INTO gap (started_at, ended_at, exchanges, reason) VALUES (?, ?, ?, ?)", g.From.UnixNano(), g.To.UnixNano(), g.Exchanges, g.Reason)
	return err
}

// A BrowserState is how the record of the browser's traffic goes.
type BrowserState struct {
	// Failing is why nothing can be written since a time, or nil. Meanwhile Waiting
	// bytes are kept in memory.
	Failing error
	Since   time.Time
	Waiting int
	// Missed is the traffic that was not recorded, until it is written as a [Gap].
	Missed Gap
}

// Browser returns how the record of the browser's traffic goes.
func (s *Store) Browser() BrowserState {
	q := s.browser
	q.mu.Lock()
	defer q.mu.Unlock()
	state := BrowserState{Failing: q.failing, Waiting: q.size, Missed: q.missed}
	if q.failing != nil {
		state.Since = q.since
	}
	return state
}
