package store

import (
	"bytes"
	"context"
	"errors"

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
	where, args, err := paged(after, limit, only)
	if err != nil {
		return nil, err
	}
	rows, err := s.reads.QueryContext(ctx, `SELECT e.id, e.outcome IS NULL AND e.unsent = '', q.id IS NOT NULL, coalesce(q.size, 0),
		CASE WHEN q.start IS NOT NULL THEN `+sentOf("min(q.size, ?1)")+` END,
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
