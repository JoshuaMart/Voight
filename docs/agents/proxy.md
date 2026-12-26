# Proxy

The listener and TLS interception. Owner page: [Live proxy](../briques/proxy.md).

## A connection

1. Read the first request. An absolute `http://` target is a plain request; `CONNECT` opens a tunnel. Anything else gets a 400: the proxy is not a web server.
2. Check the scope on the `CONNECT` host, then open the TCP connection. A failure gives a 502 in the name of Voight, and a request recorded as unsent.
3. Answer 200. Out of scope or never decrypted: copy bytes both ways, record nothing, count the connection ([Scope](scope.md#the-check)).
4. Else wait for the first bytes without consuming them. `0x16` is TLS; a request line is plain HTTP, which browsers do for `ws://`. A server that speaks first, or anything else, goes through unread and is reported.
5. Read the ClientHello for its SNI and ALPN list before answering it.
6. Do TLS with the target, then finish the handshake with the browser.

The scope applies to the `CONNECT` host. A different SNI is recorded and goes through.

Each connection has two goroutines, `client` for the requests and `upstream` for the responses, since an answer may come before the end of its request. The second interrupts a read of the first with a deadline in the past, never by closing, so that the last bytes are not lost.

## Protocol choice

Connect to the target first, with the browser's ALPN list limited to what Voight speaks, and offer the browser the one the target chose. The other order leads to translating between versions, which hides real behaviour and adds bugs of our own. Record the version of each side. A browser that offers no protocol we speak goes through unread, and one that offers `h2` alone, such as gRPC, is read. A client may also start HTTP/2 without a word, in a plain tunnel or when TLS chose nothing: its preface tells. What then differs is in [HTTP/2 through the proxy](http2-proxy.md).

`h3` disappears by itself: a browser does not use QUIC through an HTTP proxy. Leave `Alt-Svc` as it is.

## Forwarding

| Point | Rule |
| --- | --- |
| Request line | Absolute form becomes origin form; `Proxy-Connection` and `Proxy-Authorization` are removed. Nothing else changes. Chrome writes the first in place of `Connection: keep-alive`, so a plain HTTP target sees neither |
| `Accept-Encoding` | Untouched. A body in an unknown encoding is stored raw |
| Bodies | Streamed both ways and copied to the store. Buffering breaks server-sent events and large downloads |
| `Expect: 100-continue` | Forwarded; the body waits for the target's answer |
| Connections | One target connection per browser connection. A shared pool would mix the users of a desync test. A plain request for another host opens another one, once the answers due have come |
| Target closes or resets | The browser sees the same. No retry and no 502: the browser decides |
| Browser closes its side | So does Voight, and the answers due have a minute of silence to come. Those that end after it are `client-closed` even when whole: a server such as Caddy answers 499 to a client that left. One that closes its side only, and still reads, gets the same mark: nothing tells it apart in time |
| Browser disconnects | Close the target side, record the exchange as `client-closed` |

Memory is bounded: 8000 connections, then the next ones wait; 256 MB for all the messages held whole. A connection has 5 minutes to send its first request. After that there is no idle timeout: a stream may be silent for hours, and the probes of TCP find the dead peers.

## Rules

A rule has a side, a part, an action, a text to find, a text to put, and conditions: see `Rule` in `internal/proxy/rule.go`. Those on the body apply first, then those on the line and the headers. In each group they go in the order of their identifiers, each to what the one before left. The conditions look at the message as it came.

- A rule on a body needs all of it: the message waits, up to 10 MB and 10 seconds. The body is decompressed, and leaves so once changed. A message without a body is left alone.
- `text/event-stream` has no end, so a rule on a body fails there.
- A rule that fails lets the message through as it was. The exchange has the sentence, and `voight proxy` counts it.
- When a rule changes a message, both forms are recorded, and the exchange shows the one the target sent or received. The other is read with the sides `browser-request` and `browser-response`, whose body is absent when only the head changed.

Interim responses and WebSocket messages have no rule. The owner may also hold a request: see [Breakpoints](breakpoints.md).

## Recording {#recording}

The proxy does not know what comes next, and an exchange may stay open for hours. `store.Live` writes as it happens.

| When | What is written |
| --- | --- |
| The connection opens | `connection`, without a sequence nor an end |
| The head of a request leaves | `exchange` without an outcome, and `request`, incomplete. The browser's own bytes too when a rule changed them |
| Bytes go either way | `journal`, with their direction and offset. Past 10 MB of a message, their number alone |
| The request has left whole | `send` takes its bytes out of the journal |
| The response ends | `response` takes its own, and the exchange gets its outcome |
| A WebSocket message ends, before its last byte goes on | `message`. Its frames do not go to the journal, and the exchange of the handshake stays open |

One change writes a fact and removes its pieces of the journal.

Every piece is recorded before it goes on, in both directions, so a killed daemon has seen nothing that is not in the file. One exception: a WebSocket message in progress, whose first bytes go on as they come. The wait is one grouped commit, and a second at most ([Full disk](store.md#full-disk)).

## WebSocket

After a 101, record messages and not frames: reassemble fragments and undo `permessage-deflate` for display. Forward the frames as received. A message that cannot be read is kept as on the wire, with the reason. The exchange stays open until the connection ends.

## Certificates

- One authority per installation, ECDSA P-256, its key in `authority.pem` with mode 0600. Never in the project file, which gets shared. A damaged file is an error and not a new authority: browsers trust the old one.
- Leaf certificates are cached by name and valid less than 398 days. Date them a day back, for clocks that run late.
- Without SNI, use the `CONNECT` host. An IP address goes in the IP field of the certificate, not the DNS one.
- A browser that rejects the certificate fails after the handshake starts: report it with the host, since pinning looks like an outage otherwise.
- The target's own certificate is not verified, since labs use self-signed ones. Record whether it was valid. On macOS the system judges, and may look for a missing certificate on the network.
