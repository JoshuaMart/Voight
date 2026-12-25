package service

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"unicode/utf8"
)

// Bytes is a string of bytes in JSON: as text when it is valid UTF-8, else in
// base64.
type Bytes struct {
	Text   *string `json:"text,omitzero"`
	Base64 []byte  `json:"base64,omitzero"`
}

// NewBytes picks the form that keeps every byte.
func NewBytes(data []byte) Bytes {
	if utf8.Valid(data) {
		text := string(data)
		return Bytes{Text: &text}
	}
	return Bytes{Base64: data}
}

// Data returns the bytes given in one form or the other.
func (b Bytes) Data() ([]byte, error) {
	switch {
	case b.Text != nil && b.Base64 != nil:
		return nil, errors.New(`give "text" or "base64", not both`)
	case b.Text != nil:
		return []byte(*b.Text), nil
	case b.Base64 != nil:
		return b.Base64, nil
	}
	return nil, errors.New(`give the bytes as "text", or as "base64" when they are not valid UTF-8`)
}

// A NamedStep is a signal to wait for, or a barrier. In JSON, its name alone is
// enough.
type NamedStep struct {
	Name      string `json:"name"`
	TimeoutMS int64  `json:"timeout_ms,omitzero"`
}

// UnmarshalJSONFrom accepts a string or an object.
func (n *NamedStep) UnmarshalJSONFrom(decoder *jsontext.Decoder) error {
	if decoder.PeekKind() == '"' {
		return json.UnmarshalDecode(decoder, &n.Name)
	}
	type object NamedStep
	return json.UnmarshalDecode(decoder, (*object)(n))
}
