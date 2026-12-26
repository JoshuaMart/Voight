package store

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"

	"github.com/JoshuaMart/voight/engine"
)

// Heads is where the secrets of an exchange are.
type Heads struct {
	Exchange int64
	// Open is true while more may come.
	Open bool
	// Heads are those of the messages, the request first. A body may follow the
	// head of a request. In HTTP/2, Listing is true and they are listings.
	Heads   [][]byte
	Listing bool
	// Leftover is what came after the last response expected.
	Leftover []byte
}

// headStart is how much of a request is read to find its head. Few are longer,
// and an upload is not read whole.
const headStart = 16 << 10

// Heads returns the heads of the exchanges after one, in their order, at most
// limit, or those of the exchanges given.
func (s *Store) Heads(ctx context.Context, after int64, limit int, only []int64) ([]Heads, error) {
	where, args := "e.id > ? ORDER BY e.id LIMIT ?", []any{after, limit}
	if only != nil {
		list, err := json.Marshal(only)
		if err != nil {
			return nil, err
		}
		where, args = "e.id IN (SELECT value FROM json_each(?)) ORDER BY e.id", []any{string(list)}
	}
	rows, err := s.reads.QueryContext(ctx, `SELECT e.id, e.outcome IS NULL AND e.unsent = '', q.id IS NOT NULL, coalesce(q.size, 0),
		CASE WHEN q.start IS NOT NULL THEN (SELECT substr(b.data, q.start - s.start + 1, min(q.size, ?1)) FROM send s JOIN blob b ON b.id = s.blob_id
			WHERE s.connection_id = q.connection_id AND s.start <= q.start ORDER BY s.start DESC, s.id DESC LIMIT 1) END,
		(SELECT substr(data, 1, ?1) FROM blob WHERE id = q.blob_id),
		(SELECT b.data FROM connection c JOIN blob b ON b.id = c.leftover_id WHERE c.id = e.connection_id AND c.leftover_exchange_id = e.id),
		e.protocol = 'h2', (SELECT substr(data, 1, ?1) FROM blob WHERE id = q.listing_id), e.unsent = ''
		FROM exchange e LEFT JOIN request q ON q.exchange_id = e.id WHERE `+where, append([]any{headStart}, args...)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	all := []Heads{}
	var whole []int // those whose request has to be read in full
	at := map[int64]int{}
	for rows.Next() {
		var h Heads
		var asked, left bool
		var size int64
		var sent, other, listing []byte
		if err := rows.Scan(&h.Exchange, &h.Open, &asked, &size, &sent, &other, &h.Leftover, &h.Listing, &listing, &left); err != nil {
			return nil, err
		}
		if h.Listing {
			// Until its request has left, its head is in the journal.
			if sent = listing; asked && left && int64(len(sent)) < size && !hasHead(sent) {
				whole = append(whole, len(all))
			}
		} else if asked && other == nil && int64(len(sent)) < size && !hasHead(sent) {
			whole = append(whole, len(all))
		}
		h.Heads = append(h.Heads, sent, other)
		at[h.Exchange] = len(all)
		all = append(all, h)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil || len(all) == 0 {
		return all, err
	}
	for _, i := range whole {
		r, err := s.Request(ctx, all[i].Exchange)
		if err != nil {
			return nil, err
		}
		all[i].Heads[0] = r.Bytes
	}
	responses, err := s.reads.QueryContext(ctx, `SELECT r.exchange_id, r.head, (SELECT substr(data, 1, ?) FROM blob WHERE id = r.changed_id)
		FROM response r WHERE r.exchange_id BETWEEN ? AND ? ORDER BY r.exchange_id, r.id`, headStart, all[0].Exchange, all[len(all)-1].Exchange)
	if err != nil {
		return nil, err
	}
	defer responses.Close()
	for responses.Next() {
		var id int64
		var head, changed []byte
		if err := responses.Scan(&id, &head, &changed); err != nil {
			return nil, err
		}
		if i, asked := at[id]; asked {
			all[i].Heads = append(all[i].Heads, head, changed)
		}
	}
	return all, responses.Err()
}

// Sent gives to yield all that the sequences send, one connection after the other,
// from the send that follows one on. It returns the last send. Their exchanges are
// not there before they end, and what goes in a tunnel is in none. In HTTP/2, it
// gives the listing of each request, those that frames make included.
func (s *Store) Sent(ctx context.Context, after int64, yield func(data []byte, listing bool)) (last int64, err error) {
	rows, err := s.reads.QueryContext(ctx, `SELECT s.id, s.connection_id, b.data, coalesce(s.stream, 0), c.protocol = 'h2' FROM send s JOIN blob b ON b.id = s.blob_id
		JOIN connection c ON c.id = s.connection_id WHERE s.step IS NOT NULL AND s.id > ? ORDER BY s.id`, after)
	if err != nil {
		return after, err
	}
	defer rows.Close()
	var all []byte
	frames := false // all has frames
	flush := func() {
		if frames {
			for _, listing := range framed(all) {
				yield(listing, true)
			}
		} else if len(all) > 0 {
			yield(all, false)
		}
		all = nil
	}
	connection := int64(0)
	last = after
	for rows.Next() {
		var id, on, stream int64
		var data []byte
		var streams bool
		if err := rows.Scan(&id, &on, &data, &stream, &streams); err != nil {
			return after, err
		}
		if on != connection {
			flush()
		}
		if connection, last, frames = on, id, streams; stream != 0 {
			yield(data, true)
		} else {
			all = append(all, data...)
		}
	}
	if err := rows.Err(); err != nil {
		return after, err
	}
	flush()
	return last, nil
}

// framed returns the listings of the requests that frames make.
func framed(data []byte) (listings [][]byte) {
	parts, _ := engine.ReadStreams(data)
	for _, e := range (&engine.StreamTranscript{Sent: parts}).Read().Exchanges {
		listings = append(listings, e.Request.Listing())
	}
	return listings
}

func hasHead(data []byte) bool {
	return bytes.Contains(data, []byte("\n\r\n")) || bytes.Contains(data, []byte("\n\n"))
}

// SettingsSince returns the values that the settings with a prefix took after a
// change, and the last change looked at.
func (s *Store) SettingsSince(ctx context.Context, prefix string, after int64) (values []json.RawMessage, last int64, err error) {
	rows, err := s.reads.QueryContext(ctx, "SELECT id, name, value FROM setting WHERE id > ? ORDER BY id", after)
	if err != nil {
		return nil, after, err
	}
	defer rows.Close()
	last = after
	for rows.Next() {
		var name, value string
		if err := rows.Scan(&last, &name, &value); err != nil {
			return nil, after, err
		}
		if strings.HasPrefix(name, prefix) {
			values = append(values, json.RawMessage(value))
		}
	}
	return values, last, rows.Err()
}

// Templates returns what was asked for in the sends that have the request of an
// exchange, where the names of secrets were replaced.
func (s *Store) Templates(ctx context.Context, exchange int64) (all [][]byte, err error) {
	rows, err := s.reads.QueryContext(ctx, `SELECT t.data FROM request q JOIN exchange e ON e.id = q.exchange_id JOIN send s ON s.connection_id = q.connection_id
		JOIN blob b ON b.id = s.blob_id JOIN blob t ON t.id = s.template_id
		WHERE q.exchange_id = ? AND CASE WHEN q.start IS NULL THEN s.stream = e.stream
		ELSE s.start < q.start + q.size AND s.start + b.size > q.start END ORDER BY s.start, s.id`, exchange)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var data []byte
		if err := rows.Scan(&data); err != nil {
			return nil, err
		}
		all = append(all, data)
	}
	return all, rows.Err()
}

// A Blanker takes secrets out of a project.
type Blanker struct {
	// Blank replaces the bytes of the secrets, and keeps the size of the data. cut
	// is true when the end of the data is missing.
	Blank func(data []byte, cut bool) []byte
	// Clean tells whether the body of a message, as a reader sees it, has no secret
	// left.
	Clean func(Piece) bool
	// Callback replaces those of an interaction whose end is missing: Blank does not see
	// where, since the data is JSON.
	Callback func(data []byte) []byte
}

// A Piece is a message whose body may hide a secret.
type Piece struct {
	Head, Body []byte
	Response   bool
	Listing    bool   // of HTTP/2
	Method     string // of the request
	Cut        bool   // its end is missing
}

// ExportBlank writes the project to a new file without its secrets. work is a
// path for a complete copy, which is removed at the end. learn reads the copy
// first: it may have more than what the project had before the call. Then each
// blanker goes over all of it, one after the other.
func (s *Store) ExportBlank(ctx context.Context, path, work string, learn func(*Store) error, blankers ...Blanker) (err error) {
	if _, err := os.Lstat(path); err == nil {
		return os.ErrExist
	}
	if err := s.Export(ctx, work); err != nil {
		return err
	}
	defer func() {
		for _, suffix := range []string{"", "-wal", "-shm", "-journal"} {
			os.Remove(work + suffix)
		}
	}()
	db, err := connect(work)
	if err != nil {
		return err
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	if err := learn(&Store{path: work, reads: db}); err != nil {
		return err
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, b := range blankers {
		if err := b.apply(ctx, tx); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	// The pages that the changes freed still have the old bytes: this copy has
	// none of them.
	return (&Store{path: work}).Export(ctx, path)
}

// blanked are the columns that have more than words of Voight, with what tells
// that their end is missing.
var blanked = []struct{ table, key, column, cut string }{
	{"blob", "id", "data", "size > length(data)"},
	{"response", "id", "head", "NOT complete AND blob_id IS NULL"},
	{"response", "id", "method", "0"},
	{"exchange", "id", "method", "0"},
	{"exchange", "id", "path", "0"},
	{"exchange", "id", "type", "0"},
	{"exchange", "id", "unsent", "0"},
	{"exchange", "id", "rules", "0"},
	{"sequence", "id", "error", "0"},
	{"exchange", "id", "reset", "0"},
	{"connection", "id", "name", "0"},
	{"connection", "id", "error", "0"},
	{"connection", "id", "tls", "0"},
	{"connection", "id", "client_tls", "0"},
	{"message", "id", "problem", "0"},
	{"note", "id", "text", "0"},
	{"setting", "id", "value", "0"},
	{"gap", "id", "reason", "0"},
	{"interaction", "id", "data", "0"},
	{"identity", "id", "hosts", "0"},
	{"credential", "id", "name", "0"},
	{"call", "id", "about", "0"},
	{"call", "id", "asked", "0"},
	{"call", "id", "found", "0"},
	{"call", "id", "error", "0"},
}

func (b Blanker) apply(ctx context.Context, tx *sql.Tx) error {
	// First: a piece blanked alone would no longer match with the next one.
	if err := b.sends(ctx, tx); err != nil {
		return err
	}
	for _, c := range blanked {
		for last := int64(0); ; {
			var data []byte
			var cut bool
			err := tx.QueryRowContext(ctx, "SELECT "+c.key+", CAST("+c.column+" AS BLOB), "+c.cut+" FROM "+c.table+
				" WHERE "+c.key+" > ? AND "+c.column+" IS NOT NULL ORDER BY "+c.key+" LIMIT 1", last).Scan(&last, &data, &cut)
			if errors.Is(err, sql.ErrNoRows) {
				break
			}
			if err != nil {
				return err
			}
			clean := b.Blank(data, cut)
			if bytes.Equal(clean, data) {
				continue
			}
			set, value := c.column+" = ?", any(string(clean))
			if c.table == "blob" {
				set = "hash = NULL, " + set // that of bytes that are no longer there
			}
			if c.table == "blob" || c.column == "head" || c.table == "interaction" {
				value = clean
			}
			if _, err := tx.ExecContext(ctx, "UPDATE "+c.table+" SET "+set+" WHERE "+c.key+" = ?", value, last); err != nil {
				return err
			}
		}
	}
	// The corrections of the routes go: one may have a piece of a secret with a slash.
	if _, err := tx.ExecContext(ctx, "DELETE FROM setting WHERE name LIKE 'route %'"); err != nil {
		return err
	}
	// The values of the identities, the short ones too: a mask leaves those out.
	if _, err := tx.ExecContext(ctx, "UPDATE credential SET value = CAST(replace(hex(zeroblob(length(value))), '00', '*') AS BLOB)"); err != nil {
		return err
	}
	for _, rest := range []func(context.Context, *sql.Tx) error{b.callbacks, b.tags, b.steps, b.responses, b.messages, b.arriving} {
		if err := rest(ctx, tx); err != nil {
			return err
		}
	}
	return nil
}

// callbacks looks again at the interactions that the server cut.
func (b Blanker) callbacks(ctx context.Context, tx *sql.Tx) error {
	ids, err := column[int64](tx, "SELECT id FROM interaction WHERE instr(data, CAST('truncated' AS BLOB))")
	if err != nil {
		return err
	}
	for _, id := range ids {
		var data []byte
		if err := tx.QueryRowContext(ctx, "SELECT data FROM interaction WHERE id = ?", id).Scan(&data); err != nil {
			return err
		}
		if clean := b.Callback(data); !bytes.Equal(clean, data) {
			if _, err := tx.ExecContext(ctx, "UPDATE interaction SET data = ? WHERE id = ?", clean, id); err != nil {
				return err
			}
		}
	}
	return nil
}

// tags and steps have no key of one column.
func (b Blanker) tags(ctx context.Context, tx *sql.Tx) error {
	names, err := column[string](tx, "SELECT DISTINCT name FROM tag")
	if err != nil {
		return err
	}
	for _, name := range names {
		if clean := string(b.Blank([]byte(name), false)); clean != name {
			if _, err := tx.ExecContext(ctx, "UPDATE OR REPLACE tag SET name = ? WHERE name = ?", clean, name); err != nil {
				return err
			}
		}
	}
	return nil
}

func (b Blanker) steps(ctx context.Context, tx *sql.Tx) error {
	for _, name := range []string{"detail", "error"} {
		values, err := column[string](tx, "SELECT DISTINCT "+name+" FROM step")
		if err != nil {
			return err
		}
		for _, value := range values {
			if clean := string(b.Blank([]byte(value), false)); clean != value {
				if _, err := tx.ExecContext(ctx, "UPDATE step SET "+name+" = ? WHERE "+name+" = ?", clean, value); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// sends looks for what is cut between two sends of a sequence.
func (b Blanker) sends(ctx context.Context, tx *sql.Tx) error {
	connections, err := column[int64](tx, "SELECT connection_id FROM send WHERE step IS NOT NULL GROUP BY connection_id HAVING count(*) > 1")
	if err != nil {
		return err
	}
	for _, connection := range connections {
		for _, name := range []string{"blob_id", "template_id"} {
			blobs, err := column[int64](tx, "SELECT coalesce("+name+", blob_id) FROM send WHERE connection_id = ? ORDER BY id", connection)
			if err != nil {
				return err
			}
			var all []byte
			ends := make([]int, len(blobs))
			for i, blob := range blobs {
				var data []byte
				if err := tx.QueryRowContext(ctx, "SELECT data FROM blob WHERE id = ?", blob).Scan(&data); err != nil {
					return err
				}
				all = append(all, data...)
				ends[i] = len(all)
			}
			clean, from := b.Blank(all, false), 0
			for i, end := range ends {
				if !bytes.Equal(clean[from:end], all[from:end]) {
					if _, err := tx.ExecContext(ctx, "UPDATE blob SET hash = NULL, data = ? WHERE id = ?", clean[from:end], blobs[i]); err != nil {
						return err
					}
				}
				from = end
			}
		}
	}
	return b.frames(ctx, tx)
}

// frames looks for what a block of headers hides under its tables or its code, or
// what is cut between two frames. All the frames given on the connection then go.
func (b Blanker) frames(ctx context.Context, tx *sql.Tx) error {
	const from = " FROM send s JOIN connection c ON c.id = s.connection_id JOIN blob b ON b.id = s.blob_id WHERE c.protocol = 'h2' AND s.step IS NOT NULL AND s.stream IS NULL"
	connections, err := column[int64](tx, "SELECT DISTINCT s.connection_id"+from)
	if err != nil {
		return err
	}
	for _, connection := range connections {
		pieces, err := column[[]byte](tx, "SELECT b.data"+from+" AND s.connection_id = ? ORDER BY s.id", connection)
		if err != nil {
			return err
		}
		clean := true
		for _, listing := range framed(slices.Concat(pieces...)) {
			clean = clean && bytes.Equal(b.listing(listing, false), listing)
		}
		if !clean {
			if _, err := tx.ExecContext(ctx, "UPDATE blob SET hash = NULL, data = zeroblob(length(data)) WHERE id IN (SELECT s.blob_id"+from+" AND s.connection_id = ?)", connection); err != nil {
				return err
			}
		}
	}
	return nil
}

// listing takes the secrets out of a message of HTTP/2.
func (b Blanker) listing(data []byte, cut bool) []byte {
	out := bytes.Clone(b.Blank(data, cut))
	// The place of the body is that of a listing written again.
	fields, trailers, body, _ := engine.ReadListing(data)
	if len(body) == 0 {
		return out
	}
	response := slices.ContainsFunc(fields, func(f engine.Field) bool { return f.Name == ":status" })
	if at := len(data) - len(body); !b.Clean(Piece{Head: engine.List(fields, trailers, nil), Body: out[at:], Response: response, Listing: true, Cut: cut}) {
		copy(out[at:], bytes.Repeat([]byte("*"), len(body)))
	}
	return out
}

// responses looks at what the chunks and the compression of the bodies hide. One
// that has a secret is taken out, and reads as a body that was not kept.
func (b Blanker) responses(ctx context.Context, tx *sql.Tx) error {
	for last := int64(0); ; {
		var blob sql.NullInt64
		var head, body []byte
		var method string
		var cut, listing bool
		err := tx.QueryRowContext(ctx, `SELECT r.id, r.head, r.method, b.id, b.data, b.size > length(b.data) OR NOT r.complete, e.protocol = 'h2'
			FROM response r JOIN blob b ON b.id = r.blob_id JOIN exchange e ON e.id = r.exchange_id
			WHERE r.id > ? ORDER BY r.id LIMIT 1`, last).Scan(&last, &head, &method, &blob, &body, &cut, &listing)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if !b.Clean(Piece{Head: head, Body: body, Response: true, Listing: listing, Method: method, Cut: cut}) {
			if _, err := tx.ExecContext(ctx, "UPDATE blob SET hash = NULL, data = x'' WHERE id = ?", blob.Int64); err != nil {
				return err
			}
		}
	}
}

// messages does the same for those in one piece: what was sent, what the browser
// had, and what came after the last response.
func (b Blanker) messages(ctx context.Context, tx *sql.Tx) error {
	blobs, err := column[int64](tx, `SELECT blob_id FROM send UNION SELECT template_id FROM send WHERE template_id IS NOT NULL
		UNION SELECT blob_id FROM request WHERE blob_id IS NOT NULL UNION SELECT changed_id FROM response WHERE changed_id IS NOT NULL
		UNION SELECT leftover_id FROM connection WHERE leftover_id IS NOT NULL UNION SELECT listing_id FROM request WHERE listing_id IS NOT NULL`)
	if err != nil {
		return err
	}
	for _, blob := range blobs {
		var data []byte
		var cut bool
		if err := tx.QueryRowContext(ctx, "SELECT data, size > length(data) FROM blob WHERE id = ?", blob).Scan(&data, &cut); err != nil {
			return err
		}
		if clean := b.inside(data, cut); !bytes.Equal(clean, data) {
			if _, err := tx.ExecContext(ctx, "UPDATE blob SET hash = NULL, data = ? WHERE id = ?", clean, blob); err != nil {
				return err
			}
		}
	}
	return nil
}

// inside takes out the bodies that hide a secret, from requests or responses that
// follow one another.
func (b Blanker) inside(data []byte, cut bool) []byte {
	out := bytes.Clone(data)
	if line, _, _ := bytes.Cut(data, []byte("\n")); string(bytes.TrimRight(line, "\r")) == "HTTP/2" {
		// A server of HTTP/1.1 may begin like this too: what follows is done all the same.
		out = b.listing(data, cut)
	}
	blank := func(m *engine.Message, response, last bool, offset int) {
		cut := cut && last || !m.Complete
		at := offset + m.Body.Offset
		body := out[at : at+len(m.Body.Bytes)]
		if len(body) == 0 {
			copy(out[offset:], b.Blank(out[offset:offset+len(m.Raw)], cut))
			return
		}
		copy(body, b.Blank(body, cut))
		if !b.Clean(Piece{Head: m.Raw[:m.Body.Offset], Body: body, Response: response, Cut: cut}) {
			copy(body, bytes.Repeat([]byte("*"), len(body)))
		}
	}
	if !bytes.HasPrefix(data, []byte("HTTP/")) {
		requests, rest := engine.ParseRequests(data)
		for i, r := range requests {
			blank(&r.Message, false, i == len(requests)-1 && len(rest) == 0, int(r.Offset))
		}
		return out
	}
	for rest := data; bytes.HasPrefix(rest, []byte("HTTP/")); {
		offset := len(data) - len(rest)
		resp, after := engine.ParseResponse(rest, "")
		blank(&resp.Message, true, len(after) == 0, offset)
		if len(after) >= len(rest) {
			break
		}
		rest = after
	}
	return out
}

// arriving looks at the messages that are still in the journal. The network cut
// their pieces anywhere, and their end is to come.
func (b Blanker) arriving(ctx context.Context, tx *sql.Tx) error {
	for _, direction := range []string{"0", "1"} {
		lanes, err := column[string](tx, "SELECT DISTINCT connection_id || ' ' || stream FROM journal WHERE data IS NOT NULL AND outgoing = "+direction)
		if err != nil {
			return err
		}
		for _, lane := range lanes {
			var connection, stream int64
			if _, err := fmt.Sscan(lane, &connection, &stream); err != nil {
				return err
			}
			// Those of a body follow each other, whatever is between.
			const from = " FROM journal WHERE data IS NOT NULL AND connection_id = ? AND outgoing = ? AND stream = ? ORDER BY kind, id"
			rows, err := column[int64](tx, "SELECT id"+from, connection, direction, stream)
			if err != nil {
				return err
			}
			pieces, err := column[[]byte](tx, "SELECT data"+from, connection, direction, stream)
			if err != nil {
				return err
			}
			clean := b.Blank(slices.Concat(pieces...), true)
			if stream == 0 {
				clean = b.inside(clean, true)
			} else if clean, err = b.arrivingBody(tx, connection, stream, direction == "1", clean); err != nil {
				return err
			}
			for i, piece := range pieces {
				if !bytes.Equal(clean[:len(piece)], piece) {
					if _, err := tx.ExecContext(ctx, "UPDATE journal SET data = ? WHERE id = ?", clean[:len(piece)], rows[i]); err != nil {
						return err
					}
				}
				clean = clean[len(piece):]
			}
		}
	}
	return nil
}

// arrivingBody looks at what the compression of a body in progress hides. data has
// its pieces first: "data" is the first of the kinds.
func (b Blanker) arrivingBody(tx *sql.Tx, connection, stream int64, outgoing bool, data []byte) ([]byte, error) {
	var head []byte
	if !outgoing {
		err := tx.QueryRow(`SELECT r.head FROM response r JOIN exchange e ON e.id = r.exchange_id WHERE e.connection_id = ? AND e.stream = ?
			AND NOT r.interim`, connection, stream).Scan(&head)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
	}
	// A final head comes after the interim ones.
	heads, err := column[[]byte](tx, "SELECT data FROM journal WHERE connection_id = ? AND outgoing = ? AND stream = ? AND kind = 'head' ORDER BY id", connection, outgoing, stream)
	if err != nil {
		return nil, err
	}
	for _, h := range heads {
		fields, _, _, _ := engine.ReadListing(h)
		if head == nil || slices.ContainsFunc(fields, func(f engine.Field) bool { return f.Name == ":status" && !strings.HasPrefix(f.Value, "1") }) {
			head = h
		}
	}
	var size int
	if err := tx.QueryRow("SELECT coalesce(sum(length(data)), 0) FROM journal WHERE connection_id = ? AND outgoing = ? AND stream = ? AND kind = 'data'", connection, outgoing, stream).Scan(&size); err != nil {
		return nil, err
	}
	if size > 0 && !b.Clean(Piece{Head: head, Body: data[:size], Response: !outgoing, Listing: true, Cut: true}) {
		data = bytes.Clone(data)
		copy(data, bytes.Repeat([]byte("*"), size))
	}
	return data, nil
}
