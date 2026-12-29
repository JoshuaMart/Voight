# Conversions

Structured edits and body conversions. Owner page: [Repeater](../briques/repeater.md).

## Edits

An edit is a list of operations on a base exchange, applied in order: set, add, or remove on a query parameter, a header, a cookie, a form field, a JSON path, or the whole body. The method and the path are only set.

| Rule | Why |
| --- | --- |
| Patch the bytes, do not rebuild the request | [Wire format](wire.md#bytes-first) |
| `set` on a name present several times fails and asks for an index | Guessing which `id` to change makes a parameter pollution test meaningless |
| A JSON edit replaces the value's bytes in place | Decoding then encoding loses key order, duplicate keys, spacing, and integers above 2^53 |
| A value is encoded for its place, that of a [name](identities.md#placeholders) included, with an option to send it as given | `'` or `%00` must be possible unencoded. In JSON, the bytes of `base64` are a string, whose quotes and control characters alone are escaped |
| An operation that matches nothing is an error | A silent no-op makes the agent believe the target ignored its change |
| The lengths follow the body, unless an edit names them. Those edits run last | A wrong length would hide a part of the body from the other edits |
| A chunked body that changes becomes one chunk. No edit changes a compressed one: give the raw bytes | There is no neutral way to compress again |

`find` keeps a change to one text of a path, a header, or a body. In a header it replaces every place, elsewhere it asks which one. For an agent it never matches inside a secret, and the error is the same whether the guess was right or not.

A JSON path may start with `$`, as in `$.user`. `$where` is a name.

`draft` returns the request of a replay without sending or recording it. The names of secrets stay names. An agent's fields are read in the masked request: a secret cut in several would be found in none.

`Edit` in `internal/edit` has every field. A replay takes edits or raw bytes, never both. It starts from the request the target had, after the rules of the proxy.

## Between methods

| From, to | Rule |
| --- | --- |
| GET to POST | The query moves to a form body, keeping its order and its encoding. The path keeps no `?`. `Content-Type` and `Content-Length` are added ([lengths](wire.md#lengths)) |
| POST to GET | Fields are appended to the existing query, with their encoding. Blanks, line breaks, control characters, and `#` would end the URL: they are encoded, and reported. `Content-Type`, `Content-Length`, and `Transfer-Encoding` are removed |

## Between versions

A replay keeps the version of the original. The other one is asked for with `protocol`, and applies after the edits (`internal/edit/version.go`).

| From, to | Rule | Reported |
| --- | --- | --- |
| HTTP/1.1 to HTTP/2 | Names in lower case, `Host` becomes `:authority`, chunks are undone, the headers of the connection are left out | Yes, except `Host` |
| HTTP/2 to HTTP/1.1 | Pseudo-headers make the request line and `Host`, `cookie` fields are joined, trailers are left out. A line break in a value makes a line | Yes, except the first |
| A body whose end is not clear in HTTP/1.1 | An error: it is the test, and HTTP/2 cannot say it | |

An edit works on a [listing](http2.md#a-message) with the same names. `Host` is `:authority` there, and an added header is written in lower case unless it is `raw`.

## Between bodies

Every body is read into an ordered list of (path, value, type), then written.

| Case | Rule | Reported |
| --- | --- | --- |
| Form to JSON | Every value stays a string. An option turns numbers and booleans into their JSON type | No |
| Repeated field to JSON | An array | Yes |
| `a[b]=1` or `a.b=1` to JSON | A literal key by default, an object with the option for nested names | Yes |
| JSON object or array to form | `a[b]=1`, `a[]=1` by default; `a.b=1` as an option | Yes |
| JSON `null` to form | An empty value | Yes |
| JSON to XML | A root element `root`, repeated elements for an array, no attribute | Yes |
| XML to anything | Attributes become `@name`; comments and entities are dropped | Yes |
| Multipart file to JSON or XML | Its content as a string, base64 when it is not UTF-8 or, in XML, has a control character that XML forbids; the file name is dropped | Yes |
| Multipart file to form | Its content, encoded; the file name is dropped | Yes |
| Any body to multipart | A random boundary, absent from the body | No |
| Form to multipart, and back | The same fields, in their order, with their names and those that come twice | No |
| Body that does not parse | An error with the offset; the request is not sent | |

An XML element with both a text and children keeps the text as `#text`. A name that XML does not allow has its other characters replaced by `_`, and is reported. A name that cannot be read as a path, such as `a[b`, stays a literal key.

"Reported" is a list of losses in the answer, each with the field and what happened to it. Never expand an XML entity while reading: the body may be the agent's own XXE payload.

## Comparing

1. Status, headers, size, time.
2. For JSON, the paths added, removed, or changed. For HTML, the text, or the tags when only they differ. Otherwise lines, unless nothing is common. A line of more than 500 bytes, as in a script that a tool made small, is cut after each `;`, `,`, `{` and `}`, and its parts are compared as lines are: `line 1, byte 3247000`. What changes by itself then hides its part, not the line. An agent's text and lines are compared once masked.
3. Noise is what differs between two sends of the original. It is masked only when the second send was asked for, and the answer says what was masked. Never guess noise by name: a field called `token` can be the finding.

| Noise | Rule |
| --- | --- |
| A JSON value | Covers its path and what is under it, never its parent: a document replaced by `null` is not the time that it had |
| A line | Covers itself, not the lines beside it |
| A value or a line that changes each time | Does not explain that it is gone, or that another one came |
| Reading on | `noise_from` names the second send that the first answer made. Another send would give another list |

Values are compared in clear and shown masked. A secret is looked for in the whole body: when it covers several JSON values, such as a cookie that holds a document, the object that has them is one difference. Two arrays are aligned on their equal ends, so that one more item is one difference.

Time is one sample. The answer shows it and draws no conclusion.
