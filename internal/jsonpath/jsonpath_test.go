package jsonpath

import (
	"encoding/json/v2"
	"strings"
	"testing"
)

func TestFind(t *testing.T) {
	const document = ` {"a":{"b":[10, {"c d":"x"}]},"é.f":1.0,"":0,"a":12345678901234567890,"\u0061":"last"} `
	for path, want := range map[string]string{
		"a.b[1][\"c d\"]": `"x"`, `["é.f"]`: "1.0", `[""]`: "0", "a": `{"b":[10, {"c d":"x"}]} 12345678901234567890 "last"`,
		"a.b[0]": "10", "": strings.TrimSpace(document), "$": strings.TrimSpace(document), "$.a.b[0]": "10",
	} {
		steps, err := Parse(path)
		if err != nil {
			t.Errorf("%s: %v", path, err)
			continue
		}
		places, err := Find([]byte(document), steps)
		var got []string
		for _, p := range places {
			got = append(got, document[p.Start:p.End])
		}
		if strings.Join(got, " ") != want || err != nil {
			t.Errorf("%s: got %q, %v", path, got, err)
		}
	}
	for path, want := range map[string]string{
		"b": `no field named "b"`, "a.b[2]": "2 items", "a.b.c": "give an index", "a.b[1].x": `no field named "x"`,
	} {
		steps, err := Parse(path)
		if err == nil {
			_, err = Find([]byte(document), steps)
		}
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: got %v, want %q", path, err, want)
		}
	}
	for _, path := range []string{"a[", "a[x]", "a[-1]", "a..b", `["a`} {
		if steps, err := Parse(path); err == nil {
			t.Errorf("%s: got %+v", path, steps)
		}
	}
}

// Only the marker of the root is not a name.
func TestRoot(t *testing.T) {
	for path, want := range map[string]string{
		"$": "$", "$.a": "a", "$[0]": "[0]", `$["a"]`: "a", "$where": `["$where"]`, "$ref.$id": `["$ref"]["$id"]`, "$.$where": `["$where"]`, "a.$ne": `a["$ne"]`, "$$": `["$$"]`,
	} {
		if steps, err := Parse(path); err != nil || String(steps) != want {
			t.Errorf("%s: got %s, %v, want %s", path, String(steps), err, want)
		}
	}
}

// What a path is written as reads as the same path, and a document that is not
// valid gives an error.
func FuzzPath(f *testing.F) {
	f.Add(`a.b[1]["c d"]`, `{"a":{"b":[0,{"c d":[1,"\ud800"]}]}}`)
	f.Add(`$[0]["\"]"]`, `[{"\"]":1,"\"]":2}]`)
	f.Fuzz(func(t *testing.T, path, document string) {
		steps, err := Parse(path)
		if err == nil {
			again, err := Parse(String(steps))
			if err != nil || String(again) != String(steps) || len(again) != len(steps) {
				t.Fatalf("%q is written %q, read %+v, %v", path, String(steps), again, err)
			}
		}
		if Check([]byte(document)) != nil {
			return
		}
		places, err := Find([]byte(document), steps)
		for _, p := range places {
			var value any
			part := document[p.Start:p.End]
			if err := Check([]byte(part)); err != nil {
				t.Fatalf("%q at %q gives %q: %v", document, path, part, err)
			}
			_ = json.Unmarshal([]byte(part), &value)
		}
		if err == nil && len(places) == 0 {
			t.Fatalf("%q at %q gives nothing", document, path)
		}
	})
}
