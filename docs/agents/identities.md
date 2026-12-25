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
| Lengths | A raw request is not adjusted, so the agent's `Content-Length` counts the placeholder. The answer gives the real length and the notice |
| Record | The store holds the bytes sent. The template is kept beside them, for a replay with another identity |
| Unknown name | An error, nothing sent. Otherwise `{{...}}` leaves as it is, which template injection tests need |
| Host | The placeholder's identity must be valid for the connection's host, or an agent could send a secret elsewhere |

`{{e412.cookie}}` takes the value from an exchange and follows the same rules, its host included. It serves an agent that needs an authenticated raw request before any identity exists.

`{{oob}}` follows the same path ([Out-of-band](oob.md)).

## Masking

Every byte that goes to an agent passes one function, on the service's way out: tool answers, excerpts, diffs, errors, search results.

- Before any identity exists, the known values are those of `Cookie`, `Set-Cookie`, `Authorization`, and `Proxy-Authorization` in the project's exchanges, written `[secret:cookie.session]`: the name stays readable. This ships with the first agent tool, not with identities.
- An identity adds the values it declares. A token in another header or in a body is masked only then.
- Replace known values with `[secret:bob.cookie]`, in raw, URL-encoded, JSON-escaped, and base64 form. In base64, a value inside a longer text has three possible alignments.
- Mask new values too: a `Set-Cookie` that renews a declared cookie, a login response read to create an identity.
- Search runs on real bytes, so a search for a guessed secret would confirm it. Refuse a match that falls inside a masked value.
- Masking shifts offsets. Those given to an agent refer to the masked text, and the read operation translates them.
- Values under 6 bytes are not masked: they would match everywhere.

The target can transform a secret in a way this misses. Masking limits accidents, it is no boundary against a hostile target.
