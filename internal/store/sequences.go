package store

import (
	"context"
	"database/sql"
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
