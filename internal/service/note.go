package service

import (
	"context"
	"strings"
	"time"

	"github.com/JoshuaMart/voight/internal/store"
)

// A Note is a comment.
type Note struct {
	Actor string    `json:"actor" mask:"-"`
	At    time.Time `json:"at"`
	Text  string    `json:"text"`
}

// A NoteRequest comments or tags an exchange.
type NoteRequest struct {
	ID    string   `json:"id"`
	Text  string   `json:"text,omitzero"`
	Tag   []string `json:"tag,omitempty"`
	Untag []string `json:"untag,omitempty"`
}

// Asks implements [Asker].
func (r NoteRequest) Asks() (about, what string) {
	var w words
	w.list("tag", r.Tag)
	w.list("remove tag", r.Untag)
	if r.Text != "" {
		w.add("%s", within(r.Text, maxNote))
	}
	return r.ID, w.String()
}

// Note adds a comment and tags to an exchange, and returns its line.
func (s *Service) Note(ctx context.Context, actor string, r NoteRequest) (answer *Exchange, err error) {
	id, err := parseExchangeID(r.ID)
	if err != nil {
		return nil, err
	}
	if r.Text == "" && len(r.Tag) == 0 && len(r.Untag) == 0 {
		return nil, invalid("give a text, or a tag to add or remove")
	}
	for _, tag := range r.Tag {
		if tag == "" || len(tag) > 100 || strings.ContainsAny(tag, " \t\r\n,") {
			return nil, invalid("%q cannot be a tag: it is one word, without a comma", tag)
		}
	}
	ctx, p, done, err := enter(ctx, s, actor, &answer, &err)
	if err != nil {
		return nil, err
	}
	defer done()
	if err := p.store.Annotate(id, actor, store.Annotation{Text: r.Text, Tag: r.Tag, Untag: r.Untag}); err != nil {
		return nil, wrap(err, r.ID)
	}
	e, err := p.store.Exchange(ctx, id)
	if err != nil {
		return nil, wrap(err, r.ID)
	}
	line := newExchange(e)
	return &line, nil
}
