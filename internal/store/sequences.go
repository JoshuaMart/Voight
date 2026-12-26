package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"strings"
	"time"
)

// A Played is a sequence without its steps and its exchanges.
type Played struct {
	ID          int64
	Actor       string
	At, End     time.Time // End is zero while it runs
	Scheme      string
	Host        string
	Port        int
	Outcome     string
	Connections int
	Exchanges   int
	// Statuses counts the exchanges by status, 0 for those without a response.
	Statuses map[int]int
}

// A PlayedFilter selects sequences. Its zero fields select all.
type PlayedFilter struct {
	Actor  string
	Before int64 // keeps those older than this one
}

// Played returns the sequences with more than what a plain send does, one connection
// with a request and a read. The last ones come first, at most limit.
func (s *Store) Played(ctx context.Context, f PlayedFilter, limit int) ([]Played, error) {
	where, args := "1", []any{}
	if f.Actor != "" {
		where, args = where+" AND s.actor = ?", append(args, f.Actor)
	}
	if f.Before != 0 {
		where, args = where+" AND s.id < ?", append(args, f.Before)
	}
	rows, err := s.reads.QueryContext(ctx, `SELECT s.id, s.actor, s.at, s.ended_at, s.scheme, s.host, s.port, coalesce(s.outcome, ''),
		(SELECT count(*) FROM connection c WHERE c.sequence_id = s.id) AS connections
		FROM sequence s WHERE `+where+` AND (connections > 1 OR
			(SELECT count(*) FROM connection c CROSS JOIN step t ON t.connection_id = c.id WHERE c.sequence_id = s.id) > 2)
		ORDER BY s.id DESC LIMIT ?`, append(args, limit)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	all, places := []Played{}, map[int64]int{}
	for rows.Next() {
		p := Played{Statuses: map[int]int{}}
		var at, end sql.NullInt64
		if err := rows.Scan(&p.ID, &p.Actor, &at, &end, &p.Scheme, &p.Host, &p.Port, &p.Outcome, &p.Connections); err != nil {
			return nil, err
		}
		if p.At, p.End = toTime(at), toTime(end); p.End.IsZero() && s.whyUnwritten(p.ID) != nil {
			p.Outcome = OutcomeUnwritten
		}
		places[p.ID] = len(all)
		all = append(all, p)
	}
	if err := rows.Err(); err != nil || len(all) == 0 {
		return all, err
	}
	in := make([]any, len(all))
	for i := range all {
		in[i] = all[i].ID
	}
	counts, err := s.reads.QueryContext(ctx, "SELECT sequence_id, status, count(*) FROM exchange WHERE sequence_id IN (?"+strings.Repeat(", ?", len(in)-1)+") GROUP BY sequence_id, status", in...)
	if err != nil {
		return nil, err
	}
	defer counts.Close()
	for counts.Next() {
		var id int64
		var status, count int
		if err := counts.Scan(&id, &status, &count); err != nil {
			return nil, err
		}
		p := &all[places[id]]
		p.Statuses[status] = count
		p.Exchanges += count
	}
	return all, counts.Err()
}

// A Span dates an exchange. The times unknown are zero.
type Span struct {
	RequestStart, RequestEnd   time.Time
	ResponseStart, ResponseEnd time.Time
}

// Spans dates the exchanges of a sequence, by their identifiers.
func (s *Store) Spans(ctx context.Context, sequence int64) (map[int64]Span, error) {
	rows, err := s.reads.QueryContext(ctx, `SELECT e.id, q.started_at, q.ended_at, r.started_at, r.ended_at FROM exchange e
		LEFT JOIN request q ON q.exchange_id = e.id LEFT JOIN response r ON r.exchange_id = e.id AND r.interim = 0 WHERE e.sequence_id = ?`, sequence)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	all := map[int64]Span{}
	for rows.Next() {
		var id int64
		var times [4]sql.NullInt64
		if err := rows.Scan(&id, &times[0], &times[1], &times[2], &times[3]); err != nil {
			return nil, err
		}
		all[id] = Span{toTime(times[0]), toTime(times[1]), toTime(times[2]), toTime(times[3])}
	}
	return all, rows.Err()
}

// A Sequence is a sequence as recorded.
type Sequence struct {
	ID          int64
	Actor       string
	At, End     time.Time // End is zero while it runs
	Scheme      string
	Host        string
	Port        int
	Outcome     string
	Error       string
	Connections []Connection
	Exchanges   []Exchange
}

// A Connection is a connection as recorded.
type Connection struct {
	ID            int64
	Name          string
	Local, Remote string
	Dialed        time.Time
	Connected     time.Time
	Ready         time.Time
	End           time.Time
	TLS           *TLS
	// Protocol is the one spoken with the target, and ClientProtocol with the
	// browser. The second is empty without TLS, or for a sequence.
	Protocol, ClientProtocol string
	Outcome, Error           string
	Steps                    []Step
	// Unparsed is how many bytes were sent in which no request was read.
	Unparsed int64
	// Leftover is the exchange that has what came after the last response
	// expected, or 0.
	Leftover int64
}

// A Step is a step as recorded. The last fields are those of a send.
type Step struct {
	Kind       string
	Detail     StepDetail
	Outcome    string // empty while the sequence runs
	Error      string
	Start, End time.Time
	Responses  int
	Size       int64
	Written    int64 // -1 when unknown
	Writes     int
	Stream     uint32 // that the step opened, in HTTP/2
	Found      StepFinding
}

// Sequence returns one sequence with its steps and its exchanges.
func (s *Store) Sequence(ctx context.Context, id int64) (*Sequence, error) {
	q := Sequence{ID: id}
	// Asked first: results written meanwhile are in the answer.
	unwritten := s.whyUnwritten(id)
	var at, end sql.NullInt64
	err := s.reads.QueryRowContext(ctx, "SELECT actor, at, ended_at, scheme, host, port, coalesce(outcome, ''), error FROM sequence WHERE id = ?", id).
		Scan(&q.Actor, &at, &end, &q.Scheme, &q.Host, &q.Port, &q.Outcome, &q.Error)
	if err != nil {
		return nil, notFound(err)
	}
	q.At, q.End = toTime(at), toTime(end)
	if q.End.IsZero() && unwritten != nil {
		q.Outcome = OutcomeUnwritten
		q.Error = "it is over, and its results cannot be written yet: " + unwritten.Error()
	}
	if q.Connections, err = s.connections(ctx, "c.sequence_id = ? ORDER BY c.position", id); err != nil {
		return nil, err
	}
	for i := range q.Connections {
		if q.Connections[i].Steps, err = s.steps(ctx, q.Connections[i].ID); err != nil {
			return nil, err
		}
	}
	list, err := s.reads.QueryContext(ctx, "SELECT "+exchangeColumns+" FROM exchange e WHERE e.sequence_id = ? ORDER BY e.id", id)
	if err != nil {
		return nil, err
	}
	defer list.Close()
	for list.Next() {
		e, err := scanExchange(list)
		if err != nil {
			return nil, err
		}
		q.Exchanges = append(q.Exchanges, e)
	}
	return &q, list.Err()
}

// Connection returns one connection, without its steps.
func (s *Store) Connection(ctx context.Context, id int64) (*Connection, error) {
	all, err := s.connections(ctx, "c.id = ?", id)
	if err == nil && len(all) == 0 {
		err = ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &all[0], nil
}

func (s *Store) connections(ctx context.Context, where string, args ...any) ([]Connection, error) {
	rows, err := s.reads.QueryContext(ctx, `SELECT c.id, c.name, c.local, c.remote, c.dialed_at, c.connected_at, c.ready_at, c.ended_at, c.tls,
		coalesce(c.outcome, ''), c.error, c.unparsed, coalesce(c.leftover_exchange_id, 0),
		c.protocol, c.client_protocol FROM connection c WHERE `+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var all []Connection
	for rows.Next() {
		var c Connection
		var dialed, connected, ready, end sql.NullInt64
		var secured sql.NullString
		if err := rows.Scan(&c.ID, &c.Name, &c.Local, &c.Remote, &dialed, &connected, &ready, &end, &secured,
			&c.Outcome, &c.Error, &c.Unparsed, &c.Leftover, &c.Protocol, &c.ClientProtocol); err != nil {
			return nil, err
		}
		c.Dialed, c.Connected, c.Ready, c.End = toTime(dialed), toTime(connected), toTime(ready), toTime(end)
		if secured.Valid {
			if err := json.Unmarshal([]byte(secured.String), &c.TLS); err != nil {
				return nil, err
			}
		}
		all = append(all, c)
	}
	return all, rows.Err()
}

func (s *Store) steps(ctx context.Context, connection int64) ([]Step, error) {
	rows, err := s.reads.QueryContext(ctx, `SELECT t.kind, t.detail, coalesce(t.outcome, ''), t.error, t.started_at, t.ended_at, t.responses,
		coalesce(b.size, 0), coalesce(s.written, -1), coalesce(json_array_length(s.writes), 0), coalesce(s.stream, 0), t.result
		FROM step t LEFT JOIN send s ON s.connection_id = t.connection_id AND s.step = t.position LEFT JOIN blob b ON b.id = s.blob_id
		WHERE t.connection_id = ? ORDER BY t.position`, connection)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var all []Step
	for rows.Next() {
		var t Step
		var detail, found string
		var start, end sql.NullInt64
		if err := rows.Scan(&t.Kind, &detail, &t.Outcome, &t.Error, &start, &end, &t.Responses, &t.Size, &t.Written, &t.Writes, &t.Stream, &found); err != nil {
			return nil, err
		}
		t.Start, t.End = toTime(start), toTime(end)
		if err := json.Unmarshal([]byte(detail), &t.Detail); err != nil {
			return nil, err
		}
		if found != "" {
			if err := json.Unmarshal([]byte(found), &t.Found); err != nil {
				return nil, err
			}
		}
		all = append(all, t)
	}
	return all, rows.Err()
}
