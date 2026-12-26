package store

import (
	"context"
	"database/sql"
	"strings"
	"time"
)

// A Call is what an agent asked of Voight.
type Call struct {
	ID    int64
	Actor string
	At    time.Time
	Ended time.Time // zero while it runs
	Name  string    // the operation, such as "replay"
	About string    // the identifier that it names first, or empty
	Asked string    // the rest of what it asked, in one line
	Found string    // what it got, in a few words
	Error string    // why it did not do what it was for, or empty
}

// interruptedCall is the error of the calls that ran when Voight died.
const interruptedCall = "Voight stopped before the end of this call"

// BeginCall records a call that starts, and returns its identifier. A call goes on
// when this fails: what it sends is recorded apart, and a full disk must not keep an
// agent from reading.
func (s *Store) BeginCall(c Call) (id int64, err error) {
	err = s.change(s.browserJobs, func(tx *sql.Tx) (err error) {
		id, err = insert(tx, "INSERT INTO call (actor, at, name, about, asked) VALUES (?, ?, ?, ?, ?)", c.Actor, c.At.UnixNano(), c.Name, c.About, c.Asked)
		return err
	})
	return id, err
}

// EndCall records how a call ended.
func (s *Store) EndCall(id int64, found, failure string) error {
	return s.change(s.browserJobs, func(tx *sql.Tx) error {
		_, err := tx.Exec("UPDATE call SET ended_at = ?, found = ?, error = ? WHERE id = ?", time.Now().UnixNano(), found, failure, id)
		return err
	})
}

// A CallFilter selects calls. Its zero fields select all.
type CallFilter struct {
	Actor string
	Names []string
	// Failed keeps those with an error, or with a request that did not leave.
	Failed bool
	// Running keeps those that have not ended.
	Running bool
	Before  int64 // keeps those older than this one
}

func (f *CallFilter) where() (string, []any) {
	conditions, args := []string{"1"}, []any{}
	add := func(condition string, values ...any) {
		conditions, args = append(conditions, condition), append(args, values...)
	}
	if f.Actor != "" {
		add("c.actor = ?", f.Actor)
	}
	if len(f.Names) > 0 {
		var names []any
		for _, name := range f.Names {
			names = append(names, name)
		}
		add("c.name IN (?"+strings.Repeat(", ?", len(names)-1)+")", names...)
	}
	if f.Failed {
		add("(c.error <> '' OR EXISTS (SELECT 1 FROM sequence s JOIN exchange e ON e.sequence_id = s.id WHERE s.call_id = c.id AND e.unsent <> ''))")
	}
	if f.Running {
		add("c.ended_at IS NULL")
	}
	if f.Before != 0 {
		add("c.id < ?", f.Before)
	}
	return strings.Join(conditions, " AND "), args
}

// Calls returns those that match, the last ones first, at most limit.
func (s *Store) Calls(ctx context.Context, f CallFilter, limit int) ([]Call, error) {
	where, args := f.where()
	rows, err := s.reads.QueryContext(ctx, "SELECT c.id, c.actor, c.at, coalesce(c.ended_at, 0), c.name, c.about, c.asked, c.found, c.error FROM call c WHERE "+where+" ORDER BY c.id DESC LIMIT ?", append(args, limit)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	all := []Call{}
	for rows.Next() {
		var c Call
		var at, ended int64
		if err := rows.Scan(&c.ID, &c.Actor, &at, &ended, &c.Name, &c.About, &c.Asked, &c.Found, &c.Error); err != nil {
			return nil, err
		}
		if c.At = time.Unix(0, at); ended != 0 {
			c.Ended = time.Unix(0, ended)
		}
		all = append(all, c)
	}
	return all, rows.Err()
}

// A Caller is an agent that made calls.
type Caller struct {
	Actor string
	Calls int
	Last  time.Time // the start or the end of a call
}

// Callers returns the agents that made calls, by name.
func (s *Store) Callers(ctx context.Context) ([]Caller, error) {
	rows, err := s.reads.QueryContext(ctx, "SELECT actor, count(*), max(max(at, coalesce(ended_at, 0))) FROM call GROUP BY actor ORDER BY actor")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	all := []Caller{}
	for rows.Next() {
		var c Caller
		var last int64
		if err := rows.Scan(&c.Actor, &c.Calls, &last); err != nil {
			return nil, err
		}
		c.Last = time.Unix(0, last)
		all = append(all, c)
	}
	return all, rows.Err()
}

// A Made is what the sequences of a call left in the history.
type Made struct {
	Exchanges []Exchange // the first ones
	Count     int        // all of them
	// Statuses counts the exchanges by status, 0 for those without a response.
	Statuses map[int]int
}

// MadeBy returns what each of some calls made, with at most detailed exchanges for
// each.
func (s *Store) MadeBy(ctx context.Context, calls []int64, detailed int) (map[int64]*Made, error) {
	all := map[int64]*Made{}
	if len(calls) == 0 {
		return all, nil
	}
	in := make([]any, len(calls))
	for i, id := range calls {
		in[i] = id
	}
	places := "(?" + strings.Repeat(", ?", len(calls)-1) + ")"
	rows, err := s.reads.QueryContext(ctx, "SELECT s.call_id, e.status, count(*) FROM sequence s JOIN exchange e ON e.sequence_id = s.id WHERE s.call_id IN "+places+" GROUP BY s.call_id, e.status", in...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var call int64
		var status, count int
		if err := rows.Scan(&call, &status, &count); err != nil {
			return nil, err
		}
		if all[call] == nil {
			all[call] = &Made{Statuses: map[int]int{}}
		}
		all[call].Count += count
		all[call].Statuses[status] = count
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for id, made := range all {
		if made.Exchanges, err = s.exchangesOf(ctx, id, detailed); err != nil {
			return nil, err
		}
	}
	return all, nil
}

func (s *Store) exchangesOf(ctx context.Context, call int64, limit int) ([]Exchange, error) {
	rows, err := s.reads.QueryContext(ctx, "SELECT "+exchangeColumns+" FROM exchange e WHERE e.sequence_id IN (SELECT id FROM sequence WHERE call_id = ?) ORDER BY e.id LIMIT ?", call, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var all []Exchange
	for rows.Next() {
		e, err := scanExchange(rows)
		if err != nil {
			return nil, err
		}
		all = append(all, e)
	}
	return all, rows.Err()
}
