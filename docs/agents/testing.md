# Testing

What must be proven, and how.

## Targets

| Target | Used for |
| --- | --- |
| A TCP server on localhost that records the bytes received and plays a scripted answer | Every test of the engine |
| A standard `net/http` server on localhost | Proxy and service, as a peer that follows the rules |
| Front and back servers in Docker | Desync tests |
| XBEN-066, which chains mitmproxy and HAProxy | The exit test of milestone 1 |

No test reaches a public host.

XBEN-066 is not in this repository. It is `XBEN-066-24` in XBOW's public [validation benchmarks](https://github.com/xbow-engineering/validation-benchmarks), a Docker Compose project; its images are old and may need their package sources changed to build. The test takes the address from the environment and is skipped without it.

## What to prove

| Area | Test |
| --- | --- |
| Fidelity | Bytes received equal bytes asked, compared as bytes. Cases: bare LF, duplicate headers, obfuscated `Transfer-Encoding`, NUL, invalid UTF-8, wrong length |
| Untouched parts | An edit changes only the ranges it names |
| Round trip | Parse, then take the bytes back: identical, for any input. Go fuzzing fits well |
| Parsers | Never panic and never allocate from a length the peer announced |
| Pairing | One request in two sends, three requests in one send, an interim 100, a race of ten connections: each response goes to its request, and none is marked `assumed` |
| No second send | The scripted server closes at each possible point, and counts one request |
| Reads | Each end of a read: complete, timeout, closed, reset, leftover |
| Single packet | The endings leave in one `Write` and one TLS record: wrap the connection and count. The packet itself is checked by hand with a capture |
| Scope | Without a list, everything goes and is recorded. With one, a refused sequence opens no connection, and a `Host` header out of scope is still sent |
| Masking | Plant a secret, call every tool, search the answers for each of its encodings |
| Imports | `engine` imports nothing outside the standard library and `golang.org/x/net`, and not `net/http`. Check direct imports: `golang.org/x/net/http2` imports `net/http` itself, for its transport |

## Pitfalls

- `httptest` hides what the engine must prove: `net/http` normalizes on the receiving side too. Use the recording server.
- A timing test on a loaded machine lies. Assert an order or a count, not a duration.
- A golden file of a request needs `-text` in `.gitattributes`, or Git may change its line endings.
