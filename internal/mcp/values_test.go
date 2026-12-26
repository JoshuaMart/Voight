package mcp

import (
	"context"
	"encoding/json/v2"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/JoshuaMart/voight/internal/service"
)

// calls has a call for each place where a schema lists values, with one in place of %s.
var calls = map[string]string{
	"search.in":                     `{"text":"a","in":"%s"}`,
	"search.protocol":               `{"protocol":"%s"}`,
	"read.side":                     `{"id":"e1","side":"%s"}`,
	"read.view":                     `{"id":"e1","view":"%s"}`,
	"sitemap.not_tried":             `{"not_tried":"%s"}`,
	"replay.protocol":               `{"id":"e1","protocol":"%s"}`,
	"replay.edits.op":               `{"id":"e1","edits":[{"op":"%s","part":"query","name":"a","value":"1"}]}`,
	"replay.edits.part":             `{"id":"e1","edits":[{"op":"set","part":"%s","name":"a","value":"1"}]}`,
	"replay.edits.to":               `{"id":"e1","edits":[{"op":"convert","to":"%s"}]}`,
	"send.protocol":                 `{"url":"URL","protocol":"%s"}`,
	"sequence.connections.protocol": `{"target":"URL","connections":[{"id":"a","protocol":"%s","steps":[{"close":true}]}]}`,
	"configure.add_rules.on":        `{"add_rules":[{"on":"%s","part":"header","action":"add","name":"A","with":"b"}]}`,
	"configure.add_rules.part":      `{"add_rules":[{"on":"request","part":"%s","action":"replace","name":"A","find":"a","with":"b"}]}`,
	"configure.add_rules.action":    `{"add_rules":[{"on":"request","part":"header","action":"%s","name":"A","with":"b"}]}`,
}

// Voight knows each value that a schema lists: it does not answer as for one that does
// not exist. An edit may still fail for another reason, such as no JSON to change.
func TestListedValuesExist(t *testing.T) {
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, "a") }))
	defer target.Close()
	s, err := service.New(service.Options{Dir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Stop()
	if _, err := s.Open("test", service.MayCreate); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Send(t.Context(), service.Owner, service.SendRequest{URL: target.URL + "/?a=1"}); err != nil {
		t.Fatal(err)
	}
	operations := map[string]func(string) error{
		"search": operation(t, s.Search), "read": operation(t, s.Read), "sitemap": operation(t, s.Sitemap), "replay": operation(t, s.Replay),
		"send": operation(t, s.Send), "sequence": operation(t, s.Sequence), "configure": operation(t, s.Configure),
	}

	const unknown = "nonsense"
	tried := map[string]bool{}
	var walk func(at string, of schema)
	walk = func(at string, of schema) {
		for name, property := range of.Properties {
			walk(at+"."+name, property)
		}
		if of.Items != nil {
			walk(at, *of.Items)
		}
		if len(of.Enum) == 0 {
			return
		}
		tried[at] = true
		name, _, _ := strings.Cut(at, ".")
		answer := func(value string) string {
			err := operations[name](strings.ReplaceAll(fmt.Sprintf(calls[at], value), "URL", target.URL))
			if err == nil {
				return ""
			}
			return strings.ReplaceAll(err.Error(), value, "?")
		}
		if calls[at] == "" {
			t.Errorf("%s lists values: add a call above", at)
			return
		}
		refused := answer(unknown)
		if refused == "" {
			t.Errorf("%s accepts any value", at)
		}
		for _, value := range of.Enum {
			if answer(value) == refused {
				t.Errorf("%s lists %q, which Voight does not know: %s", at, value, refused)
			}
		}
	}
	for _, tool := range tools {
		walk(tool.name, read(t, tool))
	}
	for at := range calls {
		if !tried[at] {
			t.Errorf("%s lists no value any more", at)
		}
	}
}

// operation makes one of the service take JSON, as a tool does.
func operation[Request, Answer any](t *testing.T, do func(context.Context, string, Request) (Answer, error)) func(string) error {
	return func(text string) error {
		var request Request
		if err := json.Unmarshal([]byte(text), &request, json.RejectUnknownMembers(true)); err != nil {
			t.Fatalf("%s: %v", text, err)
		}
		_, err := do(t.Context(), service.AgentPrefix+"bob", request)
		return err
	}
}

func read(t *testing.T, tool tool) schema {
	t.Helper()
	var s schema
	if err := json.Unmarshal([]byte(tool.schema), &s); err != nil {
		t.Fatal(err)
	}
	return s
}

// The steps of a sequence, and the conditions of a rule, are only written in a
// description. It names each of their keys.
func TestDescriptionsNameEachKey(t *testing.T) {
	var sequence, condition string
	for _, tool := range tools {
		switch tool.name {
		case "sequence":
			sequence = tool.description
		case "configure":
			condition = tool.schema
		}
	}
	_, condition, _ = strings.Cut(condition, `"if":{`)
	condition, _, _ = strings.Cut(condition, "}")

	rule, _ := reflect.TypeFor[service.ConfigureRequest]().FieldByName("AddRules")
	when, _ := rule.Type.Elem().FieldByName("If")
	var missing []string
	var look func(in string, of reflect.Type)
	look = func(in string, of reflect.Type) {
		for of.Kind() == reflect.Pointer || of.Kind() == reflect.Slice {
			of = of.Elem()
		}
		if of.Kind() != reflect.Struct || of == reflect.TypeFor[service.Bytes]() || of == reflect.TypeFor[service.Field]() {
			return
		}
		for i := range of.NumField() {
			name, _, _ := strings.Cut(of.Field(i).Tag.Get("json"), ",")
			if name != "" && !slices.ContainsFunc([]string{`"` + name + `"`, " " + name + ",", " " + name + `"`, `"` + name + ","}, func(s string) bool { return strings.Contains(in, s) }) {
				missing = append(missing, of.Name()+"."+name)
			}
			look(in, of.Field(i).Type)
		}
	}
	// A signal, a wait and a barrier are given by their name alone. The wait before a
	// release has a good default, and the descriptions have little room.
	known := []string{"NamedStep.name", "ReleaseStep.settle_ms"}
	look(sequence, reflect.TypeFor[service.StepRequest]())
	look(condition, when.Type)
	if missing = slices.DeleteFunc(missing, func(name string) bool { return slices.Contains(known, name) }); len(missing) > 0 {
		t.Errorf("an agent cannot know of %q", missing)
	}
}
