package store

import (
	"bytes"
	"context"
	"database/sql"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/JoshuaMart/voight/engine"
)

// words are the columns that a copy for an agent leaves as they are, and why no secret of
// a target is there.
var words = map[string]string{
	"sequence.actor":             "owner, proxy or agent:name",
	"connection.actor":           "owner, proxy or agent:name",
	"exchange.actor":             "owner, proxy or agent:name",
	"tag.actor":                  "owner, proxy or agent:name",
	"note.actor":                 "owner, proxy or agent:name",
	"setting.actor":              "owner, proxy or agent:name",
	"hook.actor":                 "owner, proxy or agent:name",
	"identity.actor":             "owner, proxy or agent:name",
	"credential.actor":           "owner, proxy or agent:name",
	"call.actor":                 "owner, proxy or agent:name",
	"sequence.scheme":            "one of a few words of Voight",
	"connection.scheme":          "one of a few words of Voight",
	"exchange.scheme":            "one of a few words of Voight",
	"connection.protocol":        "one of a few words of Voight",
	"connection.client_protocol": "one of a few words of Voight",
	"exchange.protocol":          "one of a few words of Voight",
	"hook.form":                  "one of a few words of Voight",
	"interaction.type":           "one of a few words of Voight",
	"credential.kind":            "one of a few words of Voight",
	"step.kind":                  "one of a few words of Voight",
	"journal.kind":               "one of a few words of Voight",
	"call.name":                  "one of a few words of Voight",
	"sequence.outcome":           "one of the outcomes of Voight",
	"connection.outcome":         "one of the outcomes of Voight",
	"exchange.outcome":           "one of the outcomes of Voight",
	"step.outcome":               "one of the outcomes of Voight",
	"hook.ended":                 "one of the outcomes of Voight",
	"sequence.host":              "an address, which agents see",
	"connection.host":            "an address, which agents see",
	"exchange.host":              "an address, which agents see",
	"connection.local":           "an address, which agents see",
	"connection.remote":          "an address, which agents see",
	"interaction.source":         "an address, which agents see",
	"sequence.sent_as":           "the name of an identity, which agents see",
	"identity.name":              "the name of an identity, which agents see",
	"setting.name":               "one of Voight, but for the corrected routes, which go",
	"step.result":                "counts and times",
	"send.writes":                "counts and times",
	"collector.server":           "a hash",
	"hook.name":                  "the address of a hook, which agents see",
	"hook.domain":                "the address of a hook, which agents see",
	"hook.ttl":                   "a life such as 7d",
	"credential.source":          "the identifier of an exchange",
}

// Each column where a target or an agent may write is blanked in the copy of a project.
// A new one fails here, until it is blanked or listed above with the reason.
func TestCopyBlanksEachColumn(t *testing.T) {
	const secret = "s3cret-of-the-owner"
	ctx := context.Background()
	s := openTest(t)
	db := must[*sql.DB](t)(connect(s.Path()))
	defer db.Close()

	type place struct{ table, name string }
	var texts []place
	for _, table := range must[[]string](t)(column[string](db, "SELECT name FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite_%'")) {
		var names, values []string
		rows, err := db.Query("SELECT name, type FROM pragma_table_info(?)", table)
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			var name, kind string
			if err := rows.Scan(&name, &kind); err != nil {
				t.Fatal(err)
			}
			value := "1"
			switch kind {
			case "TEXT":
				value = `'["` + secret + `"]'`
			case "BLOB":
				value = `CAST('["` + secret + `"]' AS BLOB)`
			}
			if kind != "INTEGER" {
				texts = append(texts, place{table, name})
			}
			names, values = append(names, name), append(values, value)
		}
		if err := rows.Close(); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec("INSERT INTO " + table + " (" + strings.Join(names, ", ") + ") VALUES (" + strings.Join(values, ", ") + ")"); err != nil {
			t.Fatalf("%s: %v", table, err)
		}
	}
	replace := func(data []byte) []byte {
		return bytes.ReplaceAll(data, []byte(secret), bytes.Repeat([]byte("*"), len(secret)))
	}
	blank := Blanker{
		Blank:    func(data []byte, _ bool) []byte { return replace(data) },
		Clean:    func(p Piece) bool { return !bytes.Contains(p.Body, []byte(secret)) },
		Callback: replace,
	}
	path := filepath.Join(t.TempDir(), "copy.db")
	if err := s.ExportBlank(ctx, path, path+".work", func(*Store) error { return nil }, blank); err != nil {
		t.Fatal(err)
	}
	copied := must[*sql.DB](t)(connect(path))
	defer copied.Close()
	for _, c := range texts {
		name := c.table + "." + c.name
		var kept bool
		if err := copied.QueryRow("SELECT EXISTS (SELECT 1 FROM "+c.table+" WHERE instr(CAST("+c.name+" AS BLOB), CAST(? AS BLOB)))", secret).Scan(&kept); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if kept && words[name] == "" {
			t.Errorf("a copy keeps a secret in %s: blank it, or say above why it cannot have one", name)
		}
		if !kept && words[name] != "" {
			t.Errorf("%s is blanked: take it out of the list", name)
		}
	}
}

// A crash loses nothing that was seen: the history is then the one of an end without a
// crash, but for the way it ended.
func TestRecoveryReadsAsTheEnd(t *testing.T) {
	const upgrade = "HTTP/1.1 101 Switching\r\nUpgrade: other\r\n\r\n"
	// Past what is kept, bytes are counted by 4 MB: see sizeStep. These are whole.
	fill := func(head string, size int) string { return head + strings.Repeat("x", size-len(head)) }
	plain := map[string]func(*Live){
		"nothing": func(*Live) {},
		"several requests": func(l *Live) {
			asks(l, page, 9)
			answers(l, html, "GET", 9, true)
			asks(l, post, 9)
			asks(l, head, 9)
			answers(l, early, "POST", 9, true)
			answers(l, chunked, "POST", 9, true)
			answers(l, "HTTP/1.1 200 OK\r\nContent-Length: 500\r\n\r\n", "HEAD", 9, true)
		},
		"requests that wait": func(l *Live) { asks(l, page, 100); asks(l, post, 100) },
		"half a request": func(l *Live) {
			req, _ := engine.ParseRequest([]byte(post))
			l.Request(req, []byte(post[:60]), nil, nil)
		},
		"half a body": func(l *Live) { asks(l, page, 100); answers(l, html[:len(html)-5], "GET", 9, false) },
		"half a head": func(l *Live) { asks(l, page, 100); l.Receiving([]byte("HTTP/1.1 500 Oops\r\nX-Error: SQL"), false) },
		"half a head, after an answer": func(l *Live) {
			asks(l, page, 100)
			answers(l, html, "GET", 100, true)
			asks(l, post, 100)
			l.Receiving([]byte("HTTP/1.1 500 Oops\r\nX-Error: SQL"), false)
		},
		"bytes that nobody asked for": func(l *Live) {
			asks(l, page, 100)
			answers(l, html, "GET", 100, true)
			l.Receiving([]byte("more"), false)
		},
		"bytes alone":         func(l *Live) { l.Receiving([]byte("220 hello"), false) },
		"an answer to nobody": func(l *Live) { answers(l, html[:len(html)-5], "", 100, false) },
		"a tunnel": func(l *Live) {
			asks(l, page, 100)
			answers(l, upgrade, "GET", 100, true)
			l.Receiving([]byte("banner"), false)
		},
		"a large tunnel": func(l *Live) {
			asks(l, page, 100)
			answers(l, upgrade, "GET", 100, true)
			for range 14 {
				l.Receiving([]byte(fill("", 1<<20)), false)
			}
		},
		"a large answer": func(l *Live) {
			asks(l, page, 100)
			answers(l, fill("HTTP/1.1 200 OK\r\nContent-Length: 90000000\r\n\r\n", 15<<20), "GET", 1<<20, false)
		},
		"a large request": func(l *Live) {
			asks(l, fill("POST / HTTP/1.1\r\nHost: a\r\nContent-Length: 90000000\r\n\r\n", 14<<20), 1<<20)
		},
	}
	streams := func(l *Live) []*LiveStream {
		answer := engine.StreamHead{Fields: received}
		a, b, c := l.Stream(1, asked, nil, nil), l.Stream(3, asked, nil, nil), l.Stream(5, asked, nil, nil)
		a.Sending([]byte("one "), nil)
		a.Sending([]byte("two"), fields("sum", "1"))
		a.Sent(true)
		b.Sent(true)
		b.Response(engine.StreamHead{Fields: fields(":status", "103")}, nil, nil)
		b.Response(answer, nil, nil)
		b.Receiving([]byte("half"), nil, false)
		c.Sent(true)
		c.Response(answer, nil, nil)
		c.Receiving([]byte("all"), fields("grpc-status", "0"), true)
		c.Close("closed", "")
		d := l.Stream(7, asked, nil, nil)
		d.Sending([]byte("half"), nil)
		return []*LiveStream{a, b, d}
	}

	compare := func(name string, o Opened, play func(*Live) []*LiveStream) {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ended, killed := openTest(t), openTest(t)
			l := ended.Live(o)
			for _, stream := range play(l) {
				stream.Close("closed", "")
			}
			l.Close(string(engine.OutcomeClosed), "")
			written(t, ended)
			play(killed.Live(o))
			killed.Close()
			killed = reopen(t, killed.Path())
			outcome := regexp.MustCompile(`outcome (closed|interrupted)`)
			want, got := outcome.ReplaceAllString(history(t, ended), "cut"), outcome.ReplaceAllString(history(t, killed), "cut")
			if got != want {
				t.Errorf("after a crash:\n%s\nwithout one:\n%s", short(got), short(want))
			}
			for _, table := range []string{"exchange", "request", "response"} {
				if a, b := count(t, ended, "SELECT count(*) FROM "+table), count(t, killed, "SELECT count(*) FROM "+table); a != b {
					t.Errorf("%d rows of %s after a crash, %d without one", b, table, a)
				}
			}
		})
	}
	for name, play := range plain {
		compare(name, opened, func(l *Live) []*LiveStream { play(l); return nil })
	}
	compare("streams", openedStreams, streams)
}

// short leaves out what a long body repeats.
func short(text string) string {
	lines := strings.Split(text, "\n")
	for i, line := range lines {
		if len(line) > 400 {
			lines[i] = line[:200] + " ... " + line[len(line)-150:]
		}
	}
	return strings.Join(lines, "\n")
}
