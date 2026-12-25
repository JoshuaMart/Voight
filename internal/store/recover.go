package store

import (
	"database/sql"
	"encoding/json"
	"time"

	"github.com/JoshuaMart/voight/engine"
)

// recover completes the sequences that were running when Voight died, from what
// was recorded of them, and returns their number.
func (s *Store) recover() (int, error) {
	var recordings []*Recording
	rows, err := s.reads.Query("SELECT id, actor, at, scheme, host, port FROM sequence WHERE ended_at IS NULL ORDER BY id")
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	for rows.Next() {
		r := &Recording{store: s}
		var at int64
		if err := rows.Scan(&r.id, &r.plan.Actor, &at, &r.plan.Scheme, &r.plan.Host, &r.plan.Port); err != nil {
			return 0, err
		}
		r.clock.base = time.Unix(0, at)
		recordings = append(recordings, r)
	}
	if err := rows.Err(); err != nil {
		return 0, err
	}
	for _, r := range recordings {
		if err := s.update(r.recover); err != nil {
			return 0, err
		}
	}
	return len(recordings), nil
}

func (r *Recording) recover(tx *sql.Tx) error {
	ids, err := column[int64](tx, "SELECT id FROM connection WHERE sequence_id = ? ORDER BY position", r.id)
	if err != nil {
		return err
	}
	last := r.clock.base.UnixNano()
	for _, id := range ids {
		ended, err := r.recoverConnection(tx, id)
		if err != nil {
			return err
		}
		last = max(last, ended)
	}
	_, err = tx.Exec("UPDATE sequence SET ended_at = ?, outcome = ?, error = ? WHERE id = ?",
		last, OutcomeInterrupted, "Voight stopped before the end", r.id)
	return err
}

// recoverConnection returns when the last thing recorded happened.
func (r *Recording) recoverConnection(tx *sql.Tx, id int64) (last int64, err error) {
	last = r.clock.base.UnixNano()
	transcript := engine.Transcript{}
	writes := map[int][]write{} // by step
	journal, err := tx.Query("SELECT step, started_at, ended_at, size, data FROM journal WHERE connection_id = ? ORDER BY id", id)
	if err != nil {
		return 0, err
	}
	defer journal.Close()
	for journal.Next() {
		var step sql.NullInt64
		var start, end int64
		var size int
		var data []byte
		if err := journal.Scan(&step, &start, &end, &size, &data); err != nil {
			return 0, err
		}
		last = max(last, end)
		if step.Valid {
			writes[int(step.Int64)] = append(writes[int(step.Int64)], write{Len: size, Start: start, End: end})
			continue
		}
		transcript.Received = append(transcript.Received, data...)
		transcript.Arrivals = append(transcript.Arrivals, engine.Arrival{End: len(transcript.Received), At: time.Unix(0, start)})
	}
	if err := journal.Err(); err != nil {
		return 0, err
	}

	type send struct {
		step int
		data []byte
		size int
	}
	var sends []send
	rows, err := tx.Query("SELECT s.step, b.data, b.size FROM send s JOIN blob b ON b.id = s.blob_id WHERE s.connection_id = ? ORDER BY s.id", id)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	for rows.Next() {
		var s send
		if err := rows.Scan(&s.step, &s.data, &s.size); err != nil {
			return 0, err
		}
		sends = append(sends, s)
	}
	if err := rows.Err(); err != nil {
		return 0, err
	}
	if _, err := tx.Exec("UPDATE step SET outcome = ? WHERE connection_id = ?", OutcomeInterrupted, id); err != nil {
		return 0, err
	}
	// A send without all its writes may have left or not: it is kept whole, and
	// its count of bytes stays unknown.
	for _, s := range sends {
		done, list := 0, writes[s.step]
		for i := range list {
			list[i].Offset = len(transcript.Sent) + done
			done += list[i].Len
			transcript.Writes = append(transcript.Writes, engine.Write{
				Offset: list[i].Offset, Len: list[i].Len, Start: time.Unix(0, list[i].Start), End: time.Unix(0, list[i].End),
			})
		}
		var written any
		if len(list) > 0 && done == s.size {
			written = done
			if _, err := tx.Exec("UPDATE step SET outcome = ?, started_at = ?, ended_at = ? WHERE connection_id = ? AND position = ?",
				engine.OutcomeComplete, list[0].Start, list[len(list)-1].End, id, s.step); err != nil {
				return 0, err
			}
		}
		if err := saveWrites(tx, id, s.step, written, list); err != nil {
			return 0, err
		}
		// Bytes past those kept are replaced, so that the offsets stay right.
		transcript.Sent = append(append(transcript.Sent, s.data...), make([]byte, s.size-len(s.data))...)
	}
	details, err := column[string](tx, "SELECT detail FROM step WHERE connection_id = ? AND kind = 'read'", id)
	if err != nil {
		return 0, err
	}
	for _, text := range details {
		var detail StepDetail
		if err := json.Unmarshal([]byte(text), &detail); err != nil {
			return 0, err
		}
		transcript.Expected += detail.Responses
	}
	return last, r.saveReading(tx, id, transcript.Read(), OutcomeInterrupted, OutcomeInterrupted, "", last)
}

// column returns the values of a query with one column.
func column[T any](q querier, query string, args ...any) ([]T, error) {
	rows, err := q.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	all := []T{}
	for rows.Next() {
		var value T
		if err := rows.Scan(&value); err != nil {
			return nil, err
		}
		all = append(all, value)
	}
	return all, rows.Err()
}

type querier interface {
	Query(query string, args ...any) (*sql.Rows, error)
	QueryRow(query string, args ...any) *sql.Row
}
