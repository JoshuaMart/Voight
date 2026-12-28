package service

import (
	"errors"
	"fmt"

	"github.com/JoshuaMart/voight/internal/store"
)

// A Kind is the reason of an [Error].
type Kind string

const (
	// KindInvalid is a call that has to change.
	KindInvalid Kind = "invalid"
	// KindNotFound is an exchange, a sequence or a project that does not exist.
	KindNotFound Kind = "not-found"
	// KindNotSent is a send that did not leave: a refusal by the scope, or a
	// target that could not be reached. It is recorded.
	KindNotSent Kind = "not-sent"
	// KindOOB is a call that needs Hookd, which is not set, does not answer, or
	// refuses. Nothing was sent to the target.
	KindOOB Kind = "oob"
	// KindStopped is a call cut by the end of Voight or a change of project.
	KindStopped Kind = "stopped"
	// KindInternal is a failure of Voight, such as a full disk.
	KindInternal Kind = "internal"
)

// An Error is a call that did not do what it was for. An answer of the target,
// or its silence, is never one.
type Error struct {
	Kind    Kind   `json:"kind" mask:"-"`
	Message string `json:"message"`
	// Exchanges are those recorded for a send that did not leave.
	Exchanges []string `json:"exchanges,omitzero" mask:"-"`
	// left is true when the request may have left although the call failed.
	left bool
}

// Error implements error.
func (e *Error) Error() string { return e.Message }

func invalid(format string, args ...any) error {
	return &Error{Kind: KindInvalid, Message: fmt.Sprintf(format, args...)}
}

// afterSend marks an error that came once the request had left.
func afterSend(err error) error {
	var known *Error
	if !errors.As(wrap(err, ""), &known) {
		return err
	}
	marked := *known
	marked.left = true
	return &marked
}

// wrap gives a kind to an error of the store about something named id.
func wrap(err error, id string) error {
	var known *Error
	switch {
	case err == nil, errors.As(err, &known):
		return err
	case errors.Is(err, store.ErrNotFound):
		return &Error{Kind: KindNotFound, Message: fmt.Sprintf("%s does not exist in this project", id)}
	}
	return &Error{Kind: KindInternal, Message: err.Error()}
}

var errStopping = &Error{Kind: KindStopped, Message: "Voight is stopping"}

var errProjectClosed = &Error{Kind: KindStopped, Message: "the project was closed"}
