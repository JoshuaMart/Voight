# Masking

What an agent reads in place of a secret. Owner page: [Identités](../briques/identites.md#ce-que-voit-l-agent).

Every byte that goes to an agent passes one function, on the service's way out: tool answers, excerpts, diffs, errors, search results.

- Before any identity exists, the known values are those of `Cookie`, `Set-Cookie`, `Authorization`, and `Proxy-Authorization` in the project's exchanges, written `[secret:cookie.session]`: the name stays readable. No identity is needed.
- An identity adds the values it declares. A token in another header or in a body is masked only then, in what was recorded before too. The name counts for anybody: a header of this name hides its value, whoever sent it, and so does a parameter when the value looks random (`looksRandom`).
- An identity gives its name to the label, `[secret:bob.cookie.session]`, even of a value known before. The first one that has a value names it.
- The owner secret of the hooks and the key of Hookd are secrets.
- Replace known values with their label, in raw, URL-encoded, JSON-escaped, and base64 form. In base64, a value inside a longer text has three possible alignments. Escapes are undone up to four times over: JSON holds JSON, and a URL holds another one.
- Mask new values too: a `Set-Cookie` that renews a declared cookie, a login response read to create an identity.
- Search runs on real bytes, so a search for a guessed secret would confirm it. Refuse a match that falls inside a masked value.
- Masking shifts offsets. Those given to an agent refer to the masked text, and those that it gives back are taken the same way.
- Values under 6 bytes are not masked: they would match everywhere.
- A cookie may hold a common word or a small number: `theme=default`, `uid=100002`. From 6 to 11 bytes, letters only or digits only, it is hidden in the lines of `Cookie` and `Set-Cookie` and nowhere else (`internal/mask/common.go`). Hidden everywhere, it would take away the identifier that a test of access control needs. It is a secret like the others when the name of the cookie is that of a session or a key, when an identity declares a cookie of that name, or when the same value is one elsewhere.
- A cookie without a name is hidden whole, but for a word such as `HttpOnly` sent alone (`attributes` in `mask.go`): hidden in every cookie, it would take away whether they are protected.
- Two values of one name have two labels, `[secret:cookie.session]` and `[secret:cookie.session#2]`: an agent has to tell two sessions apart. The numbers hold while the project stays open, and may change when it opens again. So does the name of an identity on a value that renewed its cookie.

## An agent in clear

The owner may let an agent read the secrets: `voight agents create NAME --clear`, or `unmask` and `mask` later. The word `clear` follows the token in the file of the agent, which is read when a call starts and again when it answers: the change needs no restart, and `mask` holds for the calls that run. An export that started in clear stays so. Its [reader](#in-the-code) has no index, like that of the owner: every way out follows, exports included. The two refusals that keep a secret on its site go with the mask: a replay to another host with a secret in it, and an identity for hosts of another site. It could copy the value anyway. A name such as `{{bob.cookie}}` stays bound to its hosts, for the owner too. It stays an agent for the rest: its calls are recorded, and it has no breakpoint.

The commands refuse this when `VOIGHT_AGENT` is set. That stops an accident, not an agent with a shell. `voight mcp` gives other instructions to such an agent, chosen when it starts.

## In the code

`internal/mask` holds the index: hashes of the values, in memory only. Before each answer to an agent, `readFor` teaches it what was recorded since the last one: the heads of the exchanges, and what the sequences send, whose exchanges are only there at the end. This costs about a second for the first answer on 100,000 exchanges, then nothing that shows.

| Rule | Why |
| --- | --- |
| Anyone but the owner and an agent in clear reads through the mask | A new kind of actor is masked until someone decides otherwise |
| Mask a content before anything is cut or split from it | Half a secret matches nothing. This goes for an excerpt, a range, the fields of a query |
| In HTTP/2, learn from the fields and not from the listing (`secrets.head`) | A `cookie` may come in several fields, and a value may hold the line of another header |
| An operation gets its reader from `enter`, which needs the results and gives `done`, to defer. It ends with `show` | The end cannot be forgotten, and `TestOperationsEnter` fails for an operation that gets the project another way. It masks every other string of the answer or of the error, so a new field is safe by default. It learns nothing: a text cut inside a label would teach a piece of it |
| The value of a header shown without its name goes through `Field` | A common word is hidden by the name on its line, which the text alone does not have |
| `mask:"-"` marks a field that has words of Voight only | A cookie named after a status would otherwise hide the status |
| The host is not masked | The agent cannot work without it |

## Ways out that write a file

An agent may export, and gets a file without the secrets.

| File | What an agent gets |
| --- | --- |
| HAR | Labels in place of the secrets |
| Project | Asterisks, as many as the bytes they replace: offsets and lengths stay true. All the values of the identities are, the short ones too. A compressed body that has a secret is emptied, and reads as not kept |
| Raw bytes | The bytes of the wire with labels, or the decoded body when chunks or compression hide the secret. A note says so |

The project is blanked in two passes over the copy, not over the project, which goes on meanwhile. The first learns from every body, as reading it would. The second blanks. What was cut in pieces, by the sends of a sequence or by the network, is joined first: a piece blanked alone would hide the match.

## What it does not stop

The target can transform a secret in a way this misses, and so can an agent that sends one to a page made to transform it. An agent with a shell under the owner's account can read the project file and the owner's token: only the tools, or the command line with `VOIGHT_AGENT`, are masked. Masking limits accidents, it is no boundary against a hostile target or agent.
