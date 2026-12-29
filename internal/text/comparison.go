package text

import (
	"fmt"
	"strings"

	"github.com/JoshuaMart/voight/engine"
	"github.com/JoshuaMart/voight/internal/compare"
	"github.com/JoshuaMart/voight/internal/service"
)

// Comparison writes what differs between two exchanges.
func Comparison(c *service.Comparison) string {
	w := newWriter()
	w.line("%s", Exchange(&c.Before))
	w.line("%s", Exchange(&c.After))
	w.comparison(c, true)
	return w.String()
}

// comparison writes the differences. alone is false after a replay, where the
// call that reads on is another one.
func (w *writer) comparison(c *service.Comparison, alone bool) {
	if c == nil {
		return
	}
	var parts []string
	change := func(what, before, after string) {
		if before != after {
			parts = append(parts, fmt.Sprintf("%s %s -> %s", what, before, after))
		}
	}
	if c.Before.Protocol != c.After.Protocol {
		name := func(e *service.Exchange) string {
			if e.Protocol == engine.ProtocolHTTP2 {
				return "HTTP/2"
			}
			return "HTTP/1.1"
		}
		change("version", name(&c.Before), name(&c.After))
	}
	change("status", fmt.Sprint(c.Before.Status), fmt.Sprint(c.After.Status))
	change("type", inline(c.Before.Type), inline(c.After.Type))
	change("size", size(c.Before.ResponseSize), size(c.After.ResponseSize))
	if c.Before.WaitMS != nil && c.After.WaitMS != nil {
		change("time", times(c.Before.WaitMS, c.Before.WholeMS), times(c.After.WaitMS, c.After.WholeMS))
	}
	if c.Before.Status == c.After.Status {
		parts = append([]string{fmt.Sprintf("status %d for both", c.After.Status)}, parts...)
	}
	if c.SameBody {
		parts = append(parts, "same body")
	}
	w.line("diff with %s: %s", c.Before.ID, strings.Join(parts, ", "))
	switch {
	case c.SameBody:
	case c.How == compare.ByByte:
		w.line("the bodies differ, and are not text")
	case c.How == compare.Unlike:
		w.line("the bodies have nothing in common")
	case c.How == compare.ByMarkup:
		w.line("the text of the page is the same, its markup is not")
	case c.Markup > 0:
		w.line("the markup of the page differs too, in %s", count(c.Markup, "place", "places"))
	}
	if len(c.Headers)+len(c.Body) > 0 {
		var b strings.Builder
		for _, d := range c.Headers {
			fmt.Fprintf(&b, "header %s\n", difference(&d))
		}
		for _, d := range c.Body {
			fmt.Fprintf(&b, "%s\n", difference(&d))
		}
		w.data([]byte(b.String()))
	}
	if left := c.Count - c.From - len(c.Headers) - len(c.Body); left > 0 {
		noise := ""
		if c.NoiseFrom != "" {
			noise = " --noise-from " + c.NoiseFrom
		}
		w.line("cut: %d of %d differences left, read on with: compare %s %s%s --from %d", left, c.Count, c.Before.ID, c.After.ID, noise, c.Count-left)
	} else if alone && c.Count == 0 && !c.SameBody && c.How != compare.ByByte && c.How != compare.Unlike {
		w.line("nothing else differs than what changes by itself")
	}
	if c.NoiseFrom != "" {
		w.line("the original was sent again as %s, and %s", c.NoiseFrom, noise(c))
	}
	if c.NoNoise != "" {
		w.line("%s", c.NoNoise)
	}
}

func noise(c *service.Comparison) string {
	if len(c.Noise) == 0 {
		return "nothing was left out"
	}
	return "what changes by itself is left out: " + places(c.Noise)
}

func places(all []string) string {
	const most = 10
	var names []string
	for _, n := range all[:min(len(all), most)] {
		names = append(names, inline(n))
	}
	if more := len(all) - most; more > 0 {
		names = append(names, fmt.Sprintf("%d more", more))
	}
	return strings.Join(names, ", ")
}

func difference(d *compare.Difference) string {
	switch {
	case d.Before == nil:
		return d.Where + ": added " + *d.After
	case d.After == nil:
		return d.Where + ": removed " + *d.Before
	case strings.Contains(*d.Before+*d.After, "\n"):
		return d.Where + ":\n- " + strings.ReplaceAll(*d.Before, "\n", "\n- ") + "\n+ " + strings.ReplaceAll(*d.After, "\n", "\n+ ")
	}
	return d.Where + ": " + *d.Before + " -> " + *d.After
}
