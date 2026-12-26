package service

import (
	"bufio"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"math"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"runtime/debug"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"encoding/json/jsontext"
	"encoding/json/v2"

	"github.com/JoshuaMart/voight/engine"
	"github.com/JoshuaMart/voight/internal/mask"
	"github.com/JoshuaMart/voight/internal/store"
)

// A HARRequest names the file to write, by its absolute path, and selects the
// exchanges to put in it: all of them without a filter.
type HARRequest struct {
	File string `json:"file"`
	SearchRequest
}

// Asks implements [Asker].
func (r HARRequest) Asks() (about, what string) {
	var w words
	w.value("to", r.File)
	if _, filter := r.SearchRequest.Asks(); filter != "" {
		w.add("%s", filter)
	}
	return "", w.String()
}

// A HARExport is a HAR file just written.
type HARExport struct {
	File      string `json:"file"`
	Exchanges int    `json:"exchanges"`
	// Masked is true for an agent: the file has labels in place of the secrets.
	Masked bool `json:"masked,omitzero"`
	// Lost is what the format cannot hold. The comment of each entry says it too.
	Lost []Loss `json:"lost,omitempty"`
	// Unwritten are the sequences whose exchanges are not there, since they cannot
	// be recorded yet.
	Unwritten []string `json:"unwritten,omitempty"`
}

// A Loss is something missing from the entries of a HAR file.
type Loss struct {
	What      string `json:"what"`
	Exchanges int    `json:"exchanges"`
}

// What an entry may lack. HAR describes well-formed messages, whole and paired.
const (
	lostHead        = "the exact bytes of a head that HAR cannot write"
	lostNoRequest   = "the request: the target answered without one"
	lostNoResponse  = "the response: there is none"
	lostNotSent     = "the send itself: the request did not leave"
	lostEnd         = "the end of the response: it did not come whole"
	lostOpen        = "the end of the response: it was still coming"
	lostCut         = "the end of a body that was not kept whole"
	lostDecoding    = "the text of a body that cannot be decoded: it is as received"
	lostBinary      = "the binary body of a request: only the field _base64 has it, which other tools ignore"
	lostInterim     = "the interim responses"
	lostTrailers    = "the trailers"
	lostLeftover    = "what came after the last response asked for"
	lostBrowser     = "what the browser sent or received before a rule changed it"
	lostRaw         = "the bytes that followed a change of protocol"
	lostCallbacks   = "what the hooks of the request received"
	lostUncertainty = "the doubt on the pairing: nothing proves that the response answers this request"
)

const harComment = "Exported by Voight. The bodies are without their chunks and their compression, and the times to open the connections are not here. " +
	"The comment of each entry has its identifier in the project %q, and what this format cannot hold of it."

type (
	harEntry struct {
		Started    string      `json:"startedDateTime"`
		Time       float64     `json:"time"`
		Request    harRequest  `json:"request"`
		Response   harResponse `json:"response"`
		Cache      struct{}    `json:"cache"`
		Timings    harTimings  `json:"timings"`
		Server     string      `json:"serverIPAddress,omitempty"`
		Connection string      `json:"connection,omitempty"`
		Comment    string      `json:"comment"`
		// The names are those that Chrome gives.
		Type     string         `json:"_resourceType,omitempty" mask:"-"`
		Messages []harWebSocket `json:"_webSocketMessages,omitempty"`

		lost []string
	}
	harWebSocket struct {
		Type   string  `json:"type" mask:"-"` // "send" or "receive"
		Time   float64 `json:"time"`          // seconds since 1970
		Opcode int     `json:"opcode"`
		Data   string  `json:"data"` // in base64 unless it is a text
	}
	harMessage struct {
		Version     string      `json:"httpVersion"`
		Cookies     []harCookie `json:"cookies"`
		Headers     []harField  `json:"headers"`
		HeadersSize int         `json:"headersSize"`
		BodySize    int64       `json:"bodySize"`
	}
	harRequest struct {
		Method string `json:"method"`
		URL    string `json:"url"`
		harMessage
		Query []harField `json:"queryString"`
		Post  *harPost   `json:"postData,omitzero"`
	}
	harPost struct {
		Type   string     `json:"mimeType"`
		Params []harField `json:"params"`
		Text   string     `json:"text"`
		Base64 []byte     `json:"_base64,omitempty"`
	}
	harResponse struct {
		Status int    `json:"status"`
		Text   string `json:"statusText"`
		harMessage
		Content  harContent `json:"content"`
		Redirect string     `json:"redirectURL"`
	}
	harContent struct {
		Size        int64  `json:"size"`
		Compression int64  `json:"compression,omitzero"`
		Type        string `json:"mimeType"`
		Text        string `json:"text,omitempty"`
		Encoding    string `json:"encoding,omitempty" mask:"-"`
	}
	harField struct {
		Name  string `json:"name"`
		Value string `json:"value"`
	}
	harCookie struct {
		Name     string `json:"name"`
		Value    string `json:"value"`
		Path     string `json:"path,omitempty"`
		Domain   string `json:"domain,omitempty"`
		Expires  string `json:"expires,omitempty"`
		HTTPOnly bool   `json:"httpOnly,omitzero"`
		Secure   bool   `json:"secure,omitzero"`
	}
	harTimings struct {
		Blocked float64 `json:"blocked"` // -1 when unknown, as the next two
		DNS     float64 `json:"dns"`
		Connect float64 `json:"connect"`
		Send    float64 `json:"send"`
		Wait    float64 `json:"wait"`
		Receive float64 `json:"receive"`
	}
)

// ExportHAR writes the exchanges selected to a new HAR 1.2 file, the oldest
// first. The file of the owner has their secrets in clear, as the project does, and
// that of an agent does not.
func (s *Service) ExportHAR(ctx context.Context, actor string, r HARRequest) (answer *HARExport, err error) {
	filter, err := r.filter()
	if err != nil {
		return nil, err
	}
	if !filepath.IsAbs(r.File) {
		return nil, invalid("%q is not an absolute path", r.File)
	}
	ctx, p, done, err := enter(ctx, s, actor, &answer, &err)
	if err != nil {
		return nil, err
	}
	defer done()
	limit := r.Limit
	if limit == 0 {
		limit = math.MaxInt32
	}
	export := &HARExport{File: r.File, Masked: p.secrets != nil}
	for _, id := range p.store.Unwritten() {
		export.Unwritten = append(export.Unwritten, sequenceID(id))
	}
	found, err := p.search(ctx, filter, r.SearchRequest, limit)
	if err != nil {
		return nil, p.failure(ctx, err)
	}
	file, err := os.OpenFile(r.File, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if errors.Is(err, fs.ErrExist) {
		return nil, invalid("%s already exists", r.File)
	}
	if err != nil {
		return nil, wrap(err, "")
	}
	err = p.writeHAR(ctx, file, found, export)
	if err = errors.Join(err, file.Close()); err != nil {
		os.Remove(r.File)
		return nil, p.failure(ctx, err)
	}
	return export, nil
}

// failure prefers the reason why the context ended to what it made fail.
func (p *project) failure(ctx context.Context, err error) error {
	if cause := context.Cause(ctx); cause != nil {
		err = cause
	}
	return wrap(err, "")
}

func (p *reader) writeHAR(ctx context.Context, file io.Writer, found []store.Exchange, export *HARExport) error {
	version := "devel"
	if info, ok := debug.ReadBuildInfo(); ok && info.Main.Version != "" {
		version = info.Main.Version
	}
	head, err := json.Marshal(map[string]any{
		"version": "1.2", "creator": map[string]string{"name": "Voight", "version": version}, "comment": fmt.Sprintf(harComment, p.name),
	}, json.Deterministic(true))
	if err != nil {
		return err
	}
	w := bufio.NewWriterSize(file, 1<<20)
	fmt.Fprintf(w, "{\"log\":%s,\"entries\":[", head[:len(head)-1])
	lost := map[string]int{}
	for i, e := range slices.Backward(found) {
		if err := ctx.Err(); err != nil {
			return err
		}
		entry, err := p.harEntry(ctx, e)
		if err != nil {
			return fmt.Errorf("%s: %w", exchangeID(e.ID), err)
		}
		for _, what := range entry.lost {
			lost[what]++
		}
		if i < len(found)-1 {
			w.WriteByte(',')
		}
		w.WriteByte('\n')
		if p.secrets != nil {
			entry = rewrite(reflect.ValueOf(entry), p).Interface().(*harEntry)
		}
		if err := json.MarshalWrite(w, entry, jsontext.AllowInvalidUTF8(true)); err != nil {
			return err
		}
	}
	w.WriteString("\n]}}\n")
	export.Exchanges = len(found)
	for what, count := range lost {
		export.Lost = append(export.Lost, Loss{What: what, Exchanges: count})
	}
	slices.SortFunc(export.Lost, func(a, b Loss) int {
		if a.Exchanges != b.Exchanges {
			return b.Exchanges - a.Exchanges
		}
		return strings.Compare(a.What, b.What)
	})
	return w.Flush()
}

func (p *reader) harEntry(ctx context.Context, e store.Exchange) (*harEntry, error) {
	entry := &harEntry{Started: e.At.Format(time.RFC3339Nano)}
	entry.Timings = harTimings{Blocked: -1, DNS: -1, Connect: -1}
	entry.Request.harMessage, entry.Response.harMessage = noMessage, noMessage
	entry.Request.URL, entry.Request.Query = harURL(e), []harField{}
	entry.Response.Content.Type = "x-unknown"
	lose := func(what string) {
		if !slices.Contains(entry.lost, what) {
			entry.lost = append(entry.lost, what)
		}
	}

	responses, err := p.store.Responses(ctx, e.ID)
	if err != nil {
		return nil, err
	}
	resp := final(responses)
	req, err := p.request(ctx, e.ID, resp)
	switch {
	case errors.Is(err, store.ErrNotFound):
		lose(lostNoRequest)
	case err != nil:
		return nil, err
	default:
		entry.Request.set(p, req, lose)
		if !req.start.IsZero() && !req.end.IsZero() {
			entry.Timings.Send = toMillis(req.end.Sub(req.start))
		}
	}
	if e.Wait > 0 {
		entry.Timings.Wait = toMillis(e.Wait)
	}
	switch {
	case e.Unsent != "":
		lose(lostNotSent)
	case resp == nil:
		lose(lostNoResponse)
	default:
		entry.Response.set(p, resp, lose)
		if !resp.start.IsZero() && !resp.end.IsZero() {
			entry.Timings.Receive = toMillis(resp.end.Sub(resp.start))
		}
		switch e.Outcome {
		case string(engine.OutcomeComplete):
		case "":
			lose(lostOpen)
		default:
			// A response may be whole, and come once the browser has left.
			if e.Outcome != store.OutcomeClientClosed || !resp.Complete {
				lose(lostEnd)
			}
		}
	}
	entry.Time = entry.Timings.Send + entry.Timings.Wait + entry.Timings.Receive
	if slices.ContainsFunc(responses, func(r store.Response) bool { return r.Interim }) {
		lose(lostInterim)
	}
	leftover, err := p.store.Leftover(ctx, e.ID)
	if err != nil {
		return nil, err
	}
	if leftover != nil {
		lose(lostLeftover)
	}
	if e.Assumed {
		lose(lostUncertainty)
	}
	if sent, received, err := p.store.BrowserSide(ctx, e.ID); err != nil {
		return nil, err
	} else if sent != nil || received != nil {
		lose(lostBrowser)
	}
	if len(e.Callbacks) > 0 {
		lose(lostCallbacks)
	}
	if e.Connection != 0 {
		connection, err := p.store.Connection(ctx, e.Connection)
		if err != nil {
			return nil, err
		}
		entry.Connection = fmt.Sprint(connection.ID)
		entry.Server, _, _ = net.SplitHostPort(connection.Remote)
		if e.Status == http.StatusSwitchingProtocols && (connection.Unparsed > 0 || leftover != nil) {
			lose(lostRaw)
		}
	}
	if e.Status == http.StatusSwitchingProtocols {
		err := p.store.Messages(ctx, e.ID, 1, func(m store.Message) bool {
			entry.Type = "websocket"
			message := harWebSocket{Type: "receive", Time: float64(m.At.UnixMicro()) / 1e6, Opcode: m.Opcode}
			if m.Outgoing {
				message.Type = "send"
			}
			data := p.messageData(m)
			if message.Data = string(data); m.Opcode != 1 || !utf8.Valid(data) {
				message.Data = base64.StdEncoding.EncodeToString(data)
			}
			if m.Size > int64(len(m.Data)) {
				lose(lostCut)
			}
			entry.Messages = append(entry.Messages, message)
			return ctx.Err() == nil
		})
		if err != nil {
			return nil, err
		}
	}
	entry.Comment, err = p.harComment(ctx, e, entry.lost)
	return entry, err
}

// harComment tells what HAR has no field for.
func (p *project) harComment(ctx context.Context, e store.Exchange, lost []string) (string, error) {
	parts := []string{exchangeID(e.ID) + " by " + e.Actor}
	if e.Unsent != "" {
		parts = append(parts, "not sent: "+e.Unsent)
	} else if e.Outcome != "" && e.Outcome != string(engine.OutcomeComplete) {
		parts = append(parts, "ended by: "+e.Outcome)
	}
	if e.Reset != "" {
		parts = append(parts, "stream ended by: "+e.Reset)
	}
	parts = append(parts, e.Rules...)
	if len(e.Callbacks) > 0 {
		parts = append(parts, "callbacks: "+CountCallbacks(e.Callbacks))
	}
	if len(e.Tags) > 0 {
		parts = append(parts, "tags: "+strings.Join(e.Tags, ", "))
	}
	notes, err := p.store.Notes(ctx, e.ID)
	if err != nil {
		return "", err
	}
	for _, n := range notes {
		parts = append(parts, "note by "+n.Actor+": "+n.Text)
	}
	if len(lost) > 0 {
		parts = append(parts, "missing here: "+strings.Join(lost, "; "))
	}
	return strings.Join(parts, ". "), nil
}

// CountCallbacks writes how many callbacks of each type came, such as "2 dns, 1 http".
func CountCallbacks(byType map[string]int) string {
	var parts []string
	for _, kind := range slices.Sorted(maps.Keys(byType)) {
		parts = append(parts, fmt.Sprintf("%d %s", byType[kind], kind))
	}
	return strings.Join(parts, ", ")
}

var noMessage = harMessage{Cookies: []harCookie{}, Headers: []harField{}, HeadersSize: -1, BodySize: -1}

func harURL(e store.Exchange) string {
	host := e.Host
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	if e.Scheme == engine.SchemeHTTP && e.Port != 80 || e.Scheme == engine.SchemeHTTPS && e.Port != 443 {
		host = fmt.Sprintf("%s:%d", host, e.Port)
	}
	path := e.Path
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	return e.Scheme + "://" + host + strings.ToValidUTF8(path, "\uFFFD")
}

// set fills what requests and responses share. startLine is what an importer
// writes from the other fields: when the head it makes is not the one recorded,
// something is lost.
func (h *harMessage) set(v *reader, m *message, startLine string, lose func(string)) {
	if v.secrets != nil {
		learnHead(v.secrets, m.head(), m.listed()) // it may have come since the start of the export
	}
	h.Cookies, h.Headers = []harCookie{}, []harField{}
	written := startLine + "\r\n"
	for _, header := range m.Headers {
		field := harField{Name: valid(header.Name.Bytes), Value: valid(header.Value.Bytes)}
		written += field.Name + ": " + field.Value + "\r\n"
		field.Value = v.secrets.Field(field.Name, field.Value)
		h.Headers = append(h.Headers, field)
	}
	head := m.head()
	if m.listed() {
		// The size of its frames is not that of the listing.
		h.HeadersSize = -1
		if !utf8.Valid(head) {
			lose(lostHead)
		}
	} else if h.HeadersSize = len(head); written+"\r\n" != string(head) {
		lose(lostHead)
	}
	h.BodySize = m.size - int64(len(head))
	if len(m.Trailers) > 0 {
		lose(lostTrailers)
	}
	if m.size > m.kept {
		lose(lostCut)
	}
}

func valid(b []byte) string { return strings.ToValidUTF8(string(b), "\uFFFD") }

func (h *harRequest) set(v *reader, m *message, lose func(string)) {
	req := parseRequest(m.record, m.listed())
	h.Method, h.Version = valid(req.Method.Bytes), valid(req.Version.Bytes)
	h.harMessage.set(v, m, h.Method+" "+valid(req.Target.Bytes)+" "+h.Version, lose)
	for _, header := range m.Lookup("Cookie") {
		for pair := range strings.SplitSeq(v.secrets.Field(mask.Cookie, valid(header.Value.Bytes)), ";") {
			name, value, _ := strings.Cut(strings.TrimSpace(pair), "=")
			h.Cookies = append(h.Cookies, harCookie{Name: name, Value: value})
		}
	}
	// A secret is masked before it is cut in fields.
	if _, query, found := strings.Cut(valid(v.text(req.Target.Bytes, false)), "?"); found {
		h.Query = harFields(query)
	}
	content, _, problem := v.body(m)
	if problem != "" && m.size == m.kept {
		lose(lostDecoding)
	}
	if len(content) == 0 {
		return
	}
	h.Post = &harPost{Type: contentType(m), Params: []harField{}}
	if !utf8.Valid(content) {
		h.Post.Base64 = content
		lose(lostBinary)
		return
	}
	h.Post.Text = string(content)
	if strings.HasPrefix(strings.ToLower(h.Post.Type), "application/x-www-form-urlencoded") {
		h.Post.Params = harFields(h.Post.Text)
	}
}

func (h *harResponse) set(v *reader, m *message, lose func(string)) {
	resp := parseResponse(m.head(), m.listed(), "HEAD")
	h.Status, h.Text, h.Version = resp.Status, valid(resp.Reason.Bytes), valid(resp.Version.Bytes)
	h.harMessage.set(v, m, fmt.Sprintf("%s %03d %s", h.Version, h.Status, h.Text), lose)
	for _, header := range m.Lookup("Set-Cookie") {
		if c, err := http.ParseSetCookie(valid(header.Value.Bytes)); err == nil {
			_, value, _ := strings.Cut(v.secrets.Field(mask.SetCookie, c.Name+"="+c.Value), "=")
			cookie := harCookie{Name: c.Name, Value: value, Path: c.Path, Domain: c.Domain, HTTPOnly: c.HttpOnly, Secure: c.Secure}
			if !c.Expires.IsZero() {
				cookie.Expires = c.Expires.Format(time.RFC3339)
			}
			h.Cookies = append(h.Cookies, cookie)
		}
	}
	if locations := m.Lookup("Location"); len(locations) > 0 {
		h.Redirect = valid(locations[0].Value.Bytes)
	}
	content, _, problem := v.body(m)
	if problem != "" && m.size == m.kept {
		lose(lostDecoding)
	}
	h.Content = harContent{Size: int64(len(content)), Type: contentType(m)}
	if m.size == m.kept {
		h.Content.Compression = max(0, h.Content.Size-int64(len(m.Content())))
	}
	if utf8.Valid(content) {
		h.Content.Text = string(content)
		return
	}
	encoded, _ := json.Marshal(content) // base64, between quotes
	h.Content.Text, h.Content.Encoding = strings.Trim(string(encoded), `"`), "base64"
}

func contentType(m *message) string {
	if types := m.Lookup("Content-Type"); len(types) > 0 {
		return valid(types[0].Value.Bytes)
	}
	return "x-unknown"
}

func harFields(form string) []harField {
	fields := []harField{}
	for pair := range strings.SplitSeq(form, "&") {
		if pair == "" {
			continue
		}
		name, value, _ := strings.Cut(pair, "=")
		fields = append(fields, harField{Name: valid([]byte(unescape(name))), Value: valid([]byte(unescape(value)))})
	}
	return fields
}
