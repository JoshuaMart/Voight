package store

import (
	"context"
	"database/sql"
	"time"
)

// A Note is a comment on an exchange.
type Note struct {
	Actor string
	At    time.Time
	Text  string
}

// Notes returns the comments of an exchange, in their order.
func (s *Store) Notes(ctx context.Context, exchange int64) ([]Note, error) {
	rows, err := s.reads.QueryContext(ctx, "SELECT actor, at, text FROM note WHERE exchange_id = ? ORDER BY id", exchange)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	all := []Note{}
	for rows.Next() {
		var n Note
		var at int64
		if err := rows.Scan(&n.Actor, &at, &n.Text); err != nil {
			return nil, err
		}
		n.At = time.Unix(0, at)
		all = append(all, n)
	}
	return all, rows.Err()
}

// An Annotation is what to add to an exchange, and to remove from it.
type Annotation struct {
	Text  string // a comment, unless empty
	Tag   []string
	Untag []string
}

// Annotate adds a comment and tags to an exchange. The exchange itself does not
// change.
func (s *Store) Annotate(exchange int64, actor string, a Annotation) error {
	return s.update(func(tx *sql.Tx) error {
		now := time.Now().UnixNano()
		if err := tx.QueryRow("SELECT id FROM exchange WHERE id = ?", exchange).Scan(new(int64)); err != nil {
			return notFound(err)
		}
		if a.Text != "" {
			if _, err := insert(tx, "INSERT INTO note (exchange_id, actor, at, text) VALUES (?, ?, ?, ?)", exchange, actor, now, a.Text); err != nil {
				return err
			}
		}
		for _, tag := range a.Untag {
			if _, err := tx.Exec("DELETE FROM tag WHERE exchange_id = ? AND name = ?", exchange, tag); err != nil {
				return err
			}
		}
		for _, tag := range a.Tag {
			if _, err := tx.Exec("INSERT INTO tag (exchange_id, name, actor, at) VALUES (?, ?, ?, ?) ON CONFLICT DO NOTHING", exchange, tag, actor, now); err != nil {
				return err
			}
		}
		return nil
	})
}
