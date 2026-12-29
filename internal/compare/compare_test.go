package compare

import (
	"bytes"
	"fmt"
	"math/rand/v2"
	"strings"
	"testing"
	"time"
)

func same(b Body) View {
	return View{Text: func(start, end int) []byte { return b.Content[start:end] }, Hides: func(int, int) bool { return false }}
}

func describe(r Result) string {
	out := r.How
	for _, d := range r.Differences {
		out += "|" + d.Where + ":"
		if d.Before != nil {
			out += " -" + *d.Before
		}
		if d.After != nil {
			out += " +" + *d.After
		}
	}
	return out
}

func TestBodies(t *testing.T) {
	long := strings.Repeat("a", 300)
	for _, test := range []struct{ kind, a, b, want string }{
		{"", "same", "same", "bytes"},
		{"", `{"a":1,"b":[1,2],"c":{"d":"x"},"e":0}`, `{"a": 1,"b":[1,3,4],"c":{"d":"y"},"f":null}`, `json|b[1]: -2 +3|b[2]: +4|c.d: -"x" +"y"|e: -0|f: +null`},
		{"", `[{"i":1},{"i":2},{"i":3}]`, `[{"i":0},{"i":1}, {"i":2},{"i":3}]`, `json|[0]: +{"i":0}`},
		{"", `[{"i": 1},{"s":"a b"}]`, `[0,{"i":1}, {"s":"a b" }]`, `json|[0]: +0`},
		{"", `{"s":"a b"}`, `{"s":"ab"}`, `json|s: -"a b" +"ab"`},
		{"", `{"a":1,"a":2}`, `{"a":1,"a":3,"a":4}`, `json|a: -2 +3|a: +4`},
		{"", `{"a":1.0}`, `{"a":1}`, `json|a: -1.0 +1`},
		{"", `{"a":1}`, `[1]`, `json|$: -{"a":1} +[1]`},
		{"", `{"a b":{"c.d":1}}`, `{"a b":{"c.d":2}}`, `json|["a b"]["c.d"]: -1 +2`},
		{"", "a\nb\nc\nd\ne", "a\nB\nc\ne\nf", "lines|line 2: -b +B|line 4: -d|before line 6: +f"},
		{"", "a\nb\nc\nd", "1\n2\n3\n4", "unlike"},
		{"", "a\nb\nc\nd", "1\nb\n3\n4", "lines|line 1: -a +1|lines 3 to 4: -c\nd +3\n4"},
		{"", "a\nb", "a\nx\ny\nb", "lines|before line 2: +x\ny"},
		{"text/html", "<p class=a>Hello  <b>Bob</b></p><script>1</script>", "<p>Hello <b>Eve</b></p><script>2</script>", "text|line 2: -Bob +Eve|markup line 1: -<p class=a> +<p>|markup line 1: -1 +2"},
		{"text/html", "<style>1</style><script>1</script><p>Bob</p>", "<style>2</style><script>2</script><p>Eve</p>", "text|line 1: -Bob +Eve|markup line 1: -1 +2|markup line 1: -1 +2"},
		{"text/html", "<p class=a>Hello</p>", "<p class=b>Hello</p>", "markup|markup line 1: -<p class=a> +<p class=b>"},
		{"text/html", "<p>1</p>\n<a\nhref=x>\n<script>\na()\n\nb('1')\n</script><!--1-->", "<p>2</p>\n<a\nhref=y>\n<script>\na()\n\nb('2')\n</script><!--2-->", "text|line 1: -1 +2|markup line 2: -<a\nhref=x> +<a\nhref=y>|markup line 7: -b('1') +b('2')|markup line 8: -<!--1--> +<!--2-->"},
		{"text/html", "<p>1</p>", "<p>1</p><b>", "markup|after markup line 1: +<b>"},
		{"text/html", "<p>1</p><i title=\"a", "<p>1</p><i title=\"b", "markup|markup line 1: -<i title=\"a +<i title=\"b"},
		{"text/html", "", "<b>", "markup|after markup line 1: +<b>"},
		{"text/html", "<p>a &lt; b</p>", "<p>a &#60; b</p>", "markup|line 1: -<p>a &lt; b</p> +<p>a &#60; b</p>"},
		{"", "\x00a", "\x00b", "bytes"},
		{"", long + "x", long + "y", "lines|line 1: -..." + long[:30] + "x +..." + long[:30] + "y"},
		{"", "", long, "lines|line 1: - +" + long[:160] + "...(140 more bytes)"},
		{"", "a\nb", "a\n" + long + "\nb", "lines|before line 2: +" + long[:160] + "...(140 more bytes)"},
		{"", "a\n" + long + "\nb", "a\nb", "lines|line 2: -" + long[:160] + "...(140 more bytes)"},
		// Never in the middle of a character.
		{"", "", "x" + strings.Repeat("é", 100), "lines|line 1: - +x" + strings.Repeat("é", 79) + "...(42 more bytes)"},
		{"", strings.Repeat("é", 100) + "xy", strings.Repeat("é", 100) + "xz", "lines|line 1: -..." + strings.Repeat("é", 15) + "xy +..." + strings.Repeat("é", 15) + "xz"},
	} {
		if got := describe(Bodies(Body{Content: []byte(test.a), Type: test.kind}, Body{Content: []byte(test.b), Type: test.kind}, same)); got != test.want {
			t.Errorf("%q and %q:\ngot  %s\nwant %s", test.a, test.b, got, test.want)
		}
	}
}

// Only what changes by itself is left out, and not what is around it.
func TestNoise(t *testing.T) {
	for name, test := range map[string]struct{ original, again, other, want, masked string }{
		"values beside":      {`{"time":1,"user":{"id":1,"token":"a"}}`, `{"time":2,"user":{"id":1,"token":"b"}}`, `{"time":3,"user":{"id":2,"token":"c"}}`, "json|user.id: -1 +2", "[time user.token]"},
		"error page once":    {`{"a":1}`, "error", `{"a":2}`, "json|a: -1 +2", "[]"}, // nothing says what is noise in a document
		"parent replaced":    {`{"data":{"ts":1,"iban":"x"}}`, `{"data":{"ts":2,"iban":"x"}}`, `{"data":null}`, `json|data: -{"ts":1,"iban":"x"} +null`, "[]"},
		"parent removed":     {`{"data":{"ts":1},"a":1}`, `{"data":{"ts":2},"a":1}`, `{"a":1}`, `json|data: -{"ts":1}`, "[]"},
		"noise removed":      {`{"token":"a","b":1}`, `{"token":"b","b":1}`, `{"b":1}`, `json|token: -"a"`, "[]"},
		"inside noise":       {`{"a":{"b":1}}`, `{"a":3}`, `{"a":{"b":2}}`, "json", "[a.b]"},
		"line beside":        {"a\nb\nc\ntime 1\nstatus ok\nd", "a\nb\nc\ntime 2\nstatus ok\nd", "a\nb\nc\ntime 3\nstatus bad\nd", "lines|line 5: -status ok +status bad", "[line 4]"},
		"line in the middle": {"a\nb\nc\nd\ne\nf\ng", "a\nb\nc\nD\ne\nf\ng", "a\nb\n1\n2\n3\nf\ng", "lines|line 3: -c +1|line 5: -e +3", "[line 4]"},
		"line after":         {"a\nb\nc\ntime 1\nd\ne\nf", "a\nb\nc\ntime 2\nd\ne\nf", "a\nb\nc\ntime 1\nnew\nd\ne\nf", "lines|before line 5: +new", "[]"},
		"line added beside":  {"a\nb\nc\ntime 1\nd\ne\nf", "a\nb\nc\ntime 2\nd\ne\nf", "a\nb\nc\ntime 3\nadmin\nd\ne\nf", "lines|line 4: -time 1 +time 3\nadmin", "[]"},
		"line removed":       {"a\nb\nc\ntime 1\nd\ne\nf", "a\nb\nc\ntime 2\nd\ne\nf", "a\nb\nc\nd\ne\nf", "lines|line 4: -time 1", "[]"},
		"list that varies":   {"a\nb\nc\nx\nd\ne\nf", "a\nb\nc\ny\nz\nd\ne\nf", "a\nb\nc\nv\nw\nu\nd\ne\nf", "lines", "[line 4]"},
		"list elsewhere":     {"a\nb\nx\nc\nd\ne", "a\nb\ny\nz\nc\nd\ne", "a\nb\nx\nc\ne", "lines|line 5: -d", "[]"},
		"gone, or changed":   {"a\nb\nx\nc\nd", "a\nb\nc\nd", "a\nb\nX\nc\nd", "lines|line 3: -x +X", "[]"},
		"gone, or replaced":  {"a\nb\nx\ny\nc\nd", "a\nb\nc\nd", "a\nb\nz\nc\nd", "lines|lines 3 to 4: -x\ny +z", "[]"},
	} {
		compare := func(a, b string) Result { return Bodies(Body{Content: []byte(a)}, Body{Content: []byte(b)}, same) }
		r, masked := compare(test.original, test.other).Without(compare(test.original, test.again))
		if got := describe(r); got != test.want || fmt.Sprint(masked) != test.masked {
			t.Errorf("%s: got %s, %v, want %s, %s", name, got, masked, test.want, test.masked)
		}
	}
}

// The markup that changes by itself is left out as the text is, whatever the text does.
func TestNoiseInAPage(t *testing.T) {
	page := func(date, token, role string) Body {
		return Body{Type: "text/html", Content: fmt.Appendf(nil, "<h1>Shop</h1>\n<input name=csrf value=%s>\n<p>%s</p>\n<i class=%s>x</i>", token, date, role)}
	}
	noise := Bodies(page("mon", "a1", "user"), page("mon", "b2", "user"), same)
	for _, test := range []struct {
		other        Body
		want, masked string
	}{
		{page("mon", "c3", "admin"), "markup|markup line 4: -<i class=user> +<i class=admin>", "[markup line 2]"},
		{page("tue", "c3", "user"), "text|line 2: -mon +tue", "[markup line 2]"},
		{page("mon", "c3", "user"), "markup", "[markup line 2]"},
	} {
		r, masked := Bodies(page("mon", "a1", "user"), test.other, same).Without(noise)
		if got := describe(r); got != test.want || fmt.Sprint(masked) != test.masked {
			t.Errorf("got %s, %v, want %s, %s", got, masked, test.want, test.masked)
		}
	}
}

func TestNumbers(t *testing.T) {
	for _, test := range []struct{ a, b, numbers, rest string }{
		{"a 1\nb 1.5e-45\nc 3", "a 22\nb  -7\nd 4", "lines|line 1: -a 1 +a 22|line 2: -b 1.5e-45 +b  -7", "lines|line 3: -c 3 +d 4"},
		{"on 12/28/2026", "on 1/2/2027", "lines|line 1: -on 12/28/2026 +on 1/2/2027", "lines"},
		{"a\nb", "a\n1\nb", "lines", "lines|before line 2: +1"},
		{"token f61", "token f82", "lines", "lines|line 1: -token f61 +token f82"},
		{"took 12ms", "took 104ms", "lines|line 1: -took 12ms +took 104ms", "lines"},
		{`{"n":1,"s":"ok","gone":2}`, `{"n":2,"s":"no"}`, "json|n: -1 +2", `json|s: -"ok" +"no"|gone: -2`},
	} {
		numbers, rest := Bodies(Body{Content: []byte(test.a)}, Body{Content: []byte(test.b)}, same).Numbers()
		if got, others := describe(numbers), describe(rest); got != test.numbers || others != test.rest {
			t.Errorf("got %s and %s, want %s and %s", got, others, test.numbers, test.rest)
		}
	}
	// A long value is read whole, and not as it is shown.
	long := strings.Repeat("x", 300)
	numbers, _ := Bodies(Body{Content: []byte(`{"a":"1` + long + `a"}`)}, Body{Content: []byte(`{"a":"2` + long + `b"}`)}, same).Numbers()
	if len(numbers.Differences) != 0 {
		t.Errorf("got %s", describe(numbers))
	}
}

// Values are hidden before they are cut.
func TestMasked(t *testing.T) {
	secret := strings.Repeat("s", 50)
	mask := func(b Body) View {
		v := same(b)
		v.Text = func(start, end int) []byte {
			return bytes.ReplaceAll(b.Content[start:end], []byte(secret), []byte("[hidden]"))
		}
		return v
	}
	a, b := strings.Repeat("x", 130)+secret, strings.Repeat("x", 130)+secret+"y"
	for _, format := range []string{`{"a":"%s"}`, "%s", "<p>%s</p>"} {
		got := describe(Bodies(Body{Content: fmt.Appendf(nil, format, a), Type: "text/html"}, Body{Content: fmt.Appendf(nil, format, b), Type: "text/html"}, mask))
		if strings.Contains(got, "sss") || !strings.Contains(got, "[hidden]y") {
			t.Errorf("got %s", got)
		}
	}
}

// A secret that covers several values is found in none of them: the object that has them
// is one difference, as the reader sees it.
func TestSecretOverSeveralValues(t *testing.T) {
	const secret = `"a":"one","b":"two"`
	mask := func(b Body) View {
		from := bytes.Index(b.Content, []byte(secret))
		return View{
			Text: func(start, end int) []byte {
				return bytes.ReplaceAll(b.Content[start:end], []byte(secret), []byte("[hidden]"))
			},
			Hides: func(start, end int) bool { return from >= 0 && start < end && start < from+len(secret) && from < end },
		}
	}
	with, without := `{"n":1,"o":{`+secret+`}}`, `{"n":2,"o":{"a":"one","b":"six"}}`
	for _, test := range []struct{ a, b, want string }{
		{with, without, `json|n: -1 +2|o: -{[hidden]} +{"a":"one","b":"six"}`},
		{without, with, `json|n: -2 +1|o: -{"a":"one","b":"six"} +{[hidden]}`},
	} {
		if got := describe(Bodies(Body{Content: []byte(test.a)}, Body{Content: []byte(test.b)}, mask)); got != test.want {
			t.Errorf("got %s, want %s", got, test.want)
		}
	}
}

// The hunks turn the first list into the second one.
func TestHunks(t *testing.T) {
	random := func() []string {
		lines := make([]string, rand.IntN(30))
		for i := range lines {
			lines[i] = string(rune('a' + rand.IntN(4)))
		}
		return lines
	}
	for range 5000 {
		a, b := random(), random()
		var out []string
		at := 0
		for _, h := range hunks(a, b) {
			out = append(append(out, a[at:h.a0]...), b[h.b0:h.b1]...)
			at = h.a1
		}
		if out = append(out, a[at:]...); strings.Join(out, "") != strings.Join(b, "") {
			t.Fatalf("%v to %v: got %v", a, b, out)
		}
	}
	// Two pages with nothing in common stay cheap.
	var a, b []string
	for i := range 50_000 {
		a, b = append(a, fmt.Sprint("a", i)), append(b, fmt.Sprint("b", i))
	}
	if all := hunks(a, b); len(all) != 1 {
		t.Errorf("got %d", len(all))
	}
}

// A script that a tool wrote on one line is compared by its parts, with where they are.
func TestLongLines(t *testing.T) {
	var parts strings.Builder
	for i := range 400 {
		fmt.Fprintf(&parts, "a%d=%d;", i, i)
	}
	script := parts.String()
	change := func(pairs ...string) string { return strings.NewReplacer(pairs...).Replace(script) }
	at := func(part string) int { return strings.Index(script, part) + 1 }
	bodies := func(kind, a, b string) Result {
		return Bodies(Body{Content: []byte(a), Type: kind}, Body{Content: []byte(b), Type: kind}, same)
	}
	two := fmt.Sprintf("line 1, byte %d: -a7=7; +a7=8;|before line 1, byte %d: +x();|line 1, byte %d: -a300=300;", at("a7=7;"), at("a100=100;"), at("a300=300;"))
	changed := change("a7=7;", "a7=8;", "a100=100;", "x();a100=100;", "a300=300;", "")
	page := func(script string) string { return "<p>a</p>\n<script>\n" + script + "\n</script>" }
	for _, test := range []struct{ kind, a, b, want string }{
		{"", script, changed, "lines|" + two},
		{"text/html", page(script), page(changed), "markup|" + strings.NewReplacer("before line 1", "before markup line 3", "line 1", "markup line 3").Replace(two)},
		{"", "one\n" + script + "\ntwo", "ONE\n" + change("a7=7;", "a7=8;") + "\ntwo\nthree", fmt.Sprintf("lines|line 1: -one +ONE|line 2, byte %d: -a7=7; +a7=8;|before line 4: +three", at("a7=7;"))},
		{"", script + "\nend", script + "\nmore\nend", "lines|before line 2: +more"},
	} {
		if got := describe(bodies(test.kind, test.a, test.b)); got != test.want {
			t.Errorf("got  %s\nwant %s", got, test.want)
		}
	}
	// Two that have nothing in common are shown from their start, as short ones are.
	if got := bodies("", script, strings.ReplaceAll(strings.ToUpper(script), "=", ":")); len(got.Differences) != 1 || got.Differences[0].Where != "line 1" {
		t.Errorf("got %s", describe(got))
	}

	// What changes by itself leaves out its part, and not the line.
	noise := bodies("", script, change("a7=7;", "a7=token;"))
	left, masked := bodies("", script, change("a7=7;", "a7=other;", "a9=9;", "a9=0;")).Without(noise)
	if got, want := describe(left), fmt.Sprintf("lines|line 1, byte %d: -a9=9; +a9=0;", at("a9=9;")); got != want || len(masked) != 1 {
		t.Errorf("got %s and %v, not %s", got, masked, want)
	}
	// The parts are put back together as they were.
	d := bodies("", script, change("a7=7;a8=8;", "a7=(1,2);")).Differences[0]
	if before, after := d.Sides(); before != "a7=7;a8=8;" || after != "a7=(1,2);" {
		t.Errorf("got %q and %q", before, after)
	}
}

// Two large bodies on one line are compared in a time that nobody notices.
func TestLargeLines(t *testing.T) {
	for name, pair := range map[string][2]string{
		"signs":   {strings.Repeat(";", 5_000_000), strings.Repeat(",", 5_000_000)},
		"moved":   {strings.Repeat("a,b;", 1_000_000), strings.Repeat("b;a,", 1_000_000)},
		"unlike":  {strings.Repeat("a1,b2;c3{", 500_000), strings.Repeat("d4,e5;f6}", 500_000)},
		"no sign": {strings.Repeat("a", 5_000_000), strings.Repeat("a", 4_999_999) + "b"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			start := time.Now()
			Bodies(Body{Content: []byte(pair[0])}, Body{Content: []byte(pair[1])}, same)
			if took := time.Since(start); took > 10*time.Second {
				t.Errorf("it took %s", took)
			}
		})
	}
}
