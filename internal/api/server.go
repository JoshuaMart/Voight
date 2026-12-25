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

// Actors returns who holds a token. The history takes the actor from there, never
// from a parameter.
type Actors func(token string) (actor string, known bool)

// New returns the API of a service that listens on a port of this machine.
//
// Any page open in the owner's browser can send requests to this port. A token
// is asked for, the Host header must be ours, which stops DNS rebinding, and no
// CORS header is ever sent.
func New(s *service.Service, port int, actors Actors) http.Handler {
	routes := http.NewServeMux()
	routes.Handle("POST /api/send", handle(s.Send, text.Send))
	routes.Handle("POST /api/sequence", handle(s.Sequence, text.Sequence))
	routes.Handle("POST /api/search", handle(reading(s.Search), text.Search))
	routes.Handle("POST /api/read", handle(reading(s.Read), text.Reading))
	routes.Handle("POST /api/raw", raw(s))
	routes.Handle("POST /api/note", handle(s.Note, func(e *service.Exchange) string { return text.Exchange(e) + "\n" }))
	routes.Handle("POST /api/configure", handle(s.Configure, text.Configuration))
	routes.Handle("POST /api/proxy", handle(reading(func(ctx context.Context, _ struct{}) (*service.ProxyStatus, error) { return s.ProxyStatus(ctx) }), text.ProxyStatus))
	routes.Handle("POST /api/proxy/certificate", handle(reading(s.Certificate), text.Certificate))
	routes.Handle("POST /api/projects", handle(func(context.Context, string, struct{}) ([]service.Project, error) { return s.Projects() }, text.Projects))
	routes.Handle("POST /api/projects/open", handle(open(s), text.Project))
	routes.Handle("POST /api/projects/export", handle(export(s), func(e exported) string { return "exported to " + e.Path + "\n" }))
	routes.Handle("POST /api/projects/export-har", handle(reading(s.ExportHAR), text.HAR))
	routes.Handle("POST /api/rebuild", handle(rebuild(s), func(r rebuilt) string { return fmt.Sprintf("%d exchanges changed\n", r.Changed) }))
	routes.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		writeError(w, r, &service.Error{Kind: service.KindNotFound, Message: "no such call: " + r.Method + " " + r.URL.Path})
	})
	return protect(routes, port, actors)
}

type actorKey struct{}

func protect(next http.Handler, port int, actors Actors) http.Handler {
	hosts := map[string]bool{}
	for _, host := range []string{"127.0.0.1", "localhost", "::1"} {
		hosts[net.JoinHostPort(host, strconv.Itoa(port))] = true
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		if !hosts[strings.ToLower(r.Host)] {
			http.Error(w, "this host is not Voight", http.StatusForbidden)
			return
		}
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

// reading adapts an operation that records nothing.
func reading[Request, Answer any](do func(context.Context, Request) (Answer, error)) call[Request, Answer] {
	return func(ctx context.Context, _ string, r Request) (Answer, error) { return do(ctx, r) }
}

func handle[Request, Answer any](do call[Request, Answer], text func(Answer) string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request Request
		if !decode(w, r, &request) {
			return
		}
		answer, err := do(r.Context(), r.Context().Value(actorKey{}).(string), request)
		if err != nil {
			writeError(w, r, err)
			return
		}
		write(w, r, http.StatusOK, answer, func() string { return text(answer) })
	})
}

// decode reads the call. The JSON is strict: a field with a typo, or text that
// is not valid UTF-8 and would be altered, is an error and not a surprise.
func decode(w http.ResponseWriter, r *http.Request, into any) bool {
	err := json.UnmarshalRead(r.Body, into, json.RejectUnknownMembers(true))
	if err == nil {
		return true
	}
	message := "the call is not valid: " + strings.TrimPrefix(err.Error(), "json: ")
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		message = fmt.Sprintf("the call is larger than %d bytes", tooLarge.Limit)
	}
	writeError(w, r, &service.Error{Kind: service.KindInvalid, Message: message})
	return false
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

// A RawRequest asks for a side of an exchange as it was on the wire.
type RawRequest struct {
	ID   string `json:"id"`
	Side string `json:"side,omitzero"` // as in a read, the response by default
	// Message is the number of a WebSocket message, with that side.
	Message int `json:"message,omitzero"`
}

func raw(s *service.Service) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request RawRequest
		if !decode(w, r, &request) {
			return
		}
		data, cut, err := s.Raw(r.Context(), request.ID, request.Side, request.Message)
		if err != nil {
			writeError(w, r, err)
			return
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		if cut {
			w.Header().Set(cutHeader, "true")
		}
		w.Write(data)
	})
}

// An OpenRequest opens a project, or creates it.
type OpenRequest struct {
	Name   string `json:"name"`
	Create bool   `json:"create,omitzero"`
}

func open(s *service.Service) call[OpenRequest, *service.Project] {
	return func(_ context.Context, _ string, r OpenRequest) (*service.Project, error) {
		if r.Create {
			return s.Open(r.Name, service.MustCreate)
		}
		return s.Open(r.Name, service.MustExist)
	}
}

// An ExportRequest names the file to write, by its absolute path.
type ExportRequest struct {
	Path string `json:"path"`
}

type exported struct {
	Path string `json:"path"`
}

func export(s *service.Service) call[ExportRequest, exported] {
	return func(ctx context.Context, _ string, r ExportRequest) (exported, error) {
		return exported(r), s.Export(ctx, r.Path)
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
