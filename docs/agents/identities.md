# Identities

Using an account's secrets without showing them. Owner page: [Identités](../briques/identites.md).

## Applying an identity

1. Remove the base request's authentication: the cookies, headers, and tokens any identity of this host declares, and `Authorization`. A session that nobody declared stays, and the answer warns of it.
2. Add the identity's own, where the removed ones were. A token takes the place of the parameter of its name, in the query, a form, or a JSON body, and is not added where there is none.
3. Leave the rest in place. A locale or a feature flag changes the response and would spoil a comparison.
4. Apply the edits.

Anonymous is steps 1, 3, and 4: a declared token goes too. All the identities of a call are checked before the first request leaves, and one that then fails does not hide the others.

Voight writes names in the request, not values, with a mark made for the call (`edit.NewMark`): text of the original that looks like a name stays text.

The answer says what was removed and added, and warns:

| Warning | Why |
| --- | --- |
| A field kept has the name of a session or a key | Nobody declared it: the request may still be that of the first account |
| A field has the shape of a CSRF token | It is bound to a session: a refusal may come from it and look like a working access control |
| A 401, a redirection to a sign-in, the cookie removed | The session may be over. It is not renewed |
| The response sets a new value for a declared cookie | The identity keeps the old one |
| The same values as the original | The replay compares an account with itself |

## Making one

`configure` takes the fields of an exchange by name, so that nobody reads a value: `sourceValue` has the forms. What is given replaces what has the same name.

An identity carries the hosts it is valid for, that of the exchange by default. For an agent that is not [in clear](masking.md#an-agent-in-clear) they stay on the site of the exchange, which is the domain registered (`siteOf`), or a name would be a way to send a secret elsewhere. An empty value is refused.

A credential replaced or removed keeps its row: its value stays masked.

## Placeholders

`{{bob.cookie}}` in a request is replaced just before sending.

| Point | Rule |
| --- | --- |
| Lengths | A raw request is not adjusted, so the agent's `Content-Length` counts the placeholder. The answer gives the real length and the notice. In a request that Voight writes or edits, the length counts the value |
| Record | The store holds the bytes sent. The template is kept beside them, to say which names were replaced. Raw frames of HTTP/2 have none |
| Encoding | A value goes in as it is, except in an edit of the query, of a form, or of JSON, where it is encoded like the rest of the edit |
| Unknown name | An error, nothing sent. Any other `{{...}}` leaves as it is, which template injection tests need, and the option `literal` sends all of them so |
| Replay | The recorded bytes were sent once as they are, names and labels included. Only what the edits or the raw bytes give is replaced, and the names of hooks that a [refusal](oob.md#one-hook-for-each-place) kept |
| Host | The placeholder's identity must be valid for the connection's host, or an agent could send a secret elsewhere |
| Split | An offset of a `split` is one of the template, and follows the value. One inside a placeholder is an error |

`{{e412.cookie}}` takes the value from an exchange and follows the same rules: the host of the exchange must be exactly that of the connection. It serves an agent that needs an authenticated raw request before any identity exists.

| Written | Is |
| --- | --- |
| `{{e412.cookie}}`, `{{e412.set-cookie}}` | All the cookies, as `name=value; name=value` |
| `{{e412.cookie.session}}`, `{{e412.set-cookie.session}}` | The value of one |
| `{{e412.authorization}}`, `{{e412.proxy-authorization}}` | The whole header, its scheme included |
| `{{e412.header.X-Key}}` | Any header of the request |
| `{{e412.field.csrf}}` | A field of the page in the response of `e412`: an input, a select, a text area, or a `<meta>` tag. An error when several of this name have other values |
| `{{bob.token.csrf}}` | A token, for an identity only |

A token against forged requests stays readable in a page until an identity declares its name. Every later page then hides it, and `{{bob.token.csrf}}` is still the first value: `{{e500.field.csrf}}` gives that of the last page.

For the same reason, the replay to another host of an agent that is not in clear is refused while the request still has a secret in it, its body read without its chunks and its compression.

What an identity declares is hidden from an agent wherever it appears: see [Masking](masking.md).
