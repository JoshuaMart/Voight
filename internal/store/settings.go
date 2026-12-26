package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"maps"
	"math"
	"slices"
	"strings"
	"time"
)

// A Change is one value that a setting took.
type Change struct {
	ID    int64
	Name  string
	Value json.RawMessage
	Actor string
	At    time.Time
}

// Set records the values of some settings, together.
func (s *Store) Set(actor string, values map[string]any) error {
	return s.update(func(tx *sql.Tx) error { return set(tx, actor, values, time.Now().UnixNano()) })
}

func set(tx *sql.Tx, actor string, values map[string]any, now int64) error {
	// In order: the history of the changes reads the same each time.
	for _, name := range slices.Sorted(maps.Keys(values)) {
		text, err := json.Marshal(values[name])
		if err != nil {
			return err
		}
		if _, err := insert(tx, "INSERT INTO setting (name, value, actor, at) VALUES (?, ?, ?, ?)", name, string(text), actor, now); err != nil {
			return err
		}
	}
	return nil
}

// Setting reads the value in force of a setting into value, which stays as it is
// when the setting was never given.
func (s *Store) Setting(ctx context.Context, name string, value any) error {
	var text string
	err := s.reads.QueryRowContext(ctx, "SELECT value FROM setting WHERE name = ? ORDER BY id DESC LIMIT 1", name).Scan(&text)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	return json.Unmarshal([]byte(text), value)
}

// Settings returns the values in force of the settings whose name starts with a
// prefix. One that was removed is there, with the value null.
func (s *Store) Settings(ctx context.Context, prefix string) (map[string]json.RawMessage, error) {
	rows, err := s.reads.QueryContext(ctx, `SELECT name, value FROM setting WHERE id IN
		(SELECT max(id) FROM setting WHERE substr(name, 1, length(?1)) = ?1 GROUP BY name)`, prefix)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	all := map[string]json.RawMessage{}
	for rows.Next() {
		var name, value string
		if err := rows.Scan(&name, &value); err != nil {
			return nil, err
		}
		all[name] = json.RawMessage(value)
	}
	return all, rows.Err()
}

// Changes returns the last changes of settings, the most recent first, at most
// limit of those older than before, or of all when it is 0. left is how many are
// older still.
func (s *Store) Changes(ctx context.Context, before int64, limit int) (all []Change, left int, err error) {
	if before == 0 {
		before = math.MaxInt64
	}
	rows, err := s.reads.QueryContext(ctx, "SELECT id, name, value, actor, at FROM setting WHERE id < ? ORDER BY id DESC LIMIT ?", before, limit)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	all = []Change{}
	for rows.Next() {
		var c Change
		var value string
		var at int64
		if err := rows.Scan(&c.ID, &c.Name, &value, &c.Actor, &at); err != nil {
			return nil, 0, err
		}
		c.Value, c.At = json.RawMessage(value), time.Unix(0, at)
		all = append(all, c)
	}
	if err := rows.Err(); err != nil || len(all) == 0 {
		return all, 0, err
	}
	err = s.reads.QueryRowContext(ctx, "SELECT count(*) FROM setting WHERE id < ?", all[len(all)-1].ID).Scan(&left)
	return all, left, err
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
