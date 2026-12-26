package store

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"
)

// The reasons why a hook is no longer read.
const (
	// EndedExpired is a hook past its life, whose last interactions were read.
	EndedExpired = "expired"
	// EndedCopied is a hook of the project that this one is a copy of. Two readers
	// would each have a part of its interactions.
	EndedCopied = "copied"
)

// A Hook is an address on a Hookd server.
type Hook struct {
	ID        int64
	Collector int64
	Server    string // that has it, as its hash, for one that was stored
	// Name.Domain is the address, and Form what was written of it: "" for the host,
	// "http", "https" or "smtp".
	Name, Domain, Form string
	// TTL is the life that was asked for, or empty.
	TTL     string
	Actor   string
	At      time.Time
	Expires time.Time
	// Sequence, Connection, Step and Exchange say where it was written. All are zero
	// for one made alone, and Exchange until the exchange is recorded.
	Sequence, Connection, Exchange int64
	ConnectionName                 string
	Step                           int
	// Last is the number of the last interaction stored, and Acknowledged of the last
	// one that the server was told to erase.
	Last, Acknowledged int64
	// Interactions is how many are stored, and Bytes what they take. Lost are those
	// that the server erased unread, Skipped those that had no room here.
	Interactions, Lost, Skipped int
	Bytes                       int64
	ReadAt                      time.Time // the last answer of the server
	Unknown                     bool      // it does not have the hook
	Ended                       string
}

// Host is the name to resolve.
func (h *Hook) Host() string { return h.Name + "." + h.Domain }

// Address is a form of the address.
func (h *Hook) Address(form string) string {
	switch form {
	case "http", "https":
		return form + "://" + h.Host()
	case "smtp":
		return h.Name + "@" + h.Domain
	}
	return h.Host()
}

// Placeholder is the name that the address took the place of.
func (h *Hook) Placeholder(form string) string {
	name := "{{oob"
	for _, part := range []string{form, h.TTL} {
		if part != "" {
			name += "." + part
		}
	}
	return name + "}}"
}

// A Place is where the address of a hook is in a text: from the start of its name to
// the end of the domain.
type Place struct {
	Name       string
	Start, End int
	Separator  string // between the two: ".", "@" or "%40"
}

// Places finds the addresses on a domain in a text, whatever is around them. size is
// the length of the names of the server: what comes right before one, such as the end
// of an escape, may look like a part of it.
func Places(text []byte, domain string, size int) (all []Place) {
	if domain == "" || size == 0 {
		return nil
	}
	for at := 0; ; {
		i := bytes.Index(text[at:], []byte(domain))
		if i < 0 {
			return all
		}
		from, end := at+i, at+i+len(domain)
		at = end
		for _, separator := range []string{".", "@", "%40"} {
			before, found := bytes.CutSuffix(text[:from], []byte(separator))
			if !found || len(before) < size {
				continue
			}
			if name := before[len(before)-size:]; !slices.ContainsFunc(name, func(c byte) bool { return !isNameByte(c) }) {
				all = append(all, Place{Name: string(name), Start: len(before) - size, End: end, Separator: separator})
			}
			break
		}
	}
}

func isNameByte(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-'
}

// Collector returns the secret for the hooks of a server. fresh becomes that secret
// the first time.
func (s *Store) Collector(server, fresh string) (id int64, secret string, err error) {
	err = s.update(func(tx *sql.Tx) error {
		if _, err := tx.Exec("INSERT INTO collector (server, secret) VALUES (?1, ?2) ON CONFLICT (server) DO UPDATE SET secret = ?2 WHERE secret = ''", server, fresh); err != nil {
			return err
		}
		return tx.QueryRow("SELECT id, secret FROM collector WHERE server = ?", server).Scan(&id, &secret)
	})
	return id, secret, err
}

// Collectors returns the secrets of the hooks still read, by the server that has them.
func (s *Store) Collectors(ctx context.Context) (map[string]string, error) {
	rows, err := s.reads.QueryContext(ctx, "SELECT server, secret FROM collector c WHERE secret <> '' AND EXISTS (SELECT 1 FROM hook WHERE collector_id = c.id AND ended = '')")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	all := map[string]string{}
	for rows.Next() {
		var server, secret string
		if err := rows.Scan(&server, &secret); err != nil {
			return nil, err
		}
		all[server] = secret
	}
	return all, rows.Err()
}

// HookSecrets returns the secrets of all the hooks.
func (s *Store) HookSecrets(ctx context.Context) ([]string, error) {
	rows, err := s.reads.QueryContext(ctx, "SELECT secret FROM collector WHERE secret <> ''")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var all []string
	for rows.Next() {
		var secret string
		if err := rows.Scan(&secret); err != nil {
			return nil, err
		}
		all = append(all, secret)
	}
	return all, rows.Err()
}

func insertHook(tx *sql.Tx, h *Hook, sequence, connection, step any) (int64, error) {
	return insert(tx, `INSERT INTO hook (collector_id, name, domain, form, ttl, actor, at, expires_at, sequence_id, connection_id, step)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, h.Collector, h.Name, h.Domain, h.Form, h.TTL, h.Actor, h.At.UnixNano(), h.Expires.UnixNano(), sequence, connection, step)
}

// AddHooks records hooks made alone, and returns their identifiers.
func (s *Store) AddHooks(hooks []Hook) (ids []int64, err error) {
	err = s.update(func(tx *sql.Tx) error {
		ids = nil
		for i := range hooks {
			id, err := insertHook(tx, &hooks[i], nil, nil, nil)
			if err != nil {
				return err
			}
			ids = append(ids, id)
		}
		return nil
	})
	return ids, err
}

// linkHooks gives to an exchange the hooks whose address is in its request.
func linkHooks(tx *sql.Tx, connection any, exchange int64, request []byte) error {
	if connection == nil {
		return nil
	}
	// Those of a connection are all on one server.
	var domain string
	var size, collector int64
	err := tx.QueryRow("SELECT collector_id, domain, length(name) FROM hook WHERE connection_id = ? LIMIT 1", connection).Scan(&collector, &domain, &size)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, place := range Places(request, domain, int(size)) {
		if _, err := tx.Exec("UPDATE hook SET exchange_id = ? WHERE collector_id = ? AND name = ? AND connection_id = ? AND exchange_id IS NULL", exchange, collector, place.Name, connection); err != nil {
			return err
		}
	}
	return nil
}

// A HookFilter selects hooks. Its zero fields select all.
type HookFilter struct {
	ID, Exchange, Sequence int64
	// Loose keeps those that no exchange has.
	Loose bool
	// Server keeps those still read on a server.
	Server string
	// Before keeps the hooks older than this one.
	Before int64
}

func (f *HookFilter) where() (string, []any) {
	conditions, args := []string{"1"}, []any{}
	add := func(condition string, value any) {
		conditions, args = append(conditions, condition), append(args, value)
	}
	if f.ID != 0 {
		add("h.id = ?", f.ID)
	}
	if f.Exchange != 0 {
		add("h.exchange_id = ?", f.Exchange)
	}
	if f.Sequence != 0 {
		add("h.sequence_id = ?", f.Sequence)
	}
	if f.Loose {
		conditions = append(conditions, "h.exchange_id IS NULL")
	}
	if f.Server != "" {
		add("h.ended = '' AND h.collector_id = (SELECT id FROM collector WHERE server = ?)", f.Server)
	}
	if f.Before != 0 {
		add("h.id < ?", f.Before)
	}
	return strings.Join(conditions, " AND "), args
}

// Hooks returns the hooks that match, the last ones first, at most limit of them, or
// all when it is negative.
func (s *Store) Hooks(ctx context.Context, f HookFilter, limit int) ([]Hook, error) {
	where, args := f.where()
	rows, err := s.reads.QueryContext(ctx, `SELECT h.id, h.collector_id, h.name, h.domain, h.form, h.ttl, h.actor, h.at, h.expires_at,
		coalesce(h.sequence_id, 0), coalesce(h.connection_id, 0), coalesce(h.exchange_id, 0), coalesce(h.step, 0), coalesce(c.name, ''),
		h.last, h.acknowledged, h.lost, h.skipped, h.read_at, h.unknown, h.ended,
		(SELECT server FROM collector WHERE id = h.collector_id),
		(SELECT count(*) FROM interaction WHERE hook_id = h.id), (SELECT coalesce(sum(length(data)), 0) FROM interaction WHERE hook_id = h.id)
		FROM hook h LEFT JOIN connection c ON c.id = h.connection_id WHERE `+where+" ORDER BY h.id DESC LIMIT ?", append(args, limit)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	all := []Hook{}
	for rows.Next() {
		var h Hook
		var at, expires int64
		var read sql.NullInt64
		if err := rows.Scan(&h.ID, &h.Collector, &h.Name, &h.Domain, &h.Form, &h.TTL, &h.Actor, &at, &expires,
			&h.Sequence, &h.Connection, &h.Exchange, &h.Step, &h.ConnectionName,
			&h.Last, &h.Acknowledged, &h.Lost, &h.Skipped, &read, &h.Unknown, &h.Ended, &h.Server, &h.Interactions, &h.Bytes); err != nil {
			return nil, err
		}
		h.At, h.Expires, h.ReadAt = time.Unix(0, at), time.Unix(0, expires), toTime(read)
		all = append(all, h)
	}
	return all, rows.Err()
}

// CountHooks returns how many hooks match, whatever Before says.
func (s *Store) CountHooks(ctx context.Context, f HookFilter) (n int, err error) {
	where, args := f.where()
	err = s.reads.QueryRowContext(ctx, "SELECT count(*) FROM hook h WHERE "+where, args...).Scan(&n)
	return n, err
}

// An Interaction is what a hook received.
type Interaction struct {
	ID       int64
	Hook     int64
	Exchange int64 // that of the hook, or 0
	Number   int64 // on the server
	Type     string
	At       time.Time
	Received time.Time // here
	Source   string
	Data     []byte // JSON
}

// An InteractionFilter selects interactions. Its zero fields select all.
type InteractionFilter struct {
	ID, Hook, Exchange, Sequence int64
	Before, After                int64  // bounds of the identifier, left out
	Actor                        string // who made the hook
	// Since and Until bound its time. Until is left out.
	Since, Until time.Time
}

func (f *InteractionFilter) where() (string, []any) {
	conditions, args := []string{"1"}, []any{}
	for _, c := range []struct {
		condition string
		value     int64
	}{
		{"i.id = ?", f.ID}, {"i.hook_id = ?", f.Hook}, {"h.exchange_id = ?", f.Exchange}, {"h.sequence_id = ?", f.Sequence},
		{"i.id < ?", f.Before}, {"i.id > ?", f.After},
	} {
		if c.value != 0 {
			conditions, args = append(conditions, c.condition), append(args, c.value)
		}
	}
	if f.Actor != "" {
		conditions, args = append(conditions, "h.actor = ?"), append(args, f.Actor)
	}
	if !f.Since.IsZero() {
		conditions, args = append(conditions, "i.at >= ?"), append(args, f.Since.UnixNano())
	}
	if !f.Until.IsZero() {
		conditions, args = append(conditions, "i.at < ?"), append(args, f.Until.UnixNano())
	}
	return strings.Join(conditions, " AND "), args
}

// Interactions returns those that match, the last ones first, at most limit of them,
// or all when it is negative.
func (s *Store) Interactions(ctx context.Context, f InteractionFilter, limit int) ([]Interaction, error) {
	where, args := f.where()
	rows, err := s.reads.QueryContext(ctx, `SELECT i.id, i.hook_id, coalesce(h.exchange_id, 0), i.number, i.type, i.at, i.received_at, i.source, i.data
		FROM interaction i JOIN hook h ON h.id = i.hook_id WHERE `+where+" ORDER BY i.id DESC LIMIT ?", append(args, limit)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	all := []Interaction{}
	for rows.Next() {
		var i Interaction
		var at, received int64
		if err := rows.Scan(&i.ID, &i.Hook, &i.Exchange, &i.Number, &i.Type, &at, &received, &i.Source, &i.Data); err != nil {
			return nil, err
		}
		i.At, i.Received = time.Unix(0, at), time.Unix(0, received)
		all = append(all, i)
	}
	return all, rows.Err()
}

// EachInteraction gives those stored after one, in order, and returns the last one.
func (s *Store) EachInteraction(ctx context.Context, after int64, yield func(*Interaction)) (last int64, err error) {
	last = after
	rows, err := s.reads.QueryContext(ctx, "SELECT id, type, data FROM interaction WHERE id > ? ORDER BY id", after)
	if err != nil {
		return last, err
	}
	defer rows.Close()
	for rows.Next() {
		var i Interaction
		if err := rows.Scan(&i.ID, &i.Type, &i.Data); err != nil {
			return last, err
		}
		yield(&i)
		last = i.ID
	}
	return last, rows.Err()
}

// CountInteractions returns how many match.
func (s *Store) CountInteractions(ctx context.Context, f InteractionFilter) (n int, err error) {
	where, args := f.where()
	err = s.reads.QueryRowContext(ctx, "SELECT count(*) FROM interaction i JOIN hook h ON h.id = i.hook_id WHERE "+where, args...).Scan(&n)
	return n, err
}

// A Collection is what the server said of a hook.
type Collection struct {
	Hook         int64
	Interactions []Interaction
	Last         int64 // the number of the last one, those skipped included
	Skipped      int
	Dropped      int64 // the number of the last one erased before it was read, or 0
	Unknown      bool
}

// Collect records what was read of some hooks, together: a write to the disk for each
// would take longer than the server does. nothing are those that the server knows and has
// nothing more for. It returns once it is on the disk: the server may be told to erase
// it. The same reading twice changes nothing.
func (s *Store) Collect(all []Collection, nothing []int64, at time.Time) error {
	if len(all)+len(nothing) == 0 {
		return nil
	}
	list, err := json.Marshal(nothing)
	if err != nil {
		return err
	}
	return s.update(func(tx *sql.Tx) error {
		for i := range all {
			if err := all[i].save(tx, at); err != nil {
				return err
			}
		}
		_, err := tx.Exec("UPDATE hook SET read_at = ?, unknown = 0 WHERE id IN (SELECT value FROM json_each(?))", at.UnixNano(), string(list))
		return err
	})
}

func (c *Collection) save(tx *sql.Tx, at time.Time) error {
	var last, expires int64
	if err := tx.QueryRow("SELECT last, expires_at FROM hook WHERE id = ?", c.Hook).Scan(&last, &expires); err != nil {
		return notFound(err)
	}
	lost := max(0, c.Dropped-last)
	known := max(last, c.Dropped)
	for _, i := range slices.SortedFunc(slices.Values(c.Interactions), func(a, b Interaction) int { return int(a.Number - b.Number) }) {
		if i.Number <= last {
			continue
		}
		if i.Number <= known { // it was there all the same
			lost--
		}
		data := i.Data
		if data == nil {
			data = []byte{}
		}
		if _, err := tx.Exec("INSERT INTO interaction (hook_id, number, type, at, received_at, source, data) VALUES (?, ?, ?, ?, ?, ?, ?)",
			c.Hook, i.Number, i.Type, i.At.UnixNano(), at.UnixNano(), i.Source, data); err != nil {
			return err
		}
	}
	skipped := c.Skipped
	if c.Last <= last {
		skipped = 0
	}
	ended := ""
	if at.UnixNano() > expires {
		ended = EndedExpired
	}
	// An answer without the hook says nothing of what it received since the last one.
	_, err := tx.Exec("UPDATE hook SET last = ?, lost = lost + ?, skipped = skipped + ?, read_at = CASE WHEN ? THEN read_at ELSE ? END, unknown = ?, ended = ? WHERE id = ?",
		max(known, c.Last), lost, skipped, c.Unknown, at.UnixNano(), c.Unknown, ended, c.Hook)
	return err
}

// Acknowledged records up to which interaction the server erased those of hooks.
func (s *Store) Acknowledged(through map[int64]int64) error {
	return s.update(func(tx *sql.Tx) error {
		for hook, last := range through {
			if _, err := tx.Exec("UPDATE hook SET acknowledged = max(acknowledged, ?) WHERE id = ?", last, hook); err != nil {
				return err
			}
		}
		return nil
	})
}

// detach makes a copy of a project leave the hooks to the project itself.
func detach(ctx context.Context, path string) error {
	db, err := connect(path, "secure_delete(ON)")
	if err != nil {
		return err
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	for _, change := range []string{"UPDATE collector SET secret = ''", "UPDATE hook SET ended = '" + EndedCopied + "' WHERE ended = ''"} {
		if _, err := db.ExecContext(ctx, change); err != nil {
			return err
		}
	}
	return nil
}
