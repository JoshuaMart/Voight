// Package engine sends exact bytes to HTTP targets and reports what came back.
//
// It never fixes, retries, or reorders what it is asked to send, and it never
// refuses bytes: an anomaly is a [Notice], not an error. It holds no global
// state, writes no log and no file, and opens connections only through the
// [DialFunc] of its caller, so that a caller with a policy enforces it there.
//
// There are two entry points:
//
//   - [Run] plays a [Sequence]: one or several connections, each with its steps.
//     A plain request is one connection with a [Send] and a [Read].
//   - [Dial] opens a [Conn], for a caller that relays a stream it does not know
//     in advance. Sequences are built on it. [NewRequestReader] reads the other
//     side of such a relay, the client.
//
// HTTP/2 has both too: a [Connection] of that protocol has the steps [Submit],
// [Release] and [Frames], and [NewSession] is for a relay. A message has no bytes
// of its own there: see [List] for how it is written.
//
// Both read messages with the same parser, also available on bytes alone:
// [ParseRequest], [ParseRequests] and [ParseResponse]. A parsed message is an
// overlay on its bytes, which it never regenerates. [Message.Patch] edits the
// bytes in place, and [BuildRequest] writes a well-formed request.
package engine
