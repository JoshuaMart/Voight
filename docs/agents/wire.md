# Wire format

How the engine represents a request of HTTP/1.1. For HTTP/2, see [HTTP/2](http2.md#a-message). Owner page: [Moteur brut](../briques/moteur.md).

## Bytes first

The bytes sent and received are stored as they were. Everything else (method, headers, decoded body) is an overlay computed from them, with offsets pointing back into the bytes. The overlay never regenerates the bytes.

A part of a message is a `Part`: bytes that alias the message, and their offset. An edit (`Message.Patch`) patches the ranges it names and leaves the rest alone. Parsing then serializing is wrong even when the result is equivalent: it loses casing, order, spacing, duplicate headers, chunk sizes, and chunk extensions.

## Why not `net/http`

| `net/http` does | Consequence |
| --- | --- |
| Stores headers in a map with canonical names | Casing and order are lost |
| Computes `Content-Length`, refuses a conflicting one | CL.TE and TE.CL cannot be written |
| Rejects invalid names and values | No header injection, no obfuscated `Transfer-Encoding` |
| Retries on its own when a reused connection fails | A request may reach the target twice |
| Pools connections, negotiates HTTP/2 silently | The connection, which is what a desync tests, is out of control |
| Decompresses when it added `Accept-Encoding` itself | The recorded body is not the one received |

`httputil.ReverseProxy` inherits all of it. `net/http` is fine for the local API and for Hookd. `net/url` is not fine for a target path: it cleans and re-encodes. Keep the path as bytes.

## Headers

An ordered list of raw lines, each with its name, separator, value, and line ending. No map, at any layer, including the API's JSON. A lookup by name ignores case and returns every match.

Only `send` with a URL adds headers, those of the project (`internal/service/headers.go`). One that the request names replaces the default, even empty; raw bytes get none. The setting keeps the word `default` as such, so that Voight can raise the version of Chrome. It refuses the headers of an identity, which must stay on its hosts.

## Parsing

The parser accepts anything and never fails on malformed input: it returns what it understood and a list of notices. The kinds are in `engine/notice.go`:

| Notice | Example |
| --- | --- |
| Bare LF, bare CR | A line that ends with `\n` alone |
| Length mismatch | `Content-Length: 10` with 7 body bytes |
| Ambiguous framing | Both `Content-Length` and `Transfer-Encoding`, two lengths, or a request whose `Transfer-Encoding` does not end with `chunked` |
| Odd header | Space before the colon, folded line, NUL, empty name |
| No `Host`, or several | |
| Odd field, in HTTP/2 | Upper case, a line break in a value, a pseudo-header missing or repeated, `transfer-encoding` |

Notices are information. They never block a send.

| Point | Rule |
| --- | --- |
| Number | One notice per kind, with the first offset and a count. A list with one entry per line would let a peer fill the memory |
| Framing kinds | `NoticeKind.Framing` tells which ones put the end of the message in doubt. The [pairing](sequences.md#pairing) depends on it, so a new trick against `Transfer-Encoding` belongs there |
| Line endings | A line ends at LF, with or without CR. A CR alone ends nothing and is reported |
| Limits | A parsed header costs up to a hundred times its bytes. The headers listed are bounded per message and per connection, the requests per connection (`engine/parse.go`). A notice counts the rest, `Lookup` and the framing still read every header, and the bytes stay whole |
| One pass | A step done for each message must not look at the rest of the stream: ten thousand small messages would make it quadratic |
| Broken chunks | Nothing delimits what follows, so the rest of the stream is the body |
| One scanner | `bodyScanner` reads bodies from bytes, from a connection, and in what is written. A second one would disagree on a malformed body |

## Line endings

An LLM often writes `\n` where it means `\r\n`. Two tempting fixes are both wrong: converting makes bare-LF attacks impossible, which is the flaw of Burp's MCP server; sending it silently wastes the agent's time on a malformed request it did not intend.

| Entry point | Behaviour |
| --- | --- |
| Raw send | Bytes go out as given, but for the [names](identities.md#placeholders) of secrets and hooks, replaced unless `literal`; the answer carries the bare LF notice with the offset |
| Structured send, `BuildRequest` | The engine writes the line endings itself |

The tool description says which one to use. Bytes that are not valid UTF-8 come in as base64, since a JSON string cannot hold them: `base64` goes beside `raw` or `body`.

## Lengths

In raw mode nothing is recomputed. In structured mode `Content-Length` follows the body when the original had one, and a chunked body stays chunked. An edit that creates a body where there was none adds `Content-Length`: without it the target would read the body as a second request, a desync nobody asked for. A structured edit that changes neither the body nor the framing headers touches no length, even a wrong one.

Two cases have no length to follow. When the framing is ambiguous, `Patch.SetBody` fails, and the raw range can still be replaced. When the same patch names a framing header, the lengths are the caller's and the body goes in as given.

## Decoding for display

Keep the received body compressed and derive the decoded one (gzip, deflate, br, zstd), in `internal/decode` and not in the engine, since the standard library has neither br nor zstd. Cap the decoded size: a small body can expand to gigabytes. A search looks in the decoded body; an offset always says which of the two it refers to.
