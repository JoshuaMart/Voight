package proxy

import (
	"bytes"
	"slices"
	"time"

	"github.com/JoshuaMart/voight/engine"
)

// A form is what a message of HTTP/2 says. Its body and its trailers are there when a
// rule or a breakpoint waited for them.
type form struct {
	fields, trailers []engine.Field
	body             []byte
}

// A message is what the rules see of a request or a response of HTTP/2, and may
// change.
type message struct {
	form         // as it goes on
	came    form // as it was received
	changed bool
	end     bool // nothing follows
	notes   []string
}

func newMessage(head engine.StreamHead) message {
	f := form{fields: head.Fields}
	return message{form: f, came: f, end: head.End}
}

// other is the listing that the history keeps beside the message that a rule or a
// breakpoint changed: a request as it came, a response as it goes on. It has the body
// when that changed.
func (m *message) other(on string) []byte {
	if !m.changed {
		return nil
	}
	f := m.came
	if on == onResponse {
		f = m.form
	}
	if bytes.Equal(m.body, m.came.body) && slices.Equal(m.trailers, m.came.trailers) {
		return engine.List(f.fields, nil, nil)
	}
	return engine.List(f.fields, f.trailers, f.body)
}

// heads applies the rules on the first line and the headers.
func (m *message) heads(rules []compiled) {
	if len(rules) == 0 {
		return
	}
	before := engine.List(m.fields, nil, nil)
	changed, notes := applyHead(rules, before, true)
	m.notes = append(m.notes, notes...)
	if bytes.Equal(changed, before) {
		return
	}
	fields, _, _, err := engine.ReadListing(changed)
	if err != nil {
		return
	}
	m.fields, m.changed = fields, true
}

// hold reads a body whole and applies rules to it, if any. It returns what it takes
// from the budget, and why the body is not whole.
func (x *stream) hold(m *message, from *engine.Stream, rules []compiled, method string) (reserved int, problem error) {
	from.SetReadDeadline(time.Now().Add(ruleTimeout))
	held, problem := hold(from, from.Ended, &x.proxy.held)
	from.SetReadDeadline(time.Time{})
	if m.end = from.Ended(); m.end {
		m.trailers = from.Trailers()
	}
	m.body = held
	m.came = m.form
	if problem != nil {
		m.notes = append(m.notes, allFailed(rules, problem)...)
		return cap(held), problem
	}
	if len(rules) == 0 {
		return cap(held), nil
	}
	before := engine.List(m.fields, m.trailers, held)
	changed, notes := applyBody(rules, before, method, true)
	m.notes = append(m.notes, notes...)
	if !bytes.Equal(changed, before) {
		fields, trailers, body, err := engine.ReadListing(changed)
		if err != nil {
			return cap(held), nil // what a listing writes, it reads
		}
		m.form, m.changed = form{fields, trailers, body}, true
	}
	return cap(held), nil
}
