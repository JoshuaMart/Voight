package store

import (
	"context"
	"encoding/json"
)

// An Asked is an exchange with its request, for who reads all of them.
type Asked struct {
	ID, Base                                int64
	Actor, Scheme, Host, Method, Path, Type string
	Port, Status                            int
	// Alone is true when it belongs to no sequence: the browser made it.
	Alone bool
	// As is the identity that a replay was asked as, or empty.
	As string
	// Open is true while more may come.
	Open bool
	// Left is true when the whole request left, or when something answered. After a
	// crash, one that may not have left is not known to have.
	Left bool
	// Request is as it left, or as it would have. Its end may be missing, and it is
	// empty without one.
	Request []byte
	Listing bool // of HTTP/2
	// Page is the number of the bytes of a short HTML page that a success gave, or 0: two
	// exchanges with the same one got the same page.
	Page int64
	// Empty is true for a success that has no body, though its status announces one.
	Empty bool
}

// paged is the end of a query on the exchanges e after one, in their order, at most limit,
// or on those given.
func paged(after int64, limit int, only []int64) (where string, args []any, err error) {
	if only == nil {
		return "e.id > ? ORDER BY e.id LIMIT ?", []any{after, limit}, nil
	}
	list, err := json.Marshal(only)
	return "e.id IN (SELECT value FROM json_each(?)) ORDER BY e.id", []any{string(list)}, err
}

// sentOf is the SQL of the bytes of a request q, at most size, in the send that has its
// first one. The next sends may have others.
func sentOf(size string) string {
	return `(SELECT substr(b.data, q.start - s.start + 1, ` + size + `) FROM send s JOIN blob b ON b.id = s.blob_id
		WHERE s.connection_id = q.connection_id AND s.start <= q.start ORDER BY s.start DESC, s.id DESC LIMIT 1)`
}

// EachAsked gives to yield the exchanges after one, in their order, at most limit, or
// those given. It returns how many there were.
func (s *Store) EachAsked(ctx context.Context, after int64, limit int, only []int64, yield func(*Asked) error) (count int, err error) {
	where, args, err := paged(after, limit, only)
	if err != nil {
		return 0, err
	}
	rows, err := s.reads.QueryContext(ctx, `SELECT e.id, coalesce(e.base_id, 0), e.actor, e.scheme, e.host, e.port, e.method, e.path, e.status, e.type,
		e.sequence_id IS NULL, coalesce(s.sent_as, ''), e.outcome IS NULL AND e.unsent = '',
		e.unsent = '' AND (e.status <> 0 OR coalesce(q.complete AND q.ended_at IS NOT NULL, 0)), e.protocol = 'h2', coalesce(q.size, 0),
		CASE WHEN q.start IS NOT NULL THEN `+sentOf("q.size")+`
			ELSE (SELECT data FROM blob WHERE id = coalesce(q.listing_id, q.blob_id)) END,
		CASE WHEN e.status BETWEEN 200 AND 299 AND e.type LIKE '%html%' AND e.response_size BETWEEN 100 AND 65536
			THEN coalesce((SELECT r.blob_id FROM response r WHERE r.exchange_id = e.id AND r.interim = 0), 0) ELSE 0 END,
		e.status BETWEEN 200 AND 299 AND e.status NOT IN (204, 205) AND e.outcome IS NOT NULL AND e.method NOT IN ('HEAD', 'OPTIONS', 'CONNECT')
			AND coalesce(e.response_size, 0) = 0
		FROM exchange e LEFT JOIN request q ON q.exchange_id = e.id LEFT JOIN sequence s ON s.id = e.sequence_id WHERE `+where, args...)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	for rows.Next() {
		var a Asked
		var size int64
		if err := rows.Scan(&a.ID, &a.Base, &a.Actor, &a.Scheme, &a.Host, &a.Port, &a.Method, &a.Path, &a.Status, &a.Type,
			&a.Alone, &a.As, &a.Open, &a.Left, &a.Listing, &size, &a.Request, &a.Page, &a.Empty); err != nil {
			return count, err
		}
		if int64(len(a.Request)) < size {
			// It is in several sends, or still on its way.
			r, err := s.Request(ctx, a.ID)
			if err != nil {
				return count, err
			}
			a.Request = r.Bytes
		}
		count++
		if err := yield(&a); err != nil {
			return count, err
		}
	}
	return count, rows.Err()
}
