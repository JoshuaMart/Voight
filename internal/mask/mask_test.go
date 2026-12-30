package mask

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"html"
	"math/rand/v2"
	"net/url"
	"strings"
	"testing"
	"unicode/utf16"
	"unicode/utf8"
)

const secret = `s:Ab+9/x"<é>&=zz%41.QqWw`

// forms gives a value as pages write it, with something around it.
func forms(value string) map[string]string {
	quoted, _ := json.Marshal(value)
	all := map[string]string{
		"raw":          "a " + value + " b",
		"url":          "q=" + url.QueryEscape(value) + "&b",
		"url lower":    "q=" + strings.NewReplacer("%3A", "%3a", "%2B", "%2b", "%2F", "%2f", "%3C", "%3c").Replace(url.QueryEscape(value)) + "&b",
		"plus undone":  "q=" + strings.ReplaceAll(value, "+", " ") + "&b",
		"path":         "/x/" + url.PathEscape(value) + "/y",
		"json":         `{"a":` + string(quoted) + `}`,
		"json slash":   `{"a":` + strings.ReplaceAll(string(quoted), "/", `\/`) + `}`,
		"html":         "<p>" + html.EscapeString(value) + "</p>",
		"html numbers": "<p>" + strings.NewReplacer("+", "&#43;", "/", "&#x2F;", "=", "&#61;").Replace(html.EscapeString(value)) + "</p>",
		"every byte":   "x=" + percent(value),
	}
	ascii := string(quoted)
	for _, r := range value {
		if high, low := utf16.EncodeRune(r); high != utf8.RuneError {
			ascii = strings.ReplaceAll(ascii, string(r), fmt.Sprintf(`\u%04x\u%04x`, high, low))
		}
	}
	all["json ascii"] = `{"a":` + ascii + `}`
	twice, _ := json.Marshal(string(quoted))
	all["json in json"] = `{"a":` + string(twice) + `}`
	thrice, _ := json.Marshal(string(twice))
	all["json in json in json"] = `{"a":` + string(thrice) + `}`
	all["url in a url"] = "n=" + url.QueryEscape("/?n="+url.QueryEscape(value))
	all["url in a url in a page"] = strings.ReplaceAll("q="+url.QueryEscape(url.QueryEscape(value)), "%", "&#37;")
	for before := range 4 {
		text := strings.Repeat("k", before) + value + "tail"
		all[fmt.Sprint("base64 after ", before)] = "t=" + base64.StdEncoding.EncodeToString([]byte(text))
		all[fmt.Sprint("base64 url after ", before)] = "t=" + base64.RawURLEncoding.EncodeToString([]byte(text))
		all[fmt.Sprint("base64 in a URL after ", before)] = "t=" + url.QueryEscape(base64.StdEncoding.EncodeToString([]byte(text)))
	}
	return all
}

func percent(value string) string {
	var b strings.Builder
	for _, c := range []byte(value) {
		fmt.Fprintf(&b, "%%%02x", c)
	}
	return b.String()
}

func TestForms(t *testing.T) {
	for _, value := range []string{secret, "0123456789abcdef", "secret", "sixsix+/", "a key with+blanks", "smile 😀 key", strings.Repeat("Zx9_", 1000)} {
		x := New()
		x.Header("Cookie", "theme=dark; session="+value)
		for name, text := range forms(value) {
			got := string(x.Mask([]byte(text), false).Bytes)
			if !strings.Contains(got, "[secret:cookie.session]") {
				t.Errorf("%s: %.80q is not masked: %.200q", name, value, got)
			}
			if left := strings.Replace(got, "[secret:cookie.session]", "", 1); len(left) > 20 {
				t.Errorf("%s: %.200q is left", name, left)
			}
		}
	}
}

// The characters of a base64 text that have a bit of the secret go, and no other.
func TestBase64Edges(t *testing.T) {
	for _, value := range []string{"0123456789abcde", "0123456789abcdef", "0123456789abcdefg"} {
		x := New()
		x.Add("a", value)
		for before := range 6 {
			text := base64.StdEncoding.EncodeToString([]byte("kkkkkk"[:before] + value + "tail"))
			want := text[:before*8/6] + "[secret:a]" + text[((before+len(value))*8+5)/6:]
			if got := x.String(text); got != want {
				t.Errorf("%s after %d: got %s, want %s", value, before, got, want)
			}
		}
	}
}

// A secret is found at any place, at the very end of a text of any length too.
func TestAnyPlace(t *testing.T) {
	x := New()
	x.Add("a", "0123456789abcdef")
	for before := range 200 {
		around := strings.Repeat("-", before)
		if got := x.String(around + "0123456789abcdef"); got != around+"[secret:a]" {
			t.Errorf("after %d: got %q", before, got)
		}
	}
}

func TestWhatIsLearned(t *testing.T) {
	for head, want := range map[string]string{
		"GET / HTTP/1.1\r\ncookie : a=first-one; b=\"second-one\"; c=short\r\n\r\n": "first-one [secret:cookie.a]|second-one [secret:cookie.b]|short short",
		"HTTP/1.1 200 OK\nSet-Cookie: id=value-here; Path=/other-one\n\n":           "value-here [secret:cookie.id]|/other-one /other-one",
		"Authorization: Bearer abc.def.ghi\r\n":                                     "abc.def.ghi [secret:authorization]|Bearer Bearer",
		"AUTHORIZATION: just-a-key\r\n":                                             "just-a-key [secret:authorization]",
		"Proxy-Authorization: Basic YWxpY2U6aHVudGVyMjI=\r\n":                       "YWxpY2U6aHVudGVyMjI= [secret:proxy-authorization]|hunter22 [secret:proxy-authorization.password]|alice:hunter22 [secret:proxy-authorization]",
		"Cookie: a=folded\r\n b; c=on-the-next\r\nX: other-value\r\n":               "on-the-next [secret:cookie.c]|other-value other-value",
		"Cookie: just-a-value\r\n":                                                  "just-a-value [secret:cookie]",
		"Set-Cookie: e\x1b]v\r=stolen-value\r\n":                                    "=stolen-value =stolen-value",
		"Set-Cookie: e v]l=stolen-value\r\n":                                        "stolen-value [secret:cookie.e_v_l]",
		"Cookie: a=s%3Aencoded%2Bvalue\r\n":                                         "s:encoded+value [secret:cookie.a]|s%253Aencoded%252Bvalue [secret:cookie.a]",
		"Set-Cookie: HttpOnly;Secure\r\n":                                           "HttpOnly HttpOnly|Secure Secure",
		"Set-Cookie: httponly\r\nSet-Cookie: a=value-here; HttpOnly\r\n":            "HttpOnly HttpOnly|value-here [secret:cookie.a]",
		"Set-Cookie: just-a-value; HttpOnly\r\n":                                    "just-a-value [secret:cookie]",
		"Cookie: a={{e1.cookie.a}}\r\n":                                             "{{e1.cookie.a}} {{e1.cookie.a}}",
	} {
		x := New()
		x.Head([]byte(head))
		for pair := range strings.SplitSeq(want, "|") {
			value, masked, _ := strings.Cut(pair, " ")
			if got := x.String(value); got != masked {
				t.Errorf("%q: %q gives %q, want %q", head, value, got, masked)
			}
		}
	}
	// A text shows a head, or talks about one.
	x := New()
	x.Content([]byte("GET / HTTP/1.1\r\nCookie: a=captured-one\r\nAuthorization: Bearer captured-two\r\n\r\nCookie: what we do with them\nAuthorization: we ask for a password\n"))
	if got := x.String("captured-one captured-two we do with them ask for a password"); got != "[secret:cookie.a] [secret:authorization] we do with them ask for a password" {
		t.Errorf("got %q", got)
	}
}

func TestLabels(t *testing.T) {
	x := New()
	for _, value := range []string{"first-one", "second-one", "first-one", "first-one-longer"} {
		x.Header("Cookie", "session="+value)
	}
	if got := x.String("first-one second-one first-one-longer"); got != "[secret:cookie.session] [secret:cookie.session#2] [secret:cookie.session#3]" {
		t.Errorf("got %q", got)
	}
	// Two that overlap leave nothing of either.
	x.Add("a", "abcdefghij")
	x.Add("b", "fghijklmnopqrst")
	if got := x.String("-abcdefghijklmnopqrst-"); got != "-[secret:b]-" {
		t.Errorf("got %q", got)
	}
	var none *Index
	none.Head([]byte("Cookie: a=whatever\r\n"))
	if text := none.Mask([]byte("whatever"), true); string(text.Bytes) != "whatever" || text.Changed() || !none.Empty() || none.String("whatever") != "whatever" {
		t.Error("a nil index does something")
	}
}

// What is around a secret that was escaped twice stays, byte for byte.
func TestLayers(t *testing.T) {
	x := New()
	x.Add("a", "abc/de+gh")
	for text, want := range map[string]string{
		`%2541bc%252Fde%252Bgh %252F`:         `%2541bc%252Fde%252Bgh %252F`,
		`%2561bc%252Fde%252Bgh%252F`:          `[secret:a]%252F`,
		`\\/abc\\/de\\u002bgh\\/`:             `\\/[secret:a]\\/`,
		`x%2526abc%25252Fde%25252Bgh%2526y=1`: `x%2526[secret:a]%2526y=1`,
		`abc%252525252Fde`:                    `abc%252525252Fde`,
		`%61bc%2fde%2bgh abc/de+gh`:           `[secret:a] [secret:a]`,
	} {
		if got := x.String(text); got != want {
			t.Errorf("%s: got %s, want %s", text, got, want)
		}
	}
}

func TestCutEnd(t *testing.T) {
	x := New()
	x.Add("a", "0123456789abcdef")
	for size := MinLength; size < 16; size++ {
		text := "body 0123456789abcdef"[:5+size]
		if got := string(x.Mask([]byte(text), true).Bytes); got != "body [secret:cut]" {
			t.Errorf("got %q", got)
		}
		if got := string(x.Mask([]byte(text), false).Bytes); got != text {
			t.Errorf("whole: got %q", got)
		}
	}
	for _, text := range []string{"%30%31%32%33%34%35", "%30%31%32%33%34%35%36%37%38", `\u003012345`, "MDEyMz", "MDEyMzQ1Njc4"} {
		if got := string(x.Mask([]byte(text), true).Bytes); got != "[secret:cut]" {
			t.Errorf("%s: got %q", text, got)
		}
	}
}

func TestOffsets(t *testing.T) {
	x := New()
	x.Add("a", "abc/defgh")
	real := []byte(`one abc/defgh two abc\/defgh three %61bc%2fdefgh four`)
	text := x.Mask(real, false)
	if string(text.Bytes) != "one [secret:a] two [secret:a] three [secret:a] four" {
		t.Fatalf("got %q", text.Bytes)
	}
	for _, word := range []string{"one", "two", "three", "four"} {
		if got, want := text.Offset(bytes.Index(real, []byte(word))), bytes.Index(text.Bytes, []byte(word)); got != want {
			t.Errorf("%s: got %d, want %d", word, got, want)
		}
	}
	if text.Offset(8) != 4 || text.Offset(len(real)) != len(text.Bytes) || !text.Hides(0, 5) || text.Hides(0, 4) {
		t.Error("the places inside a secret are wrong")
	}
	// The pieces of a path that has a secret with a slash.
	for _, part := range []struct {
		start, end int
		want       string
	}{{0, 3, "one"}, {4, 7, "[secret:a]"}, {8, 13, "[secret:a]"}, {0, 7, "one [secret:a]"}, {4, 17, "[secret:a] two"}} {
		if got := string(text.Part(part.start, part.end)); got != part.want {
			t.Errorf("%d to %d: got %q, want %q", part.start, part.end, got, part.want)
		}
	}
	blank := x.Blank(real, false)
	if len(blank) != len(real) || string(blank) != "one ********* two ********** three ************* four" {
		t.Errorf("got %q", blank)
	}
}

// Whatever the text, no secret is left, and what is not hidden does not change.
func FuzzMask(f *testing.F) {
	f.Add([]byte("a%2541bcdefg%"), []byte("abcdefg"))
	f.Add([]byte(`\ud83d\ude00\u00e9 abcdef&#97;bcdef`), []byte("abcdef"))
	f.Add([]byte("aaaaaaaaaaaaaaaaaaaa"), []byte("aaaaaaaa"))
	f.Fuzz(func(t *testing.T, around, value []byte) {
		if len(value) < MinLength || bytes.Contains(value, []byte("secret")) || bytes.Contains([]byte("[secret:a#1234567890]"), value) {
			return
		}
		x := New()
		x.Add("a", string(value))
		real := append(append(append([]byte{}, around...), value...), around...)
		text := x.Mask(real, false)
		at, masked := 0, 0
		for _, s := range text.spans {
			if !bytes.Equal(real[at:s.start], text.Bytes[masked:s.masked]) || bytes.Contains(real[at:s.start], value) {
				t.Fatalf("%q in %q gives %q", value, real, text.Bytes)
			}
			at, masked = s.end, s.masked+s.size
		}
		if !text.Changed() || !bytes.Equal(real[at:], text.Bytes[masked:]) || bytes.Contains(real[at:], value) {
			t.Fatalf("%q in %q gives %q", value, real, text.Bytes)
		}
		for from := range real {
			if got := text.Offset(from); got < 0 || got > len(text.Bytes) || !text.Hides(from, from+1) && text.Bytes[got] != real[from] {
				t.Fatalf("offset %d of %q gives %d in %q", from, real, got, text.Bytes)
			}
		}
		if len(x.Blank(real, true)) != len(real) {
			t.Fatal("the size changed")
		}
	})
}

func random(n int) string {
	const letters = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"
	b := make([]byte, n)
	for i := range b {
		b[i] = letters[rand.IntN(len(letters))]
	}
	return string(b)
}

// Sessions that start alike, as frameworks make them, and a page of a usual size.
func BenchmarkMask(b *testing.B) {
	for _, known := range []int{10, 10_000, 200_000} {
		x := New()
		for range known {
			x.Header("Cookie", "session=eyJpdiI6"+random(300))
		}
		var page strings.Builder
		for page.Len() < 90_000 {
			fmt.Fprintf(&page, `<div class="item %s"><a href="/item?id=%d&amp;sort=%%20x">%s</a></div>`+"\n", random(8), rand.IntN(9999), random(40))
			if page.Len()%50 == 0 {
				page.WriteString("eyJpdiI6" + random(200))
			}
		}
		text := []byte(page.String())
		b.Run(fmt.Sprint(known, " secrets"), func(b *testing.B) {
			b.SetBytes(int64(len(text)))
			for b.Loop() {
				x.Mask(text, false)
			}
		})
	}
	b.Run("learn", func(b *testing.B) {
		x := New()
		for b.Loop() {
			x.Header("Set-Cookie", "session=eyJpdiI6"+random(300)+"; Path=/")
		}
	})
}

// The cut may be inside an escape, whose start is not a character of the text.
func TestCutInsideAnEscape(t *testing.T) {
	for secret, texts := range map[string][]string{
		"0123456789abcde=": {"0123456789abcde%3D", `0123456789abcde\u003d`, `0123456789abcde\x3d`, "0123456789abcde&#61;", "0123456789abcde&#x3d;", "0123456789abcde%253D"},
		"0123456789abcde<": {"0123456789abcde&lt;", "0123456789abcde&#60;"},
		"0123456789abcde😀": {`0123456789abcde\ud83d\ude00`},
	} {
		x := New()
		x.Add("a", secret)
		for _, text := range texts {
			for size := MinLength; size < len(text); size++ {
				if got := string(x.Mask([]byte(text[:size]), true).Bytes); got != "[secret:cut]" {
					t.Errorf("%s: got %s", text[:size], got)
				}
			}
			if got := string(x.Mask([]byte(text), true).Bytes); got != "[secret:a]" {
				t.Errorf("%s: got %s", text, got)
			}
		}
	}
}
