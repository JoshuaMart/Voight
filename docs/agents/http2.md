# HTTP/2

Sending malformed HTTP/2, and many requests in one packet. Owner page: [Moteur brut](../briques/moteur.md).

## Frames

Use the `Framer` and `hpack` of `golang.org/x/net/http2`, never its `Transport`.

| Setting | Why |
| --- | --- |
| `AllowIllegalWrites`, `AllowIllegalReads` | The framer otherwise enforces parts of the protocol both ways |
| `ReadMetaHeaders` left nil | When set, the framer merges and validates headers. Decode the block with an `hpack.Decoder` |

The `hpack` encoder writes names and values as given, so CR, LF, upper case, and `:` go through. That is what downgrade attacks need (H2.CL, H2.TE, a header or a request line injected through a value).

An HTTP/2 request has no text form. Represent it as an ordered list of fields, pseudo-headers included, plus the body. Never show it as an HTTP/1.1 request without saying so: the difference is the test.

In the engine, HTTP/2 comes as new kinds of `Step` and as a `Message` whose `Raw` is empty and whose `Headers` hold the fields. Nothing in the types of HTTP/1.1 has to change.

## What the client must still do

- Send the preface and `SETTINGS`, acknowledge the peer's, answer `PING`.
- Honour the flow-control windows and the maximum frame size. A body past the window waits for `WINDOW_UPDATE`, unless the sequence says to ignore it.
- Keep one `hpack.Decoder` per connection and feed it every header block, those of cancelled streams too. Skipping one corrupts all that follow.
- Report `GOAWAY` and `RST_STREAM` with their code. They are results.

## Single-packet attack

Method: [PortSwigger's research](https://portswigger.net/research/smashing-the-state-machine). In short:

1. For each request, send everything but its end: the headers without `END_STREAM`, and the body without its last byte.
2. Wait about 100 ms, then send a `PING`.
3. Send all the endings in one packet: an empty `DATA` frame with `END_STREAM`, or the last byte.

Three things break it silently in Go:

| Pitfall | Do |
| --- | --- |
| `Framer` makes one `Write` per frame, so one TLS record and often one packet each | Point the framer at a buffer, then write the buffer to the connection once |
| `crypto/tls` starts with records of about 1200 bytes and grows them after 128 KiB | Set `DynamicRecordSizingDisabled` in the TLS configuration |
| The endings together exceed one segment | Keep them under about 1300 bytes, TLS overhead included; report when they do not fit |

20 to 30 requests is the practical range. The peer's `SETTINGS_MAX_CONCURRENT_STREAMS` may be lower: read it before starting, and refuse with the number rather than letting streams be rejected.

The result gives, for each stream, the order and time of its response. Response order says little about processing order.

## Through the proxy

See [Proxy](proxy.md#protocol-choice): the version used on each side is recorded, since a request seen in HTTP/2 and replayed in HTTP/1.1 may behave differently.
