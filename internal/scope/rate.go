package scope

import (
	"context"
	"sync"
	"time"
)

// A Limiter spaces the requests sent to each host. The zero value sets no limit.
type Limiter struct {
	mu    sync.Mutex
	rate  float64 // requests per second, 0 for no limit
	hosts map[string]*bucket
}

// A bucket holds what a host may still receive at once: one second of the rate,
// and at least one request. It goes below zero when a sequence larger than that
// leaves.
type bucket struct {
	tokens float64
	at     time.Time
}

// SetRate changes the number of requests per second allowed for each host. Zero
// removes the limit. It applies to the reservations that follow.
func (l *Limiter) SetRate(perSecond float64) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.rate, l.hosts = perSecond, map[string]*bucket{}
}

// Reserve waits until n requests may go to host, all at once, and returns how
// long it waited. When ctx ends first, the reservation is given back.
func (l *Limiter) Reserve(ctx context.Context, host string, n int) (time.Duration, error) {
	host = Host(host)
	if ctx.Err() != nil {
		return 0, context.Cause(ctx)
	}
	wait, b := l.take(host, n, time.Now())
	if wait <= 0 {
		return 0, nil
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-timer.C:
		return wait, nil
	case <-ctx.Done():
		l.mu.Lock()
		b.tokens += float64(n)
		l.mu.Unlock()
		return 0, context.Cause(ctx)
	}
}

// take removes n requests from the bucket of host, at once so that the next
// caller waits after this one, and returns how long to wait before sending them.
func (l *Limiter) take(host string, n int, now time.Time) (time.Duration, *bucket) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.rate <= 0 || n <= 0 {
		return 0, nil
	}
	size := max(l.rate, 1)
	b := l.hosts[host]
	if b == nil {
		b = &bucket{tokens: size, at: now}
		l.hosts[host] = b
	}
	if elapsed := now.Sub(b.at).Seconds(); elapsed > 0 {
		b.tokens, b.at = min(size, b.tokens+elapsed*l.rate), now
	}
	// More than a full bucket leaves once it is full.
	missing := min(float64(n), size) - b.tokens
	b.tokens -= float64(n)
	return time.Duration(missing / l.rate * float64(time.Second)), b
}
