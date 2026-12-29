package service

import (
	"bytes"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/JoshuaMart/voight/engine"
	"github.com/JoshuaMart/voight/internal/store"
)

func exchangeID(id int64) string { return "e" + strconv.FormatInt(id, 10) }

func sequenceID(id int64) string { return "s" + strconv.FormatInt(id, 10) }

// parseID reads an identifier such as e412 or s7.
func parseID(id string) (kind byte, number int64, err error) {
	if len(id) > 1 && (id[0] == 'e' || id[0] == 's') {
		if number, err = strconv.ParseInt(id[1:], 10, 64); err == nil && number > 0 {
			return id[0], number, nil
		}
	}
	return 0, 0, invalid("%q is not an identifier such as e412 for an exchange or s7 for a sequence", id)
}

func parseExchangeID(id string) (int64, error) {
	kind, number, err := parseID(id)
	if err == nil && kind != 'e' {
		return 0, invalid("%s is a sequence, not an exchange", id)
	}
	return number, err
}

func toMillis(d time.Duration) float64 { return float64(d.Microseconds()) / 1000 }

// An Exchange is a line of the history.
type Exchange struct {
	ID       string `json:"id" mask:"-"`
	Sequence string `json:"sequence,omitzero" mask:"-"`
	Base     string `json:"base,omitzero" mask:"-"` // the exchange it replays
	// BasePath is the path of that one, when it is not the same.
	BasePath string `json:"base_path,omitzero"`
	// Changed is what the replay changed outside of its address: "form a=1, without header b".
	Changed string    `json:"changed,omitzero"`
	Actor   string    `json:"actor" mask:"-"`
	At      time.Time `json:"at"`
	Scheme  string    `json:"scheme" mask:"-"`
	Host    string    `json:"host" mask:"-"`
	Port    int       `json:"port"`
	Method  string    `json:"method"`
	Path    string    `json:"path"`
	Status  int       `json:"status,omitzero"`
	Type    string    `json:"type,omitzero"`
	// Outcome is "complete" for a whole response, else how it ended. It is
	// "client-closed" when the browser left before the end, even if the target
	// answered. Open is true while nothing ended it.
	Outcome string `json:"outcome,omitzero" mask:"-"`
	Open    bool   `json:"open,omitzero"`
	// Assumed is true when nothing proves that the response answers the request.
	Assumed bool `json:"assumed,omitzero"`
	// Protocol is "h2" for HTTP/2, and absent for HTTP/1.1. Stream is then the number
	// of the stream, and Reset why a side ended it before its end.
	Protocol string `json:"protocol,omitzero" mask:"-"`
	Stream   uint32 `json:"stream,omitzero"`
	Reset    string `json:"reset,omitzero" mask:"-"`
	// NotSent is why nothing left.
	NotSent      string `json:"not_sent,omitzero"`
	RequestSize  int64  `json:"request_size"`
	ResponseSize int64  `json:"response_size"` // of the body, as received
	// WaitMS is from the last byte sent to the first received.
	WaitMS *float64 `json:"wait_ms,omitzero"`
	// WholeMS is from the last byte sent to the end of the response, when it is far from
	// WaitMS: a program may write its first bytes long before it is done.
	WholeMS *float64 `json:"whole_ms,omitzero"`
	// GaveUpMS is from the last byte sent to the end of the wait, for a response that ended by
	// timeout, and OpenedMS how long its connection took to open: a slow program has a
	// connection that opens fast.
	GaveUpMS *float64 `json:"gave_up_ms,omitzero"`
	OpenedMS *float64 `json:"opened_ms,omitzero"`
	Tags     []string `json:"tags,omitempty"`
	// Rules is what those of the proxy did, one sentence each.
	Rules []string `json:"rules,omitempty"`
	// Callbacks counts by type what the hooks of the request received so far.
	Callbacks map[string]int `json:"callbacks,omitempty" mask:"-"`
}

func newExchange(e store.Exchange) Exchange {
	v := Exchange{
		ID: exchangeID(e.ID), Actor: e.Actor, At: e.At, Scheme: e.Scheme, Host: e.Host, Port: e.Port,
		Method: e.Method, Path: e.Path, Status: e.Status, Type: e.Type, Outcome: e.Outcome, Assumed: e.Assumed, NotSent: e.Unsent,
		RequestSize: e.RequestSize, ResponseSize: e.ResponseSize, Tags: e.Tags,
		Open: e.Outcome == "" && e.Unsent == "", Rules: e.Rules, Stream: e.Stream, Reset: e.Reset, Callbacks: e.Callbacks,
	}
	if e.Streams() {
		v.Protocol = e.Protocol
	}
	if e.Sequence != 0 {
		v.Sequence = sequenceID(e.Sequence)
	}
	if e.Base != 0 {
		if v.Base = exchangeID(e.Base); e.BasePath != e.Path {
			v.BasePath = e.BasePath
		}
		v.Changed = e.Changed
	}
	if e.Wait >= 0 {
		wait := toMillis(e.Wait)
		v.WaitMS = &wait
		if whole := toMillis(e.Whole); whole >= wait+500 && whole >= wait*1.5 {
			v.WholeMS = &whole
		}
	}
	if e.Gave >= 0 {
		gave := toMillis(e.Gave)
		v.GaveUpMS = &gave
	}
	if e.Opened >= 0 {
		opened := toMillis(e.Opened)
		v.OpenedMS = &opened
	}
	return v
}

// took is how long the answer of an exchange took, to its last byte.
func (e *Exchange) took() *float64 {
	if e.WholeMS != nil {
		return e.WholeMS
	}
	return e.WaitMS
}

// A Notice is an anomaly in a message.
type Notice struct {
	Kind   string `json:"kind" mask:"-"`
	Offset int    `json:"offset"` // in the bytes on the wire
	Count  int    `json:"count"`
	Detail string `json:"detail"`
}

func newNotices(all []engine.Notice) []Notice {
	var views []Notice
	for _, n := range all {
		views = append(views, Notice{Kind: string(n.Kind), Offset: n.Offset, Count: n.Count, Detail: n.Detail})
	}
	return views
}

// An Excerpt is a part of a content, or its description when it is binary.
type Excerpt struct {
	// Content is empty for binary data, which Binary describes.
	Content Bytes  `json:"content,omitzero"`
	Binary  string `json:"binary,omitzero"`
	// From is where Content starts in the whole, which has Size bytes. A body is
	// counted without its chunks and its compression.
	From int `json:"from"`
	Size int `json:"size"`
	// Encoding is the compression undone, and Problem why the content is not whole
	// or not decoded.
	Encoding string `json:"encoding,omitzero"`
	Problem  string `json:"problem,omitzero"`
	// Wire is what a body took on the network, when that is not its size.
	Wire int64 `json:"wire,omitzero"`
}

// Length is the number of bytes shown.
func (e *Excerpt) Length() int {
	if e.Content.Text != nil {
		return len(*e.Content.Text)
	}
	return len(e.Content.Base64)
}

// excerpt takes at most length bytes from an offset. It cuts between two
// characters when it can.
// onWire says how much of the network a body took, when it is not its size: it had chunks,
// or it was compressed.
func (m *message) onWire(encoding string) int64 {
	if encoding == "" && len(m.Content()) == len(m.Body.Bytes) {
		return 0
	}
	return m.size - int64(len(m.head()))
}

func excerpt(content []byte, from, length int) *Excerpt {
	e := &Excerpt{From: min(from, len(content)), Size: len(content)}
	part := content[e.From:]
	if len(part) > length {
		end := length
		for back := 0; back < utf8.UTFMax-1 && end > 1 && !utf8.RuneStart(part[end]); back++ {
			end--
		}
		if !utf8.RuneStart(part[end]) {
			end = length
		}
		part = part[:end]
	}
	if !isText(part) {
		e.Binary = fmt.Sprintf("binary data, starts with %x", part[:min(len(part), 16)])
		return e
	}
	e.Content = NewBytes(part)
	return e
}

// isText tells what can be read from what cannot. Old character sets are text
// although they are not valid UTF-8.
func isText(data []byte) bool {
	sample := data[:min(len(data), 4096)]
	if bytes.IndexByte(sample, 0) >= 0 {
		return false
	}
	odd := 0
	for _, c := range sample {
		if c < ' ' && !strings.ContainsRune("\t\n\r\f\x1b", rune(c)) || c == 0x7f {
			odd++
		}
	}
	return odd*50 <= len(sample)
}
