package text

import (
	"fmt"
	"strings"
	"time"

	"github.com/JoshuaMart/voight/internal/proxy"
	"github.com/JoshuaMart/voight/internal/service"
)

// Configuration writes the settings in force.
func Configuration(c *service.Configuration) string {
	w := newWriter()
	list := func(hosts []string, none string) string {
		if len(hosts) == 0 {
			return none
		}
		return strings.Join(hosts, ", ")
	}
	w.line("project: %s", c.Project)
	w.line("allowed hosts: %s", list(c.Allowed, "all"))
	w.line("excluded hosts: %s", list(c.Excluded, "none"))
	if c.Rate == 0 {
		w.line("rate: no limit")
	} else {
		w.line("rate: %g requests per second for each host", c.Rate)
	}
	if c.StopAfter == 0 {
		w.line("stop a host that fails: never")
	} else {
		w.line("stop a host that fails: after %s in a row", plural(c.StopAfter, "time"))
	}
	if len(c.Stopped) > 0 {
		w.line("stopped now: %s. Only the owner says when to go on, with: configure --stop-after %d", strings.Join(c.Stopped, ", "), c.StopAfter)
	} else if c.StopAfter > 0 {
		w.line("stopped now: none")
	}
	w.defaultHeaders(c.Headers)
	w.line("never decrypted by the proxy: %s", list(c.NeverDecrypt, "none"))
	w.rules(c.Rules)
	for i := range c.Identities {
		w.identity(&c.Identities[i])
	}
	w.kept(c.KeptConnections)
	for _, change := range c.Changes {
		w.line("%s  %s = %s  by %s", change.At.Format(time.RFC3339), change.Name, change.Value, change.Actor)
	}
	if c.ChangesLeft > 0 {
		w.line("cut: %d older changes left, read on with: configure --history --before %d", c.ChangesLeft, c.Changes[len(c.Changes)-1].ID)
	}
	return w.String()
}

// defaultHeaders writes what a request made from a URL gets, one a line: a value may have
// commas.
func (w *writer) defaultHeaders(list []string) {
	all, err := service.DefaultHeaders(list)
	if err != nil || len(all) == 0 {
		w.line("headers added to a URL: none")
		return
	}
	w.line("headers added to a URL, unless the request has its own:")
	for _, h := range all {
		w.line("  %s: %s", inline(h.Name), inline(h.Value))
	}
}

func (w *writer) rules(all []proxy.Rule) {
	if len(all) == 0 {
		w.line("rules of the proxy: none")
	}
	for _, r := range all {
		w.line("rule %s", rule(&r))
	}
}

// rule writes a rule in words.
func rule(r *proxy.Rule) string {
	part := map[string]string{"line": "the start line", "body": "the body", "header": "the header " + Argument(r.Name)}[r.Part]
	find := Argument(r.Find)
	if r.Regexp {
		find = "what matches " + find
	}
	what := ""
	switch {
	case r.Action == "add" && r.Part == "header":
		what = part + " with " + Argument(r.With)
	case r.Action == "add":
		what = Argument(r.With) + " to " + part
	case r.Find == "" && r.Action == "remove":
		what = part
	case r.Find == "":
		what = "the value of " + part + " with " + Argument(r.With)
	case r.Action == "remove" && r.Part == "header":
		what = part + " when it has " + find
	case r.Action == "remove":
		what = find + " from " + part
	default:
		what = find + " with " + Argument(r.With) + " in " + part
	}
	line := fmt.Sprintf("%s: on a %s, %s %s", r.ID, r.On, r.Action, what)
	for _, c := range []struct{ name, value string }{{"host", r.If.Host}, {"method", r.If.Method}, {"path", r.If.Path}, {"status", r.If.Status}, {"type", r.If.Type}} {
		if c.value != "" {
			line += fmt.Sprintf(", if %s %s", c.name, Argument(c.value))
		}
	}
	return line
}

func (w *writer) kept(connections int) {
	if connections > 0 {
		w.line("%d connections of the browser are older than a change, and keep what was in force: restart the browser for all to follow", connections)
	}
}
