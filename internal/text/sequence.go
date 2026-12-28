package text

import (
	"fmt"
	"strings"
	"time"

	"github.com/JoshuaMart/voight/engine"
	"github.com/JoshuaMart/voight/internal/service"
)

const leftover = "leftover, after the last response asked for"

func (w *writer) connectionEnd(c *service.Connection) {
	if c.Error != "" {
		w.line("connection: %s", inline(c.Error))
	}
	if c.Unparsed > 0 {
		w.line("%d bytes sent are not read as requests", c.Unparsed)
	}
	if c.Leftover != nil {
		w.excerpt(leftover, c.Leftover, "read "+c.LeftoverExchange+" --leftover")
	}
}

// Sequences writes a sequence a line.
func Sequences(all *service.Sequences) string {
	w := newWriter()
	for i := range all.Sequences {
		s := &all.Sequences[i]
		counts := ""
		if s.Exchanges > 0 {
			counts = ": " + statuses(s.Statuses)
		}
		w.line("%s  %s  %s  %s  %s  %d connections  %d exchanges%s  by %s", s.ID, s.At.Format(time.RFC3339), url(s.Scheme, s.Host, s.Port, ""), s.Outcome, millis(s.DurationMS),
			s.Connections, s.Exchanges, counts, inline(s.Actor))
	}
	if len(all.Sequences) == 0 {
		w.line("no sequence with more than one request and one read")
	}
	if all.Before != "" {
		w.line("more: add --before %s", all.Before)
	}
	return w.String()
}

// Sequence writes a sequence: each connection with its steps, then the
// exchanges.
func Sequence(s *service.Sequence) string {
	w := newWriter()
	w.line("%s  %s  %s  %s  %d exchanges", s.ID, url(s.Scheme, s.Host, s.Port, ""), s.Outcome, millis(s.DurationMS), len(s.Exchanges))
	if s.Error != "" {
		w.line("%s", inline(s.Error))
	}
	if s.WaitedMS > 0 {
		w.line("held back %s by the rate", millis(s.WaitedMS))
	}
	w.stopped(s)
	for _, c := range s.Connections {
		name := inline(c.ID)
		if name == "" {
			name = "(unnamed)"
		}
		version := ""
		if c.Protocol == engine.ProtocolHTTP2 {
			version = "  HTTP/2"
		}
		w.line("connection %s  %s%s  opened in %s  ended by: %s  %s", name, c.Remote, version, millis(c.OpenMS), c.Outcome, strings.Join(c.Exchanges, " "))
		w.steps(c.Steps)
		w.connectionEnd(&c)
	}
	w.answers(s)
	w.hooks(s.Hooks, s.MoreHooks, s.ID)
	return w.String()
}

// steps writes those of a connection. Requests in a row that went the same way take
// one line.
func (w *writer) steps(all []service.Step) {
	alike := func(a, b *service.Step) bool {
		return a.Kind == "request" && b.Kind == "request" && a.Outcome == b.Outcome && a.Error == b.Error && a.Size == b.Size &&
			a.Hold == b.Hold && a.IgnoreWindow == b.IgnoreWindow && a.Unsent == b.Unsent && (a.StartMS == nil) == (b.StartMS == nil)
	}
	for i := 0; i < len(all); {
		end := i + 1
		for end < len(all) && alike(&all[i], &all[end]) {
			end++
		}
		line := step(&all[i])
		if n := end - i; n > 1 {
			line += fmt.Sprintf("  and %d more like it", n-1)
			if last := all[end-1].Stream; last > 0 {
				line += fmt.Sprintf(", to stream %d", last)
			}
		}
		w.line("  %s", line)
		i = end
	}
}

func step(t *service.Step) string {
	what := t.Kind
	switch t.Kind {
	case "send":
		sent := "an unknown number"
		if t.Written != nil {
			sent = fmt.Sprint(*t.Written)
		}
		what = fmt.Sprintf("send %s of %d bytes in %d writes", sent, t.Size, t.Writes)
	case "read":
		what = fmt.Sprintf("read %d of %d responses", t.Got, t.Responses)
		if t.StartMS == nil {
			what = fmt.Sprintf("read %d responses", t.Responses)
		}
	case "sleep":
		what = "sleep " + millis(t.Millis)
	case "signal", "wait", "barrier":
		what += " " + inline(t.Name)
	case "request":
		if t.Stream > 0 {
			what = fmt.Sprintf("request on stream %d", t.Stream)
		}
		if t.Hold {
			what += ", its end held"
		}
		if t.IgnoreWindow {
			what += ", whatever the window"
		}
		if t.Unsent > 0 {
			what += fmt.Sprintf(", %d bytes of its body did not leave", t.Unsent)
		}
	case "release":
		if t.StartMS != nil {
			what = fmt.Sprintf("release of %d requests, %d bytes", t.Released, t.Bytes)
			switch {
			case t.Packets == 1:
				what += " in one packet"
			case t.Packets > 1:
				what += fmt.Sprintf(" in %d packets, so they did not arrive together: hold fewer requests", t.Packets)
			}
			if t.Early > 0 {
				what += fmt.Sprintf(", but %d had their answer already: this target does not wait for their end, so they did not run together", t.Early)
			}
		}
	case "frames":
		what = "frames " + inline(strings.Join(t.Frames, ", "))
		if t.Written != nil && *t.Written < t.Size {
			what += fmt.Sprintf(", %d of %d bytes sent", *t.Written, t.Size)
		}
	}
	parts := []string{what, t.Outcome}
	if t.StartMS != nil {
		parts = append([]string{"+" + millis(*t.StartMS)}, parts...)
		if took := *t.EndMS - *t.StartMS; took >= 1 && t.Kind != "sleep" {
			parts = append(parts, "after "+millis(took))
		}
	}
	if t.Error != "" {
		parts = append(parts, inline(t.Error))
	}
	return strings.Join(parts, "  ")
}
