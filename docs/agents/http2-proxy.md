# HTTP/2 through the proxy

The relay between a browser and a target that both speak HTTP/2. What is common with HTTP/1.1 is in [Proxy](proxy.md). Owner page: [Live proxy](../briques/proxy.md).

`relayStreams` puts a session on each side: numbers, windows and header tables are their own, and a stream of the browser is one of the target.

| Point | Rule |
| --- | --- |
| Fields, trailers, interim responses | Passed as they are, in their order, bodies as they come. The frames are not the same: padding, priorities and sizes are lost |
| Order | The target gets the requests in the order of the browser. One that waits for a rule lets the others pass |
| Limit of streams | The browser gets that of the target, up to 250 |
| `RST_STREAM` | Goes to the other side with its code, after what was said before it. The exchange keeps it |
| `GOAWAY` | Goes to the browser with the last stream in its own numbers. What the target did not take is refused, so the browser sends it again itself |
| Target closes | The browser sees it once all that came has gone through |
| WebSocket | Extended CONNECT is not offered, so a browser opens a connection in HTTP/1.1 for it |
| Head past 256 KB | HTTP/2 cannot pass it unread: the stream is reset, and it is reported |

## Rules

The first line is `GET /path HTTP/2` or `HTTP/2 200`, and `Host` is `:authority`. A rule that takes this form from the line has failed, and the message passes without it. An added name is written in lower case. A rule on a body holds its stream only, and so does a [breakpoint](breakpoints.md).

## Recording

What [Proxy](proxy.md#recording) says of a connection is true of each stream (`store.LiveStream`). A stream is recorded before it starts, and its number has to be known for that: the engine reserves it, then starts the streams in the order of their numbers.

A request that the target cannot take any more, after a `GOAWAY`, is refused to the browser and not recorded: nothing left.
