# Wire format

How the engine represents a request. Owner page: [Moteur brut](../briques/moteur.md).

## Bytes first

The bytes sent and received are stored as they were. Everything else (method, headers, decoded body) is an overlay computed from them, with offsets pointing back into the bytes. The overlay never regenerates the bytes.

An edit patches the ranges it names and leaves the rest alone. Parsing then serializing is wrong even when the result is equivalent: it loses casing, order, spacing, duplicate headers, chunk sizes, and chunk extensions.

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

## Parsing

The parser accepts anything and never fails on malformed input: it returns what it understood and a list of notices.

| Notice | Example |
| --- | --- |
| Bare LF, bare CR | A line that ends with `\n` alone |
| Length mismatch | `Content-Length: 10` with 7 body bytes |
| Ambiguous framing | Both `Content-Length` and `Transfer-Encoding`, or two lengths |
| Odd header | Space before the colon, folded line, NUL, empty name |
| No `Host`, or several | |

Notices are information. They never block a send.

## Line endings

An LLM often writes `\n` where it means `\r\n`. Two tempting fixes are both wrong: converting makes bare-LF attacks impossible, which is the flaw of Burp's MCP server; sending it silently wastes the agent's time on a malformed request it did not intend.

| Entry point | Behaviour |
| --- | --- |
| Raw send | Bytes go out as given; the answer carries the bare LF notice with the offset |
| Structured send | The engine writes the line endings itself |

The tool description says which one to use. Bytes that are not valid UTF-8 come in as base64, since a JSON string cannot hold them.

## Lengths

In raw mode nothing is recomputed. In structured mode `Content-Length` follows the body when the original had one, and a chunked body stays chunked. An edit that creates a body where there was none adds `Content-Length`: without it the target would read the body as a second request, a desync nobody asked for. A structured edit that changes neither the body nor the framing headers touches no length, even a wrong one.

## Decoding for display

Keep the received body compressed and derive the decoded one (gzip, deflate, br, zstd), in `internal/decode` and not in the engine, since the standard library has neither br nor zstd. Cap the decoded size: a small body can expand to gigabytes. A search looks in the decoded body; an offset always says which of the two it refers to.
