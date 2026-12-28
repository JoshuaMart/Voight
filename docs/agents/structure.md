# Structure

Packages, dependencies, and the local API. Owner page: [Architecture](../architecture.md).

## Layout

Module `github.com/JoshuaMart/voight`, lower case like the owner's other Go modules.

| Path | Holds | May import |
| --- | --- | --- |
| `engine/` | Sequences, HTTP/1.1 and HTTP/2 on the wire, parsers, notices. Public | Standard library, `golang.org/x/net` |
| `internal/decode` | Decompression of bodies for display and search | Standard library, a brotli and a zstd module |
| `internal/scope` | The optional host filter and rate | Standard library, `golang.org/x/net/idna` |
| `internal/store` | The SQLite project file | `engine`, `modernc.org/sqlite` |
| `internal/proxy` | Listener, TLS interception, rules | `engine`, `decode`, `scope` |
| `internal/jsonpath` | A value in a JSON document, by its bytes | Standard library |
| `internal/edit` | Edits and conversions of a request | `engine`, `jsonpath` |
| `internal/compare` | What differs between two bodies | `jsonpath`, `golang.org/x/net/html` |
| `internal/mask` | The index of the secrets, and the masking of a text | Standard library |
| `internal/sitemap` | Routes and their coverage, from exchanges that `service` describes | Standard library |
| `internal/hookd` | A client of the Hookd server. `hookdtest` has one in memory for the tests, and runs the real one | Standard library. `hookdtest`: `hookd`, `golang.org/x/net/dns/dnsmessage` |
| `internal/service` | Every operation, one method each | All of the above, `golang.org/x/net/publicsuffix` |
| `internal/text` | The answers as text, for the CLI and the agent | `service`, and the packages whose types an answer has: `engine`, `store`, `proxy`, `compare`, `edit` |
| `internal/api` | Transport only: decode, call the service, encode | `service`, `text` |
| `internal/mcp` | The tools. Each one is a call of the API | The MCP SDK |
| `cmd/voight` | The command line: a client of the API, and what starts the daemon | `daemon`, `mcp`, and the types of a call: `api`, `service`, `engine`, `edit`, `hookd`, `proxy`, `text` |
| `internal/daemon` | The life of the process: folder, lock, token, authority, start, stop, and what the terminal of the owner shows | `service`, `api`, `proxy`, `hookd`, `web` |
| `bench/` | Vulnerable labs that the tests attack, under the license of Voight, or its own beside it | What its test needs |
| `web/` | The interface, and the Go handler that serves its files, embedded | The API, over HTTP. The handler: standard library |

`engine` is the only package made for other modules, which cannot import what is under `internal/`. An imports test keeps it free of the rest.

## Contracts

| Rule | Why |
| --- | --- |
| `engine` takes its dialer from the caller and holds no global state | A caller with its own policy enforces it there |
| `engine` returns results and writes nothing: no log, no file, no database | The caller decides what to record |
| `service` is the only place that records and checks the scope. The proxy gets both as interfaces that `service` implements | A new transport cannot forget either |
| An operation exists in `service` before it has a tool, a command, or a screen | The agent and the owner get the same behaviour |
| A transport makes each operation through `service.Follow`. A new request type needs `Asks` | Otherwise the owner does not see [what the agent asked](store.md#calls) |
| The daemon has one project open at a time. Changing project closes it and its connections | An identifier such as `e412` then means one thing for every client |
| The daemon owns the project file; the CLI and MCP over stdio talk to the daemon | Two writers on one SQLite file, and two rate limiters on one host, would both be wrong |

## Engine entry points

| Entry point | For | Contract |
| --- | --- | --- |
| Connection, `Dial` | The live proxy | Opened with the caller's dialer. Writes the bytes given as they come, and reads responses as a stream: head first, then the body as it arrives. The caller decides when it closes |
| `NewRequestReader` | The live proxy, on the browser's side | Reads requests as a stream, head first, with the same scanners. It writes nothing |
| `Session`, `Stream` | The live proxy, on both sides, in HTTP/2 | See [HTTP/2](http2.md#one-connection-two-uses) |
| Sequence, `Run` | Everything else | Built on connections. Runs the [steps](sequences.md#steps), then closes everything |

Both share the parser, the notices, and the rule that nothing is fixed or retried. A sequence uses `Conn` only: one with a socket of its own would be a second engine.

The parser also works on bytes alone, for stored traffic.

Without a TLS configuration, `TLSConfig` accepts any certificate and any version. One given by the caller is used as it is. The standard library still refuses negative serial numbers, RSA keys under 1024 bits, and SHA-1 signatures: `cmd/voight` lifts this with `//go:debug` lines, and another program that imports the engine needs its own.

A host that is not ASCII is dialed, and sent as SNI, in Punycode. The bytes of the request do not change.

A caller that must survive its own crash gives an `Observer`: the engine reports each write and each byte received as they happen. It then reads what it kept with a `Transcript`, or a `StreamTranscript` in HTTP/2, which `Run` uses too, so that a recovered sequence is paired by the same code.

## Local API

Any page open in the owner's browser can reach `127.0.0.1`. The API therefore needs all three:

1. A bearer token. The owner's is made at first start, in a file only the owner can read; each agent gets its own, in `agents/NAME`. Any valid token makes any call but `hold` and `release`, which are the [owner's](breakpoints.md), and an agent's reads through the [mask](masking.md), unless the owner put it in clear.
2. A `Host` header check against the listening address, which stops DNS rebinding.
3. No permissive CORS header.

Each operation is a `POST` with a JSON body, since even a search has a dozen fields. `Accept: text/plain` gives the text of the CLI and of the tools, rendered by the daemon: the CLI holds no format of its own.

The JSON is read strictly. An unknown field is an error, and so is text that is not valid UTF-8: the usual decoder replaces it in silence, which would change a payload. Hence `encoding/json/v2`.

The proxy port and the API port are distinct. A request through the proxy to either of them is refused, or a target page could reach the API or loop.

## Daemon

| Point | Rule |
| --- | --- |
| One per folder | A lock of the system on `daemon.lock`. It disappears with the process, so it is never stale |
| Finding it | A command tries the lock before it trusts `daemon.json`. After a crash another program may hold the port, and would receive the token |
| Listening | A loopback address only for the API. The proxy takes any, with a warning: a phone may be under test, and it gives nothing of what Voight knows |
| Stopping | The service first: it cancels the sequences and the connections of the browser, and records them. Then the servers |
| Changing project | The new file opens before the old one closes, so that a failure changes nothing. Refused while [results wait](store.md#full-disk). Once it has changed, a problem is a warning in the answer, never an error |
| Deleting a project | The owner only, by its exact name, and never the open one. The files beside go first, so that a failure leaves a project that can be deleted again |

No route creates, lists, or gives a token, nor the address and the key of Hookd: `voight agents` and `voight hookd` work on the files. The daemon reads them at each call, so a change needs no restart.
