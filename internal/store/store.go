// Package store keeps a project in one SQLite file: what was sent, what came
// back, and what was said about it.
package store

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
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

	jobs        chan job
	browserJobs chan job // see change
	synchronous string   // the mode in force, known to the writer goroutine only
	once        sync.Once
	closing     chan struct{}
	closed      chan struct{} // the writer is over
	pending     *pending
	browser     *queue

	recovered Recovered

	watching sync.Mutex
	changed  chan struct{} // closed at the next change
}

// Recovered is what a crash had interrupted, completed when the file was opened.
type Recovered struct {
	Sequences int
	Browser   int // connections of the browser
}

// A job is a change that waits for the writer. It may run more than once, so it
// starts from nothing each time.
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
	if err := inspect(path); err != nil {
		return nil, err
	}
	s := &Store{
		path: path, jobs: make(chan job), browserJobs: make(chan job), synchronous: "FULL",
		closing: make(chan struct{}), closed: make(chan struct{}), pending: newPending(),
		changed: make(chan struct{}),
	}
	s.browser = newQueue(s)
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
	go s.retry()
	go s.browser.run()
	if s.recovered, err = s.recover(); err != nil {
		s.Close()
		return nil, fmt.Errorf("recovering what a crash interrupted: %w", err)
	}
	return s, nil
}

func connect(path string, pragmas ...string) (*sql.DB, error) {
	query := url.Values{"_pragma": append([]string{"busy_timeout(10000)"}, pragmas...)}
	return sql.Open("sqlite", (&url.URL{Scheme: "file", Path: path, RawQuery: query.Encode()}).String())
}

var errForeign = errors.New("not a Voight project")

// inspect refuses the file of another program, and that of a newer version, before SQLite
// opens it for writing, which would already change its journal mode.
func inspect(path string) error {
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()
	// The header of the file, then that of its first table: the list of tables.
	header := make([]byte, 105)
	switch n, err := io.ReadFull(file, header); {
	case n == 0 && err == io.EOF:
		return nil // a new project
	case err != nil && err != io.ErrUnexpectedEOF:
		return err
	case err != nil || !bytes.HasPrefix(header, []byte("SQLite format 3\x00")):
		return errForeign
	}
	version, application := binary.BigEndian.Uint32(header[60:]), binary.BigEndian.Uint32(header[68:])
	if application == applicationID {
		return tooNew(int(version), len(migrations))
	}
	if recent, err := os.Stat(path + "-wal"); err != nil || recent.Size() == 0 {
		const leaf = 0x0d
		if application == 0 && version == 0 && header[100] == leaf && binary.BigEndian.Uint16(header[103:]) == 0 {
			return nil // empty: a project whose creation was cut
		}
		return errForeign
	}
	// The last changes are beside: SQLite has to read them, and changes nothing.
	db, err := sql.Open("sqlite", (&url.URL{Scheme: "file", Path: path, RawQuery: "mode=ro"}).String())
	if err != nil {
		return err
	}
	defer db.Close()
	_, err = readFormat(db)
	return err
}

// readFormat returns the version of a project, 0 for an empty file.
func readFormat(db *sql.DB) (version int, err error) {
	var application, tables int
	row := db.QueryRow(`SELECT (SELECT application_id FROM pragma_application_id), (SELECT user_version FROM pragma_user_version), (SELECT count(*) FROM sqlite_master)`)
	if err := row.Scan(&application, &version, &tables); err != nil {
		return 0, err
	}
	if application != applicationID && (application != 0 || tables > 0 || version > 0) {
		return 0, errForeign
	}
	return version, nil
}

func tooNew(version, known int) error {
	if version > known {
		return fmt.Errorf("made by a newer version of Voight (format %d, this one knows %d): update Voight", version, known)
	}
	return nil
}

// migrate checks that the file is a project this version can read, and runs the
// migrations it lacks, all or none.
func migrate(db *sql.DB, migrations []string) error {
	version, err := readFormat(db)
	if err == nil {
		err = tooNew(version, len(migrations))
	}
	switch {
	case err != nil:
		return err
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

// Recovered is what was completed at the opening.
func (s *Store) Recovered() Recovered { return s.recovered }

// Path is the absolute path of the file.
func (s *Store) Path() string { return s.path }

// Close waits for the changes in progress and closes the file, which then holds
// everything. Results that still cannot be written are lost, and the error says
// so. The next opening completes with what the journal has.
func (s *Store) Close() error {
	var err error
	s.once.Do(func() {
		err = errors.Join(s.lastRetry(), s.browser.close())
		close(s.closing)
		<-s.closed
		err = errors.Join(err, s.reads.Close(), s.write.Close())
	})
	return err
}

// Changed returns a channel that closes at the next change of the file. Who reads
// the file after asking for it misses nothing.
func (s *Store) Changed() <-chan struct{} {
	s.watching.Lock()
	defer s.watching.Unlock()
	return s.changed
}

// announce tells that the file changed.
func (s *Store) announce() {
	s.watching.Lock()
	defer s.watching.Unlock()
	close(s.changed)
	s.changed = make(chan struct{})
}

// update runs a change in the writer and returns once it is on disk. A change
// that fails leaves no trace.
func (s *Store) update(change func(*sql.Tx) error) error { return s.change(s.jobs, change) }

// change runs a change given through one of the two channels of the writer. Those
// of browserJobs are in the file when it returns, and survive the death of Voight,
// but the disk may not have them yet: a power cut can take the last ones. This is
// what lets the browser wait for each.
func (s *Store) change(jobs chan job, change func(*sql.Tx) error) error {
	j := job{change: change, done: make(chan error, 1)}
	select {
	case jobs <- j:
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
			s.commit(first, s.jobs, "FULL")
		case first := <-s.browserJobs:
			s.commit(first, s.browserJobs, "NORMAL")
		case <-s.closing:
			return
		}
	}
}

func (s *Store) commit(first job, jobs chan job, synchronous string) {
	if s.synchronous != synchronous {
		if _, err := s.write.Exec("PRAGMA synchronous = " + synchronous); err != nil {
			first.done <- err
			return
		}
		s.synchronous = synchronous
	}
	tx, err := s.write.Begin()
	if err != nil {
		first.done <- err
		return
	}
	var made []job
	for j, more := first, true; more; {
		err, whole := attempt(tx, j.change)
		switch {
		case !whole:
			s.separate(tx, append(made, j))
			return
		case err != nil:
			j.done <- err
		default:
			made = append(made, j)
		}
		more = false
		if len(made) < maxGroup {
			select {
			case j = <-jobs:
				more = true
			default:
			}
		}
	}
	if err := tx.Commit(); err != nil {
		s.separate(tx, made)
		return
	}
	if len(made) > 0 {
		s.announce()
	}
	for _, j := range made {
		j.done <- nil
	}
}

// separate makes the changes of a group again, each in its own transaction. When
// the disk is full, SQLite undoes a whole transaction and not only the change
// that had no room: those that have some succeed alone, and each gets its own
// answer.
func (s *Store) separate(tx *sql.Tx, group []job) {
	s.undo(tx)
	for _, j := range group {
		j.done <- s.alone(j.change)
	}
}

func (s *Store) alone(change func(*sql.Tx) error) error {
	tx, err := s.write.Begin()
	if err != nil {
		return err
	}
	if err = change(tx); err == nil {
		err = tx.Commit()
	}
	if err != nil {
		s.undo(tx)
		return err
	}
	s.announce()
	return nil
}

// undo ends a transaction that failed. SQLite may have undone it already, or
// still hold it after a commit without effect, which the driver does not know:
// left there, it would refuse the next one. Hence the second rollback.
func (s *Store) undo(tx *sql.Tx) {
	tx.Rollback()
	s.write.Exec("ROLLBACK")
}

// attempt runs a change so that its failure does not undo the others. whole is
// false when it did all the same.
func attempt(tx *sql.Tx, change func(*sql.Tx) error) (err error, whole bool) {
	if _, err := tx.Exec("SAVEPOINT change"); err != nil {
		return err, false
	}
	if err = change(tx); err != nil {
		if _, e := tx.Exec("ROLLBACK TO change"); e != nil {
			return err, false
		}
	}
	if _, e := tx.Exec("RELEASE change"); e != nil {
		return e, false
	}
	return err, true
}

// LimitSize bounds the size of the file, in bytes: past it, changes fail as they
// do on a full disk, which is how the tests fill one. Zero removes the bound.
func (s *Store) LimitSize(size int64) error {
	var page int64
	if err := s.write.QueryRow("PRAGMA page_size").Scan(&page); err != nil {
		return err
	}
	pages := int64(1<<32 - 2) // the most that SQLite takes
	if size > 0 {
		pages = max(size/page, 1)
	}
	_, err := s.write.Exec(fmt.Sprintf("PRAGMA max_page_count = %d", pages))
	return err
}

// Export writes the project to a new file, complete on its own but for its hooks, which
// stay to the project: see [EndedCopied].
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
	if _, err = db.ExecContext(ctx, "VACUUM INTO ?", path); err == nil {
		err = detach(ctx, path)
	}
	if err != nil {
		os.Remove(path)
	}
	return err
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

// putCut stores bytes of which only the first are there, when size is larger.
// Nothing tells what the others were, so these are not shared.
func putCut(tx *sql.Tx, data []byte, size int64) (int64, error) {
	if size == int64(len(data)) {
		return putBlob(tx, data)
	}
	return insert(tx, "INSERT INTO blob (hash, size, data) VALUES (NULL, ?, ?)", size, append([]byte{}, data[:min(len(data), MaxBody)]...))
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
