package service

import (
	"context"
	"log"
	"net/http"
	"runtime/debug"
	"strconv"
	"strings"
	"time"

	"github.com/JoshuaMart/voight/internal/store"
)

// An Asker is a call that is kept when an agent makes it. Asks gives the identifier
// that it names first, if any, and the rest in one line. The line has no value of an
// identity, and a value that is too long is described and not cut: half a secret would
// not be recognized.
type Asker interface {
	Asks() (about, what string)
}

// An Opener is a call that changes the open project. It cannot hold the one that it closes,
// so it is recorded once done, in the project that is then open.
type Opener interface {
	Asker
	Opens()
}

type callKey struct{}

// A journaled is a call in the journal of its project.
type journaled struct {
	id      int64
	project *project
}

// callOf is the call that an operation is made for, or 0.
func callOf(ctx context.Context) int64 {
	call, _ := ctx.Value(callKey{}).(journaled)
	return call.id
}

// Follow makes a call, and records it when an agent asks. A transport makes all of
// them here. The project stays open until the end of the call is written, so that
// opening another one is not to be followed. The operation works on that project too,
// even when another one opens meanwhile: see [Service.use].
func Follow[Answer any](ctx context.Context, s *Service, actor, name string, request any, do func(context.Context) (Answer, error)) (Answer, error) {
	do = guarded(do)
	asker, kept := request.(Asker)
	if !kept || actor == Owner {
		return do(ctx)
	}
	if _, opens := request.(Opener); opens {
		answer, err := do(ctx)
		about, what := asker.Asks()
		Follow(context.WithoutCancel(ctx), s, actor, name, line{about, what}, func(context.Context) (struct{}, error) { return struct{}{}, err })
		return answer, err
	}
	_, p, release, err := s.use(ctx)
	if err != nil {
		return do(ctx)
	}
	defer release()
	about, asked := asker.Asks()
	id, err := p.store.BeginCall(store.Call{Actor: actor, At: time.Now(), Name: name, About: brief(about), Asked: asked})
	if err != nil {
		return do(ctx) // see BeginCall
	}
	answer, err := do(context.WithValue(ctx, callKey{}, journaled{id, p}))
	found, failure := "", ""
	if err != nil {
		failure = err.Error()
	} else {
		found = foundBy(answer)
	}
	p.store.EndCall(id, found, failure)
	return answer, err
}

// guarded makes an error of a panic. The caller of a send has to know that it may have left:
// a connection that only closes invites to send it again.
func guarded[Answer any](do func(context.Context) (Answer, error)) func(context.Context) (Answer, error) {
	return func(ctx context.Context) (answer Answer, err error) {
		defer func() {
			failure := recover()
			if failure == nil {
				return
			}
			if failure == http.ErrAbortHandler {
				panic(failure)
			}
			log.Printf("a call failed, and this is a bug of Voight: %v\n%s", failure, debug.Stack())
			var none Answer
			answer, err = none, &Error{Kind: KindInternal, Message: "Voight failed on this call: this is a bug, and its terminal says where. What the call sent is in the history: look there before you send anything again"}
		}()
		return do(ctx)
	}
}

// A line is what an [Opener] asked, to record it like any other.
type line struct{ about, what string }

func (l line) Asks() (about, what string) { return l.about, l.what }

// Misread records a call of an agent that could not be read.
func (s *Service) Misread(ctx context.Context, actor, name string, why error) {
	Follow(ctx, s, actor, name, unread{}, func(context.Context) (struct{}, error) { return struct{}{}, why })
}

type unread struct{}

func (unread) Asks() (about, what string) { return "", "" }

// foundBy says in a few words what an answer has. An exchange that a call made is read
// from the history.
func foundBy(answer any) string {
	switch answer := answer.(type) {
	case *SearchResult:
		if answer.Before != "" {
			return many(len(answer.Exchanges), "exchange") + " and more"
		}
		return many(len(answer.Exchanges), "exchange")
	case *Sequences:
		if answer.Before != "" {
			return many(len(answer.Sequences), "sequence") + " and more"
		}
		return many(len(answer.Sequences), "sequence")
	case *Sitemap:
		if answer.Route == nil {
			return many(answer.Count, "route")
		}
	case *Reading:
		if answer.Found != nil {
			return many(*answer.Found, "match")
		}
	case *Comparison:
		return many(answer.Count, "difference")
	case *OOB:
		if len(answer.Interactions) == 0 && answer.Waited {
			return "no callback"
		}
		if len(answer.Interactions) == 0 {
			return many(len(answer.Hooks)+answer.HooksLeft, "hook")
		}
		return many(len(answer.Interactions)+answer.InteractionsLeft, "callback")
	case *HARExport:
		return many(answer.Exchanges, "exchange")
	}
	return ""
}

func many(n int, what string) string {
	switch {
	case n == 1:
	case strings.HasSuffix(what, "ch"):
		what += "es"
	default:
		what += "s"
	}
	return strconv.Itoa(n) + " " + what
}
