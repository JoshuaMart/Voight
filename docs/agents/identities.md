# Identities

Using an account's secrets without showing them. Owner page: [Identités](../briques/identites.md).

## Applying an identity

1. Remove the base request's authentication: the cookies and headers any identity of this host declares, and `Authorization`.
2. Add the identity's own, where the removed ones were.
3. Leave other cookies in place. A locale or a feature flag changes the response and would spoil a comparison.

Anonymous is step 1 alone. An identity carries the hosts it is valid for, and applying it to another host fails.

CSRF tokens are bound to a session: a replay as another account may fail for that reason and look like a working access control. When a removed or kept field has the shape of one, the answer says so.

## Placeholders

`{{bob.cookie}}` in a raw request is replaced just before sending.

| Point | Rule |
| --- | --- |
| Lengths | A raw request is not adjusted, so the agent's `Content-Length` counts the placeholder. The answer gives the real length and the notice. In a request that Voight writes or edits, the length counts the value |
| Record | The store holds the bytes sent. The template is kept beside them, for a replay with another identity |
| Unknown name | An error, nothing sent. Any other `{{...}}` leaves as it is, which template injection tests need, and the option `literal` sends all of them so |
| Replay | The recorded bytes were sent once as they are, names and labels included. Only what the edits or the raw bytes give is replaced |
| Host | The placeholder's identity must be valid for the connection's host, or an agent could send a secret elsewhere |
| Split | An offset of a `split` is one of the template, and follows the value. One inside a placeholder is an error |

`{{e412.cookie}}` takes the value from an exchange and follows the same rules: the host of the exchange must be exactly that of the connection. It serves an agent that needs an authenticated raw request before any identity exists.

| Written | Is |
| --- | --- |
| `{{e412.cookie}}`, `{{e412.set-cookie}}` | All the cookies, as `name=value; name=value` |
| `{{e412.cookie.session}}`, `{{e412.set-cookie.session}}` | The value of one |
| `{{e412.authorization}}`, `{{e412.proxy-authorization}}` | The whole header, its scheme included |

For the same reason, an agent's replay to another host is refused while the request still has a secret in it.

`{{oob}}` follows the same path ([Out-of-band](oob.md)).

## Masking

Every byte that goes to an agent passes one function, on the service's way out: tool answers, excerpts, diffs, errors, search results.

- Before any identity exists, the known values are those of `Cookie`, `Set-Cookie`, `Authorization`, and `Proxy-Authorization` in the project's exchanges, written `[secret:cookie.session]`: the name stays readable. This ships with the first agent tool, not with identities.
- An identity adds the values it declares. A token in another header or in a body is masked only then.
- Replace known values with `[secret:bob.cookie]`, in raw, URL-encoded, JSON-escaped, and base64 form. In base64, a value inside a longer text has three possible alignments. Escapes are undone up to four times over: JSON holds JSON, and a URL holds another one.
- Mask new values too: a `Set-Cookie` that renews a declared cookie, a login response read to create an identity.
- Search runs on real bytes, so a search for a guessed secret would confirm it. Refuse a match that falls inside a masked value.
- Masking shifts offsets. Those given to an agent refer to the masked text, and the read operation translates them.
- Values under 6 bytes are not masked: they would match everywhere.
- Two values of one name have two labels, `[secret:cookie.session]` and `[secret:cookie.session#2]`: an agent has to tell two sessions apart. The numbers hold while the daemon runs, and may change when it starts again.

### In the code

`internal/mask` holds the index: hashes of the values, in memory only. Before each answer to an agent, `readFor` teaches it what was recorded since the last one: the heads of the exchanges, and what the sequences send, whose exchanges are only there at the end. This costs about a second for the first answer on 100,000 exchanges, then nothing that shows.

| Rule | Why |
| --- | --- |
| Anyone but the owner reads through the mask | A new kind of actor is masked until someone decides otherwise |
| Mask a content before anything is cut or split from it | Half a secret matches nothing. This goes for an excerpt, a range, the fields of a query |
| In HTTP/2, learn from the fields and not from the listing (`secrets.head`) | A `cookie` may come in several fields, and a value may hold the line of another header |
| Each operation defers `show`, right after `useFor` | It masks every other string of the answer or of the error, so a new field is safe by default |
| `mask:"-"` marks a field that has words of Voight only | A cookie named after a status would otherwise hide the status |
| The host is not masked | The agent cannot work without it |

### Ways out that write a file

An agent may export, and gets a file without the secrets.

| File | What an agent gets |
| --- | --- |
| HAR | Labels in place of the secrets |
| Project | Asterisks, as many as the bytes they replace: offsets and lengths stay true. A compressed body that has a secret is emptied, and reads as not kept |
| Raw bytes | The bytes of the wire with labels, or the decoded body when chunks or compression hide the secret. A note says so |

The project is blanked in two passes over the copy, not over the project, which goes on meanwhile. The first learns from every body, as reading it would. The second blanks. What was cut in pieces, by the sends of a sequence or by the network, is joined first: a piece blanked alone would hide the match.

### What it does not stop

The target can transform a secret in a way this misses, and so can an agent that sends one to a page made to transform it. An agent with a shell under the owner's account can read the project file and the owner's token: only the tools, or the command line with `VOIGHT_AGENT`, are masked. Masking limits accidents, it is no boundary against a hostile target or agent.
