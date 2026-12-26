package service

import (
	"context"
	"time"
)

// An Event tells that the project changed: something was recorded, noted or set.
// It says neither what nor where, so that it needs no mask: the reader makes its
// search again.
type Event struct {
	Project string `json:"project" mask:"-"`
}

// watchPace is the least time between two events. A page that loads makes hundreds
// of changes in a second.
const watchPace = 250 * time.Millisecond

// Watch calls yield at once, then after each change of the open project. It returns
// when yield fails, when the context ends, or when the project closes.
func (s *Service) Watch(ctx context.Context, yield func(Event) error) error {
	ctx, p, release, err := s.use(ctx)
	if err != nil {
		return err
	}
	defer release()
	for {
		// Asked before the event: a change made while it is read gives another one.
		changed := p.store.Changed()
		if err := yield(Event{Project: p.name}); err != nil {
			return err
		}
		select {
		case <-time.After(watchPace):
		case <-ctx.Done():
			return context.Cause(ctx)
		}
		select {
		case <-changed:
		case <-ctx.Done():
			return context.Cause(ctx)
		}
	}
}
