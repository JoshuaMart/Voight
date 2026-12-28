package service

import (
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"encoding/json/jsontext"
	"encoding/json/v2"
)

// Bytes is a string of bytes in JSON: as text when it is valid UTF-8, else in
// base64.
type Bytes struct {
	Text   *string `json:"text,omitzero"`
	Base64 []byte  `json:"base64,omitzero"`
}

// UnmarshalJSONFrom accepts a string or an object.
func (b *Bytes) UnmarshalJSONFrom(decoder *jsontext.Decoder) error {
	if decoder.PeekKind() == '"' {
		b.Text = new(string)
		return json.UnmarshalDecode(decoder, b.Text)
	}
	type object Bytes
	return json.UnmarshalDecode(decoder, (*object)(b))
}

// UnmarshalJSONFrom accepts an address such as https://lab.test:8443, or an
// object.
func (t *Target) UnmarshalJSONFrom(decoder *jsontext.Decoder) error {
	if decoder.PeekKind() == '"' {
		var address string
		if err := json.UnmarshalDecode(decoder, &address); err != nil {
			return err
		}
		parsed, err := ParseTarget(address)
		*t = parsed
		return err
	}
	type object Target
	return json.UnmarshalDecode(decoder, (*object)(t))
}

// UnmarshalJSONFrom accepts "Name: value", or an object.
func (f *Field) UnmarshalJSONFrom(decoder *jsontext.Decoder) error {
	if decoder.PeekKind() == '"' {
		var line string
		if err := json.UnmarshalDecode(decoder, &line); err != nil {
			return err
		}
		parsed, err := ParseField(line)
		*f = parsed
		return err
	}
	type object Field
	return json.UnmarshalDecode(decoder, (*object)(f))
}

// ParseField reads a header written "Name: value".
func ParseField(line string) (Field, error) {
	start := ""
	if strings.HasPrefix(line, ":") { // a pseudo-header of HTTP/2
		start, line = ":", line[1:]
	}
	name, value, found := strings.Cut(line, ":")
	line, name = start+line, start+name
	if !found {
		return Field{}, fmt.Errorf("%q is not a header such as \"Name: value\"; send raw bytes for a malformed one", line)
	}
	return Field{Name: name, Value: strings.TrimPrefix(value, " ")}, nil
}

// plain returns b, or the bytes that its text has in base64 when encoded is true. The text
// alone cannot say so: a body such as {"base64":"aGk="} is also one to send.
func (b *Bytes) plain(encoded bool) (*Bytes, error) {
	if !encoded || b == nil {
		return b, nil
	}
	if b.Text == nil || b.Base64 != nil {
		return nil, errors.New(`with "base64", give the bytes as one text in base64`)
	}
	data, err := base64.StdEncoding.DecodeString(*b.Text)
	if err != nil {
		return nil, fmt.Errorf("not valid base64: %w", err)
	}
	return &Bytes{Base64: data}, nil
}

// decoded is Data, of a text in base64 when encoded is true.
func (b *Bytes) decoded(encoded bool) ([]byte, error) {
	plain, err := b.plain(encoded)
	if err != nil {
		return nil, err
	}
	return plain.Data()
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

// jsonText is the text of a JSON string.
func jsonText(value []byte) []byte {
	text, _ := jsontext.AppendUnquote(nil, value) // the best it can, for invalid text
	return text
}
