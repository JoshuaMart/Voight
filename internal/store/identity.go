package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"time"
)

// The kinds of a [Credential].
const (
	CredentialCookie = "cookie"
	CredentialHeader = "header"
	// CredentialToken is a parameter of the query or of the body.
	CredentialToken = "token"
)

// An Identity is an account of the target.
type Identity struct {
	ID    int64
	Name  string
	Hosts []string
	Actor string
	At    time.Time
	// Credentials are those in force, in the order they were given.
	Credentials []Credential
}

// A Credential is a value that authenticates an identity.
type Credential struct {
	ID       int64
	Identity string // the name of the identity
	Kind     string
	Name     string
	Value    []byte
	Source   string // the exchange that had it, or empty
	Actor    string
	At       time.Time
}

// Identities returns those that are there, by name.
func (s *Store) Identities(ctx context.Context) (all []Identity, err error) {
	err = s.snapshot(ctx, func(tx *sql.Tx) (err error) {
		all, err = identities(ctx, tx)
		return err
	})
	return all, err
}

func identities(ctx context.Context, db reader) ([]Identity, error) {
	rows, err := db.QueryContext(ctx, "SELECT id, name, hosts, actor, at FROM identity WHERE ended_at IS NULL ORDER BY name")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	all := []Identity{}
	places := map[int64]int{}
	for rows.Next() {
		var i Identity
		var at int64
		var hosts string
		if err := rows.Scan(&i.ID, &i.Name, &hosts, &i.Actor, &at); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(hosts), &i.Hosts); err != nil {
			return nil, err
		}
		i.At = time.Unix(0, at)
		places[i.ID] = len(all)
		all = append(all, i)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows.Close()
	credentials, err := db.QueryContext(ctx, `SELECT c.identity_id, c.id, i.name, c.kind, c.name, c.value, c.source, c.actor, c.at
		FROM credential c JOIN identity i ON i.id = c.identity_id WHERE c.ended_at IS NULL AND i.ended_at IS NULL ORDER BY c.id`)
	if err != nil {
		return nil, err
	}
	defer credentials.Close()
	for credentials.Next() {
		var identity int64
		c, err := scanCredential(credentials, &identity)
		if err != nil {
			return nil, err
		}
		of := &all[places[identity]]
		of.Credentials = append(of.Credentials, c)
	}
	return all, credentials.Err()
}

func scanCredential(rows *sql.Rows, first any) (c Credential, err error) {
	var at int64
	err = rows.Scan(first, &c.ID, &c.Identity, &c.Kind, &c.Name, &c.Value, &c.Source, &c.Actor, &at)
	c.At = time.Unix(0, at)
	return c, err
}

// CredentialsSince returns every credential recorded after one, those that are no
// longer in force included.
func (s *Store) CredentialsSince(ctx context.Context, after int64) ([]Credential, error) {
	return s.credentials(ctx, "c.id > ?", after)
}

func (s *Store) credentials(ctx context.Context, where string, args ...any) (all []Credential, err error) {
	rows, err := s.reads.QueryContext(ctx, `SELECT c.identity_id, c.id, i.name, c.kind, c.name, c.value, c.source, c.actor, c.at
		FROM credential c JOIN identity i ON i.id = c.identity_id WHERE `+where+" ORDER BY c.id", args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		c, err := scanCredential(rows, new(int64))
		if err != nil {
			return nil, err
		}
		all = append(all, c)
	}
	return all, rows.Err()
}

// CredentialsOf returns every credential that the identities still there ever had, those
// that are no longer in force included.
func (s *Store) CredentialsOf(ctx context.Context) ([]Credential, error) {
	return s.credentials(ctx, "i.ended_at IS NULL")
}

// ChangeIdentities replaces some identities by what is given, together, and removes
// others. What it changes in settings is recorded with it, for their history.
func (s *Store) ChangeIdentities(actor string, change []Identity, remove []string, settings map[string]any) error {
	return s.update(func(tx *sql.Tx) error {
		now := time.Now().UnixNano()
		for _, name := range remove {
			for _, table := range []string{"credential SET ended_at = ? WHERE ended_at IS NULL AND identity_id IN (SELECT id FROM identity WHERE name = ? AND ended_at IS NULL)",
				"identity SET ended_at = ? WHERE ended_at IS NULL AND name = ?"} {
				if _, err := tx.Exec("UPDATE "+table, now, name); err != nil {
					return err
				}
			}
		}
		for _, i := range change {
			if err := changeIdentity(tx, actor, i, now); err != nil {
				return fmt.Errorf("%s: %w", i.Name, err)
			}
		}
		return set(tx, actor, settings, now)
	})
}

// changeIdentity keeps the rows of the credentials that are the same.
func changeIdentity(tx *sql.Tx, actor string, i Identity, now int64) error {
	hosts, err := json.Marshal(i.Hosts)
	if err != nil {
		return err
	}
	ids, err := column[int64](tx, "SELECT id FROM identity WHERE name = ? AND ended_at IS NULL", i.Name)
	if err != nil {
		return err
	}
	if len(ids) == 0 {
		id, err := insert(tx, "INSERT INTO identity (name, hosts, actor, at) VALUES (?, ?, ?, ?)", i.Name, string(hosts), actor, now)
		if err != nil {
			return err
		}
		ids = []int64{id}
	} else if _, err := tx.Exec("UPDATE identity SET hosts = ? WHERE id = ?", string(hosts), ids[0]); err != nil {
		return err
	}
	kept := []int64{}
	for _, c := range i.Credentials {
		if c.ID == 0 {
			if c.ID, err = insert(tx, "INSERT INTO credential (identity_id, kind, name, value, source, actor, at) VALUES (?, ?, ?, ?, ?, ?, ?)",
				ids[0], c.Kind, c.Name, append([]byte{}, c.Value...), c.Source, actor, now); err != nil {
				return err
			}
		}
		kept = append(kept, c.ID)
	}
	list, err := json.Marshal(kept)
	if err != nil {
		return err
	}
	_, err = tx.Exec("UPDATE credential SET ended_at = ? WHERE identity_id = ? AND ended_at IS NULL AND id NOT IN (SELECT value FROM json_each(?))", now, ids[0], string(list))
	return err
}
