package mcp

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"io"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/JoshuaMart/voight/internal/service"
)

type schema struct {
	Type       jsontext.Value    `json:"type"`
	Properties map[string]schema `json:"properties"`
	Items      *schema           `json:"items"`
	Enum       []string          `json:"enum"`
	Required   []string          `json:"required"`
	Additional *bool             `json:"additionalProperties"`
	Rest       jsontext.Value    `json:",unknown"`
}

// typeOf returns the type of a value in JSON, or nothing when it has several.
func typeOf(of reflect.Type) string {
	for of.Kind() == reflect.Pointer {
		of = of.Elem()
	}
	if of == reflect.TypeFor[jsontext.Value]() || reflect.PointerTo(of).Implements(reflect.TypeFor[json.UnmarshalerFrom]()) {
		return ""
	}
	switch of.Kind() {
	case reflect.Slice:
		if of.Elem().Kind() == reflect.Uint8 {
			return "string"
		}
		return "array"
	case reflect.Struct:
		return "object"
	case reflect.Bool:
		return "boolean"
	case reflect.Int, reflect.Int64:
		return "integer"
	case reflect.Float64:
		return "number"
	}
	return of.Kind().String()
}

// requests are the calls that the tools make.
var requests = map[string]any{
	"search": service.SearchRequest{}, "read": service.ReadRequest{}, "replay": service.ReplayRequest{},
	"send": service.SendRequest{}, "sequence": service.SequenceRequest{}, "compare": service.CompareRequest{},
	"configure": service.ConfigureRequest{}, "note": service.NoteRequest{}, "oob": service.OOBRequest{}, "sitemap": service.SitemapRequest{},
}

// The schemas say what the calls take, no more and no less.
func TestSchemas(t *testing.T) {
	var compare func(at string, s schema, of reflect.Type)
	compare = func(at string, s schema, of reflect.Type) {
		for of.Kind() == reflect.Pointer || of.Kind() == reflect.Slice && s.Items != nil {
			if of.Kind() == reflect.Slice {
				s = *s.Items
			}
			of = of.Elem()
		}
		if s.Properties == nil {
			return
		}
		if s.Additional == nil || *s.Additional {
			t.Errorf("%s: the schema takes a field that does not exist", at)
		}
		for _, name := range s.Required {
			if _, known := s.Properties[name]; !known {
				t.Errorf("%s: %q is required and does not exist", at, name)
			}
		}
		var names, known []string
		for name := range s.Properties {
			known = append(known, name)
		}
		for i := range of.NumField() {
			field := of.Field(i)
			name, _, _ := strings.Cut(field.Tag.Get("json"), ",")
			if name == "" || name == "-" {
				continue
			}
			names = append(names, name)
			if p, ok := s.Properties[name]; ok {
				if want := typeOf(field.Type); p.Type != nil && want != "" && string(p.Type) != `"`+want+`"` {
					t.Errorf("%s.%s: the schema says %s, the call takes %s", at, name, p.Type, want)
				}
				compare(at+"."+name, p, field.Type)
			}
		}
		slices.Sort(names)
		slices.Sort(known)
		if at == "configure.add_rules" { // its number is given by the daemon
			names = slices.DeleteFunc(names, func(n string) bool { return n == "id" })
		}
		if !slices.Equal(names, known) {
			t.Errorf("%s: the schema has %q, the call %q", at, known, names)
		}
	}
	for _, tool := range tools {
		var s schema
		if err := json.Unmarshal([]byte(tool.schema), &s); err != nil {
			t.Errorf("%s: %v", tool.name, err)
			continue
		}
		compare(tool.name, s, reflect.TypeOf(requests[tool.name]))
	}
	if len(tools) != len(requests) {
		t.Errorf("%d tools", len(tools))
	}
}

// All this is in the context at each turn. A token is about 3.5 bytes here.
func TestDescriptionsAreShort(t *testing.T) {
	if !strings.Contains(instructions, hidden) {
		t.Error("the part on the secrets is not there")
	}
	size := len(instructions) + max(0, len(shown)-len(hidden))
	for _, tool := range tools {
		size += len(tool.name) + len(tool.description) + len(strings.ReplaceAll(tool.schema, "\n", ""))
	}
	t.Logf("%d bytes, about %d tokens", size, size*2/7)
	if size > 13_500 {
		t.Errorf("the tools take %d bytes", size)
	}
}

// connect starts a server, and checks that it ends well once the client leaves.
func connect(t *testing.T, inClear bool, call Caller) *mcp.ClientSession {
	t.Helper()
	in, toServer := io.Pipe()
	fromServer, out := io.Pipe()
	done := make(chan error, 1)
	go func() { done <- Serve(context.Background(), in, out, inClear, call) }()
	client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil)
	session, err := client.Connect(t.Context(), &mcp.IOTransport{Reader: fromServer, Writer: toServer}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		session.Close()
		if err := <-done; err != nil {
			t.Error(err)
		}
	})
	return session
}

// A client gets the text of the daemon, and an error as one.
func TestServe(t *testing.T) {
	var name string
	var given jsontext.Value
	call := func(_ context.Context, n string, request jsontext.Value) (string, error) {
		name, given = n, request
		if strings.Contains(string(request), "e9") {
			return "", errors.New("e9 does not exist")
		}
		return "the answer", nil
	}
	session := connect(t, false, call)
	if got := session.InitializeResult(); got.Instructions != instructions || got.Capabilities.Logging != nil {
		t.Errorf("got %+v", got)
	}
	list, err := session.ListTools(t.Context(), nil)
	if err != nil || len(list.Tools) != len(tools) {
		t.Fatalf("got %+v, %v", list, err)
	}
	for _, test := range []struct {
		arguments any
		want      string
		failed    bool
	}{
		{map[string]any{"id": "e1"}, "the answer", false},
		{nil, "the answer", false},
		{map[string]any{"id": "e9"}, "e9 does not exist", true},
	} {
		r, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: "read", Arguments: test.arguments})
		if err != nil || r.IsError != test.failed || len(r.Content) != 1 || r.Content[0].(*mcp.TextContent).Text != test.want {
			t.Errorf("%v: got %+v, %v", test.arguments, r, err)
		}
		if name != "read" || !given.IsValid() {
			t.Errorf("%v: called %s with %s", test.arguments, name, given)
		}
	}
}

// An agent that reads the secrets is not told that it cannot.
func TestInstructionsInClear(t *testing.T) {
	if got := connect(t, true, nil).InitializeResult().Instructions; !strings.Contains(got, shown) || strings.Contains(got, hidden) {
		t.Errorf("got %s", got)
	}
}

// A client may turn a text that looks like JSON into JSON. Voight would take some of it for
// its own way to write bytes, and send something else.
func TestBodyIsText(t *testing.T) {
	for _, tool := range tools {
		if strings.Contains(tool.schema, `["string","object"]`) {
			t.Errorf("%s: a client may give the text of a body as an object", tool.name)
		}
	}
	called := 0
	session := connect(t, false, func(context.Context, string, jsontext.Value) (string, error) {
		called++
		return "the answer", nil
	})
	step := func(request string) string {
		return `{"target":"http://a","connections":[{"id":"a","protocol":"h2","steps":[{"request":` + request + `}]}]}`
	}
	for _, test := range []struct {
		tool, arguments string
		sent            bool
	}{
		{"send", `{"url":"http://a/","body":"{\"text\":\"hello\"}"}`, true},
		{"send", `{"url":"http://a/","body":"aGk=","base64":true}`, true},
		{"send", `{"url":"http://a/","body":{"text":"hello"}}`, false},
		{"send", `{"url":"http://a/","body":{"base64":"aGk="}}`, false},
		{"send", `{"url":"http://a/","body":{"a":1}}`, false},
		{"send", `{"url":"http://a/","body":[1]}`, false},
		{"send", `{"target":"http://a","raw":{"text":"hello"}}`, false},
		{"replay", `{"id":"e1","raw":{"text":"hello"}}`, false},
		{"replay", `{"id":"e1","edits":[{"op":"set","part":"json","name":"a","value":{"body":{"text":"hello"}}}]}`, true},
		{"sequence", step(`{"method":"POST","path":"/","body":"a=1"}`), true},
		{"sequence", step(`{"method":"POST","path":"/","body":{"base64":"aGk="}}`), true},
		{"sequence", step(`{"method":"POST","path":"/","body":{"text":"hello"}}`), false},
	} {
		called = 0
		r, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: test.tool, Arguments: jsontext.Value(test.arguments)})
		if err != nil {
			t.Fatal(err)
		}
		if text := r.Content[0].(*mcp.TextContent).Text; r.IsError == test.sent || (called == 1) != test.sent || !test.sent && !strings.Contains(text, "is a text") {
			t.Errorf("%s %s: got %q, %d calls", test.tool, test.arguments, text, called)
		}
	}
}

// Only the tools that change and send nothing, whatever they are given, say so.
func TestReadOnlyTools(t *testing.T) {
	list, err := connect(t, false, nil).ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	var all []string
	for _, tool := range list.Tools {
		if tool.Annotations != nil && tool.Annotations.ReadOnlyHint {
			all = append(all, tool.Name)
		}
	}
	if got := strings.Join(all, " "); got != "read search" && got != "search read" {
		t.Errorf("got %s", got)
	}
}
