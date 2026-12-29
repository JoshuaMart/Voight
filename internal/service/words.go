package service

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/JoshuaMart/voight/engine"
	"github.com/JoshuaMart/voight/internal/edit"
)

// What the line of a call shows of a value, of a note, and of a list.
const (
	maxValue  = 500
	maxNote   = 4000
	maxListed = 20
)

func brief(value string) string { return within(value, maxValue) }

func within(value string, limit int) string {
	if len(value) > limit {
		return fmt.Sprintf("(%d bytes)", len(value))
	}
	return value
}

// A words is the line of a call, in parts.
type words []string

func (w *words) add(format string, args ...any) { *w = append(*w, fmt.Sprintf(format, args...)) }

// value adds a field when it has a value.
func (w *words) value(name, value string) {
	if value != "" {
		w.add("%s %s", name, brief(value))
	}
}

func (w *words) number(name string, value int64) {
	if value != 0 {
		w.add("%s %d", name, value)
	}
}

func (w *words) flag(name string, set bool) {
	if set {
		w.add("%s", name)
	}
}

func (w *words) list(name string, all []string) {
	if len(all) == 0 {
		return
	}
	shown := []string{}
	for _, value := range all[:min(len(all), maxListed)] {
		shown = append(shown, brief(value))
	}
	if left := len(all) - len(shown); left > 0 {
		shown = append(shown, fmt.Sprintf("%d more", left))
	}
	w.add("%s %s", name, strings.Join(shown, ", "))
}

func (w words) String() string {
	if len(w) > maxListed {
		w = append(w[:maxListed:maxListed], fmt.Sprintf("%d more", len(w)-maxListed))
	}
	return strings.Join(w, "; ")
}

// names keeps what comes before the separator. What has none may be a value.
func names(all []string, separator string) (names []string) {
	for _, one := range all {
		name, _, found := strings.Cut(one, separator)
		if !found {
			name = "(no name)"
		}
		names = append(names, name)
	}
	return names
}

func spoken(protocol string) string {
	if protocol == engine.ProtocolHTTP2 {
		return "HTTP/2"
	}
	return brief(protocol)
}

func addressOf(t *Target) string {
	address := brief(t.Scheme) + "://" + brief(t.Host)
	if t.Port != 0 {
		address += ":" + strconv.Itoa(t.Port)
	}
	return address
}

// requestLine is the first line of a request, or what stands for it in a listing.
func requestLine(raw *Bytes, protocol string) string {
	data, err := raw.Data()
	if err != nil {
		return "(unreadable)"
	}
	size := fmt.Sprintf("(%d bytes)", len(data))
	if protocol == engine.ProtocolHTTP2 {
		fields, _, _ := strings.Cut(string(data), "\n\n")
		var parts []string
		for line := range strings.SplitSeq(fields, "\n") {
			for _, name := range []string{":method: ", ":path: "} {
				if value, found := strings.CutPrefix(line, name); found {
					parts = append(parts, brief(value))
				}
			}
		}
		return strings.TrimSpace(strings.Join(parts, " ") + " " + size)
	}
	line, _, _ := strings.Cut(string(data), "\n")
	if line = strings.TrimSuffix(line, "\r"); !isText([]byte(line)) || len(line) > maxValue {
		return size
	}
	return line + " " + size
}

// reads adds how the answer is waited for, unless it is as usual.
func (w *words) reads(responses int, timeoutMS int64) {
	if responses > 1 {
		w.add("%d responses", responses)
	}
	if timeoutMS > 0 && millis(timeoutMS) != defaultReadTimeout {
		w.add("timeout %s", millis(timeoutMS))
	}
}

// edits adds those of a replay.
func (w *words) edits(all []edit.Edit) {
	for _, e := range all {
		if e.Op == "convert" {
			w.add("convert to %s", brief(e.To))
			continue
		}
		text := brief(e.Op) + " " + brief(e.Part)
		if e.Name != "" {
			text += " " + brief(e.Name)
		}
		if e.Index != nil {
			text += fmt.Sprintf(" (%d)", *e.Index)
		}
		if e.All {
			text += " (all)"
		}
		if e.Find != "" {
			text += ", in place of " + brief(e.Find)
		}
		switch {
		case len(e.Base64) > 0:
			text += fmt.Sprintf(" = (%d bytes)", len(e.Base64))
		case e.Value.Kind() == '"':
			text += " = " + brief(string(jsonText(e.Value)))
		case len(e.Value) > 0:
			text += " = " + brief(string(e.Value))
		}
		w.add("%s", text)
	}
}

// changedBy says what the edits of a replay did outside of its address, which shows the rest.
// A value is whole or not there: half a secret would not be hidden.
func changedBy(edits []edit.Edit, try *edit.Edit, placed *edit.Placed) string {
	const most, value = 4, 100
	var all []string
	add := func(e *edit.Edit, text string) {
		place := strings.TrimSpace(within(e.Part, value) + " " + within(e.Name, value))
		switch {
		case e.Op == "convert":
			all = append(all, "a conversion to "+within(e.To, value))
		case e.Part == "query" || e.Part == "path" || e.Part == "method":
		case e.Op == "remove":
			all = append(all, "without "+place)
		default:
			if len(e.Base64) > 0 {
				text = fmt.Sprintf("(%d bytes)", len(e.Base64))
			}
			if e.Find != "" {
				place += ", in place of " + within(e.Find, value)
			}
			all = append(all, place+"="+within(text, value))
		}
	}
	text := func(e *edit.Edit) string {
		if e.Value.Kind() == '"' {
			return string(jsonText(e.Value))
		}
		return string(e.Value)
	}
	for i := range edits {
		add(&edits[i], text(&edits[i]))
	}
	if try != nil {
		given := text(try)
		if placed != nil && placed.Kept && placed.Known && try.Part != "cookie" && try.Part != "header" {
			given = strings.ToValidUTF8(string(placed.After), "\uFFFD") // {} would read as itself
		}
		add(try, given)
	}
	if more := len(all) - most; more > 0 {
		all = append(all[:most], fmt.Sprintf("%d more", more))
	}
	return strings.Join(all, ", ")
}

// tries adds the values of a series, by place.
func (w *words) tries(all []Try) {
	for i := range all {
		t := &all[i]
		var values []string
		for _, value := range t.Values {
			e := edit.Edit{Part: t.Part, Name: t.Name, Index: t.Index, Find: t.Find, Value: value}
			values = append(values, labelOf(&e))
		}
		if t.Raw {
			values = append(values, "raw")
		}
		w.list("try", values)
	}
}
