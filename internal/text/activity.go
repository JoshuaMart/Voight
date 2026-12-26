package text

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/JoshuaMart/voight/internal/service"
)

// Activity writes what the agents do and did, the last calls first. Each callback is
// where it came among them.
func Activity(a *service.Activity) string {
	w := newWriter()
	for i := range a.Agents {
		agent := &a.Agents[i]
		reads := ""
		if agent.InClear {
			reads = ", reads the secrets in clear"
		}
		w.line("%s  %d calls, the last one at %s%s", agent.Name, agent.Calls, agent.Last.Format(time.RFC3339), reads)
		for j := range agent.Running {
			call := &agent.Running[j]
			w.line("  now: %s, for %s", asked(call), time.Since(call.At).Round(time.Second))
		}
	}
	if len(a.Agents) == 0 {
		w.line("no agent made a call in this project")
	}
	callbacks := a.Callbacks
	until := func(at time.Time) {
		for len(callbacks) > 0 && !callbacks[0].At.Before(at) {
			w.received(&callbacks[0])
			callbacks = callbacks[1:]
		}
	}
	for i := range a.Calls {
		call := &a.Calls[i]
		until(call.At)
		w.call(call)
	}
	until(time.Time{})
	if a.CallbacksLeft > 0 {
		w.line("not here: %d older callbacks, see them with --kind callback", a.CallbacksLeft)
	}
	if len(a.Agents) > 0 && len(a.Calls)+len(a.Callbacks) == 0 {
		w.line("no call matches")
	}
	if a.Before != "" {
		w.line("more: add --before %s", a.Before)
	}
	return w.String()
}

func asked(c *service.Call) string {
	text := strings.TrimSpace(c.Name + " " + inline(c.About))
	if c.Asked != "" {
		text += "  " + strings.ReplaceAll(Escape([]byte(c.Asked)), "\n", `\n`)
	}
	return text
}

func (w *writer) call(c *service.Call) {
	parts := []string{c.ID, c.At.Format(time.RFC3339), strings.TrimPrefix(c.Actor, service.AgentPrefix), asked(c)}
	switch {
	case c.Ended.IsZero():
		parts = append(parts, "running")
	case c.Error != "":
		parts = append(parts, "FAILED: "+inlineNote(c.Error))
	case c.Found != "":
		parts = append(parts, c.Found)
	}
	switch {
	case c.Made > 1:
		parts = append(parts, fmt.Sprintf("made %s and %d more: %s", c.Exchanges[0].ID, c.Made-1, statuses(c.Statuses)))
	case len(c.Exchanges) > 0:
		e := &c.Exchanges[0]
		result := fmt.Sprint(e.Status)
		switch {
		case e.NotSent != "":
			result = "not sent"
		case e.Status == 0:
			result = "no response"
		}
		parts = append(parts, "made "+e.ID+": "+result)
	}
	w.line("%s", strings.Join(parts, "  "))
}

// statuses writes how many exchanges have each status.
func statuses(all map[int]int) string {
	var counts []string
	for _, status := range slices.Sorted(maps.Keys(all)) {
		name := fmt.Sprint(status)
		if status == 0 {
			name = "no response"
		}
		counts = append(counts, fmt.Sprintf("%d x %s", all[status], name))
	}
	return strings.Join(counts, ", ")
}

func (w *writer) received(i *service.Interaction) {
	from := i.Hook
	if i.Exchange != "" {
		from = i.Exchange
	}
	content := ""
	if i.Content != nil {
		text, _ := i.Content.Content.Data()
		first, _, _ := strings.Cut(string(text), "\n")
		content = "  " + inline(first)
	}
	w.line("%s  %s  callback of %s  %s from %s%s", i.ID, i.At.Format(time.RFC3339), from, strings.ToUpper(inline(i.Type)), inline(i.Source), content)
}
