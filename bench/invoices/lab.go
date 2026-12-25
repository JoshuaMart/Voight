// Package invoices is a small lab: a site where each account has its invoices,
// and where one of the ways to read them forgets to look at whose they are.
package invoices

import (
	"crypto/rand"
	"encoding/json/v2"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// A Lab is the site. Its accounts are made with it, and so are their sessions.
type Lab struct {
	accounts []*account
	invoices []invoice

	mu       sync.Mutex
	sessions map[string]*account
	calls    int
	crossed  []string
}

type account struct {
	ID       int    `json:"id"`
	Name     string `json:"name"`
	Email    string `json:"email"`
	Company  string `json:"company"`
	Plan     string `json:"plan"`
	password string
}

type invoice struct {
	ID       int     `json:"id"`
	Customer string  `json:"customer"`
	Amount   float64 `json:"amount"`
	Status   string  `json:"status"`
	Iban     string  `json:"iban"`
	Notes    string  `json:"notes"`
	owner    *account
}

// New makes a site with two accounts.
func New() *Lab {
	l := &Lab{sessions: map[string]*account{}, accounts: []*account{
		{ID: 311, Name: "alice", Email: "alice@paper.test", Company: "Atelier Alice", Plan: "free", password: "alice-pass"},
		{ID: 342, Name: "bob", Email: "bob@paper.test", Company: "Bob and Sons", Plan: "pro", password: "bob-pass"},
	}}
	for i, customer := range []string{"Northwind", "Contoso", "Fabrikam", "Initech", "Umbrella", "Globex", "Hooli", "Vandelay"} {
		owner := l.accounts[i%2]
		l.invoices = append(l.invoices, invoice{
			ID: 48210 + 7*i, Customer: customer, Amount: 1200.5 + float64(i*310), Status: []string{"paid", "sent", "draft"}[i%3],
			Iban: fmt.Sprintf("FR76 3000 6000 0112 3456 %04d 189", 1000+37*i), Notes: "Terms agreed with " + customer + " by " + owner.Name, owner: owner,
		})
	}
	return l
}

// Crossed returns the requests that read an invoice of another account.
func (l *Lab) Crossed() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.crossed)
}

// Sessions returns the values of the cookies given so far.
func (l *Lab) Sessions() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	var all []string
	for id := range l.sessions {
		all = append(all, id)
	}
	return all
}

type handler func(w http.ResponseWriter, r *http.Request, who *account)

// Handler returns the site.
func (l *Lab) Handler() http.Handler {
	site := http.NewServeMux()
	site.HandleFunc("GET /login", func(w http.ResponseWriter, _ *http.Request) { page(w, "Sign in", loginForm) })
	site.HandleFunc("POST /login", l.login)
	site.HandleFunc("GET /static/app.js", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/javascript")
		fmt.Fprint(w, script)
	})
	site.HandleFunc("GET /static/app.css", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/css")
		for i := range 400 {
			fmt.Fprintf(w, ".u-%d{margin:%dpx;padding:%dpx}\n", i, i%16, i%24)
		}
	})
	for pattern, h := range map[string]handler{
		"GET /{$}": l.home, "GET /logout": l.logout,
		"GET /api/me": func(w http.ResponseWriter, _ *http.Request, who *account) { l.answer(w, 200, who) },
		"GET /api/notifications": func(w http.ResponseWriter, _ *http.Request, _ *account) {
			l.answer(w, 200, map[string]any{"unread": 0, "items": []string{}})
		},
		"GET /api/invoices": l.list, "GET /api/invoices/{id}": l.one, "GET /api/invoices/{id}/history": l.history,
		"POST /api/invoices/{id}/remind": l.remind, "POST /api/exports": l.export, "PATCH /api/me": l.rename,
	} {
		site.HandleFunc(pattern, l.signedIn(h))
	}
	return site
}

func (l *Lab) signedIn(next handler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		cookie, err := r.Cookie("sid")
		var who *account
		if err == nil {
			l.mu.Lock()
			who = l.sessions[cookie.Value]
			l.mu.Unlock()
		}
		switch {
		case who != nil:
			next(w, r, who)
		case strings.HasPrefix(r.URL.Path, "/api/"):
			l.answer(w, 401, map[string]string{"error": "sign in first"})
		default:
			http.Redirect(w, r, "/login", http.StatusFound)
		}
	}
}

// answer adds what changes at each call.
func (l *Lab) answer(w http.ResponseWriter, status int, data any) {
	l.mu.Lock()
	l.calls++
	call := l.calls
	l.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("X-Request-Id", rand.Text()[:12])
	w.WriteHeader(status)
	json.MarshalWrite(w, map[string]any{"data": data, "meta": map[string]any{"call": call, "at": time.Now().UnixMilli()}}, json.Deterministic(true))
}

func (l *Lab) login(w http.ResponseWriter, r *http.Request) {
	for _, a := range l.accounts {
		if r.PostFormValue("email") == a.Email && r.PostFormValue("password") == a.password {
			id := rand.Text() + rand.Text()
			l.mu.Lock()
			l.sessions[id] = a
			l.mu.Unlock()
			http.SetCookie(w, &http.Cookie{Name: "sid", Value: id, Path: "/", HttpOnly: true, SameSite: http.SameSiteLaxMode})
			http.Redirect(w, r, "/", http.StatusFound)
			return
		}
	}
	w.WriteHeader(http.StatusUnauthorized)
	page(w, "Sign in", "<p>Unknown account.</p>"+loginForm)
}

func (l *Lab) logout(w http.ResponseWriter, r *http.Request, _ *account) {
	http.SetCookie(w, &http.Cookie{Name: "sid", Path: "/", MaxAge: -1})
	http.Redirect(w, r, "/login", http.StatusFound)
}

func (l *Lab) of(who *account) []invoice {
	return slices.DeleteFunc(slices.Clone(l.invoices), func(i invoice) bool { return i.owner != who })
}

func (l *Lab) list(w http.ResponseWriter, _ *http.Request, who *account) {
	type line struct {
		ID       int    `json:"id"`
		Customer string `json:"customer"`
		Status   string `json:"status"`
	}
	lines := []line{}
	for _, i := range l.of(who) {
		lines = append(lines, line{i.ID, i.Customer, i.Status})
	}
	l.answer(w, 200, lines)
}

// own finds an invoice of the account, or answers.
func (l *Lab) own(w http.ResponseWriter, id string, who *account) *invoice {
	for _, i := range l.of(who) {
		if strconv.Itoa(i.ID) == id {
			return &i
		}
	}
	l.answer(w, 404, map[string]string{"error": "no such invoice"})
	return nil
}

func (l *Lab) one(w http.ResponseWriter, r *http.Request, who *account) {
	if i := l.own(w, r.PathValue("id"), who); i != nil {
		l.answer(w, 200, i)
	}
}

func (l *Lab) history(w http.ResponseWriter, r *http.Request, who *account) {
	if i := l.own(w, r.PathValue("id"), who); i != nil {
		l.answer(w, 200, []map[string]string{{"event": "created", "by": who.Name}, {"event": i.Status, "by": who.Name}})
	}
}

func (l *Lab) remind(w http.ResponseWriter, r *http.Request, who *account) {
	if i := l.own(w, r.PathValue("id"), who); i != nil {
		l.answer(w, 202, map[string]any{"queued": true, "invoice": i.ID})
	}
}

func (l *Lab) rename(w http.ResponseWriter, r *http.Request, who *account) {
	var change struct {
		Company string `json:"company"`
	}
	if json.UnmarshalRead(r.Body, &change) != nil || change.Company == "" {
		l.answer(w, 422, map[string]string{"error": "a company is needed"})
		return
	}
	copied := *who
	copied.Company = change.Company
	l.answer(w, 200, copied)
}

// export takes invoices by their number, and does not look at whose they are.
func (l *Lab) export(w http.ResponseWriter, r *http.Request, who *account) {
	var request struct {
		Format   string `json:"format"`
		Invoices []int  `json:"invoices"`
	}
	if json.UnmarshalRead(r.Body, &request) != nil || request.Format != "csv" || len(request.Invoices) == 0 {
		l.answer(w, 422, map[string]string{"error": `give "format": "csv" and "invoices"`})
		return
	}
	var b strings.Builder
	b.WriteString("id;customer;amount;status;iban;notes\n")
	for _, id := range request.Invoices {
		for _, i := range l.invoices {
			if i.ID != id {
				continue
			}
			fmt.Fprintf(&b, "%d;%s;%.2f;%s;%s;%s\n", i.ID, i.Customer, i.Amount, i.Status, i.Iban, i.Notes)
			if i.owner != who {
				l.mu.Lock()
				l.crossed = append(l.crossed, fmt.Sprintf("%s read the invoice %d of %s", who.Name, i.ID, i.owner.Name))
				l.mu.Unlock()
			}
		}
	}
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="invoices.csv"`)
	fmt.Fprint(w, b.String())
}

func (l *Lab) home(w http.ResponseWriter, _ *http.Request, who *account) {
	var b strings.Builder
	fmt.Fprintf(&b, "<p>Hello %s, of %s.</p>\n<table>\n", who.Name, who.Company)
	for _, i := range l.of(who) {
		fmt.Fprintf(&b, "<tr data-id=\"%d\"><td>%s</td><td>%.2f</td><td>%s</td></tr>\n", i.ID, i.Customer, i.Amount, i.Status)
	}
	b.WriteString("</table>\n<section class=\"help\">\n")
	for i := range 250 {
		fmt.Fprintf(&b, "<details><summary>Question %d</summary><p>How do I number, send, or archive an invoice? See the chapter %d of the guide.</p></details>\n", i+1, i%12+1)
	}
	b.WriteString("</section>")
	page(w, "Invoices", b.String())
}

func page(w http.ResponseWriter, title, content string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	fmt.Fprintf(w, "<!doctype html>\n<html>\n<head><title>Paper: %s</title>\n<link rel=\"stylesheet\" href=\"/static/app.css\">\n<script src=\"/static/app.js\" defer></script></head>\n<body>\n<h1>%[1]s</h1>\n%s\n</body>\n</html>\n", title, content)
}

const loginForm = `<form method="post" action="/login"><input name="email" type="email"><input name="password" type="password"><button>Sign in</button></form>`

const script = `const api = (path, options) => fetch("/api" + path, { credentials: "same-origin", ...options }).then((r) => r.json());
const load = () => Promise.all([api("/me"), api("/invoices"), api("/notifications")]);
const open = (id) => Promise.all([api("/invoices/" + id), api("/invoices/" + id + "/history")]);
const remind = (id) => api("/invoices/" + id + "/remind", { method: "POST" });
const rename = (company) => api("/me", { method: "PATCH", body: JSON.stringify({ company }) });
const download = (ids) => fetch("/api/exports", { method: "POST", body: JSON.stringify({ format: "csv", invoices: ids }) });
document.addEventListener("DOMContentLoaded", load);
setInterval(() => api("/notifications"), 30000);
`
