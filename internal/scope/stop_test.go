package scope

import (
	"slices"
	"strings"
	"testing"
)

func TestStopper(t *testing.T) {
	var s Stopper
	s.Failed("a.test", "e1: 500")
	if s.Stopped("a.test") != nil || s.Hosts() != nil {
		t.Error("the zero value stops")
	}
	s.SetAfter(2)
	s.Failed("a.test", "e2: 500")
	s.Answered("a.test")
	s.Failed("A.test.", "e4: 500")
	s.Failed("b.test", "e5: 500")
	if s.Stopped("a.test") != nil {
		t.Error("an answer does not end the row")
	}
	if got := s.Near("A.TEST"); !slices.Equal(got, []string{"e4: 500"}) || s.Near("c.test") != nil {
		t.Errorf("near its end: %q", got)
	}
	s.Failed("a.test", "e6: no answer")
	if s.Near("a.test") != nil {
		t.Error("a host that is stopped is not near its end")
	}
	s.Failed("a.test", "e7: 500") // was on its way
	s.Answered("a.test")
	if got := strings.Join(s.Stopped("A.TEST"), ", "); got != "e4: 500, e6: no answer" || !slices.Equal(s.Hosts(), []string{"a.test"}) {
		t.Errorf("got %q, %q", got, s.Hosts())
	}
	s.SetAfter(2)
	if s.Stopped("a.test") != nil || s.Hosts() != nil {
		t.Error("the stop is not lifted")
	}
}
