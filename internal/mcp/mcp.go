// Package mcp gives the operations of the daemon to an agent as MCP tools. It
// holds nothing: each call goes to the daemon with the token of the agent, and the
// answer is the text that the command line prints.
package mcp

import (
	"context"
	"encoding/json/jsontext"
	"errors"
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
		server.AddTool(&mcp.Tool{Name: tool.name, Description: tool.description, InputSchema: jsontext.Value(tool.schema)},
			func(ctx context.Context, r *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
				request := jsontext.Value(r.Params.Arguments)
				if len(request) == 0 {
					request = jsontext.Value("{}")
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
