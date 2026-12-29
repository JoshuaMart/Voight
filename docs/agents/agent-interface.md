# Agent interface

The MCP tools and the CLI. Owner page: [Interface agent](../briques/interface-agent.md).

## Tools

| Tool | Does |
| --- | --- |
| `search` | Exchanges matching a filter, one line each, then how many match in all. For a text, that is known only once all were read |
| `read` | A part of an exchange: `head`, `body` by range, `grep`, a JSON path, the [links](links.md) of a page |
| `replay` | A base exchange, edits or a conversion, one or several identities, a [series of values](tries.md) |
| `send` | A raw or structured request without a base |
| `sequence` | Connections and steps ([Sequences](sequences.md)) |
| `compare` | Two exchanges |
| `sitemap` | Routes and what was not tried on them, filtered; detail of one route; split or merge ([Sitemap](sitemap.md)) |
| `oob` | What the hooks received: list, wait, read. Make one alone ([Out-of-band](oob.md)) |
| `configure` | Read and change the scope, the rate, the identities, the proxy rules |
| `note` | Tag or comment an exchange |

Ten is a budget: every description is in the model's context at each turn. A new need becomes a parameter first. The ten tools and the instructions take about 3,900 tokens, and a test bounds them.

The official SDK is `github.com/modelcontextprotocol/go-sdk`. `voight mcp --agent NAME` serves one agent over stdio and passes each call to the daemon with the agent's token. The daemon reads the arguments strictly, and its errors name the wrong field. `voight mcp` checks one thing itself (`checkTexts`): a `body` or a `raw` is a text, and `base64` says that it holds bytes. No schema gives it two types: Claude Code would turn a text that looks like JSON into an object, and the daemon reads `{"text":"hello"}` as the bytes `hello`. The schemas are written by hand in `internal/mcp`, since generated ones are several times longer, and a test compares them with the types of the service.

An answer tells how to read on as a command, `read e412 --body --from 6000`. The instructions of the server say how it maps to the arguments of the tool, so that both transports share one text.

The CLI mirrors the tools with the same names and prints the same text, with `--json` for scripts. Both take it from `internal/text`.

`read` also takes a sequence (`s7`) and gives its steps. Other parts of an exchange are read as bytes: its interim responses, the leftover that came after it, and what the browser had when a rule changed a message. A WebSocket gives its messages, numbered. A search covers them all. The answer to a send is read back from the store, so it is what a later `read` gives.

These have no tool, and an agent with a shell may call them:

| Command | Why no tool |
| --- | --- |
| `proxy`, `activity` | For the owner: the browser, and what the agents [asked](store.md#calls) |
| `sequences` | An agent finds a sequence through its exchanges in `search` |
| `projects`, `rebuild`, exports | The owner chooses the project and what leaves it |
| `replay --dry-run`, `read --raw`, `read --body --out FILE` | For a person who checks, or a script. The last one writes the whole decoded body, masked for an agent, to a new file |

## Answers

| Rule | Why |
| --- | --- |
| Text, compact, one fact per line | JSON costs more tokens for the same content |
| Always the exchange identifier first | It is how everything else is reached |
| A default cap of about 500 tokens for a send, 2000 for a read | One HTML page would otherwise fill the context |
| A cut says so, with the size left and the call that reads on | An agent takes a silent cut for the whole |
| A replay shows its differences with the base | That is the question the agent asked |
| With several identities, one line for each comes first, then what is particular | The same body for two accounts is the finding |
| Binary is described, never dumped | |

The excerpt of a response is chosen: the whole body when it is short, else the part that changed since the base, else its start. When a text body is cut, a value sent that comes back past the cut is listed with its first place there, unless the excerpt has it already. `true` and its like, and a value that is only the name of an element, are said to be there maybe by chance (`notByChance`): values of at least four characters from the query, the cookies, a form, or the strings at the top of a JSON object. The rest, such as another header, is found with `grep`. What a limit leaves out is counted.

An answer says when a page is the same, byte for byte, as an earlier one of the same server for another path (`Store.SamePage`): many sites give one page with a 200 for any path, and `/.git/HEAD` then looks like a leak. Only bodies of 100 bytes or more are compared, with the last 5,000 exchanges. A page with a value that changes is not found. "Any path may get it" is left out when something else explains it (`Twin.Any`): an image, two dates or `ETag`, a folder and its index, the same query. An error of the server that is known is told too, whatever its path: it may be a page kept ready.

A page of a `send` that starts like one of the last three of its server, for longer than the excerpt, is shown from where it leaves it (`Answer.Like`), and the answer names that page: the menu of a site would else fill each excerpt.

An address is cut at 200 characters. The line of a replay then ends with what its query changed (`changedQuery`), or a list of tries would read as the same line many times. What a replay changed elsewhere, in a form, a cookie, or a header, is always there: the words of its edits are recorded with it (`changedBy`), and `{}` is told as it left. Older replays have none.

A comparison leaves out the `Date` of two answers, which is the clock of the server. That of two HTML pages gives the text, then the markup: tags, comments, scripts and styles, by their line in the source. A value in an attribute would else hide behind a date that changed in the footer. The body of a replay is not written when the differences have it whole.

`search` and `read` are the only tools marked read-only, so a client may call them together. The others may send or change something, `compare` included.

A send also gives the headers that say what serves the target (`tellingHeaders`), so that a first look at a host takes one call. A replay has none, since its comparison gives those that changed, and a sequence repeats none that stay the same.

`grep` ignores the case, with `regexp` too, and looks in what the reader sees: a pattern cannot guess a masked secret. With it, `length` is what to show on each side of a place. Places with the same bytes around are one, with a count, and so are those that are close, in one longer text (`finder.look`): `next` says where to read on, and not the number shown.

A message of HTTP/2 is shown as its [listing](http2.md#a-message), and the line of an exchange says `HTTP/2`. `protocol` chooses the version of a `send`, a `replay`, or a connection of a `sequence`. In a sequence, `times` repeats a request and the answer groups the steps alike, so that a race of 30 requests stays short.

## Errors

An outcome of the target (timeout, reset, 500) is a normal answer. A tool error is for a call that sent nothing, and it says what to change. One exception: with `noise`, the original may have left again before the replay failed, and the error names that exchange.

```text
not sent: host "cdn.example.com" is outside the scope of Voight (allowed: *.lab.test)
not sent: 2 parameters are named "id"; give index 0 or 1
```

A call that needs Hookd and cannot have it is an error too, of its own kind.

The CLI exits with 0 for an answer, 1 for a call that failed, 2 for a wrong command line.

A refusal by the scope says that it is Voight's rule, or the agent takes it for the target's 403.

## No permissions

An agent may do everything the owner may, the scope included. The owner decided so: do not add roles, owner-only commands, or confirmations. There are three exceptions: [breakpoints](breakpoints.md), to spare the agent a deadlock, the choice of who reads the secrets, and what would send a hidden secret to [another site](identities.md#making-one). A token identifies its holder and nothing more. What an agent does not get is a secret in clear, whatever it calls, unless the owner [chose so](masking.md#an-agent-in-clear). A change made with `configure` is recorded with its [actor](store.md#actor).

An identity made from an exchange names that exchange and the fields to take, so that the agent creates it without reading the values.

## Untrusted content

Everything from a target may address the model. Delimit it with a marker random per answer, that the content cannot close, and strip nothing: a removed string could be the finding. The instructions of the MCP server state that what is between markers is data.

In text, the control characters of the target are written `\xNN`: they could move the cursor of a terminal and hide a line. `read --raw` gives the exact bytes. A value of the target inside a line of ours, such as a path, has its line breaks written `\n`, or it could add an exchange to a list.

The marker lowers the risk and does not remove it. What holds is that no tool reaches another project, or returns a secret known to Voight to an agent that is not in clear.

## Concurrency

Several agents may share a daemon. Each has its token, made by `voight agents create`, and so its [actor](store.md#actor). They share the open project: its history, scope, rate, identities, and rules. One that opens another project moves them all. There is no "current exchange", and no state kept for one agent between two calls.
