package service

import (
	"regexp"
	"slices"
	"strings"
)

// A mention is a text of a script that looks like an address.
type mention struct {
	text   string
	method string // of the call that has it, or empty
	// before and after are true when the script puts a value there: base + "/users/" + id.
	before, after bool
}

// An addition is a query that a script puts after a variable: PAGE + "&c=list".
type addition struct {
	name   string // of the variable, or empty when it is no plain one
	text   string
	after  bool // as for a mention
	called bool // it starts an argument of a call
}

// scriptRead is what a script has.
type scriptRead struct {
	found []mention
	added []addition
	// bases are the variables that hold an address, each with it, or with nothing when it
	// is not always the same.
	bases map[string]string
	left  bool // there was too much to read
}

const (
	// maxAdded bounds the additions of a script, and its bases.
	maxAdded = 500
	// maxStrings bounds the texts of a script that are looked at, and maxString their length.
	maxStrings = 200_000
	maxString  = 300
	// aroundCall is what is read before a text to find the call that has it.
	aroundCall = 80
	// aroundOptions is what is read after it, for the method in its options.
	aroundOptions = 200
)

var (
	// rooted is a path from the root. One letter alone is what is left of a regular
	// expression.
	rooted = regexp.MustCompile(`^/[A-Za-z_$](?:[A-Za-z0-9_$.~%-]|/[A-Za-z0-9_$])`)
	// system are the folders that a program compiled for the browser has names of.
	system = regexp.MustCompile(`^/(?:usr|tmp|dev|proc|etc|home|var|bin|opt|lib|sys|mnt|root)(?:/|$)`)
	// dynamic are the files that a server runs, and exposed those that need a folder or a
	// query to be told from a name with a dot, such as "menu.action".
	dynamic = regexp.MustCompile(`(?i)^[^?#]*[^?#/.]\.(?:php[0-9]?|cgi|jspx?|do|aspx?|asmx|ashx|cfm)(?:[?#;/]|$)`)
	exposed = regexp.MustCompile(`(?i)^[^?#]*[^?#/.]\.(?:action|py|pl|rb|svc|json|xml|html?|txt|csv)(?:[?#;]|$)`)
	// queried is a folder, a name, and a query with a value: code has no text like it.
	queried = regexp.MustCompile(`^[A-Za-z0-9_.~%-]+(?:/[A-Za-z0-9_.~%-]+)+/?\?[A-Za-z_][A-Za-z0-9_.%\[\]-]*=`)
	media   = regexp.MustCompile(`^(?:application|audio|font|image|message|model|multipart|text|video)/[a-z0-9.+-]+(?:[;,]|$)`)
	letters = regexp.MustCompile(`[A-Za-z]{2}`)
	small   = regexp.MustCompile(`[a-z]`)

	called    = regexp.MustCompile(`(?i)\.(get|post|put|patch|delete|head)\s*\(\s*` + base)
	openedAs  = regexp.MustCompile(`(?i)\.open\s*\(\s*["'](get|post|put|patch|delete|head|options)["']\s*,\s*` + base)
	fetched   = regexp.MustCompile(`\b(?:fetch|axios|ajax|request)\s*\(\s*` + base)
	option    = regexp.MustCompile(`(?i)\b(?:url|uri|endpoint|action)["']?\s*[:=]\s*` + base)
	methodFor = regexp.MustCompile(`(?i)\b(?:method|type)["']?\s*:\s*["'](get|post|put|patch|delete|head|options)["']`)
	joined    = regexp.MustCompile(`(?:\+|\.concat\([^()]*,)\s*$`)
	joins     = regexp.MustCompile(`^\s*(?:\+[^+]|\.concat\()`)
	inserted  = regexp.MustCompile(`\$\{[^{}]*\}`)

	queryPart = regexp.MustCompile(`^[?&][A-Za-z_][\w.\[\]%-]*=`)
	addedTo   = regexp.MustCompile(`([\w$.\])]+)\s*\+$`)
	argument  = regexp.MustCompile(`\(\s*[\w$.]+\s*\+$`)
	plainName = regexp.MustCompile(`^[A-Za-z_$][\w$]*$`)
	assigned  = regexp.MustCompile(`(?:^|[^\w$.])([A-Za-z_$][\w$]*)\s*=$`)
)

// base is what may stand between a call and its address: base + "/users", or
// "".concat(base, "/users").
const base = `(?:(?:[\w$.]+\s*\+|["']{2}\.concat\([\w$.]+,)\s*)?$`

var unescapeScript = strings.NewReplacer(`\/`, `/`, `\u002F`, `/`, `\u002f`, `/`, `\u0026`, `&`, `\u003D`, `=`, `\u003d`, `=`)

// readScript finds the addresses that a script has as texts, each one once for a method. It
// does not run nor understand the script: these are likely ones.
func readScript(script string) (r scriptRead) {
	known, adds, seen := map[mention]bool{}, map[addition]bool{}, 0
	r.bases = map[string]string{}
	for i := 0; i < len(script); i++ {
		if !isQuote(script[i]) {
			continue
		}
		text, end := stringAt(script, i+1)
		if end < 0 || !strings.ContainsAny(text, "/?.") && !strings.HasPrefix(text, "&") {
			continue
		}
		if seen++; seen > maxStrings {
			r.left = true
			return r
		}
		if strings.Contains(text, `\`) {
			text = unescapeScript.Replace(text)
		}
		before, after := script[max(0, i-aroundCall):i], script[end:min(len(script), end+aroundOptions)]
		if queryPart.MatchString(text) {
			if a, ok := added(text, before, after); ok && !adds[a] && len(adds) < maxAdded {
				adds[a] = true
				r.added = append(r.added, a)
			}
			continue
		}
		m, ok := mentioned(text, before, after)
		if !ok {
			continue
		}
		if !m.before && !m.after {
			if before = strings.TrimRight(before, " \t\r\n"); strings.HasSuffix(before, "=") {
				if name := assigned.FindStringSubmatch(before); name != nil {
					keepBase(r.bases, name[1], text)
				}
			}
		}
		if !known[m] {
			known[m] = true
			r.found = append(r.found, m)
		}
	}
	// One that a call has says more than the same one alone.
	r.found = slices.DeleteFunc(r.found, func(m mention) bool {
		if m.method != "" {
			return false
		}
		for _, method := range []string{"GET", "POST", "PUT", "PATCH", "DELETE", "HEAD", "OPTIONS"} {
			with := m
			if with.method = method; known[with] {
				return true
			}
		}
		return false
	})
	return r
}

// keepBase keeps the address of a variable, or that it has several.
func keepBase(bases map[string]string, name, address string) {
	if former, known := bases[name]; known && former != address {
		bases[name] = ""
	} else if known || len(bases) < maxAdded {
		bases[name] = address
	}
}

// added tells a query that is added to something.
func added(text, before, after string) (a addition, ok bool) {
	before = strings.TrimRight(before, " \t\r\n")
	if !strings.HasSuffix(before, "+") {
		return a, false
	}
	to := addedTo.FindStringSubmatch(before)
	if to == nil {
		return a, false
	}
	a = addition{text: text, after: joins.MatchString(after), called: argument.MatchString(before)}
	if plainName.MatchString(to[1]) {
		a.name = to[1]
	}
	return a, true
}

func isQuote(c byte) bool { return c == '"' || c == '\'' || c == '`' }

// stringAt returns the text from a quote to the next one, and where it ends after that
// one, or -1 for a text that is no address. The quotes may differ: a script that writes
// HTML has '<a href="/x?id=' + id. Which one opens is not known, since a regular expression
// may have one: the text between two strings is tried too.
func stringAt(script string, from int) (text string, end int) {
	depth := 0 // inside ${}
	for i := from; i < len(script) && i-from <= maxString; i++ {
		switch c := script[i]; {
		case isQuote(c):
			return script[from:i], i + 1
		case c == '\\':
			if i+1 < len(script) && isQuote(script[i+1]) {
				return script[from:i], i + 2
			}
			if i+1 == len(script) || script[i+1] != '/' && script[i+1] != 'u' {
				return "", -1
			}
		case c == '$' && i+1 < len(script) && script[i+1] == '{':
			depth++
			i++
		case c == '}' && depth > 0:
			depth--
		case depth > 0 && c != '\n':
		case c <= ' ', c == '<', c == '>', c == '{', c == '}', c == '^', c == '|':
			return "", -1
		}
	}
	return "", -1
}

// mentioned tells an address from any other text, by its form and by what is around it.
func mentioned(text, before, after string) (m mention, ok bool) {
	// A look at the closest character spares most of the expressions: there may be as many
	// texts as the target wants.
	before = strings.TrimRight(before, " \t\r\n")
	last := ""
	if before != "" {
		last = before[len(before)-1:]
	}
	next := strings.TrimLeft(after[:min(len(after), 10)], " \t\r\n")
	m.before = last == "+" || last == "," && joined.MatchString(before)
	m.after = (strings.HasPrefix(next, "+") || strings.HasPrefix(next, ".")) && joins.MatchString(after)
	bare := text
	if strings.Contains(text, "${") {
		if at := inserted.FindStringIndex(text); at != nil && at[0] == 0 {
			text, m.before = text[at[1]:], true // `${base}/users`
		}
		bare = inserted.ReplaceAllString(text, "0")
	}
	call := false
	if last == "" || !strings.Contains("(,:=+", last) {
		// no call has it
	} else if one := called.FindStringSubmatch(before); one != nil {
		m.method, call = strings.ToUpper(one[1]), true
	} else if one := openedAs.FindStringSubmatch(before); one != nil {
		m.method, call = strings.ToUpper(one[1]), true
	} else if fetch := fetched.MatchString(before); fetch || option.MatchString(before) {
		call = true
		rest, _, _ := strings.Cut(after, ";")
		if one := methodFor.FindStringSubmatch(rest); one != nil {
			m.method = strings.ToUpper(one[1])
		} else if one := methodFor.FindStringSubmatch(before); one != nil {
			m.method = strings.ToUpper(one[1])
		} else if fetch {
			m.method = "GET"
		}
	}
	m.text = text
	switch {
	case !strings.HasPrefix(text, "/") && !letters.MatchString(bare), media.MatchString(bare), strings.Contains(text, "www.w3.org/"):
		return m, false
	case strings.HasPrefix(text, "http://"), strings.HasPrefix(text, "https://"), strings.HasPrefix(text, "//"):
		_, host, _ := strings.Cut(text, "//")
		host, _, _ = strings.Cut(host, "/")
		m.before = false
		return m, strings.Contains(host, ".") || strings.HasPrefix(host, "localhost")
	case strings.HasPrefix(text, "/"):
		return m, rooted.MatchString(text) && !system.MatchString(text)
	case strings.HasPrefix(text, "./"), strings.HasPrefix(text, "../"):
		return m, call || dynamic.MatchString(text) // else the name of a module
	case strings.ContainsAny(bare, ":,()*@;[]\"") && !strings.Contains(bare, "?"), strings.HasPrefix(text, "?"), strings.HasPrefix(text, "#"), strings.HasPrefix(text, "."):
		return m, false
	case strings.Contains(strings.SplitN(bare, "?", 2)[0], ":"):
		return m, false // another scheme
	case dynamic.MatchString(bare), queried.MatchString(bare):
		return m, true
	case exposed.MatchString(bare):
		return m, call || strings.ContainsAny(bare, "/?")
	}
	// Else only the call tells it. A name such as LAYERS/ADD is an action.
	return m, call && strings.ContainsAny(bare, "/?") && small.MatchString(bare)
}
