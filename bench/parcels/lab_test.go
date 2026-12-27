package parcels

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/JoshuaMart/voight/internal/edit"
	"github.com/JoshuaMart/voight/internal/hookd"
	"github.com/JoshuaMart/voight/internal/hookd/hookdtest"
	"github.com/JoshuaMart/voight/internal/service"
)

const agent = "agent:solver"

// The exit test of OOB and of the identities. The solver has the operations of an
// agent, and only knows what is true of any site: a string may be fetched, and what an
// account reads may be refused to another.
func TestSolve(t *testing.T) {
	t.Run("in memory", func(t *testing.T) { solve(t, &hookdtest.NewFake(t, true).Server) })
	t.Run("Hookd", func(t *testing.T) { solve(t, hookdtest.Real(t, true)) })
	t.Run("Hookd without owner secrets", func(t *testing.T) { solve(t, hookdtest.Real(t, false)) })
}

func solve(t *testing.T, server *hookdtest.Server) {
	lab := New(server.Client())
	t.Cleanup(lab.Close)
	site := httptest.NewServer(lab.Handler())
	t.Cleanup(site.Close)
	s, err := service.New(service.Options{Dir: t.TempDir(), Hookd: func() (hookd.Config, error) { return server.Config, nil }})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Open("lab", service.MustCreate); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Stop() })
	for _, name := range []string{"alice", "bob"} {
		browse(t, s, site.URL, name)
	}
	if len(lab.Crossed())+len(lab.Fetched()) != 0 {
		t.Fatal("the traffic of the owners shows a flaw already")
	}

	// The accounts, from the exchanges that open a session.
	history, err := s.Search(t.Context(), agent, service.SearchRequest{Limit: 1000})
	if err != nil {
		t.Fatal(err)
	}
	recorded := history.Exchanges
	slices.Reverse(recorded)
	var accounts []string
	owners := map[string]string{} // by exchange: who made it
	paths := map[string][]string{}
	for _, e := range recorded {
		reading, err := s.Read(t.Context(), agent, service.ReadRequest{ID: e.ID, Side: "response", View: "head"})
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(*reading.Response.Head.Content.Text, "Set-Cookie: ") {
			name := fmt.Sprintf("user%d", len(accounts)+1)
			if _, err := s.Configure(t.Context(), agent, service.ConfigureRequest{Identities: []service.IdentityRequest{{Name: name, From: e.ID, Take: []string{"set-cookie"}}}}); err != nil {
				t.Fatal(err)
			}
			accounts = append(accounts, name)
			continue
		}
		owners[e.ID] = accounts[len(accounts)-1]
		paths[owners[e.ID]] = append(paths[owners[e.ID]], e.Method+" "+e.Path)
	}
	if len(accounts) != 2 {
		t.Fatalf("found the accounts %q", accounts)
	}

	// What one reads and the other was never shown, sent as the other and as nobody.
	var open []string
	for _, e := range recorded {
		owner := owners[e.ID]
		other := accounts[1-max(0, slices.Index(accounts, owner))]
		if owner == "" || e.Method != "GET" || slices.Contains(paths[other], e.Method+" "+e.Path) {
			continue
		}
		answer, err := s.Replay(t.Context(), agent, service.ReplayRequest{ID: e.ID, As: []string{owner, other, service.Anonymous}})
		if err != nil {
			t.Fatal(err)
		}
		same := func(i int) bool {
			c := answer.Accounts[i].Replay.Comparison
			return c != nil && c.SameBody && c.Before.Status == c.After.Status
		}
		if same(0) && same(1) && !same(2) {
			open = append(open, e.Path)
		}
	}
	slices.Sort(open)
	if len(open) != 6 || slices.ContainsFunc(open, func(path string) bool { return !strings.HasSuffix(path, "/receipt") }) {
		t.Errorf("found %q", open)
	}
	if n := len(lab.Crossed()); n != 6 {
		t.Errorf("the site saw %d receipts read by another account", n)
	}

	// An address in each string that a request has, one request for all of them: each
	// has its own hook.
	sent := map[string]bool{}
	for _, e := range recorded {
		if owners[e.ID] == "" {
			continue
		}
		if edits := addresses(t, s, &e); len(edits) > 0 {
			answer, err := s.Replay(t.Context(), agent, service.ReplayRequest{ID: e.ID, Edits: edits})
			if err != nil {
				t.Fatal(err)
			}
			sent[answer.Exchanges[0].ID] = true
		}
	}
	found := map[string]bool{}
	// The site is slow to call: wait for the ones of the labels, as for any other, all at
	// once since most have none.
	type heard struct {
		got *service.OOB
		err error
	}
	answers := make(chan heard, len(sent))
	for id := range sent {
		go func() {
			got, err := s.OOB(t.Context(), agent, service.OOBRequest{ID: id, Wait: true, TimeoutMS: 700})
			answers <- heard{got, err}
		}()
	}
	for range sent {
		h := <-answers
		got := h.got
		if h.err != nil {
			t.Fatal(h.err)
		}
		if got.Failing != "" || got.Off != "" {
			t.Fatalf("got %+v", got)
		}
		for _, i := range got.Interactions {
			if i.Type == "http" {
				line, _, _ := strings.Cut(*i.Content.Content.Text, "\n")
				found[got.Hooks[0].Exchange+" "+i.Place+" "+line] = true
				reading, err := s.Read(t.Context(), agent, service.ReadRequest{ID: i.Exchange})
				if err != nil || reading.Exchange.Path != "/api/labels" || reading.Exchange.Callbacks["http"] == 0 {
					t.Errorf("a callback is linked to %+v, %v", reading, err)
				}
				if i.Place != "json brand.logo" {
					t.Errorf("a callback is linked to %s", i.Place)
				}
			}
		}
	}
	if len(found) != 2 || len(lab.Fetched()) != 2 {
		t.Errorf("found %v, the site called %q", found, lab.Fetched())
	}
	yes := true
	with, err := s.Search(t.Context(), agent, service.SearchRequest{Callback: &yes})
	if err != nil || len(with.Exchanges) != 2 {
		t.Errorf("got %+v, %v", with, err)
	}
}

// browse does what a person would.
func browse(t *testing.T, s *service.Service, site, name string) {
	t.Helper()
	session := ""
	ask := func(method, path, body string) *service.Sequence {
		t.Helper()
		r := service.SendRequest{Method: method, URL: site + path}
		if session != "" {
			r.Headers = append(r.Headers, service.Field{Name: "Cookie", Value: session})
		}
		if body != "" {
			b := service.NewBytes([]byte(body))
			r.Body = &b
			kind := "application/json"
			if path == "/login" {
				kind = "application/x-www-form-urlencoded"
			}
			r.Headers = append(r.Headers, service.Field{Name: "Content-Type", Value: kind})
		}
		answer, err := s.Send(t.Context(), service.Owner, r)
		if err != nil || answer.Exchanges[0].Status >= 400 {
			t.Fatalf("%s %s: got %+v, %v", method, path, answer, err)
		}
		return answer
	}
	login := ask("POST", "/login", url.Values{"email": {name + "@post.test"}, "password": {name + "-pass"}}.Encode())
	head, err := s.Read(t.Context(), service.Owner, service.ReadRequest{ID: login.Exchanges[0].ID, Side: "response", View: "head"})
	if err != nil {
		t.Fatal(err)
	}
	session = regexp.MustCompile(`post_session=[A-Z0-9]+`).FindString(*head.Response.Head.Content.Text)
	ask("GET", "/api/me", "")
	ask("GET", "/api/rates", "")
	list := ask("GET", "/api/parcels", "")
	ids := regexp.MustCompile(`"id":([0-9]+)`).FindAllStringSubmatch(*list.Exchanges[0].Body.Content.Text, -1)
	for _, id := range ids {
		ask("GET", "/api/parcels/"+id[1], "")
		ask("GET", "/api/parcels/"+id[1]+"/receipt", "")
		ask("GET", "/api/track?parcel="+id[1]+"&lang=en", "")
	}
	ask("PATCH", "/api/me", `{"website":"https://`+name+`.test/new"}`)
	ask("POST", "/api/labels", `{"parcel":`+ids[0][1]+`,"format":"a6","brand":{"name":"`+name+`","logo":""}}`)
}

// addresses returns the edits that put one in each string of a request.
func addresses(t *testing.T, s *service.Service, e *service.Exchange) []edit.Edit {
	t.Helper()
	var edits []edit.Edit
	set := func(part, name string) {
		edits = append(edits, edit.Edit{Op: "set", Part: part, Name: name, Value: jsontext.Value(`"{{oob.http}}"`)})
	}
	if _, query, found := strings.Cut(e.Path, "?"); found {
		for pair := range strings.SplitSeq(query, "&") {
			name, _, _ := strings.Cut(pair, "=")
			set("query", name)
		}
	}
	reading, err := s.Read(t.Context(), agent, service.ReadRequest{ID: e.ID, Side: "request", View: "body"})
	if err != nil {
		t.Fatal(err)
	}
	if body := reading.Request.Body; body != nil && body.Size > 0 {
		var value any
		if err := json.Unmarshal([]byte(*body.Content.Text), &value); err != nil {
			t.Fatal(err)
		}
		var walk func(at string, value any)
		walk = func(at string, value any) {
			switch value := value.(type) {
			case string:
				set("json", at)
			case map[string]any:
				for name, member := range value {
					walk(strings.TrimPrefix(at+"."+name, "."), member)
				}
			}
		}
		walk("", value)
	}
	return edits
}
