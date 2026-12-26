# Store

The project file. Owner page: [Historique](../briques/historique.md).

## Model

```mermaid
erDiagram
  SEQUENCE |o--o{ CONNECTION : opens
  CONNECTION ||--o{ SEND : carries
  CONNECTION ||--o{ RESPONSE : carries
  CONNECTION ||--o{ MESSAGE : "WebSocket"
  EXCHANGE }o--o| REQUEST : pairs
  REQUEST }o--o{ SEND : "read in"
  EXCHANGE }o--o| RESPONSE : pairs
  EXCHANGE }o--o| EXCHANGE : "replay of"
  EXCHANGE |o--o{ HOOK : "has the address of"
  HOOK ||--o{ INTERACTION : received
  IDENTITY ||--o{ CREDENTIAL : declares
  CALL |o--o{ SEQUENCE : makes
```

Connections, sends, responses, and messages are facts. A request is a range of the bytes sent on a connection, and an exchange pairs it with a response: both are readings ([pairing](sequences.md#pairing)). One row for both would leave a desync nowhere to be recorded.

| Case | How it is stored |
| --- | --- |
| Browser traffic | A connection without a sequence, written [as it happens](proxy.md#recording) |
| A message changed by a rule | The send and the response hold what the target had. What the browser had is kept beside, on the request or the response |
| A WebSocket | The handshake is an exchange; its messages hang from the connection, with a direction and a time |
| A response nobody asked for | An exchange without a request |
| Bytes after the last response expected | On the connection, and read with the last exchange answered before them |
| A refused request | An exchange without a send, with its bytes and the reason |
| A replay | A link to the exchange it replays, on the sequence and on its exchanges |
| A message of HTTP/2 | Its [listing](http2.md#a-message), on a `send` for each stream of a sequence and on the request itself for the browser: the frames mix the streams, and their blocks need all those before. `exchange.protocol` says it, and `exchange.stream` and `exchange.reset` go with it. What was written byte for byte (`Send`, `Frames`) is kept as such |
| A send with [placeholders](identities.md#placeholders) | The bytes sent, and the template beside them |

The schema and its comments are in `internal/store/schema.go`. A send has its offset in the bytes of its connection, so that one request is found without reading the others.

## Recording a sequence

1. The whole plan is written, with the bytes of every send, before anything opens. Writing each send just before it leaves would put the disk between a barrier and the last byte of a race.
2. While it runs, what the engine observes goes to `journal`, without making it wait.
3. At the end, one change writes the facts and the readings, and removes the journal.

If the journal cannot be written, the sequence is stopped.

## After a crash

At the opening of a file, whatever has no end is completed from the journal, with the outcome `interrupted`. An exchange already there keeps its identifier.

| Case | What the record says |
| --- | --- |
| A send in the journal | It left |
| A send of a sequence that is not there | `written` is NULL: it may have left just before the crash. Its requests appear in the history, without a response |
| HTTP/2 | The journal has the parts of each stream, by lane, and the listings are made from them. A body that waited for the window and is not there did not leave |
| A message cut at 10 MB | Its size, and no hash: nothing tells what the end was. While it goes by, the size is noted every 4 MB |

## Full disk {#full-disk}

SQLite then undoes the whole transaction, not the change that had no room. The changes of a group are made again one by one, so a change may run twice: it starts from nothing each time.

The browser never waits for a disk that takes nothing. Its changes stay in memory, up to 64 MB, and are written once there is room. Past that, exchanges are counted and not kept, and a `gap` says when, how many, and why. Every search over that time says so, and so does the log of the daemon.

Results without room stay in memory, and the sequence reads as `unwritten`. They are tried again in the background, before the next sequence, and at the closing. Nothing is sent meanwhile, which bounds that memory. A closing that fails says which results it loses; the next opening completes them from the journal.

## Contracts

| Rule | Why |
| --- | --- |
| Facts are never updated once complete. Tags and notes live apart | A replay and a report cite them |
| A send is recorded before its first byte leaves | A crash must not leave traffic without a trace |
| If the record fails, the send does not happen | Same reason. The browser's traffic [goes on](#full-disk) |
| Method, host, path, status, and type are derived columns, rebuilt by a command | A better parser must be able to run on old projects |
| Bodies and sends are stored once, by SHA-256 of the bytes on the wire | The same bundle is downloaded a hundred times |
| A body is kept whole up to 10 MB, then cut. A cut body keeps its full size, its hash, and a flag | A comparison must not say that two cut bodies are equal |
| An identifier (`e412`) is per project and never reused | The agent and the owner quote it |

## SQLite

- Driver `modernc.org/sqlite`: no cgo, so one static binary.
- WAL mode, one writer goroutine that groups inserts, many readers.
- A change of format is a new entry of `migrations`, run in one transaction. Never edit one that was released. A file from a newer version, or from another program, is refused before SQLite opens it for writing.
- `synchronous` is FULL for what Voight sends, and NORMAL for the browser's traffic: its record survives a killed process, but a power cut may take the last instants. FULL costs close to a millisecond for each piece of a page on Linux.
- Text has no index. It would weigh more than the traffic, and a scan on several cores reads 10,000 pages of 90 KB in about two seconds. Filters on columns run first.
- With WAL, copying the main file alone loses the latest writes. An export uses `VACUUM INTO`.

## Secrets

The file holds them in clear: a replay needs them. Masking is done on the way out to the agent ([Identities](masking.md)), never in the store. The one exception is a copy.

| In a copy | Of the owner | Of an agent |
| --- | --- | --- |
| Traffic, values of identities | In clear: a replay needs them | [Blanked](masking.md#ways-out-that-write-a-file), then vacuumed twice so that no free page keeps one |
| Owner secret of the hooks | Removed | Removed |
| Callbacks received | There | There, blanked |

A change of an identity is in the history of the settings, with names only.

## Actor

Every exchange has one: `owner`, `proxy`, or `agent:<name>`. The transport sets it from the token used, never from a parameter, or the history could not be trusted. It gives no right. Changes of settings carry one too.

## Calls {#calls}

`call` has what each agent asked, for the owner to follow it: `service.Follow` writes a row when a call starts, and completes it at its end. A sequence has the identifier of its call, so what a call sent is found even when it failed. The operation keeps the project of its call (`Service.use`): in another one, this identifier is that of another call.

| Rule | Why |
| --- | --- |
| The owner's calls are not kept | The interface makes several at each change |
| A call goes on when its row cannot be written | A full disk must not keep an agent from reading. What it sends has its own record |
| `asked` is one line, made by `Asks` of the request. It has names and no value of an identity | The settings have the values, and this text is only there to be read |
| A value that is too long is described, never cut | Half a secret would not be recognized by the mask |
| Opening a project is not followed | It waits for the calls of the current one, and would wait for itself |

A call that ran when the process died is closed at the opening, with an error.

## Sitemap {#sitemap}

A view over exchanges, computed on demand. The only stored part is the owner's corrections: split or merge.

A path segment becomes a parameter when:

| Rule | Example |
| --- | --- |
| Its shape is an identifier: digits, UUID, ULID, long hexadecimal | `/users/12` |
| Or many values were seen at that place, with the same method, status, and type | `/blog/my-first-post` |

The second rule needs a threshold, to be set on real traffic. A literal seen next to identifiers (`/users/me`) stays a route of its own. Prefer splitting too much to merging too much: a merged route looks tested when one of its members never was.

Coverage counts replays per parameter and identity. A parameter counts as tried when its value differs from the original's. The output says "tried", never "safe".
