// Package store keeps a project in one SQLite file: what was sent, what came
// back, and what was said about it.
package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"sync"
	"time"

	_ "modernc.org/sqlite" // the driver
)

// MaxBody is how much is kept of a body or a send. The rest is counted and
// hashed, not stored.
const MaxBody = 10 << 20

// ErrNotFound means that no record has the identifier asked for.
var ErrNotFound = errors.New("not found")

var errClosed = errors.New("the project is closed")

// A Store is an open project file. Its methods may be called from several
// goroutines. A file is opened by one process at a time: the caller sees to it.
type Store struct {
	path  string
	reads *sql.DB
	write *sql.DB // one connection, used by the writer goroutine only

	jobs    chan job
	once    sync.Once
	closing chan struct{}
	closed  chan struct{} // the writer is over

	recovered int
}

// A job is a change that waits for the writer.
type job struct {
	change func(*sql.Tx) error
	done   chan error
}

// maxGroup bounds the changes committed together.
const maxGroup = 256

// Open opens a project file and brings it to the current version. It creates the
// file when create is set, and fails when it does not exist otherwise. Sequences
// that a crash interrupted are completed with what was recorded of them.
func Open(path string, create bool) (*Store, error) {
	s, err := open(path, create, migrations)
	if err != nil {
		return nil, fmt.Errorf("project file %s: %w", path, err)
	}
	return s, nil
}

func open(path string, create bool, migrations []string) (*Store, error) {
	path, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	// The file holds secrets. SQLite gives its mode to the files next to it.
	if create {
		file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
		if err != nil {
			return nil, err
		}
		file.Close()
	} else if info, err := os.Stat(path); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			err = fs.ErrNotExist
		}
		return nil, err
	} else if !info.Mode().IsRegular() {
		return nil, errors.New("not a regular file")
	}
	s := &Store{path: path, jobs: make(chan job), closing: make(chan struct{}), closed: make(chan struct{})}
	if s.write, err = connect(path, "journal_mode(WAL)", "synchronous(FULL)", "foreign_keys(ON)"); err != nil {
		return nil, err
	}
	s.write.SetMaxOpenConns(1)
	err = migrate(s.write, migrations)
	if err == nil {
		s.reads, err = connect(path, "query_only(ON)")
	}
	if err != nil {
		s.write.Close()
		return nil, err
	}
	s.reads.SetMaxOpenConns(8)
	go s.run()
	if s.recovered, err = s.recover(); err != nil {
		s.Close()
		return nil, fmt.Errorf("recovering interrupted sequences: %w", err)
	}
	return s, nil
}

func connect(path string, pragmas ...string) (*sql.DB, error) {
	query := url.Values{"_pragma": append([]string{"busy_timeout(10000)"}, pragmas...)}
	return sql.Open("sqlite", (&url.URL{Scheme: "file", Path: path, RawQuery: query.Encode()}).String())
}

// migrate checks that the file is a project this version can read, and runs the
// migrations it lacks, all or none.
func migrate(db *sql.DB, migrations []string) error {
	var application, version, tables int
	row := db.QueryRow(`SELECT (SELECT application_id FROM pragma_application_id), (SELECT user_version FROM pragma_user_version), (SELECT count(*) FROM sqlite_master)`)
	if err := row.Scan(&application, &version, &tables); err != nil {
		return err
	}
	switch {
	case application != applicationID && (tables > 0 || version > 0):
		return errors.New("not a Voight project")
	case version > len(migrations):
		return fmt.Errorf("made by a newer version of Voight (format %d, this one knows %d): update Voight", version, len(migrations))
	case version == len(migrations):
		return nil
	}
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for i, m := range migrations[version:] {
		if _, err := tx.Exec(m); err != nil {
			return fmt.Errorf("migration to format %d: %w", version+i+1, err)
		}
	}
	if _, err := tx.Exec(fmt.Sprintf("PRAGMA application_id = %d; PRAGMA user_version = %d", applicationID, len(migrations))); err != nil {
		return err
	}
	return tx.Commit()
}

// Recovered is how many interrupted sequences were completed at the opening.
func (s *Store) Recovered() int { return s.recovered }

// Path is the absolute path of the file.
func (s *Store) Path() string { return s.path }

// Close waits for the changes in progress and closes the file, which then holds
// everything.
func (s *Store) Close() error {
	var err error
	s.once.Do(func() {
		close(s.closing)
		<-s.closed
		err = errors.Join(s.reads.Close(), s.write.Close())
	})
	return err
}

// update runs a change in the writer and returns once it is on disk. A change
// that fails leaves no trace.
func (s *Store) update(change func(*sql.Tx) error) error {
	j := job{change: change, done: make(chan error, 1)}
	select {
	case s.jobs <- j:
		return <-j.done
	case <-s.closing:
		return errClosed
	}
}

// run commits the changes, those that wait together in one transaction: writing
// to the disk is what takes time.
func (s *Store) run() {
	defer close(s.closed)
	for {
		select {
		case first := <-s.jobs:
			s.commit(first)
		case <-s.closing:
			return
		}
	}
}

func (s *Store) commit(first job) {
	tx, err := s.write.Begin()
	if err != nil {
		first.done <- err
		return
	}
	defer tx.Rollback()
	var done []chan error
	for j, more := first, true; more; {
		if err := attempt(tx, j.change); err != nil {
			j.done <- err
		} else {
			done = append(done, j.done)
		}
		more = false
		if len(done) < maxGroup {
			select {
			case j = <-s.jobs:
				more = true
			default:
			}
		}
	}
	err = tx.Commit()
	for _, d := range done {
		d <- err
	}
}

// attempt runs a change so that its failure does not undo the others.
func attempt(tx *sql.Tx, change func(*sql.Tx) error) error {
	if _, err := tx.Exec("SAVEPOINT change"); err != nil {
		return err
	}
	err := change(tx)
	if err != nil {
		if _, e := tx.Exec("ROLLBACK TO change"); e != nil {
			return errors.Join(err, e)
		}
	}
	_, e := tx.Exec("RELEASE change")
	return errors.Join(err, e)
}

// Export writes the project to a new file, complete on its own.
func (s *Store) Export(ctx context.Context, path string) error {
	// VACUUM INTO accepts an empty file: this one gets the right mode, and an
	// existing file is not overwritten.
	file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	file.Close()
	db, err := connect(s.path)
	if err != nil {
		return err
	}
	defer db.Close()
	if _, err := db.ExecContext(ctx, "VACUUM INTO ?", path); err != nil {
		os.Remove(path)
		return err
	}
	return nil
}

// putBlob stores bytes once and returns their identifier.
func putBlob(tx *sql.Tx, data []byte) (int64, error) {
	hash := sha256.Sum256(data)
	var id int64
	err := tx.QueryRow("SELECT id FROM blob WHERE hash = ?", hash[:]).Scan(&id)
	if !errors.Is(err, sql.ErrNoRows) {
		return id, err
	}
	kept := data[:min(len(data), MaxBody)]
	if kept == nil {
		kept = []byte{} // NULL otherwise
	}
	return insert(tx, "INSERT INTO blob (hash, size, data) VALUES (?, ?, ?)", hash[:], len(data), kept)
}

func insert(tx *sql.Tx, query string, args ...any) (int64, error) {
	result, err := tx.Exec(query, args...)
	if err != nil {
		return 0, err
	}
	return result.LastInsertId()
}

// A clock writes times as wall clock nanoseconds, from one reading of the wall
// clock: a change of the system time does not distort durations.
type clock struct{ base time.Time }

// at returns the column value of t, NULL for the zero time.
func (c clock) at(t time.Time) any {
	if t.IsZero() {
		return nil
	}
	return c.base.UnixNano() + int64(t.Sub(c.base))
}

func toTime(ns sql.NullInt64) time.Time {
	if !ns.Valid {
		return time.Time{}
	}
	return time.Unix(0, ns.Int64)
}
