# HTTP/2

Sending malformed HTTP/2, and many requests in one packet. Owner page: [Moteur brut](../briques/moteur.md).

## A message

An HTTP/2 request has no text form. It is an ordered list of fields, pseudo-headers included, plus a body and trailers. A `Message` holds it with the framing `stream`: `Raw` is empty, `Headers` has the fields as they are, and nothing in the types of HTTP/1.1 changed.

Where a text is needed (a file, the screen, an edit, a raw send), it is a **listing** (`engine/fields.go`):

```
HTTP/2
:method: POST
:path: /login
x-inject: a\r\nTransfer-Encoding: chunked
HTTP/2 trailers
grpc-status: 0

the body, as it is
```

- The first line says what it is. A listing is never shown as an HTTP/1.1 request: the difference is the test.
- One field is one line. CR, LF and backslash are escaped, and so is a colon inside a name. `\xNN` and `\uNNNN` are read too. Writing then reading gives the same fields: `FuzzListing`.
- A listing that a caller gives is read strictly, and one that is stored is read as far as it goes.
- The offsets of a notice are in the listing. Those of a `Part` only serve `Patch`, which returns a new listing.
- `Patch.SetBody` moves a `content-length` only when it was right before, and adds none: the stream ends the body, so a wrong one is the test (H2.CL).
- In a request given as a method, a path and headers, a pseudo-header or `Host` replaces the one made from the URL. A repeated one, or a `Host` beside an `:authority`, leaves as another field.

## A target without HTTP/2

The engine offers `h2` alone. A target may then choose nothing, end the handshake, or choose `http/1.1`, which was not offered. The three give the same error, "the target does not speak HTTP/2". `crypto/tls` has only texts for the last two, so `refusesProtocol` compares them, and `TestTargetWithoutHTTP2` fails when Go changes one.

## Frames

Use the `Framer` and `hpack` of `golang.org/x/net/http2`, never its `Transport`.

| Setting | Why |
| --- | --- |
| `AllowIllegalWrites`, `AllowIllegalReads` | The framer otherwise enforces parts of the protocol both ways. It then no longer checks the order of the frames: `link.read` does |
| `ReadMetaHeaders` left nil | When set, the framer merges and validates headers. Decode the block with an `hpack.Decoder` |

Names and values go through as given: CR, LF, upper case, `:`. That is what downgrade attacks need (H2.CL, H2.TE, a header or a request line injected through a value).

A sequence writes its blocks in full, without the tables nor the Huffman code (`appendBlock`). The bytes are then known before they leave, a raw frame cannot desynchronize what follows, and a secret in a recorded frame can be found. The proxy uses the usual encoder.

## One connection, two uses

`link` is a connection of HTTP/2 from either end: a goroutine reads, another writes, and a peer that does not read never stops the reading.

| Use | For |
| --- | --- |
| `Session` and `Stream` | The proxy, on both sides. Heads and bodies pass as they come |
| The steps `Submit`, `Release`, `Frames` of a `Sequence` | Everything else. `Send` writes raw bytes on the connection |

It does what the protocol asks of an endpoint:

- Send the preface and `SETTINGS`, acknowledge the peer's, answer `PING`. A sequence waits for the peer's settings before its first step.
- Honour the flow-control windows and the maximum frame size. A body past the window waits for `WINDOW_UPDATE`, unless the step says to ignore it. The result says how much did not leave.
- Keep one `hpack.Decoder` per connection and feed it every header block, those of cancelled streams too. Skipping one corrupts all that follow.
- Report `GOAWAY` and `RST_STREAM` with their code. They are results, and a read does not wait for a stream that was reset. What comes on a stream that no step opened counts for a read only once no other is waiting.
- Give each stream a window of 1 MB that opens as it is read, and the connection one that never closes: a stream that nobody reads must not hold the others.

The target is offered `h2` only. When it takes something else, the connection fails before any step.

## Single-packet attack

Method: [PortSwigger's research](https://portswigger.net/research/smashing-the-state-machine). In short:

1. For each request, send everything but its end: the headers without `END_STREAM`, and the body without its last byte (`Submit` with `Hold`).
2. Wait about 100 ms, then send a `PING` and wait for its answer: what came before is then there.
3. Send all the endings in one packet: an empty `DATA` frame with `END_STREAM`, or the last byte (`Release`).

Three things break it silently in Go:

| Pitfall | Do |
| --- | --- |
| `Framer` makes one `Write` per frame, so one TLS record and often one packet each | Point the framer at a buffer, then write the buffer to the connection once |
| `crypto/tls` starts with records of about 1200 bytes and grows them after 128 KiB | Set `DynamicRecordSizingDisabled` in the TLS configuration |
| The endings together exceed one segment | Keep them under about 1300 bytes, TLS overhead included. The result gives the number of segments, and more than one is no single packet |

An ending is 9 or 10 bytes, so about 125 fit. 20 to 30 requests is the practical range: a server has fewer workers than that. The peer's `SETTINGS_MAX_CONCURRENT_STREAMS` may be lower: `Run` refuses with the number before any step, rather than letting streams be rejected.

Some servers run a request as soon as its headers are there, without waiting for `END_STREAM`: that of Go does when the handler does not read the body. The ends then prove nothing, and the result counts those answered before their end (`StepResult.Early`). A request with a body that the application reads is the way around.

The result gives, for each stream, the order and time of its response. Response order says little about processing order.

`TestSinglePacket` counts the writes to the socket and the TLS records. `TestOnePacket` captures the packets, on Linux and with the rights of root: thirty endings leave in one.

## Through the proxy

See [HTTP/2 through the proxy](http2-proxy.md). The version used on each side is recorded, since a request seen in HTTP/2 and replayed in HTTP/1.1 may behave differently.
