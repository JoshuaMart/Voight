# Sequences

The unit of everything Voight sends on its own. The live proxy, which relays a stream it does not know in advance, uses the connection below it ([Structure](structure.md#engine-entry-points)). Owner page: [Moteur brut](../briques/moteur.md).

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

A plain request is one connection, one `send`, one `read`. There is no second code path for it.

## Steps

This list is the reference; the owner's page follows it.

| Step | Effect |
| --- | --- |
| `send` | Writes bytes. `split` gives the offsets of a cut and `gap_ms` the pause at each. The bytes need not be a whole request |
| `read` | Waits for `responses` complete responses, or `timeout_ms` |
| `sleep` | Waits a number of milliseconds |
| `signal`, `wait` | `signal` sets a name for good; `wait` blocks until it is set |
| `barrier` | Blocks until every connection that names this barrier has reached it, then releases them together |
| `close` | Closes the connection. Implied after the last step |

## Execution

| Rule | Why |
| --- | --- |
| Every connection is open, TLS included, before the first step of any | A handshake in the middle would spoil the timing |
| A send does not wait for a response; only `read` does | Pipelining and early responses must be visible |
| A reader runs from the start and timestamps bytes as they arrive | A response that comes before the end of the send, such as an early 400, is often the finding |
| A write error does not end the sequence: the pending bytes are still read | A server often answers, then closes |
| After a `read` that ends by timeout, the next step runs | Sending more after a silence is a detection technique |
| Once a connection is closed or reset, its later sends are recorded as not sent, and its signals and barriers are still released | One dead connection must not hang the others |
| A step that waits has a deadline, and the sequence has one too | A signal never sent must not hang the agent |
| A connection closes at the end and is never pooled or reused | The next test starts clean |
| Nothing is retried | See [Wire format](wire.md#why-not-net-http) |

`split` cuts the send into several writes. The kernel may still merge them without a gap, and behind a TLS terminator the back end sees other boundaries. Report writes, never claim packets.

## Reading a response

- Its framing depends on the request: a response to `HEAD`, a 204, or a 304 has no body whatever its headers say, and a 2xx to `CONNECT` starts a tunnel.
- 1xx responses are interim. Record them, and do not count them in `responses`.
- With neither a length nor chunks, the body runs until the close.
- Bytes after the last expected response are returned as `leftover`, never dropped.
- How the read ended is a value: `complete`, `timeout`, `closed`, `reset`. A timeout is the signal of several detection techniques, not a Go error.

## Pairing

A send is not a request. Last-byte sync writes one request in two sends, and pipelining writes several requests in one. So the engine joins all the bytes sent on a connection, reads the requests in them, and pairs the response n with the request n. An interim 1xx pairs with the request that its final response answers.

Requests are delimited by their declared framing: chunks when `Transfer-Encoding` says so, else `Content-Length`, else no body. When the framing is ambiguous the target may have read them differently, and a desync breaks the order on purpose. The pairing is then marked `assumed`: when the numbers of requests and responses differ, or when a notice about framing exists. No code may treat an assumed pair as a fact.

## Proving a desync

| Observation | Worth |
| --- | --- |
| A timeout | A lead. Slow back ends do the same |
| Two responses on one connection for one send | Not a proof: a server that pipelines normally answers this way |
| The response of a second connection changes, repeatedly, and only after the attack | A proof |

The tool answer uses these terms, so that the agent does not report the first two as findings.

## Races on HTTP/1.1

Last-byte sync, one request per connection: `send` everything but the last byte, `barrier`, `send` the last byte. A `sleep` before the barrier leaves the first part time to arrive. The barrier releases goroutines already blocked on one channel, so that their writes start together. For HTTP/2 use the [single-packet attack](http2.md#single-packet-attack), which is far more precise.
