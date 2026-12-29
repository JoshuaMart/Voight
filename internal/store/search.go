package store

import (
	"context"
	"encoding/json"
	"strings"
)

// A Filter selects exchanges. Its zero fields select all.
type Filter struct {
	Host   string // exact, or "*.example.com" for its subdomains, in the form of the scope
	Path   string // a part of the path, ignoring case
	Method string
	Status []Range
	Type   string // a part of the content type
	Size   *Range // of the response body
	Actor  string
	Tag    string
	Unsent *bool
	// Callback keeps those whose hooks received something, or the others.
	Callback *bool
	// Protocol is http/1.1 or h2.
	Protocol string
	// Sequence keeps the exchanges of one sequence.
	Sequence int64
	// Before keeps the exchanges older than this one.
	Before int64
	// Only keeps those of this list, unless it is nil.
	Only []int64
}

// A Range is two bounds, both included.
type Range struct{ Min, Max int64 }

func (f *Filter) where() (string, []any) {
	conditions, args := []string{"1"}, []any{}
	add := func(condition string, values ...any) {
		conditions, args = append(conditions, condition), append(args, values...)
	}
	if parent, wildcard := strings.CutPrefix(f.Host, "*"); wildcard {
		add("length(e.host) > length(?) AND substr(e.host, -length(?)) = ?", parent, parent, parent)
	} else if f.Host != "" {
		add("e.host = ?", f.Host)
	}
	if f.Path != "" {
		add("instr(lower(e.path), lower(?)) > 0", f.Path)
	}
	if f.Method != "" {
		add("e.method = ? COLLATE NOCASE", f.Method)
	}
	if len(f.Status) > 0 {
		var ranges []string
		var bounds []any
		for _, r := range f.Status {
			ranges, bounds = append(ranges, "e.status BETWEEN ? AND ?"), append(bounds, r.Min, r.Max)
		}
		add("("+strings.Join(ranges, " OR ")+")", bounds...)
	}
	if f.Type != "" {
		add("instr(e.type, lower(?)) > 0", f.Type)
	}
	if f.Size != nil {
		add("e.response_size BETWEEN ? AND ?", f.Size.Min, f.Size.Max)
	}
	if f.Actor != "" {
		add("e.actor = ?", f.Actor)
	}
	if f.Tag != "" {
		add("EXISTS (SELECT 1 FROM tag WHERE exchange_id = e.id AND name = ?)", f.Tag)
	}
	if f.Unsent != nil {
		add("(e.unsent <> '') = ?", *f.Unsent)
	}
	if f.Callback != nil {
		add("EXISTS (SELECT 1 FROM hook h JOIN interaction i ON i.hook_id = h.id WHERE h.exchange_id = e.id) = ?", *f.Callback)
	}
	if f.Protocol != "" {
		add("e.protocol = ?", f.Protocol)
	}
	if f.Sequence != 0 {
		add("e.sequence_id = ?", f.Sequence)
	}
	if f.Before != 0 {
		add("e.id < ?", f.Before)
	}
	if f.Only != nil {
		list, _ := json.Marshal(f.Only) // numbers always can be
		add("e.id IN (SELECT value FROM json_each(?))", string(list))
	}
	return strings.Join(conditions, " AND "), args
}

// Search returns the exchanges that match, the last ones first, at most limit.
func (s *Store) Search(ctx context.Context, filter Filter, limit int) ([]Exchange, error) {
	where, args := filter.where()
	rows, err := s.reads.QueryContext(ctx, "SELECT "+exchangeColumns+" FROM exchange e WHERE "+where+" ORDER BY e.id DESC LIMIT ?", append(args, limit)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	all := []Exchange{}
	for rows.Next() {
		e, err := scanExchange(rows)
		if err != nil {
			return nil, err
		}
		all = append(all, e)
	}
	return all, rows.Err()
}

// Count returns how many exchanges match.
func (s *Store) Count(ctx context.Context, filter Filter) (count int, err error) {
	where, args := filter.where()
	err = s.reads.QueryRowContext(ctx, "SELECT count(*) FROM exchange e WHERE "+where, args...).Scan(&count)
	return count, err
}
