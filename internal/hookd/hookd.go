// Package hookd talks to a Hookd server, which records what a target sends to the
// addresses it gives: https://github.com/JoshuaMart/Hookd.
//
// The Go client of Hookd is not used. It takes no context, so that a wait could not
// be cancelled, it follows redirections with the key in its headers, and it skips in
// silence an interaction that it cannot read, which an acknowledgement would then
// erase.
package hookd

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"syscall"
	"time"
)

// A Config is where a server is and the key of its API. Both are private: they go in
// no record, answer or error.
type Config struct {
	Address string `json:"address"`
	Key     string `json:"key"`
}

// Limits of the server.
const (
	// MaxRegister is how many hooks one call registers.
	MaxRegister = 500
	// MaxRead is how many hooks one call reads or acknowledges.
	MaxRead = 1000
)

// An Error is a call that failed, in words that name neither the server nor the key.
type Error struct {
	// Off is true when no later try will do better: the settings have to change.
	Off     bool
	Message string
}

// Error implements error.
func (e *Error) Error() string { return e.Message }

func wrong(format string, args ...any) error {
	return &Error{Off: true, Message: fmt.Sprintf(format, args...)}
}

func failed(format string, args ...any) error { return &Error{Message: fmt.Sprintf(format, args...)} }

// A Client calls one server.
type Client struct {
	config Config
	base   string
	http   *http.Client
}

// timeout bounds a call. A flood of large callbacks takes a while.
const timeout = 2 * time.Minute

// New checks a configuration, without calling the server.
func New(c Config) (*Client, error) {
	address, err := url.Parse(strings.TrimSpace(c.Address))
	switch {
	case err != nil || address.Scheme != "http" && address.Scheme != "https" || address.Hostname() == "":
		return nil, errors.New("the address of Hookd is a URL such as https://hookd.example.com")
	case address.User != nil || address.RawQuery != "" || address.Fragment != "":
		return nil, errors.New("the address of Hookd has no credentials, no query and no fragment")
	case c.Key == "":
		return nil, errors.New("the key of the API of Hookd is missing")
	case strings.IndexFunc(c.Key, func(r rune) bool { return r <= ' ' || r > '~' }) >= 0:
		return nil, errors.New("the key of the API of Hookd has a blank or a character out of ASCII")
	}
	transport := &http.Transport{ // no proxy of the environment: it may be Voight
		DialContext:         (&net.Dialer{Timeout: 10 * time.Second}).DialContext,
		TLSHandshakeTimeout: 10 * time.Second, IdleConnTimeout: 90 * time.Second, ForceAttemptHTTP2: true,
	}
	return &Client{
		config: c, base: strings.ToLower(address.Scheme+"://"+address.Host) + strings.TrimRight(address.EscapedPath(), "/"),
		http: &http.Client{
			Transport: transport, Timeout: timeout,
			// A redirection would take the key elsewhere.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}, nil
}

// Close ends the connections that wait for a next call.
func (c *Client) Close() { c.http.CloseIdleConnections() }

// Server identifies the server without naming it.
func (c *Client) Server() string {
	sum := sha256.Sum256([]byte(c.base))
	return hex.EncodeToString(sum[:8])
}

// NewSecret makes the secret of an owner: a server that asks for them gives the hooks
// registered with it to nobody else. The others ignore it.
func NewSecret() string { return rand.Text() + rand.Text() }

// A Hook is an address that records who calls it.
type Hook struct {
	ID    string `json:"id"`
	DNS   string `json:"dns"`
	HTTP  string `json:"http"`
	HTTPS string `json:"https"`
	// SMTP is empty when the server takes no mail.
	SMTP    string    `json:"smtp"`
	Expires time.Time `json:"expires_at"`
}

// Register makes hooks, all or none. They live for ttl, such as "7d", or for what the
// server gives when it is empty. tag goes with them: whoever has the key can read it.
func (c *Client) Register(ctx context.Context, secret string, count int, ttl, tag string) ([]Hook, error) {
	type spec struct {
		TTL      string            `json:"ttl,omitzero"`
		Metadata map[string]string `json:"metadata,omitzero"`
	}
	request := struct {
		Hooks []spec `json:"hooks"`
	}{}
	for range count {
		request.Hooks = append(request.Hooks, spec{TTL: ttl, Metadata: map[string]string{"voight": tag}})
	}
	var answer struct {
		ID    string `json:"id"`
		Hooks []Hook `json:"hooks"`
	}
	err := c.call(ctx, "/register", secret, request, func(d *jsontext.Decoder) error { return json.UnmarshalDecode(d, &answer, lenient) })
	switch {
	case err != nil:
		return nil, err
	case answer.Hooks == nil && answer.ID != "": // it does not know the field
		return nil, errOld
	case len(answer.Hooks) != count:
		return nil, failed("Hookd made %d hooks out of %d", len(answer.Hooks), count)
	}
	for _, h := range answer.Hooks {
		if h.ID == "" || !strings.HasPrefix(h.DNS, h.ID+".") {
			return nil, failed("Hookd gave a hook without its address")
		}
	}
	return answer.Hooks, nil
}

// An Interaction is what a hook recorded.
type Interaction struct {
	// Seq grows for each hook. It is the cursor of a reading.
	Seq    int64     `json:"seq"`
	Type   string    `json:"type"` // dns, http or smtp
	At     time.Time `json:"timestamp"`
	Source string    `json:"source_ip"`
	// Data is what the server gave, as it is.
	Data jsontext.Value `json:"data"`
}

// A Reading is what a hook has after a cursor.
type Reading struct {
	Interactions []Interaction
	// Last is the cursor for the next reading. It counts those left out.
	Last int64
	// Skipped is how many were left out, past what the caller has room for.
	Skipped int
	// Dropped is the last one that the server erased before it was acknowledged.
	Dropped int64
	// Unknown is true when the server does not know the hook: it expired, or the
	// server lost it.
	Unknown bool
}

// Room is what a caller still takes for a hook.
type Room struct {
	Interactions int
	Bytes        int64
}

// Read gives what each hook has after its cursor. Nothing is erased. It gives them to
// yield one hook after the other, so that the largest has to fit in memory and not
// the sum.
func (c *Client) Read(ctx context.Context, secret string, after map[string]int64, room func(id string) Room, yield func(id string, r Reading) error) error {
	seen := 0
	err := c.results(ctx, "/read", secret, map[string]map[string]int64{"after": after}, func(id string, d *jsontext.Decoder) error {
		cursor, asked := after[id]
		if !asked {
			return failed("Hookd answered about a hook that was not asked for")
		}
		r := Reading{Last: cursor}
		var problem string
		left := room(id)
		err := members(d, func(name string) error {
			switch name {
			case "dropped_through":
				return json.UnmarshalDecode(d, &r.Dropped)
			case "error":
				return json.UnmarshalDecode(d, &problem)
			case "interactions":
				return items(d, func() error {
					var i Interaction
					if err := json.UnmarshalDecode(d, &i, lenient); err != nil {
						return err
					}
					if i.Seq <= cursor {
						return nil
					}
					r.Last = max(r.Last, i.Seq)
					if left.Interactions--; left.Interactions < 0 || left.Bytes < int64(len(i.Data)) {
						r.Skipped++
						return nil
					}
					left.Bytes -= int64(len(i.Data))
					i.Data = i.Data.Clone()
					r.Interactions = append(r.Interactions, i)
					return nil
				})
			}
			return d.SkipValue()
		})
		switch {
		case err != nil:
			return err
		case problem == notFound:
			r.Unknown = true
		case problem != "":
			return failed("Hookd failed to read a hook")
		}
		seen++
		return yield(id, r)
	})
	if err == nil && seen != len(after) {
		return failed("Hookd answered about %d hooks out of %d", seen, len(after))
	}
	return err
}

// notFound is what the server says of a hook that it does not have, or that has
// another owner.
const notFound = "Hook not found"

// Ack erases on the server what was read of each hook, up to a cursor. It returns the
// hooks for which it is done, which includes those that the server no longer has.
func (c *Client) Ack(ctx context.Context, secret string, through map[string]int64) (done []string, err error) {
	err = c.results(ctx, "/ack", secret, map[string]map[string]int64{"through": through}, func(id string, d *jsontext.Decoder) error {
		var result struct {
			Error string `json:"error"`
		}
		if err := json.UnmarshalDecode(d, &result, lenient); err != nil {
			return err
		}
		if result.Error == "" || result.Error == notFound {
			done = append(done, id)
		}
		return nil
	})
	return done, err
}

// Check tells whether the server answers, takes the key, and is recent enough. It
// asks for a hook that does not exist, which changes nothing.
func (c *Client) Check(ctx context.Context) error {
	return c.Read(ctx, NewSecret(), map[string]int64{"voight": 0}, func(string) Room { return Room{} }, func(string, Reading) error { return nil })
}

var lenient = json.JoinOptions(jsontext.AllowDuplicateNames(true), jsontext.AllowInvalidUTF8(true))

// errOld is for a server that does not know a call. It records the request as one of
// anybody and answers with nothing, and so does the public address of a server whose
// API is elsewhere.
var errOld = wrong("this address does not answer as the API of Hookd 1.5 or later: update Hookd, or give the address of its API if it has one of its own")

// results reads the object that an answer has for each hook.
func (c *Client) results(ctx context.Context, path, secret string, request any, each func(id string, d *jsontext.Decoder) error) error {
	return c.call(ctx, path, secret, request, func(d *jsontext.Decoder) error {
		return members(d, func(name string) error {
			if name != "results" {
				return d.SkipValue()
			}
			return members(d, func(id string) error { return each(id, d) })
		})
	})
}

// members reads an object, whose values read has to consume.
func members(d *jsontext.Decoder, read func(name string) error) error {
	return inside(d, '{', func() error {
		name, err := d.ReadToken()
		if err != nil {
			return err
		}
		return read(name.String())
	})
}

// items reads an array, or null.
func items(d *jsontext.Decoder, read func() error) error {
	if d.PeekKind() == 'n' {
		return d.SkipValue()
	}
	return inside(d, '[', read)
}

var errShape = errors.New("an unexpected value")

func inside(d *jsontext.Decoder, start jsontext.Kind, read func() error) error {
	token, err := d.ReadToken()
	if err != nil {
		return err
	}
	if token.Kind() != start {
		return errShape
	}
	for {
		switch d.PeekKind() {
		case '}', ']':
			_, err := d.ReadToken()
			return err
		case 0:
			_, err := d.ReadToken()
			if err == nil {
				err = errShape
			}
			return err
		}
		if err := read(); err != nil {
			return err
		}
	}
}

// call posts a request and gives the answer to read.
func (c *Client) call(ctx context.Context, path, secret string, request any, read func(*jsontext.Decoder) error) error {
	body, err := json.Marshal(request)
	if err != nil {
		return err
	}
	r, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base+path, bytes.NewReader(body))
	if err != nil {
		return wrong("the address of Hookd is not valid")
	}
	r.Header.Set("X-API-Key", c.config.Key)
	r.Header.Set("X-Hookd-Secret", secret)
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("User-Agent", "voight")
	response, err := c.http.Do(r)
	if err != nil {
		return unreachable(ctx, err)
	}
	defer response.Body.Close()
	switch status := response.StatusCode; {
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		return wrong("Hookd refuses the key of its API")
	case status == http.StatusUpgradeRequired:
		return wrong("Hookd wants its API to be called in https")
	case status >= 300 && status < 400:
		return wrong("the address of Hookd leads to another one (HTTP %d): give that one, since the key is not sent along", status)
	case status == http.StatusNotFound || status == http.StatusMethodNotAllowed:
		return errOld
	case status == http.StatusTooManyRequests:
		return refused(response, "Hookd has no room for more hooks")
	case status == http.StatusBadRequest:
		return refused(response, "Hookd refused the call")
	case status != http.StatusOK:
		return failed("Hookd answered with an error (HTTP %d)", status)
	}
	d := jsontext.NewDecoder(response.Body, lenient)
	if d.PeekKind() == 0 {
		if _, err := d.ReadToken(); errors.Is(err, io.EOF) {
			return errOld
		}
	}
	if err := read(d); err != nil {
		var known *Error
		var malformed *jsontext.SyntacticError
		var unexpected *json.SemanticError
		var caller interface{ Timeout() bool }
		switch {
		case errors.As(err, &known):
			return err
		case errors.As(err, &malformed) && !errors.Is(err, io.ErrUnexpectedEOF), errors.As(err, &unexpected), errors.Is(err, errShape):
			return wrong("this address does not answer as Hookd does")
		case errors.Is(err, io.ErrUnexpectedEOF), errors.As(err, &caller), ctx.Err() != nil:
			return unreachable(ctx, err)
		}
		return err // that of the caller
	}
	return nil
}

// refused adds the reason of the server, which is about the request alone.
func refused(response *http.Response, what string) error {
	var answer struct {
		Error string `json:"error"`
	}
	if json.UnmarshalRead(io.LimitReader(response.Body, 1<<16), &answer, lenient) == nil && answer.Error != "" {
		what += ": " + answer.Error[:min(len(answer.Error), 300)]
	}
	return failed("%s", what)
}

// unreachable says why a call failed. The errors of the library name the address.
func unreachable(ctx context.Context, err error) error {
	var name *net.DNSError
	var unknown x509.UnknownAuthorityError
	var invalid x509.CertificateInvalidError
	var host x509.HostnameError
	var record interface{ Timeout() bool }
	why := "the connection failed"
	switch {
	case ctx.Err() != nil:
		return ctx.Err()
	case errors.As(err, &name):
		why = "its name does not resolve"
	case errors.Is(err, syscall.ECONNREFUSED):
		why = "the connection is refused"
	case errors.As(err, &unknown), errors.As(err, &invalid), errors.As(err, &host):
		why = "its certificate is not valid"
	case errors.As(err, &record) && record.Timeout():
		why = "it takes too long to answer"
	case errors.Is(err, io.ErrUnexpectedEOF), errors.Is(err, io.EOF), errors.Is(err, syscall.ECONNRESET):
		why = "it closed the connection"
	}
	return failed("Hookd cannot be reached: %s", why)
}
