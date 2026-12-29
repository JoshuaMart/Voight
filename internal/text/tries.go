package text

import (
	"fmt"
	"strings"

	"github.com/JoshuaMart/voight/internal/service"
)

const (
	// maxGroups bounds the groups shown, maxTried the values of each, and allTried those of
	// them all, one for each group at least.
	maxGroups = 30
	maxTried  = 12
	allTried  = 60
	// maxDiffering bounds the headers of a group.
	maxDiffering = 6
)

// tries writes a series: what ended it, the reference, then a line for each group.
func (w *writer) tries(t *service.Tries) {
	if t.Stopped != "" {
		w.line("the series ended: %s", inline(t.Stopped))
	}
	if t.Next != nil {
		when := ", go on"
		if t.Stopped != "" { // the next value would go to what has just failed
			when = ": once a request that worked before has answered again, go on"
		}
		if t.Late {
			when = ", for lack of time: one only starts while its whole timeout fits in the minute of the call, so a shorter timeout sends more. Go on"
		}
		w.line("not sent: %d of the %s%s with the same call and --from %d", t.Total-*t.Next, count(t.Total, "try", "tries"), when, *t.Next)
	}
	if t.WaitedMS > 0 {
		w.line("held back %s by the rate", millis(t.WaitedMS))
	}
	if t.Recorded {
		w.line("the reference, recorded on %s and not sent again:", t.Reference.Exchanges[0].At.Format("2006-01-02 15:04"))
		w.line("%s", Exchange(&t.Reference.Exchanges[0].Exchange))
	} else {
		w.line("the reference, sent first:")
		w.WriteString(Replay(t.Reference))
	}
	different := 0
	for i := range t.Groups {
		if !t.Groups[i].Same {
			different++
		}
	}
	w.line("")
	w.line("%s sent, %s than that of the reference", count(t.Sent, "try", "tries"), count(different, "other answer", "other answers"))
	if len(t.Varying) > 0 {
		w.line("left out of the groups, since it changes between two sends: %s", places(t.Varying))
	}
	if t.Unsure && t.Recorded {
		w.line("many answers are alone: if the page changes at each send, --noise in place of --against makes better groups, and sends the original twice")
	} else if t.Unsure && different > 1 {
		w.line("the reference is not like the original, with no edit: if the page changes at each send, --noise makes better groups")
	}
	most := max(1, min(maxTried, allTried/max(1, min(len(t.Groups), maxGroups))))
	for i := range t.Groups {
		if i == maxGroups {
			w.line("cut: %d more groups, the first one of the next is %s: read it, or give fewer values", len(t.Groups)-i, t.Groups[i].First.ID)
			break
		}
		w.group(&t.Groups[i], t.Reference, most)
	}
}

func (w *writer) group(g *service.TryGroup, reference *service.Replay, most int) {
	if g.Same {
		if len(reference.Exchanges) == 0 {
			return
		}
		var same, echoed []service.Tried
		for _, t := range g.Tries {
			if t.Echoed {
				echoed = append(echoed, t)
			} else {
				same = append(same, t)
			}
		}
		if len(same) > 0 {
			w.line("same as %s  %s", reference.Exchanges[0].ID, tried(same, most))
		}
		if len(echoed) > 0 {
			w.line("same as %s but for the value sent, which comes back  %s", reference.Exchanges[0].ID, tried(echoed, most))
		}
		return
	}
	e := &g.First
	parts := []string{"no response, " + e.Outcome + gaveUp(e)}
	if e.Status != 0 {
		parts = []string{fmt.Sprint(e.Status)}
		if e.Type != "" {
			parts = append(parts, inline(e.Type))
		}
		parts = append(parts, size(e.ResponseSize))
		if e.Outcome != "complete" {
			parts = append(parts, "ended by: "+e.Outcome+gaveUp(e))
		}
	}
	w.line("%s  %s", strings.Join(parts, "  "), tried(g.Tries, most))
	if len(g.Headers) > 0 {
		var lines []string
		for _, h := range g.Headers[:min(len(g.Headers), maxDiffering)] {
			lines = append(lines, inline(h.Name)+": "+inline(h.Value))
		}
		w.line("  headers that the reference has not:")
		w.data([]byte(strings.Join(lines, "\n")))
		if more := len(g.Headers) - len(lines); more > 0 {
			w.line("  cut: %d more, all of them with: read %s --head", more, e.ID)
		}
	}
	if len(g.Removed) > 0 {
		w.line("  without the header %s", inline(strings.Join(g.Removed, ", ")))
	}
	if g.Body != nil {
		w.excerpt("  body", g.Body, "read "+e.ID+" --body")
	}
}

// tried lists values with their exchanges, at most as many. What is worth a look comes
// before the rest, in the order of the series.
func tried(all []service.Tried, most int) string {
	notable := func(t *service.Tried) bool { return len(t.Shown) > 0 || t.Slow }
	picked := make([]bool, len(all))
	left := most
	for _, first := range []bool{true, false} {
		for i := range all {
			if left > 0 && !picked[i] && notable(&all[i]) == first {
				picked[i] = true
				left--
			}
		}
	}
	var parts []string
	hidden, last := 0, ""
	for i := range all {
		t := &all[i]
		if !picked[i] {
			last = t.ID
			if notable(t) {
				hidden++
			}
			continue
		}
		part := inline(short(t.Value))
		if t.Sent != "" {
			part += ", sent as " + inline(short(t.Sent))
		}
		part += " (" + t.ID
		if len(t.Shown) > 0 {
			part += ", the value is in " + inline(strings.Join(t.Shown, ", "))
		}
		if len(t.Edited) > 0 {
			part += ", an edited value is in " + inline(strings.Join(t.Edited, ", "))
		}
		if t.Slow && t.WaitMS != nil {
			part += ", SLOW: " + times(t.WaitMS, t.WholeMS)
		}
		parts = append(parts, part+")")
	}
	if more := len(all) - len(parts); more > 0 {
		what := ""
		if hidden > 0 {
			what = fmt.Sprintf(", %d of them slow or with the value in the answer", hidden)
		}
		parts = append(parts, fmt.Sprintf("%d more, up to %s%s", more, last, what))
	}
	return count(len(all), "try", "tries") + ": " + strings.Join(parts, "  ")
}

// short cuts a long value: the exchange has it whole.
func short(value string) string {
	const most, shown = 100, 80
	if len(value) <= most {
		return value
	}
	return fmt.Sprintf("%s...(%d bytes)", strings.ToValidUTF8(value[:shown], ""), len(value))
}

func count(n int, one, several string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %s", n, several)
}
