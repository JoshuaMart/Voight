# Sequences

The unit of everything Voight sends on its own. The live proxy uses the connection below it ([Structure](structure.md#engine-entry-points)). Owner page: [Moteur brut](../briques/moteur.md).

## Shape

A sequence has a target and connections. Each connection has ordered steps and runs in its own goroutine.

```json
{
  "target": { "scheme": "https", "host": "lab.test", "port": 443 },
  "connections": [
    { "id": "attack", "steps": [
      { "send": { "text": "POST / HTTP/1.1\r\nHost: lab.test\r\n...", "split": [120], "gap_ms": 50 } },
      { "read": { "responses": 1, "timeout_ms": 5000 } },
      { "signal": "poisoned" }
    ] },
    { "id": "victim", "steps": [
      { "wait": "poisoned" },
      { "send": { "text": "GET / HTTP/1.1\r\nHost: lab.test\r\n\r\n" } },
      { "read": { "responses": 1, "timeout_ms": 5000 } }
    ] }
  ]
}
```

This JSON is the form of the API. In Go, see `engine/sequence.go`. A plain request is one connection, one `send`, one `read`, without a code path of its own.

## Steps

| Step | Effect |
| --- | --- |
| `send` | Writes bytes. `split` gives the offsets of a cut and `gap_ms` the pause at each. The bytes need not be a whole request |
| `read` | Waits for `responses` more complete responses, or `timeout_ms`. A response that comes after a timeout counts for the next `read` |
| `sleep` | Waits a number of milliseconds |
| `signal`, `wait` | `signal` sets a name for good; `wait` blocks until it is set |
| `barrier` | Blocks until every connection that names this barrier has reached it, then releases them together. Once per connection: another round needs another name |
| `close` | Closes the connection. Implied after the last step |

A connection with `"protocol": "h2"` speaks [HTTP/2](http2.md), and has three more. On it, `send` writes raw bytes between the frames.

| Step | Effect |
| --- | --- |
| `request` | Opens a stream, with the fields of a `raw` listing as given, or with `method`, `path`, `headers` and `body`. `hold` keeps its end back, `ignore_window` sends the body whatever the peer allows, and `times` repeats the step |
| `release` | Sends the ends of the streams held, in one packet. `true`, or `settle_ms` for the wait before it |
| `frames` | Writes frames as given, in one write: `type`, `flags`, `stream`, `payload`, `headers`, and `length` for one that lies |

## Execution

| Rule | Why |
| --- | --- |
| Every connection is open, TLS included, before the first step of any | A handshake in the middle would spoil the timing |
| If one connection cannot open, no step runs and the others are closed | Half a race proves nothing |
| A sequence without meaning is refused before anything opens, such as a wait for a signal that nobody sets | It can only be a mistake. The bytes are never judged |
| A send does not wait for a response; only `read` does | Pipelining and early responses must be visible |
| A reader runs from the start and timestamps bytes as they arrive | A response that comes before the end of the send, such as an early 400, is often the finding |
| A write error does not end the sequence: the pending bytes are still read | A server often answers, then closes |
| After a `read` that ends by timeout, the next step runs | Sending more after a silence is a detection technique |
| Once a connection is closed or reset, its later sends are recorded as not sent, and its signals and barriers are still released | One dead connection must not hang the others |
| The sequence has a deadline, opening included, and a step that waits may have a shorter one | A signal never sent must not hang the agent |
| The deadline of the sequence, or the end of the caller's context, cuts a write in progress | A peer that stops reading would block it for good |
| A connection closes at the end and is never pooled or reused | The next test starts clean |
| Nothing is retried | See [Wire format](wire.md#why-not-net-http) |

`split` cuts the send into several writes. The kernel may merge them, and a TLS terminator changes the boundaries. Report writes, never claim packets.

## Reading a response

- Its framing depends on the request: a response to `HEAD`, a 204, or a 304 has no body whatever its headers say, and a 2xx to `CONNECT` starts a tunnel.
- 1xx responses are interim. Record them, and do not count them in `responses`.
- A 101 is not interim: it is the last response before the connection changes protocol. It starts a tunnel too.
- After a tunnel starts, bytes are `leftover` unless another `read` asks for a response: a request sent through a `CONNECT` is paired as usual, even when a 100 is all that answers it.
- With neither a length nor chunks, the body runs until the close.
- Bytes after the last expected response are returned as `leftover`, never dropped. Only what came before the close is there: end with a `sleep` to wait for late bytes.
- What a connection keeps is bounded, in bytes and in responses. Past it, reading stops with `limit`.
- A request ends with the end of the write that has its last byte. A response that starts before it came early, and its wait is 0.
- `OpenTimeout` bounds the opening alone, TLS and the settings of HTTP/2 included. A plain send sets it to its `timeout_ms`, with one second at least: a shorter one is there to measure the answer.
- How the read ended is a value: `complete`, `timeout`, `closed`, `reset`, and the rest of `Outcome`. A timeout is the signal of several detection techniques, not a Go error. Its line tells a slow program from a host that lets nothing in: how long the wait was, and how long the opening (`Gave`, `Opened`, `DialError.After`).

## Pairing

A send is not a request. Last-byte sync writes one request in two sends, and pipelining writes several requests in one. So the engine joins all the bytes sent on a connection, reads the requests in them, and pairs the response n with the request n. An interim 1xx pairs with the request that its final response answers.

Requests are delimited by their declared framing: chunks when `Transfer-Encoding` says so, else `Content-Length`, else no body. When the framing is ambiguous the target may have read them differently, and a desync breaks the order on purpose. The pairing is then marked `assumed`: when the numbers of requests and responses differ, when bytes are left over, when a notice about framing exists, or when a response came before its request. No code may treat an assumed pair as a fact.

In HTTP/2 the number of the stream makes the pair, and only a response that came before its request is `assumed`.

## Proving a desync

| Observation | Worth |
| --- | --- |
| A timeout | A lead. Slow back ends do the same |
| Two responses on one connection for one send | Not a proof: a server that pipelines normally answers this way |
| The response of a second connection changes, repeatedly, and only after the attack | A proof |

The answer gives the observations and draws no conclusion: this table is for the one who reads it.

## Races on HTTP/1.1

Last-byte sync, one request per connection: `send` everything but the last byte, `barrier`, `send` the last byte. A `sleep` before the barrier leaves the first part time to arrive. For HTTP/2 use the [single-packet attack](http2.md#single-packet-attack), which is far more precise.
