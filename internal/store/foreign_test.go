package store

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The file of another program is refused without a change.
func TestForeignFiles(t *testing.T) {
	dir := t.TempDir()
	create := func(name string, statements ...string) string {
		t.Helper()
		path := filepath.Join(dir, name)
		db, err := connect(path)
		if err != nil {
			t.Fatal(err)
		}
		db.SetMaxOpenConns(1)
		for _, statement := range statements {
			if _, err := db.Exec(statement); err != nil {
				t.Fatal(err)
			}
		}
		if strings.HasSuffix(name, "live.db") {
			// A program that died: its last changes are in the file beside.
			for _, end := range []string{"", "-wal"} {
				data, err := os.ReadFile(path + end)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path+".copy"+end, data, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			path += ".copy"
		}
		db.Close()
		return path
	}
	many := "CREATE TABLE a0 (b)"
	for i := range 200 {
		many += "; CREATE TABLE " + strings.Repeat("a", i+2) + " (b)"
	}
	for _, path := range []string{
		create("plain.db", "CREATE TABLE a (b)"),
		create("many.db", many),
		create("wal.db", "PRAGMA journal_mode = WAL", "CREATE TABLE a (b)"),
		create("live.db", "PRAGMA journal_mode = WAL", "CREATE TABLE a (b)"),
		create("version.db", "PRAGMA user_version = 1"),
		create("application.db", "PRAGMA application_id = 5"),
	} {
		before := map[string][]byte{}
		for _, end := range []string{"", "-wal"} {
			before[end], _ = os.ReadFile(path + end)
		}
		if _, err := Open(path, true); err == nil || !strings.Contains(err.Error(), "not a Voight project") {
			t.Errorf("%s: got %v", filepath.Base(path), err)
		}
		for end, want := range before {
			if got, _ := os.ReadFile(path + end); !bytes.Equal(got, want) {
				t.Errorf("%s%s was changed", filepath.Base(path), end)
			}
		}
	}

	// Nor does that of a newer version change: another journal mode would be the first.
	newer := create("newer.db", fmt.Sprintf("PRAGMA application_id = %d", applicationID), "PRAGMA user_version = 9999", "CREATE TABLE a (b)")
	before, err := os.ReadFile(newer)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Open(newer, true); err == nil || !strings.Contains(err.Error(), "newer version") {
		t.Errorf("got %v", err)
	}
	if after, _ := os.ReadFile(newer); !bytes.Equal(after, before) {
		t.Error("the project of a newer version was changed")
	}

	// A project whose creation was cut is still one of ours: SQLite wrote its first
	// page, and nothing else.
	path := create("cut.db", "PRAGMA journal_mode = WAL")
	if s, err := Open(path, false); err != nil {
		t.Errorf("got %v", err)
	} else {
		s.Close()
	}
	// So is one that died before its first changes reached the main file.
	s := reopen(t, filepath.Join(dir, "died.db"))
	for _, end := range []string{"", "-wal"} {
		data, err := os.ReadFile(s.Path() + end)
		if err != nil {
			t.Fatal(err)
		}
		os.WriteFile(filepath.Join(dir, "died.copy")+end, data, 0o600)
	}
	if s, err := Open(filepath.Join(dir, "died.copy"), false); err != nil {
		t.Errorf("got %v", err)
	} else {
		s.Close()
	}
}
