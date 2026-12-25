package api

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"io"
	"net/http"
)

// A Client calls the API of the daemon.
type Client struct {
	// Address is host:port.
	Address string
	Token   string
	// JSON asks for JSON answers rather than text.
	JSON bool
	// Note, if set, receives why raw bytes are not the exact ones.
	Note func(string)
}

// An AnswerError is a call that failed. Its text is the answer, in the format
// asked for.
type AnswerError struct{ Answer []byte }

// Error implements error.
func (e *AnswerError) Error() string { return string(e.Answer) }

// ErrCut means that the end of the bytes returned was not kept.
var ErrCut = errors.New("the end was not kept")

// direct ignores the proxy variables of the environment, which may name Voight.
var direct = &http.Client{Transport: &http.Transport{}}

// Call makes a call, such as "search", and returns the answer.
func (c *Client) Call(ctx context.Context, name string, request any) ([]byte, error) {
	body, err := json.Marshal(request)
	if err != nil {
		return nil, err
	}
	r, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://"+c.Address+"/api/"+name, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	r.Header.Set("Authorization", "Bearer "+c.Token)
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Accept", "text/plain")
	if c.JSON {
		r.Header.Set("Accept", "application/json")
	}
	response, err := direct.Do(r)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	answer, err := io.ReadAll(response.Body)
	if note := response.Header.Get(noteHeader); note != "" && c.Note != nil {
		c.Note(note)
	}
	switch {
	case err != nil:
		return nil, err
	case response.StatusCode != http.StatusOK:
		return nil, &AnswerError{Answer: answer}
	case response.Header.Get(cutHeader) != "":
		return answer, ErrCut
	}
	return answer, nil
}
