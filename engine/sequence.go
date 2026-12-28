package engine

import (
	"fmt"
	"time"
)

const (
	// DefaultTimeout bounds a [Sequence] that sets no Timeout.
	DefaultTimeout = 30 * time.Second
	// DefaultMaxReceived bounds what each connection of a [Sequence] keeps when it
	// sets no MaxReceived.
	DefaultMaxReceived = 64 << 20
	// MaxResponses is the number of responses, interim ones included, from which a
	// connection of a [Sequence] is no longer read.
	MaxResponses = 10_000
)

// A Sequence is one or several connections to a target, each with its steps.
type Sequence struct {
	Target Target
	// Connections run at the same time, one goroutine each. All are open, TLS
	// included, before the first step of any.
	Connections []Connection
	// Timeout bounds the whole sequence, opening included. Zero stands for
	// [DefaultTimeout].
	Timeout time.Duration
	// OpenTimeout bounds the opening of the connections, TLS included, within
	// Timeout. Zero leaves it to Timeout.
	OpenTimeout time.Duration
	// MaxReceived is how many bytes are kept from each connection. One that sends
	// more is no longer read, and its reads end with [OutcomeLimit]. Zero stands
	// for [DefaultMaxReceived].
	MaxReceived int64
	// Observer, if any, follows the sequence while it runs.
	Observer Observer
}

// A Connection is the plan of one connection. It is closed after its last step
// and never reused.
type Connection struct {
	// ID names the connection in the results. It is unique in the sequence.
	ID string
	// Protocol is [ProtocolHTTP1], also when empty, or [ProtocolHTTP2]. The second
	// is asked for in the TLS handshake, unless the target has a TLS configuration of
	// its own, and spoken from the start without TLS.
	Protocol string
	Steps    []Step
}

// A Step is one of [Send], [Read], [Sleep], [Signal], [Wait], [Barrier] and
// [Close], and on a connection of HTTP/2 [Submit], [Release] and [Frames] too.
//
// The Timeout of a step that waits bounds that step. Zero leaves it to the
// timeout of the sequence.
type Step interface{ step() }

// Send writes bytes, which need not be a whole request. It does not wait for a
// response. On a connection of HTTP/2, they are frames, as they are.
type Send struct {
	// Data is sent as given. It must not change while the sequence runs.
	Data []byte
	// Split gives the offsets where Data is cut, in increasing order. Each piece
	// is one write to the connection. What the peer receives in one read depends on
	// the network.
	Split []int
	// Gap is the pause at each cut.
	Gap time.Duration
}

// Read waits for a number of complete responses. Interim responses do not count.
// In HTTP/2 a stream that the peer resets will not have one, and is not waited for.
type Read struct {
	Responses int
	Timeout   time.Duration
}

// Sleep waits for a duration.
type Sleep struct{ Duration time.Duration }

// Signal sets a name for good.
type Signal struct{ Name string }

// Wait blocks until a connection sets the name.
type Wait struct {
	Name    string
	Timeout time.Duration
}

// Barrier blocks until every connection that has a barrier with this name
// reached it, then releases them together.
type Barrier struct {
	Name    string
	Timeout time.Duration
}

// Close closes the connection. It is implied after the last step.
type Close struct{}

// Submit sends a request on a new stream of a connection of HTTP/2. It returns once
// the request has left, which takes as long as the peer lets the body come.
type Submit struct {
	// Fields are written as given and in this order, pseudo-headers included,
	// whatever they contain. Nothing is added.
	Fields []Field
	// Body goes in DATA frames, as large as the peer accepts, and Trailers after it.
	Body     []byte
	Trailers []Field
	// Hold keeps back what ends the stream, until a [Release]: the last byte of the
	// body, the trailers, or an empty frame without either.
	Hold bool
	// IgnoreWindow sends the body whatever the peer lets come.
	IgnoreWindow bool
}

// Release sends the ends of all the streams held on the connection, in one write:
// the single-packet attack. Before, it waits for what was sent to be there: a time,
// then the answer to a ping, at most a second.
type Release struct {
	// Settle is the time to wait first. Zero stands for [DefaultSettle], and a
	// negative one for none.
	Settle time.Duration
}

// DefaultSettle leaves the time to a front end to pass the requests on, before
// their ends come.
const DefaultSettle = 100 * time.Millisecond

// Frames writes frames of HTTP/2 as given, in one write. The windows of the peer
// are not looked at.
type Frames struct{ Frames []Frame }

func (Send) step()    {}
func (Read) step()    {}
func (Sleep) step()   {}
func (Signal) step()  {}
func (Wait) step()    {}
func (Barrier) step() {}
func (Close) step()   {}
func (Submit) step()  {}
func (Release) step() {}
func (Frames) step()  {}

// Outcome is how a step or a connection ended. None is an error.
type Outcome string

const (
	// OutcomeComplete is a step that did all it had to, or a connection that was
	// still open when the sequence closed it.
	OutcomeComplete Outcome = "complete"
	// OutcomeTimeout is a deadline reached first, that of the step or of the
	// sequence.
	OutcomeTimeout Outcome = "timeout"
	// OutcomeClosed is a connection that the peer closed.
	OutcomeClosed Outcome = "closed"
	// OutcomeReset is a connection that the peer cut.
	OutcomeReset Outcome = "reset"
	// OutcomeLimit is a peer that sent more than what the sequence keeps.
	OutcomeLimit Outcome = "limit"
	// OutcomeFailed is any other failure of the connection, such as a TLS alert.
	OutcomeFailed Outcome = "failed"
	// OutcomeSkipped is a step that did not run: a send on a closed connection, or
	// any step once the sequence is over. Nothing was sent.
	OutcomeSkipped Outcome = "skipped"
	// OutcomeCancelled is a step or a connection stopped by the caller's context.
	OutcomeCancelled Outcome = "cancelled"
)

// A Result is what happened during a [Sequence].
type Result struct {
	// Start is when the first steps started, all connections being open.
	Start, End time.Time
	// Connections are in the order of the sequence.
	Connections []ConnectionResult
}

// Connection returns the result of the connection with this ID, or nil.
func (r *Result) Connection(id string) *ConnectionResult {
	for i := range r.Connections {
		if r.Connections[i].ID == id {
			return &r.Connections[i]
		}
	}
	return nil
}

// A ConnectionResult is what happened on one connection.
type ConnectionResult struct {
	ID   string
	Info ConnInfo
	// Steps has one result for each step.
	Steps []StepResult
	// Sent is all the bytes written, in one piece. In HTTP/2, those are frames, with
	// the ones that the protocol asks for.
	Sent []byte
	// Reading is the requests and responses found, and what is left over once the
	// responses that the steps asked for are read. Add a [Sleep] or a [Read] to
	// give late bytes the time to arrive.
	Reading
	// Outcome is how the connection ended, at EndedAt, and Err the cause given by
	// the system, if any.
	Outcome Outcome
	EndedAt time.Time
	Err     error
	// GoAway is the last one that the peer sent, in HTTP/2.
	GoAway *GoAway
}

// A StepResult is what one step did.
type StepResult struct {
	Outcome    Outcome
	Start, End time.Time
	// Writes are the writes of a [Send]. Fewer bytes than asked were sent unless
	// the outcome is complete.
	Writes []Write
	// Responses is how many complete responses a [Read] got.
	Responses int
	// Err is why a [Send] stopped, or why the connection of a [Read] ended.
	Err error
	// Stream is the one that a [Submit] opened, and Unsent how many bytes of its body
	// did not leave. Those that it holds are not counted.
	Stream uint32
	Unsent int
	// Released is how many streams a [Release] ended, and Packets how many TCP
	// segments of a usual size their ends take at least. More than one is no
	// single-packet attack: the ends may come apart.
	Released, Packets int
	// Early is how many of those streams had their response already: the peer did not
	// wait for their end, so ending them together proves nothing.
	Early int
}

// A Write is one write to a connection. It says nothing of the packets.
type Write struct {
	// Offset is where the bytes start in [ConnectionResult.Sent], and Len their
	// number.
	Offset, Len int
	// Start is just before the write, and End when the system had taken the bytes.
	Start, End time.Time
}

// An Exchange pairs a request with a response. Either may be missing.
type Exchange struct {
	Request *Request
	// Interim are the 1xx responses that came before Response.
	Interim  []*Response
	Response *Response
	// Assumed is true when the peer may have paired them differently: the numbers
	// of requests and responses differ, bytes are left over, the end of a message
	// is ambiguous, or the response came before its request. Such a pair is not a
	// fact. In HTTP/2 the stream makes the pair.
	Assumed bool
	// Stream is the number of the stream in HTTP/2, and 0 in HTTP/1.1.
	Stream uint32
	// Reset is why the peer ended the stream, such as "RST_STREAM REFUSED_STREAM".
	// The response may be whole all the same.
	Reset string
}

// A SequenceError is a sequence that cannot be played. Nothing was opened.
type SequenceError struct {
	// Connection is the ID of the connection at fault, and Step the index of its
	// step, -1 when the fault is not in a step.
	Connection string
	Step       int
	Reason     string
}

// Error implements error.
func (e *SequenceError) Error() string {
	if e.Step < 0 {
		return "engine: invalid sequence: " + e.Reason
	}
	return fmt.Sprintf("engine: invalid sequence: connection %q, step %d: %s", e.Connection, e.Step, e.Reason)
}

// Check returns a [*SequenceError] when the sequence has no meaning. [Run] calls
// it; a caller that records a sequence first may do so before. It judges neither
// the bytes nor the number of requests.
func (s *Sequence) Check() error {
	invalid := func(format string, args ...any) error {
		return &SequenceError{Step: -1, Reason: fmt.Sprintf(format, args...)}
	}
	problem := s.Target.problem()
	switch {
	case problem != "":
		return invalid("%s", problem)
	case len(s.Connections) == 0:
		return invalid("no connection")
	case s.Timeout < 0:
		return invalid("negative timeout")
	case s.OpenTimeout < 0:
		return invalid("negative timeout of the opening")
	case s.MaxReceived < 0:
		return invalid("negative limit of bytes received")
	}
	ids, signals := map[string]bool{}, map[string]bool{}
	for _, c := range s.Connections {
		if ids[c.ID] {
			return invalid("two connections named %q", c.ID)
		}
		ids[c.ID] = true
		for _, step := range c.Steps {
			if signal, ok := step.(Signal); ok {
				signals[signal.Name] = true
			}
		}
	}
	for _, c := range s.Connections {
		if c.Protocol != "" && c.Protocol != ProtocolHTTP1 && c.Protocol != ProtocolHTTP2 {
			return invalid("unknown protocol %q", c.Protocol)
		}
		barriers := map[string]bool{}
		held := 0
		for i, step := range c.Steps {
			reason := checkStep(step, signals, barriers)
			if reason == "" {
				reason = checkStream(step, c.Protocol == ProtocolHTTP2, &held)
			}
			if reason != "" {
				return &SequenceError{Connection: c.ID, Step: i, Reason: reason}
			}
		}
	}
	return nil
}

func checkStep(step Step, signals, barriers map[string]bool) (reason string) {
	var wait time.Duration
	switch step := step.(type) {
	case Send:
		wait = step.Gap
		previous := 0
		for _, at := range step.Split {
			if at <= previous || at >= len(step.Data) {
				return fmt.Sprintf("split offsets must increase between 1 and %d", len(step.Data)-1)
			}
			previous = at
		}
	case Read:
		wait = step.Timeout
		if step.Responses < 1 {
			return "a read waits for at least one response"
		}
	case Sleep:
		wait = step.Duration
	case Signal, Close, Submit, Release, Frames:
	case Wait:
		wait = step.Timeout
		if !signals[step.Name] {
			return fmt.Sprintf("no connection sets the signal %q", step.Name)
		}
	case Barrier:
		wait = step.Timeout
		if barriers[step.Name] {
			return fmt.Sprintf("the connection already has a barrier named %q", step.Name)
		}
		barriers[step.Name] = true
	default:
		return fmt.Sprintf("unknown step %T", step)
	}
	if wait < 0 {
		return "negative duration"
	}
	return ""
}

// checkStream checks the steps of HTTP/2. held is how many streams wait for their
// end.
func checkStream(step Step, http2 bool, held *int) (reason string) {
	switch step := step.(type) {
	case Submit:
		if step.Hold {
			*held++
		}
	case Release:
		if http2 && *held == 0 {
			return "no request is held before this release"
		}
		*held = 0
	case Frames:
		if len(step.Frames) == 0 {
			return "no frame"
		}
	default:
		return ""
	}
	if !http2 {
		return "this step needs a connection whose protocol is h2"
	}
	return ""
}
