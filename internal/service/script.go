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
	// before and after are true when the script puts a value there that is not in text.
	before, after bool
	// lead are the variables before the text, with a + between two: BASE + API + "users/".
	// One that is no plain name is empty.
	lead string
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
	// names are the variables that hold a part of an address, the bases included.
	names map[string]string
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
	// aroundLater is what is read after it to find a call that has its variable.
	aroundLater = 300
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

	called   = regexp.MustCompile(`(?i)\.(get|post|put|patch|delete|head)\s*\(\s*` + base)
	openedAs = regexp.MustCompile(`(?i)\.open\s*\(\s*["'](get|post|put|patch|delete|head|options)["']\s*,\s*` + base)
	fetched  = regexp.MustCompile(`\b(?:fetch|axios|ajax|request)\s*\(\s*` + base)
	option   = regexp.MustCompile(`(?i)\b(?:url|uri|endpoint|action)["']?\s*[:=]\s*` + base)
	// loads is a call that runs another script.
	loads = regexp.MustCompile(`(?:\bnew\s+(?:Shared)?Worker|\bimportScripts|\bserviceWorker\.register)\s*\(\s*(?:new\s+URL\s*\(\s*)?` + base)
	// opens is a call, or a value, that sends the browser somewhere.
	opens     = regexp.MustCompile(`(?:\bwindow\.open\s*\(|\blocation\.(?:assign|replace)\s*\(|\blocation(?:\.href)?\s*=)\s*` + base)
	methodFor = regexp.MustCompile(`(?i)\b(?:method|type)["']?\s*:\s*["'](get|post|put|patch|delete|head|options)["']`)
	joined    = regexp.MustCompile(`(?:\+|\.concat\([^()]*,)\s*$`)
	joins     = regexp.MustCompile(`^\s*(?:\+[^+]|\.concat\()`)
	inserted  = regexp.MustCompile(`\$\{[^{}]*\}`)

	// inConcat is before a text that concat adds, and leads are the variables before one.
	inConcat = regexp.MustCompile(`\.concat\((?:[^()]*,)?\s*$`)
	leads    = regexp.MustCompile(`(?:[\w$.]+\s*\+\s*)+$`)
	leadOf   = regexp.MustCompile(`(?:^|[^"'\x60])["']{2}\.concat\(\s*([\w$.]+)\s*,\s*$`)

	queryPart = regexp.MustCompile(`^[?&][A-Za-z_][\w.\[\]%-]*=`)
	addedTo   = regexp.MustCompile(`([\w$.\])]+)\s*\+$`)
	argument  = regexp.MustCompile(`\(\s*[\w$.]+\s*\+$`)
	plainName = regexp.MustCompile(`^[A-Za-z_$][\w$]*$`)
	assigned  = regexp.MustCompile(`(?:^|[^\w$.])([A-Za-z_$][\w$]*)\s*=$`)

	// calledWith is a call whose address is a variable: go.post(e, or .open("POST", e.
	calledWith = regexp.MustCompile(`(?i)(?:\.(get|post|put|patch|delete|head)\s*\(|\.open\s*\(\s*["'](get|post|put|patch|delete|head|options)["']\s*,)\s*([\w$]+)\s*[,)]`)
)

// base is what may stand between a call and its address: base + "/users", or
// "".concat(base, "/users").
const base = `(?:(?:(?:[\w$.]+\s*\+\s*)+|["']{2}\.concat\([\w$.]+,)\s*)?$`

var unescapeScript = strings.NewReplacer(`\/`, `/`, `\u002F`, `/`, `\u002f`, `/`, `\u0026`, `&`, `\u003D`, `=`, `\u003d`, `=`)

// readScript finds the addresses that a script has as texts, each one once for a method. It
// does not run nor understand the script: these are likely ones. handler is true for the code
// of an attribute such as onclick.
func readScript(script string, handler bool) (r scriptRead) {
	known, adds, seen := map[mention]bool{}, map[addition]bool{}, 0
	r.bases, r.names = map[string]string{}, map[string]string{}
	used := map[int]bool{} // the texts that a longer one has
	for i := 0; i < len(script); i++ {
		if !isQuote(script[i]) || used[i] {
			continue
		}
		text, end := templateAt(script, i)
		if end < 0 {
			text, end = stringAt(script, i+1)
		}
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
		before := script[max(0, i-aroundCall):i]
		alone := text
		text, end, open, parts := chain(script, end, text, inConcat.MatchString(before))
		after := script[end:min(len(script), end+aroundOptions)]
		if queryPart.MatchString(text) {
			if a, ok := added(text, before); ok && !adds[a] && len(adds) < maxAdded {
				a.after = open
				adds[a] = true
				r.added = append(r.added, a)
			}
			continue
		}
		m, ok := mentioned(text, before, after, handler)
		m.after = m.after || open
		if ends := strings.TrimRight(before, " \t\r\n"); text == alone && !m.after && strings.HasSuffix(ends, "=") && strings.Contains(text, "/") {
			if name := assigned.FindStringSubmatch(ends); name != nil {
				keepBase(r.names, name[1], text)
				if ok {
					keepBase(r.bases, name[1], text)
				}
			}
		}
		if !ok {
			continue
		}
		if m.method == "" {
			m.method = laterMethod(before, script[end:min(len(script), end+aroundLater)])
		}
		if m.before {
			m.lead = leading(before, i > aroundCall)
		}
		for _, at := range parts {
			used[at] = true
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

// laterMethod is that of the call that gets an address put in a variable just before:
// var e = BASE + "users/"; http.post(e). It is empty when no close call has the variable, or
// when that gets another value first.
func laterMethod(before, after string) string {
	if before = strings.TrimRight(before, " \t\r\n"); strings.HasSuffix(before, "+") {
		before = strings.TrimRight(before[:len(before)-len(leads.FindString(before))], " \t\r\n")
	}
	if !strings.HasSuffix(before, "=") || !strings.Contains(after, "(") {
		return ""
	}
	name := assigned.FindStringSubmatch(before)
	if name == nil {
		return ""
	}
	for _, call := range calledWith.FindAllStringSubmatchIndex(after, -1) {
		if after[call[6]:call[7]] != name[1] {
			continue
		}
		for _, one := range assignments.FindAllStringSubmatch(after[:call[0]], -1) {
			if one[1] == name[1] {
				return ""
			}
		}
		if call[2] >= 0 {
			return strings.ToUpper(after[call[2]:call[3]])
		}
		return strings.ToUpper(after[call[4]:call[5]])
	}
	return ""
}

// assignments are the variables that get a value.
var assignments = regexp.MustCompile(`(?:^|[^\w$.])([A-Za-z_$][\w$]*)\s*=(?:[^=]|$)`)

// keepBase keeps the address of a variable, or that it has several.
func keepBase(bases map[string]string, name, address string) {
	if former, known := bases[name]; known && former != address {
		bases[name] = ""
	} else if known || len(bases) < maxAdded {
		bases[name] = address
	}
}

// added tells a query that is added to something.
func added(text, before string) (a addition, ok bool) {
	before = strings.TrimRight(before, " \t\r\n")
	if !strings.HasSuffix(before, "+") {
		return a, false
	}
	to := addedTo.FindStringSubmatch(before)
	if to == nil {
		return a, false
	}
	a = addition{text: text, called: argument.MatchString(before)}
	if plainName.MatchString(to[1]) {
		a.name = to[1]
	}
	return a, true
}

// leading names the variables before a text, as in [mention]. cut is true when before is not
// all that comes before it.
func leading(before string, cut bool) string {
	if one := leadOf.FindStringSubmatch(before); one != nil {
		return plainOnly(one[1])
	}
	run := leads.FindString(before)
	if run == "" {
		return ""
	}
	names := strings.Split(strings.TrimRight(run, "+ \t\r\n"), "+")
	for i := range names {
		names[i] = plainOnly(strings.TrimSpace(names[i]))
	}
	if rest := strings.TrimRight(before[:len(before)-len(run)], " \t\r\n"); rest == "" && cut || strings.HasSuffix(rest, "+") {
		names = append([]string{""}, names...) // something comes before
	}
	return strings.Join(names, "+")
}

func plainOnly(name string) string {
	if plainName.MatchString(name) {
		return name
	}
	return ""
}

const (
	// maxParts and maxJoined bound a text in several parts, and maxOperand what is between
	// two of them.
	maxParts   = 40
	maxJoined  = 600
	maxOperand = 120
	// aValue takes the place of what a script adds and that is no text.
	aValue = "${}"
)

// chain reads what a script adds to a text that ends at at: "/a/" + id + "/b?c=" + d, or the
// same with concat, whose arguments it is in when inside is true. open is true when it goes
// on after what is read. parts are where the other texts start.
func chain(script string, at int, text string, inside bool) (whole string, end int, open bool, parts []int) {
	value := func() {
		if !strings.HasSuffix(text, aValue) {
			text += aValue
		}
	}
	for range maxParts {
		if len(text) > maxJoined {
			return text, at, true, parts
		}
		next := skipBlank(script, at)
		rest := script[next:]
		switch {
		case inside && strings.HasPrefix(rest, ")"):
			inside, at = false, next+1
			continue
		case inside && strings.HasPrefix(rest, ","), !inside && strings.HasPrefix(rest, "+") && !strings.HasPrefix(rest, "++") && !strings.HasPrefix(rest, "+="):
			next++
		case !inside && strings.HasPrefix(rest, ".concat("):
			inside, next = true, next+len(".concat(")
		default:
			return text, at, false, parts
		}
		next = skipBlank(script, next)
		if next == len(script) {
			return text, at, true, parts
		}
		if !isQuote(script[next]) {
			if at = operand(script, next); at < 0 {
				return text, next, true, parts
			}
			value()
			continue
		}
		part, stop := literal(script, next)
		if stop < 0 {
			return text, next, true, parts
		}
		parts, at = append(parts, next), stop
		if strings.TrimSpace(part) == "" {
			value() // of a value with a space
			continue
		}
		if ends := endOfAddress(part); ends >= 0 {
			return text + part[:ends], at, false, parts // the rest is no address, such as the end of a tag
		}
		text += part
	}
	return text, at, true, parts
}

func skipBlank(script string, at int) int {
	for at < len(script) && (script[at] == ' ' || script[at] == '\t' || script[at] == '\r' || script[at] == '\n') {
		at++
	}
	return at
}

// operand returns where a variable or a call ends, or -1.
func operand(script string, from int) int {
	at := from
	for at < len(script) && at-from <= maxOperand {
		c := script[at]
		if c == '(' || c == '[' {
			depth := 0
			for ; at < len(script) && at-from <= maxOperand; at++ {
				if c = script[at]; isQuote(c) {
					if stop := endOfLiteral(script, at); stop > 0 {
						at = stop - 1
					}
				} else if c == '(' || c == '[' {
					depth++
				} else if c == ')' || c == ']' {
					if depth--; depth == 0 {
						break
					}
				}
			}
			if at >= len(script) || depth > 0 {
				return -1
			}
			at++
			continue
		}
		if c != '_' && c != '$' && c != '.' && (c < '0' || c > '9') && (c < 'a' || c > 'z') && (c < 'A' || c > 'Z') {
			break
		}
		at++
	}
	if at == from || at-from > maxOperand {
		return -1
	}
	return at
}

// literal returns a text whose first quote is known, and where it ends, or -1.
func literal(script string, from int) (text string, end int) {
	if text, end = templateAt(script, from); end > 0 {
		return inserted.ReplaceAllString(unescapeScript.Replace(text), aValue), end
	}
	if end = endOfLiteral(script, from); end < 0 {
		return "", -1
	}
	if text = script[from+1 : end-1]; strings.Contains(text, `\`) {
		text = unescapeScript.Replace(text)
	}
	if script[from] == '`' {
		text = inserted.ReplaceAllString(text, aValue)
	}
	return text, end
}

func endOfLiteral(script string, from int) int {
	for i := from + 1; i < len(script) && i-from <= maxString; i++ {
		switch script[i] {
		case '\\':
			i++
		case script[from]:
			return i + 1
		}
	}
	return -1
}

// endOfAddress is where a text has a character that no address has, or -1.
func endOfAddress(text string) int {
	for i := 0; i < len(text); i++ {
		if strings.HasPrefix(text[i:], aValue) {
			i += len(aValue) - 1
			continue
		}
		if notInAddress(text[i]) {
			return i
		}
	}
	return -1
}

func isQuote(c byte) bool { return c == '"' || c == '\'' || c == '`' }

// templateAt returns the text of a template that is an address, whose first quote is known,
// and where it ends, or -1. An expression with a quote or a brace, which [inserted] would
// not find, is left out of it: `/a/${b.join("&")}/c`.
func templateAt(script string, from int) (text string, end int) {
	if script[from] != '`' {
		return "", -1
	}
	kept := from + 1 // where what is not in text yet starts
	for i := from + 1; i < len(script) && i-from <= maxString; i++ {
		switch c := script[i]; {
		case c == '`':
			return text + script[kept:i], i + 1
		case c == '$' && i+1 < len(script) && script[i+1] == '{':
			stop, plain := endOfExpression(script, i+2, from+maxString)
			if stop < 0 {
				return "", -1
			}
			if !plain {
				text += script[kept:i] + aValue
				kept = stop
			}
			i = stop - 1
		case c == '\\' && (i+1 == len(script) || script[i+1] != '/' && script[i+1] != 'u'), c != '\\' && notInAddress(c):
			return "", -1
		}
	}
	return "", -1
}

// endOfExpression returns where the expression of a template ends, its brace included, or
// -1. plain is true when it has no quote and no brace.
func endOfExpression(script string, from, most int) (end int, plain bool) {
	depth := 1
	plain = true
	for i := from; i < len(script) && i <= most; i++ {
		switch c := script[i]; {
		case isQuote(c):
			stop := endOfLiteral(script, i)
			if stop < 0 {
				return -1, false
			}
			i, plain = stop-1, false
		case c == '{':
			depth++
			plain = false
		case c == '}':
			if depth--; depth == 0 {
				return i + 1, plain
			}
		}
	}
	return -1, false
}

// notInAddress reports whether no address has a character as it is.
func notInAddress(c byte) bool { return c <= ' ' || strings.IndexByte("<>{}^|\"'`\\", c) >= 0 }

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
func mentioned(text, before, after string, handler bool) (m mention, ok bool) {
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
	call, script := false, false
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
	} else if (last == "(" || last == "+" || last == ",") && (strings.Contains(before, "orker") || strings.Contains(before, "importScripts")) && loads.MatchString(before) {
		m.method, call, script = "GET", true, true
	} else if (strings.Contains(before, "open") || strings.Contains(before, "location")) && opens.MatchString(before) {
		m.method, call = "GET", true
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
		// Else the name of a module, which has no variable part and is in no handler.
		return m, call || dynamic.MatchString(text) || (handler || m.before || m.after || bare != text) && (exposed.MatchString(bare) || handler && isAsset(bare))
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
	return m, script || call && strings.ContainsAny(bare, "/?") && small.MatchString(bare)
}
