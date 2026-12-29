# For coding agents

How to build Voight. The owner's pages, in French, say what each brick does and why. The pages here hold what is easy to get wrong: contracts, ordering, pitfalls. Read only the page of the area you change.

| Area | Page | Covers |
| --- | --- | --- |
| Base | [Structure](structure.md) | Packages, who may import whom, the local API |
| Engine | [Wire format](wire.md) | Bytes as the source of truth, why not `net/http`, parsing, notices |
| | [Sequences](sequences.md) | Steps, timing, reading, pairing responses, proving a desync |
| | [HTTP/2](http2.md) | Malformed frames, the single-packet attack in Go |
| | [Scope](scope.md) | The optional host filter, what it must not check, dialing, rate |
| Service | [Proxy](proxy.md) | TLS interception, protocol choice, streaming, rules |
| | [HTTP/2 through the proxy](http2-proxy.md) | Streams, limits, resets, the end of a connection |
| | [Breakpoints](breakpoints.md) | Holding a request of the browser, what ends the wait |
| | [Store](store.md) | What is recorded, what is derived |
| | [Sitemap](sitemap.md) | Grouping paths into routes, what counts as tried, masking a template |
| | [Conversions](conversions.md) | Structured edits and body conversions, what each loses |
| | [Series of values](tries.md) | Trying values one at a time, grouping the answers, where a series ends |
| | [Links of a page](links.md) | Reading a page, what nobody requested yet |
| | [Addresses in scripts](scripts.md) | What is taken from JavaScript, and what is left out |
| | [Identities](identities.md) | Replaying as an account, placeholders |
| | [Masking](masking.md) | What an agent reads in place of a secret, everywhere |
| | [Out-of-band](oob.md) | Hookd, linking a callback to a request |
| | [Agent interface](agent-interface.md) | Tools, answer format, untrusted content |
| Interface | [Web interface](web.md) | How it is built and served, its token, live updates, content of targets |
| Quality | [Testing](testing.md) | What must be proven, and how |

## Read the status first

[Roadmap](../roadmap.md) says what is built. These pages are the spec: a page about a milestone not started describes the target. When the code and a page disagree on something built, find out which is wrong and fix it in the same commit.

[Decisions](../decisions.md) is binding. A question it does not answer goes in [À trancher](../a-trancher.md) with a proposal: ask the owner before you code it.

## Where a fact goes

| Fact | Page |
| --- | --- |
| What a brick does, its settings, its guardrails | `docs/briques/` |
| A choice settled by the owner | `docs/decisions.md` |
| An open question | `docs/a-trancher.md` |
| Where a milestone stands | `docs/roadmap.md` |
| A contract, a pitfall, a non-obvious reason | `docs/agents/` |
| A field, a column, a flag, a route | The code only |

## Words

The French terms of [Architecture](../architecture.md#vocabulaire) map to these names in code: projet `Project`, envoi `Send`, requête `Request`, réponse `Response`, échange `Exchange`, séquence `Sequence`, auteur `Actor`. Use no synonym (no "flow", "request log", "session").
