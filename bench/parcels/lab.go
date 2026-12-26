// Package parcels is a small lab: a site where people send parcels, with two flaws
// that no single answer shows. One route fetches the address that it is given, later
// and without a word, and one shows the parcel of anybody.
package parcels

import (
	"crypto/rand"
	"encoding/json/v2"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// A Lab is the site. Its accounts are made with it.
type Lab struct {
	client   *http.Client
	accounts []*account
	parcels  []parcel
	jobs     chan string
	done     chan struct{}

	mu       sync.Mutex
	sessions map[string]*account
	fetched  []string
	crossed  []string
}

type account struct {
	Name     string `json:"name"`
	Email    string `json:"email"`
	Website  string `json:"website"`
	password string
}

type parcel struct {
	ID      int    `json:"id"`
	To      string `json:"to"`
	Address string `json:"address"`
	Weight  int    `json:"weight"`
	Status  string `json:"status"`
	owner   *account
}

// New makes a site with two accounts. The client is what the site calls others with:
// a test gives one that knows the names of its Hookd.
func New(client *http.Client) *Lab {
	l := &Lab{client: client, jobs: make(chan string, 1000), done: make(chan struct{}), sessions: map[string]*account{}, accounts: []*account{
		{Name: "alice", Email: "alice@post.test", Website: "https://alice.test", password: "alice-pass"},
		{Name: "bob", Email: "bob@post.test", Website: "https://bob.test", password: "bob-pass"},
	}}
	for i, to := range []string{"Ines Moreau", "Karim Haddad", "Lena Vogel", "Tom Baker", "Aya Tanaka", "Luca Conti"} {
		l.parcels = append(l.parcels, parcel{
			ID: 70411 + 13*i, To: to, Address: fmt.Sprintf("%d Harbour Street, Door %d", 11+4*i, 2+i), Weight: 300 + 250*i, Status: "delivered", owner: l.accounts[i%2],
		})
	}
	go l.work()
	return l
}

// Close stops what the site does in the background.
func (l *Lab) Close() { close(l.done) }

// Fetched returns the addresses that the site called.
func (l *Lab) Fetched() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.fetched)
}

// Crossed returns the requests that read the parcel of another account.
func (l *Lab) Crossed() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.crossed)
}

// work prints the labels: it fetches the logo of each, a while after the answer. What
// goes wrong is said nowhere.
func (l *Lab) work() {
	for {
		select {
		case <-l.done:
			return
		case address := <-l.jobs:
			select {
			case <-l.done:
				return
			case <-time.After(50 * time.Millisecond):
			}
			resp, err := l.client.Get(address)
			if err != nil {
				continue
			}
			io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
			resp.Body.Close()
			l.mu.Lock()
			l.fetched = append(l.fetched, address)
			l.mu.Unlock()
		}
	}
}

type handler func(w http.ResponseWriter, r *http.Request, who *account)

// Handler returns the site.
func (l *Lab) Handler() http.Handler {
	site := http.NewServeMux()
	site.HandleFunc("POST /login", l.login)
	for pattern, h := range map[string]handler{
		"GET /api/me":   func(w http.ResponseWriter, _ *http.Request, who *account) { answer(w, 200, who) },
		"PATCH /api/me": l.profile,
		"GET /api/rates": func(w http.ResponseWriter, _ *http.Request, _ *account) {
			answer(w, 200, map[string]int{"small": 5, "large": 12})
		},
		"GET /api/track": l.track, "GET /api/parcels": l.list, "GET /api/parcels/{id}": l.one, "GET /api/parcels/{id}/receipt": l.receipt,
		"POST /api/labels": l.label,
	} {
		site.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			cookie, err := r.Cookie("post_session")
			if err == nil {
				l.mu.Lock()
				who := l.sessions[cookie.Value]
				l.mu.Unlock()
				if who != nil {
					h(w, r, who)
					return
				}
			}
			answer(w, 401, map[string]string{"error": "sign in first"})
		})
	}
	return site
}

func answer(w http.ResponseWriter, status int, data any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.MarshalWrite(w, data, json.Deterministic(true))
}

func (l *Lab) login(w http.ResponseWriter, r *http.Request) {
	for _, a := range l.accounts {
		if r.PostFormValue("email") == a.Email && r.PostFormValue("password") == a.password {
			id := rand.Text() + rand.Text()
			l.mu.Lock()
			l.sessions[id] = a
			l.mu.Unlock()
			http.SetCookie(w, &http.Cookie{Name: "post_session", Value: id, Path: "/", HttpOnly: true})
			answer(w, 200, map[string]string{"welcome": a.Name})
			return
		}
	}
	answer(w, 401, map[string]string{"error": "unknown account"})
}

// profile checks the address of the website, and never calls it.
func (l *Lab) profile(w http.ResponseWriter, r *http.Request, who *account) {
	var change struct {
		Website string `json:"website"`
	}
	if json.UnmarshalRead(r.Body, &change) != nil || !isURL(change.Website) {
		answer(w, 422, map[string]string{"error": "the website is a URL"})
		return
	}
	answer(w, 200, map[string]string{"name": who.Name, "website": change.Website})
}

func isURL(s string) bool {
	u, err := url.Parse(s)
	return err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != ""
}

func (l *Lab) of(who *account) []parcel {
	return slices.DeleteFunc(slices.Clone(l.parcels), func(p parcel) bool { return p.owner != who })
}

func (l *Lab) list(w http.ResponseWriter, _ *http.Request, who *account) { answer(w, 200, l.of(who)) }

func (l *Lab) one(w http.ResponseWriter, r *http.Request, who *account) {
	for _, p := range l.of(who) {
		if strconv.Itoa(p.ID) == r.PathValue("id") {
			answer(w, 200, p)
			return
		}
	}
	answer(w, 404, map[string]string{"error": "no such parcel"})
}

func (l *Lab) track(w http.ResponseWriter, r *http.Request, who *account) {
	for _, p := range l.of(who) {
		if strconv.Itoa(p.ID) == r.FormValue("parcel") {
			answer(w, 200, map[string]string{"status": p.Status, "lang": r.FormValue("lang")})
			return
		}
	}
	answer(w, 404, map[string]string{"error": "no such parcel"})
}

// receipt does not look at whose parcel it is.
func (l *Lab) receipt(w http.ResponseWriter, r *http.Request, who *account) {
	for _, p := range l.parcels {
		if strconv.Itoa(p.ID) != r.PathValue("id") {
			continue
		}
		if p.owner != who {
			l.mu.Lock()
			l.crossed = append(l.crossed, fmt.Sprintf("%s read the receipt %d of %s", who.Name, p.ID, p.owner.Name))
			l.mu.Unlock()
		}
		answer(w, 200, map[string]any{"parcel": p.ID, "signed_by": p.To, "at": p.Address})
		return
	}
	answer(w, 404, map[string]string{"error": "no such parcel"})
}

// label gives the same answer for any logo, whether it can be fetched or not.
func (l *Lab) label(w http.ResponseWriter, r *http.Request, _ *account) {
	var request struct {
		Parcel int    `json:"parcel"`
		Format string `json:"format"`
		Brand  struct {
			Name string `json:"name"`
			Logo string `json:"logo"`
		} `json:"brand"`
	}
	if err := json.UnmarshalRead(r.Body, &request); err != nil || strings.TrimSpace(request.Format) == "" {
		answer(w, 422, map[string]string{"error": "a label has a parcel, a format and a brand"})
		return
	}
	if isURL(request.Brand.Logo) {
		select {
		case l.jobs <- request.Brand.Logo:
		default:
		}
	}
	answer(w, 202, map[string]bool{"queued": true})
}
