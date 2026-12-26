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
	Rest       jsontext.Value    `json:",unknown"`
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
	if size > 13_000 {
		t.Errorf("the tools take %d bytes", size)
	}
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
	in, toServer := io.Pipe()
	fromServer, out := io.Pipe()
	done := make(chan error, 1)
	go func() { done <- Serve(t.Context(), in, out, false, call) }()
	client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil)
	session, err := client.Connect(t.Context(), &mcp.IOTransport{Reader: fromServer, Writer: toServer}, nil)
	if err != nil {
		t.Fatal(err)
	}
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
	session.Close()
	if err := <-done; err != nil {
		t.Error(err)
	}
}

// An agent that reads the secrets is not told that it cannot.
func TestInstructionsInClear(t *testing.T) {
	client, server := mcp.NewInMemoryTransports()
	go newServer(true, nil).Run(t.Context(), server)
	session, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil).Connect(t.Context(), client, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := session.InitializeResult().Instructions; !strings.Contains(got, shown) || strings.Contains(got, "cannot see") {
		t.Errorf("got %s", got)
	}
}
