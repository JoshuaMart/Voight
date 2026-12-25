# Structure

Packages, dependencies, and the local API. Owner page: [Architecture](../architecture.md).

## Layout

Module `github.com/JoshuaMart/voight`, lower case like the owner's other Go modules.

| Path | Holds | May import |
| --- | --- | --- |
| `engine/` | Sequences, HTTP/1.1 and HTTP/2 on the wire, parsers, notices. Public | Standard library, `golang.org/x/net` |
| `internal/decode` | Decompression of bodies for display and search | Standard library, a brotli and a zstd module |
| `internal/scope` | The optional host filter and rate | `engine` |
| `internal/store` | The SQLite project file | `engine` |
| `internal/proxy` | Listener, TLS interception, rules | `engine` |
| `internal/service` | Every operation, one method each | All of the above |
| `internal/api`, `internal/mcp`, `cmd/voight` | Transport only: decode, call the service, encode | `service` |
| `bench/` | Vulnerable labs that the tests attack, each with its license | `engine`, from its test |
| `web/` | The interface, embedded with `go:embed` | The API, over HTTP |

`engine` is the only package outside `internal/`, since another module cannot import what is under it. An imports test keeps it free of the rest.

## Contracts

| Rule | Why |
| --- | --- |
| `engine` takes its dialer from the caller and holds no global state | A caller with its own policy enforces it there |
| `engine` returns results and writes nothing: no log, no file, no database | The caller decides what to record |
| `service` is the only place that records and checks the scope. The proxy gets both as interfaces that `service` implements | A new transport cannot forget either |
| An operation exists in `service` before it has a tool, a command, or a screen | The agent and the owner get the same behaviour |
| The daemon has one project open at a time. Changing project closes it and its connections | An identifier such as `e412` then means one thing for every client |
| The daemon owns the project file; the CLI and MCP over stdio talk to the daemon | Two writers on one SQLite file, and two rate limiters on one host, would both be wrong |

## Engine entry points

| Entry point | For | Contract |
| --- | --- | --- |
| Connection, `Dial` | The live proxy | Opened with the caller's dialer. Writes the bytes given as they come, and reads responses as a stream: head first, then the body as it arrives. The caller decides when it closes |
| Sequence, `Run` | Everything else | Built on connections. Runs the [steps](sequences.md#steps), then closes everything |

Both share the parser, the notices, and the rule that nothing is fixed or retried. A sequence writes and reads through `Conn` only: one that used a socket on its own would be a second engine.

The parser also works on bytes alone (`ParseRequest`, `ParseRequests`, `ParseResponse`), for a caller that reads stored traffic or counts the requests of a send before it leaves.

Without a TLS configuration, `TLSConfig` accepts any certificate and any version. One given by the caller is used as it is: an empty server name stays empty.

A caller that must survive its own crash gives an `Observer`: the engine reports each write and each byte received as they happen. It then reads what it kept with a `Transcript`, which `Run` uses too, so that a recovered sequence is paired by the same code.

## Local API

Any page open in the owner's browser can send requests to `127.0.0.1`. The API therefore needs all three:

1. A bearer token. The owner's is made at first start, in a file only the owner can read; each agent gets its own. Any valid token gives full access.
2. A `Host` header check against the listening address, which stops DNS rebinding.
3. No permissive CORS header.

The proxy port and the API port are distinct. A request through the proxy to either of them is refused, or a target page could reach the API or loop.

## Web interface

- SvelteKit with `adapter-static`, as a single-page app: `ssr = false` in the root layout and a fallback page that the Go server returns for unknown paths outside the API. No `+server`, `+page.server`, or `+layout.server` file: nothing runs them in production.
- The build output is committed nowhere. `go:embed` fails on a missing folder, so a build without the interface needs a placeholder file.
- It calls the same routes as the CLI and has no route of its own.
- Live updates go through server-sent events: the push is one way.
- Target content is attacker-controlled. Render it as text, or in an `iframe` with an empty `sandbox` attribute and a policy that blocks the network, since a rendered page would fetch its images outside the scope.
