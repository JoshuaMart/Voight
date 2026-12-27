package service

import (
	"encoding/json/jsontext"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/JoshuaMart/voight/internal/edit"
)

// untold are the fields that the line of a call leaves out, and why.
var untold = map[string]string{
	"SendRequest.headers": "the exchange has them, and they may be long",
	"SendRequest.body":    "the exchange has it",
}

// The owner follows an agent by the line of each call. Each field of a request changes
// it, or is named above.
func TestAsksTellsEachField(t *testing.T) {
	requests := []Asker{
		ActivityRequest{}, CompareRequest{}, ConfigureRequest{}, DraftRequest{}, HARRequest{}, HoldRequest{}, NoteRequest{}, OOBRequest{},
		ReadRequest{}, ReleaseRequest{}, ReplayRequest{}, SearchRequest{}, SendRequest{}, SequenceRequest{}, SequencesRequest{}, SitemapRequest{},
	}
	var known []string
	for _, r := range requests {
		of := reflect.TypeOf(r)
		known = append(known, of.Name())
		full := reflect.New(of).Elem()
		set(full, "any")
		for _, field := range reflect.VisibleFields(of) {
			name, _, _ := strings.Cut(field.Tag.Get("json"), ",")
			if field.Anonymous || name == "" || untold[of.Name()+"."+name] != "" {
				continue
			}
			// Alone, or beside the others: a timeout goes with a wait.
			alone, without := reflect.New(of).Elem(), reflect.New(of).Elem()
			set(alone.FieldByIndex(field.Index), name)
			without.Set(full)
			without.FieldByIndex(field.Index).SetZero()
			if lineOf(alone) == lineOf(reflect.Zero(of)) && lineOf(full) == lineOf(without) {
				t.Errorf("the line of a call does not tell %s.%s: add it to Asks, or to the list above with the reason", of.Name(), name)
			}
		}
	}

	// The list is whole.
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range files {
		source, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		for _, found := range regexp.MustCompile(`(?m)^func \((?:\w+ )?(\w+Request)\) Asks\(\)`).FindAllSubmatch(source, -1) {
			if name := string(found[1]); !slices.Contains(known, name) {
				t.Errorf("%s is not tried here", name)
			}
		}
	}
}

// The line of a call is kept with the project, and the secrets that it gives are not known
// yet: a value is never there, a malformed one included, and neither is the start of a long
// one.
func TestAsksHasNoValue(t *testing.T) {
	_, line := ConfigureRequest{Identities: []IdentityRequest{{
		Name: "bob", Cookies: []string{"session=cookie-value", "cookie-value"}, Headers: []string{"X-Key: header-value", "header-value"}, Tokens: []string{"csrf=token-value", "token-value"},
	}}}.Asks()
	if want := "identity bob, cookies session, (no name), headers X-Key, (no name), tokens csrf, (no name)"; line != want {
		t.Errorf("got %q, not %q", line, want)
	}
	if _, line = (SearchRequest{Text: strings.Repeat("a", maxValue) + "b"}).Asks(); line != "text (501 bytes)" {
		t.Errorf("got %q", line)
	}
	if _, line = (NoteRequest{Tag: slices.Repeat([]string{"a"}, maxListed+2)}).Asks(); !strings.HasSuffix(line, "a, 2 more") {
		t.Errorf("got %q", line)
	}
}

func lineOf(request reflect.Value) string {
	about, what := request.Interface().(Asker).Asks()
	return about + "\n" + what
}

// set gives a field a value that no call has by default.
func set(v reflect.Value, name string) {
	switch v.Interface().(type) {
	case Bytes:
		v.Set(reflect.ValueOf(NewBytes([]byte("PUT /other HTTP/1.1\r\n\r\n"))))
		return
	case Target:
		v.Set(reflect.ValueOf(Target{Scheme: "https", Host: "other.test", Port: 8443}))
		return
	case edit.Edit:
		v.Set(reflect.ValueOf(edit.Edit{Op: "set", Part: "query", Name: "id", Value: jsontext.Value("2")}))
		return
	}
	switch v.Kind() {
	case reflect.Pointer:
		v.Set(reflect.New(v.Type().Elem()))
		set(v.Elem(), name)
	case reflect.Slice:
		v.Set(reflect.MakeSlice(v.Type(), 1, 1))
		set(v.Index(0), name)
	case reflect.Struct:
		for i := range v.NumField() {
			if v.Type().Field(i).IsExported() {
				set(v.Field(i), name)
			}
		}
	case reflect.String:
		v.SetString("any-" + name)
	case reflect.Bool:
		v.SetBool(true)
	case reflect.Int, reflect.Int64:
		v.SetInt(7)
	case reflect.Float64:
		v.SetFloat(7)
	}
}
