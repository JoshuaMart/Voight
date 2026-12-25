# Proxy

The listener and TLS interception. Owner page: [Live proxy](../briques/proxy.md).

## A connection

1. Read the first request. An absolute `http://` target is a plain request; `CONNECT` opens a tunnel.
2. For a tunnel, check the scope on the `CONNECT` host. Out of scope: copy bytes both ways, record nothing, count the connection ([Scope](scope.md#the-check)).
3. Answer 200, then peek at the first bytes without consuming them. `0x16` is TLS; anything else is plain HTTP, which browsers do for `ws://`.
4. Read the ClientHello for its SNI and ALPN list before answering it.
5. Open the target side, then finish the handshake with the browser.

The scope applies to the `CONNECT` host. A different SNI is recorded and goes through.

## Protocol choice

Connect to the target first, with the browser's ALPN list limited to what Voight speaks, and offer the browser the one the target chose. The other order leads to translating between versions, which hides real behaviour and adds bugs of our own. Record the version of each side.

`h3` disappears by itself: a browser does not use QUIC through an HTTP proxy. Leave `Alt-Svc` as it is.

## Forwarding

| Point | Rule |
| --- | --- |
| Request line | Absolute form becomes origin form; `Proxy-Connection` and `Proxy-Authorization` are removed. Nothing else changes |
| `Accept-Encoding` | Untouched. A body in an unknown encoding is stored raw |
| Bodies | Streamed both ways and copied to the store. Buffering breaks server-sent events and large downloads |
| Rules on a body | Need the whole body, so buffer only the exchanges a rule matches, never `text/event-stream` |
| `Expect: 100-continue` | Forwarded; the body waits for the target's answer |
| Client disconnects | Close the target side, record the exchange as cut |
| Connections | One target connection per browser connection. A shared pool would mix the users of a desync test |

When a rule changes a request, both forms are recorded, and the exchange shows the one that left.

Read the browser with `engine.NewRequestReader`, and write to the target through `engine.Conn`.

## Recording {#recording}

The proxy does not know what comes next, and an exchange may stay open for hours. The writer comes with the proxy; the schema and the recovery are there.

| When | What is written |
| --- | --- |
| The connection opens | `connection`, without a sequence nor an end |
| The head of a request leaves | `exchange` without an outcome, and `request`, incomplete. The browser's own bytes too when a rule changed them |
| Bytes go either way | `journal`, with their direction and offset. Past 10 MB of a message, their number alone |
| The request has left whole | `send` takes its bytes out of the journal |
| The response ends | `response` takes its own, and the exchange gets its outcome |
| A WebSocket message ends | `message`. Its frames do not go to the journal, and the exchange of the handshake stays open |

One change writes a fact and removes its pieces of the journal.

## WebSocket

After a 101, record messages and not frames: reassemble fragments and undo `permessage-deflate` for display. Forward the frames as received. The exchange stays open, so readers of the store must accept an exchange without an end.

## Certificates

- One authority per installation, ECDSA P-256, its key in a file with mode 0600. Never in the project file, which gets shared.
- Leaf certificates are cached by name and valid less than 398 days. Date them a day back, for clocks that run late.
- Without SNI, use the `CONNECT` host. An IP address goes in the IP field of the certificate, not the DNS one.
- A browser that rejects the certificate fails after the handshake starts: report it with the host, since pinning looks like an outage otherwise.
- The target's own certificate is not verified, since labs use self-signed ones. Record whether it was valid.

## Breakpoints

For the interface: an agent that waits for a page held by itself would block. A held exchange has a deadline and leaves unchanged when it expires or when the interface disconnects.
