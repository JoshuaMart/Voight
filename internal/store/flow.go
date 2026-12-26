package store

import (
	"crypto/sha256"
	"hash"
	"slices"
	"time"
)

// sizeStep is how many bytes go by before the journal counts them, once a message
// is past what is kept.
const sizeStep = 4 << 20

// A flow is what goes one way on a connection. It counts the message in progress.
type flow struct {
	total int64 // bytes so far
	start int64 // where the message starts
	limit int64 // how many of its bytes are kept
	skip  int   // bytes to come that are not hashed
	hash  hash.Hash
	// Bytes that the journal does not count yet.
	dropped   int64
	droppedAt time.Time
}

func (f *flow) begin(limit int64, skip int) {
	*f = flow{total: f.total, start: f.total, limit: limit, skip: skip, hash: sha256.New()}
}

// A pieceOf is a row of the journal.
type pieceOf struct {
	start, size int64
	data        []byte
	from, to    time.Time
}

// take counts bytes, and returns the piece to write in the journal if any.
func (f *flow) take(data []byte, now time.Time) *pieceOf {
	if f.hash != nil {
		skipped := min(f.skip, len(data))
		f.skip -= skipped
		f.hash.Write(data[skipped:])
	}
	at := f.total
	f.total += int64(len(data))
	kept := min(max(f.start+f.limit-at, 0), int64(len(data)))
	if kept > 0 {
		return &pieceOf{start: at, size: int64(len(data)), data: slices.Clone(data[:kept]), from: now, to: now}
	}
	if f.dropped == 0 {
		f.droppedAt = now
	}
	if f.dropped += int64(len(data)); f.dropped < sizeStep {
		return nil
	}
	p := &pieceOf{start: f.total - f.dropped, size: f.dropped, data: []byte{}, from: f.droppedAt, to: now}
	f.dropped = 0
	return p
}

// size is that of the message so far.
func (f *flow) size() int64 { return f.total - f.start }

func (f *flow) sum() []byte {
	if f.hash == nil {
		return nil
	}
	return f.hash.Sum(nil)
}
