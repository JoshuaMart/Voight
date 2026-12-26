package store

import (
	"context"
	"database/sql"
	"errors"

	"github.com/JoshuaMart/voight/engine"
)

// rebuildGroup is how many exchanges are rebuilt in one change, so that the
// other changes do not wait for long.
const rebuildGroup = 200

// Rebuild computes again what is derived from the bytes, and returns the number
// of exchanges that changed.
func (s *Store) Rebuild(ctx context.Context) (changed int, err error) {
	for last := int64(0); ; {
		if err := ctx.Err(); err != nil {
			return changed, err
		}
		var ids []int64
		count := 0
		if err := s.update(func(tx *sql.Tx) (err error) {
			count = 0
			if ids, err = column[int64](tx, "SELECT id FROM exchange WHERE id > ? ORDER BY id LIMIT ?", last, rebuildGroup); err != nil {
				return err
			}
			for _, id := range ids {
				n, err := rebuild(ctx, tx, id)
				if err != nil {
					return err
				}
				count += n
			}
			return nil
		}); err != nil {
			return changed, err
		}
		changed += count
		if len(ids) < rebuildGroup {
			return changed, nil
		}
		last = ids[len(ids)-1]
	}
}

func rebuild(ctx context.Context, tx *sql.Tx, id int64) (int, error) {
	var req *engine.Request
	var resp *engine.Response
	var protocol string
	if err := tx.QueryRowContext(ctx, "SELECT protocol FROM exchange WHERE id = ?", id).Scan(&protocol); err != nil {
		return 0, err
	}
	stored, err := request(ctx, tx, id)
	if err == nil && len(stored.Bytes) == 0 && stored.Size > 0 {
		return 0, nil // its bytes were not kept: what is there is all we know
	}
	if err == nil {
		req = parseRequest(protocol, stored.Bytes, stored.Complete)
	} else if !errors.Is(err, ErrNotFound) {
		return 0, err
	}
	all, err := responses(ctx, tx, id)
	if err != nil {
		return 0, err
	}
	if n := len(all); n > 0 && !all[n-1].Interim {
		resp = parseResponse(protocol, all[n-1].Raw(), all[n-1].Method, all[n-1].Complete)
	}
	d := derive(req, resp)
	result, err := tx.Exec("UPDATE exchange SET method = ?1, path = ?2, status = ?3, type = ?4 WHERE id = ?5 AND (method, path, status, type) IS NOT (?1, ?2, ?3, ?4)",
		d.method, d.path, d.status, d.contentType, id)
	if err != nil {
		return 0, err
	}
	n, err := result.RowsAffected()
	return int(n), err
}
