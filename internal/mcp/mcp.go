// Package mcp gives the operations of the daemon to an agent as MCP tools. It
// holds nothing: each call goes to the daemon with the token of the agent, and the
// answer is the text that the command line prints.
package mcp

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// A Caller makes a call to the daemon, such as "search", and returns its text. An
// error is one of the call, whose text says what to change.
type Caller func(ctx context.Context, name string, request jsontext.Value) (string, error)

// Serve answers one client, until its input ends. inClear tells that the agent reads the
// secrets.
func Serve(ctx context.Context, in io.ReadCloser, out io.WriteCloser, inClear bool, call Caller) error {
	err := newServer(inClear, call).Run(ctx, &mcp.IOTransport{Reader: in, Writer: out, MaxLineLength: maxLine})
	if errors.Is(err, io.EOF) || ctx.Err() != nil {
		return nil
	}
	return err
}

// maxLine is that of the API: a raw request in base64 fits.
const maxLine = 100 << 20

func newServer(inClear bool, call Caller) *mcp.Server {
	text := instructions
	if inClear {
		text = strings.Replace(text, hidden, shown, 1)
	}
	server := mcp.NewServer(&mcp.Implementation{Name: "voight", Version: "0.1.0"}, &mcp.ServerOptions{
		Instructions: text, Capabilities: &mcp.ServerCapabilities{},
	})
	for _, tool := range tools {
		server.AddTool(&mcp.Tool{Name: tool.name, Description: tool.description, InputSchema: jsontext.Value(tool.schema), Annotations: hints(tool.name)},
			func(ctx context.Context, r *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
				request := jsontext.Value(r.Params.Arguments)
				if len(request) == 0 {
					request = jsontext.Value("{}")
				}
				if err := checkTexts(tool.name, request); err != nil {
					return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: err.Error()}}, IsError: true}, nil
				}
				text, err := call(ctx, tool.name, request)
				if err != nil {
					text = err.Error()
				}
				return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: text}}, IsError: err != nil}, nil
			})
	}
	return server
}

// hints tells a client which tools change nothing, so that it may call them together. The
// others may all send or change something: compare sends for its noise, sitemap corrects
// routes, and oob makes hooks.
func hints(tool string) *mcp.ToolAnnotations {
	if tool == "search" || tool == "read" {
		return &mcp.ToolAnnotations{ReadOnlyHint: true}
	}
	return nil
}

// contents are the bytes that a call gives to send.
type contents struct {
	Body jsontext.Value `json:"body"`
	Raw  jsontext.Value `json:"raw"`
}

// checkTexts refuses a body given as JSON and not as a text. The API of the daemon takes
// {"text":...} and {"base64":...} for bytes, so a body that looks like one would leave as
// something else, without a word.
func checkTexts(tool string, request jsontext.Value) error {
	var all []contents
	switch tool {
	case "send", "replay":
		var one contents
		if json.Unmarshal(request, &one) != nil {
			return nil // the daemon says what is wrong
		}
		all = append(all, one)
	case "sequence":
		var sequence struct {
			Connections []struct {
				Steps []struct {
					Request contents `json:"request"`
				} `json:"steps"`
			} `json:"connections"`
		}
		if json.Unmarshal(request, &sequence) != nil {
			return nil
		}
		for _, c := range sequence.Connections {
			for _, step := range c.Steps {
				all = append(all, step.Request)
			}
		}
	}
	for _, c := range all {
		for name, value := range map[string]jsontext.Value{"body": c.Body, "raw": c.Raw} {
			// A step has no other way to give bytes than {"base64":...}, as its payload.
			var bytes struct {
				Base64 *string `json:"base64"`
			}
			if tool == "sequence" && json.Unmarshal(value, &bytes, json.RejectUnknownMembers(true)) == nil && bytes.Base64 != nil {
				continue
			}
			if len(value) > 0 && value.Kind() != '"' {
				return fmt.Errorf("not sent: %q is a text: write the JSON to send as one string, with its quotes escaped", name)
			}
		}
	}
	return nil
}
