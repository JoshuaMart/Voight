package compare

import (
	"bytes"
	"fmt"
	"math/rand/v2"
	"strings"
	"testing"
)

func same(value []byte) []byte { return value }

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
		{"", `{"a":1,"a":2}`, `{"a":1,"a":3,"a":4}`, `json|a: -2 +3|a: +4`},
		{"", `{"a":1.0}`, `{"a":1}`, `json|a: -1.0 +1`},
		{"", `{"a":1}`, `[1]`, `json|$: -{"a":1} +[1]`},
		{"", `{"a b":{"c.d":1}}`, `{"a b":{"c.d":2}}`, `json|["a b"]["c.d"]: -1 +2`},
		{"", "a\nb\nc\nd\ne", "a\nB\nc\ne\nf", "lines|line 2: -b +B|line 4: -d|before line 6: +f"},
		{"", "a\nb\nc\nd", "1\n2\n3\n4", "unlike"},
		{"", "a\nb\nc\nd", "1\nb\n3\n4", "lines|line 1: -a +1|lines 3 to 4: -c\nd +3\n4"},
		{"", "a\nb", "a\nx\ny\nb", "lines|before line 2: +x\ny"},
		{"text/html", "<p class=a>Hello  <b>Bob</b></p><script>1</script>", "<p>Hello <b>Eve</b></p><script>2</script>", "text|line 2: -Bob +Eve"},
		{"text/html", "<p class=a>Hello</p>", "<p class=b>Hello</p>", "markup|line 1: -<p class=a>Hello</p> +<p class=b>Hello</p>"},
		{"", "\x00a", "\x00b", "bytes"},
		{"", long + "x", long + "y", "lines|line 1: -..." + long[:30] + "x +..." + long[:30] + "y"},
		{"", "", long, "lines|line 1: - +" + long[:160] + "...(140 more bytes)"},
	} {
		if got := describe(Bodies(Body{[]byte(test.a), test.kind}, Body{[]byte(test.b), test.kind}, same)); got != test.want {
			t.Errorf("%q and %q:\ngot  %s\nwant %s", test.a, test.b, got, test.want)
		}
	}
}

func TestNoise(t *testing.T) {
	compare := func(a, b string) Result { return Bodies(Body{Content: []byte(a)}, Body{Content: []byte(b)}, same) }
	r, masked := compare(`{"time":1,"user":{"id":1,"token":"a"}}`, `{"time":3,"user":{"id":2,"token":"c"}}`).
		Without(compare(`{"time":1,"user":{"id":1,"token":"a"}}`, `{"time":2,"user":{"id":1,"token":"b"}}`))
	if got := describe(r); got != "json|user.id: -1 +2" || fmt.Sprint(masked) != "[time user.token]" {
		t.Errorf("got %s, %v", got, masked)
	}
	r, masked = compare("a\ntoken 1\nb\nc", "a\ntoken 3\nb\nd").Without(compare("a\ntoken 1\nb\nc", "a\ntoken 2\nb\nc"))
	if got := describe(r); got != "lines|line 4: -c +d" || fmt.Sprint(masked) != "[line 2]" {
		t.Errorf("got %s, %v", got, masked)
	}
	// An error page in place of a document: nothing says what is noise in it.
	if r, masked = compare(`{"a":1}`, "error").Without(compare(`{"a":1}`, `{"a":2}`)); len(r.Differences) != 1 || masked != nil {
		t.Errorf("got %s, %v", describe(r), masked)
	}
}

// Values are hidden before they are cut.
func TestMasked(t *testing.T) {
	secret := strings.Repeat("s", 50)
	mask := func(value []byte) []byte { return bytes.ReplaceAll(value, []byte(secret), []byte("[hidden]")) }
	a, b := strings.Repeat("x", 130)+secret, strings.Repeat("x", 130)+secret+"y"
	for _, format := range []string{`{"a":"%s"}`, "%s", "<p>%s</p>"} {
		got := describe(Bodies(Body{fmt.Appendf(nil, format, a), "text/html"}, Body{fmt.Appendf(nil, format, b), "text/html"}, mask))
		if strings.Contains(got, "sss") || !strings.Contains(got, "[hidden]y") {
			t.Errorf("got %s", got)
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
