package scope

import (
	"slices"
	"sync"
)

// A Stopper counts the failures in a row of each host, and says when to stop there. The
// zero value never stops.
type Stopper struct {
	mu    sync.Mutex
	after int
	hosts map[string][]string // the failures of each one, up to after
}

// SetAfter changes how many failures in a row stop a host, 0 for never. It forgets those
// there are, so that every host may be sent to again.
func (s *Stopper) SetAfter(failures int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.after, s.hosts = failures, map[string][]string{}
}

// Failed counts a failure of a host, in words such as "e12: 500". Answered ends the row.
func (s *Stopper) Failed(host, what string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if host = Host(host); len(s.hosts[host]) < s.after {
		s.hosts[host] = append(s.hosts[host], what)
	}
}

// Answered says that a host works. One that is stopped stays so: what was already on its
// way does not lift it.
func (s *Stopper) Answered(host string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if host = Host(host); len(s.hosts[host]) < s.after {
		delete(s.hosts, host)
	}
}

// Stopped returns the failures that stop a host, or nil.
func (s *Stopper) Stopped(host string) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if of := s.hosts[Host(host)]; s.after > 0 && len(of) >= s.after {
		return slices.Clone(of)
	}
	return nil
}

// Near returns the failures of a host that one more would stop, or nil.
func (s *Stopper) Near(host string) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if of := s.hosts[Host(host)]; len(of) > 0 && len(of) == s.after-1 {
		return slices.Clone(of)
	}
	return nil
}

// Hosts returns those that are stopped, in order.
func (s *Stopper) Hosts() (all []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for host, of := range s.hosts {
		if s.after > 0 && len(of) >= s.after {
			all = append(all, host)
		}
	}
	slices.Sort(all)
	return all
}
