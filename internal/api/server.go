// Package api exposes the service over HTTP on this machine. It decodes a call,
// makes it, and encodes the answer: as JSON, or as the text of the package text
// when the caller accepts text/plain.
package api

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strconv"
	"strings"

	"github.com/JoshuaMart/voight/internal/service"
	"github.com/JoshuaMart/voight/internal/text"
)

// maxRequest bounds the body of a call. A send of 64 MB in base64 fits.
const maxRequest = 100 << 20

// cutHeader marks raw bytes whose end was not kept.
const cutHeader = "Voight-Cut"

// noteHeader says why raw bytes are not the exact ones.
const noteHeader = "Voight-Note"

// Actors returns who holds a token. The history takes the actor from there, never
// from a parameter.
type Actors func(token string) (actor string, known bool)

// New returns the API of a service that listens on a port of this machine, and
// serves the interface beside it.
//
// Any page open in the owner's browser can send requests to this port. A token
// is asked for, the Host header must be ours, which stops DNS rebinding, and no
// CORS header is ever sent. The files of the interface need no token: they are
// public, and hold nothing of a project.
func New(s *service.Service, port int, actors Actors, site http.Handler) http.Handler {
	routes := http.NewServeMux()
	routes.Handle("POST /api/send", handle(s, s.Send, text.Send))
	routes.Handle("POST /api/sequence", handle(s, s.Sequence, text.Sequence))
	routes.Handle("POST /api/replay", handle(s, s.Replay, text.Replay))
	routes.Handle("POST /api/draft", handle(s, s.Draft, text.Draft))
	routes.Handle("POST /api/compare", handle(s, s.Compare, text.Comparison))
	routes.Handle("POST /api/search", handle(s, s.Search, text.Search))
	routes.Handle("POST /api/sitemap", handle(s, s.Sitemap, text.Sitemap))
	routes.Handle("POST /api/sequences", handle(s, s.Sequences, text.Sequences))
	routes.Handle("POST /api/read", handle(s, s.Read, text.Reading))
	routes.Handle("POST /api/raw", raw(s))
	routes.Handle("POST /api/oob", handle(s, s.OOB, text.OOB))
	routes.Handle("POST /api/note", handle(s, s.Note, func(e *service.Exchange) string { return text.Exchange(e) + "\n" }))
	routes.Handle("POST /api/activity", handle(s, s.Activity, text.Activity))
	routes.Handle("POST /api/configure", handle(s, s.Configure, text.Configuration))
	routes.Handle("POST /api/proxy", handle(s, plain(s.ProxyStatus), text.ProxyStatus))
	routes.Handle("POST /api/proxy/certificate", handle(s, plain(s.Certificate), text.Certificate))
	routes.Handle("POST /api/projects", handle(s, plain(func(context.Context, string, struct{}) ([]service.Project, error) { return s.Projects() }), text.Projects))
	routes.Handle("POST /api/projects/open", handle(s, open(s), text.Project))
	routes.Handle("POST /api/projects/delete", handle(s, remove(s), text.Deleted))
	routes.Handle("POST /api/projects/export", handle(s, export(s), text.Export))
	routes.Handle("POST /api/projects/export-har", handle(s, s.ExportHAR, text.HAR))
	routes.Handle("POST /api/rebuild", handle(s, plain(rebuild(s)), func(r rebuilt) string { return fmt.Sprintf("%d exchanges changed\n", r.Changed) }))
	routes.Handle("POST /api/release", handle(s, s.Release, text.Left))
	// Those that never end.
	routes.Handle("POST /api/hold", stream(s, s.Hold))
	routes.Handle("POST /api/events", stream(s, func(ctx context.Context, _ string, _ struct{}, yield func(service.Event) error) error {
		return s.Watch(ctx, yield)
	}))
	routes.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		writeError(w, r, &service.Error{Kind: service.KindNotFound, Message: "no such call: " + r.Method + " " + r.URL.Path})
	})
	all := http.NewServeMux()
	all.Handle("/api/", authenticate(routes, actors))
	all.Handle("/", site)
	return protect(all, port)
}

type actorKey struct{}

// protect refuses what does not name this machine.
func protect(next http.Handler, port int) http.Handler {
	hosts := map[string]bool{}
	for _, host := range []string{"127.0.0.1", "localhost", "::1"} {
		hosts[net.JoinHostPort(host, strconv.Itoa(port))] = true
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		if !hosts[strings.ToLower(r.Host)] {
			http.Error(w, "this host is not Voight", http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// authenticate asks for a token, and tells who holds it.
func authenticate(next http.Handler, actors Actors) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		token, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		actor, known := actors(token)
		if !known {
			w.Header().Set("WWW-Authenticate", "Bearer")
			http.Error(w, "a valid token is needed", http.StatusUnauthorized)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, maxRequest)
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), actorKey{}, actor)))
	})
}

type call[Request, Answer any] func(ctx context.Context, actor string, r Request) (Answer, error)

// handle serves an operation. The name that its call has in the journal is that of the
// route. Without Asks, the call of an agent would not be in the journal, and nobody would
// know: the compiler asks for it.
func handle[Request service.Asker, Answer any](s *service.Service, do call[Request, Answer], text func(Answer) string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request Request
		actor, name := r.Context().Value(actorKey{}).(string), strings.TrimPrefix(r.URL.Path, "/api/")
		if err := decode(r, &request); err != nil {
			s.Misread(r.Context(), actor, name, err)
			writeError(w, r, err)
			return
		}
		answer, err := service.Follow(r.Context(), s, actor, name, request, func(ctx context.Context) (Answer, error) { return do(ctx, actor, request) })
		if err != nil {
			writeError(w, r, err)
			return
		}
		write(w, r, http.StatusOK, answer, func() string { return text(answer) })
	})
}

// nothing is the request of a call that has no field. It is kept as the others are.
type nothing struct{}

// Asks implements [service.Asker].
func (nothing) Asks() (about, what string) { return "", "" }

func plain[Answer any](do call[struct{}, Answer]) call[nothing, Answer] {
	return func(ctx context.Context, actor string, _ nothing) (Answer, error) { return do(ctx, actor, struct{}{}) }
}

// decode reads the call. The JSON is strict: a field with a typo, or text that
// is not valid UTF-8 and would be altered, is an error and not a surprise.
func decode(r *http.Request, into any) error {
	err := json.UnmarshalRead(r.Body, into, json.RejectUnknownMembers(true))
	if err == nil {
		return nil
	}
	message := "the call is not valid: " + strings.TrimPrefix(err.Error(), "json: ")
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		message = fmt.Sprintf("the call is larger than %d bytes", tooLarge.Limit)
	}
	return &service.Error{Kind: service.KindInvalid, Message: message}
}

func write(w http.ResponseWriter, r *http.Request, status int, answer any, text func() string) {
	if strings.HasPrefix(r.Header.Get("Accept"), "text/plain") {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(status)
		w.Write([]byte(text()))
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	// A path or a type may not be valid UTF-8. The bytes are read elsewhere.
	json.MarshalWrite(w, answer, jsontext.AllowInvalidUTF8(true), jsontext.Multiline(true))
	w.Write([]byte("\n"))
}

var statuses = map[service.Kind]int{
	service.KindInvalid:  http.StatusBadRequest,
	service.KindNotFound: http.StatusNotFound,
	service.KindNotSent:  http.StatusConflict,
	service.KindOOB:      http.StatusBadGateway,
	service.KindStopped:  http.StatusServiceUnavailable,
	service.KindInternal: http.StatusInternalServerError,
}

func writeError(w http.ResponseWriter, r *http.Request, err error) {
	var known *service.Error
	if !errors.As(err, &known) {
		known = &service.Error{Kind: service.KindInternal, Message: err.Error()}
	}
	answer := struct {
		Error *service.Error `json:"error"`
	}{known}
	write(w, r, statuses[known.Kind], answer, func() string { return text.Error(known) })
}

// A RawRequest asks for a side of an exchange as it was on the wire, or for its decoded
// body with the view "body".
type RawRequest struct {
	ID   string `json:"id"`
	Side string `json:"side,omitzero"` // as in a read, the response by default
	View string `json:"view,omitzero"`
	// Message is the number of a WebSocket message, with that side.
	Message int `json:"message,omitzero"`
}

// Asks implements [service.Asker].
func (r RawRequest) Asks() (about, what string) {
	return service.ReadRequest{ID: r.ID, Side: r.Side, View: r.View, Message: r.Message}.Asks()
}

func raw(s *service.Service) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request RawRequest
		actor := r.Context().Value(actorKey{}).(string)
		if err := decode(r, &request); err != nil {
			s.Misread(r.Context(), actor, "raw", err)
			writeError(w, r, err)
			return
		}
		raw, err := service.Follow(r.Context(), s, actor, "raw", request, func(ctx context.Context) (service.Raw, error) {
			switch {
			case request.View == "body" && request.Message == 0:
				return s.Body(ctx, actor, request.ID, request.Side)
			case request.View != "":
				return service.Raw{}, &service.Error{Kind: service.KindInvalid, Message: `the view is "body", without a message, or nothing for the exact bytes`}
			}
			return s.Raw(ctx, actor, request.ID, request.Side, request.Message)
		})
		if err != nil {
			writeError(w, r, err)
			return
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		if raw.Cut {
			w.Header().Set(cutHeader, "true")
		}
		if raw.Note != "" {
			w.Header().Set(noteHeader, raw.Note)
		}
		w.Write(raw.Data)
	})
}

// stream serves an operation that sends events, until the caller leaves or the project
// closes.
func stream[Request, Event any](s *service.Service, do func(context.Context, string, Request, func(Event) error) error) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request Request
		actor, name := r.Context().Value(actorKey{}).(string), strings.TrimPrefix(r.URL.Path, "/api/")
		if err := decode(r, &request); err != nil {
			writeError(w, r, err)
			return
		}
		started, out := false, http.NewResponseController(w)
		_, err := service.Follow(r.Context(), s, actor, name, request, func(ctx context.Context) (struct{}, error) {
			return struct{}{}, do(ctx, actor, request, func(e Event) error {
				if !started {
					w.Header().Set("Content-Type", "text/event-stream")
					started = true
				}
				data, err := json.Marshal(e, jsontext.AllowInvalidUTF8(true))
				if err != nil {
					return err
				}
				if _, err := fmt.Fprintf(w, "data: %s\n\n", data); err != nil {
					return err
				}
				return out.Flush()
			})
		})
		if err != nil && !started {
			writeError(w, r, err)
		}
	})
}

// An OpenRequest opens a project, or creates it.
type OpenRequest struct {
	Name   string `json:"name"`
	Create bool   `json:"create,omitzero"`
}

// Asks implements [service.Asker].
func (r OpenRequest) Asks() (about, what string) {
	if r.Create {
		return "", r.Name + "; create"
	}
	return "", r.Name
}

// Opens implements [service.Opener].
func (OpenRequest) Opens() {}

func open(s *service.Service) call[OpenRequest, *service.Project] {
	return func(_ context.Context, _ string, r OpenRequest) (*service.Project, error) {
		if r.Create {
			return s.Open(r.Name, service.MustCreate)
		}
		return s.Open(r.Name, service.MustExist)
	}
}

// A DeleteRequest deletes a project that is not open.
type DeleteRequest struct {
	Name string `json:"name"`
}

// Asks implements [service.Asker].
func (r DeleteRequest) Asks() (about, what string) { return "", r.Name }

func remove(s *service.Service) call[DeleteRequest, *service.Project] {
	return func(_ context.Context, actor string, r DeleteRequest) (*service.Project, error) {
		return s.Delete(actor, r.Name)
	}
}

// An ExportRequest names the file to write, by its absolute path.
type ExportRequest struct {
	Path string `json:"path"`
}

// Asks implements [service.Asker].
func (r ExportRequest) Asks() (about, what string) { return service.HARRequest{File: r.Path}.Asks() }

func export(s *service.Service) call[ExportRequest, *service.Export] {
	return func(ctx context.Context, actor string, r ExportRequest) (*service.Export, error) {
		return s.Export(ctx, actor, r.Path)
	}
}

type rebuilt struct {
	Changed int `json:"changed"`
}

func rebuild(s *service.Service) call[struct{}, rebuilt] {
	return func(ctx context.Context, _ string, _ struct{}) (rebuilt, error) {
		changed, err := s.Rebuild(ctx)
		return rebuilt{changed}, err
	}
}
