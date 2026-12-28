# Links of a page

Where an HTML response leads, and what of it nobody requested. Owner page: [Sitemap](../briques/sitemap.md#ce-que-les-pages-citent).

`read e412 --links`, or `"view":"links"`. `internal/service/page.go` reads the page, and `links.go` beside it says what each address is. Nothing is sent and nothing is stored: a page is read again at each call, in about 10 ms.

```mermaid
flowchart LR
  B[Decoded body] -->|masked| P[Tags, read one by one]
  P --> R[Addresses, resolved]
  R --> G[One line per path template]
  S[Sitemap] -->|route, methods, parameters| G
  G --> A[Never requested first]
```

## What the answer says

| Written | Means |
| --- | --- |
| `NEVER` | No request of the history has this route |
| `NEVER, only by POST` | The path was requested, with another method. A link counts as a `GET`, and a form as its own method |
| `e12 NEVER WITH sort` | `e12` is an example of the route, and no request of it had this parameter |
| `SECRET IN ITS PATH` | The address has a masked value there, so it cannot be compared |

An address is matched to the routes of the [sitemap](sitemap.md) by the most precise template that takes it (`View.Finder`), corrections included. The addresses of one template are one line. This says what was requested, never what was tested: the sitemap does.

The links to the host of the page come first, then those to other hosts in scope. Hosts out of scope are only counted, and so are images, styles, and fonts.

## Pitfalls

| Pitfall | What is done |
| --- | --- |
| Half a secret matches nothing | The whole body is masked before it is read. A label has `#`, `[` and `:`, which would end an address: a word takes its place while the address is resolved |
| `<base>` moves every link, but not a form without an action | That form goes to the page itself |
| A page may be broken, or huge | Tags are read without making a tree. The number of addresses is bounded, and what is left out is counted |
| Links in comments and in `<noscript>` | Both are read, and the first ones are marked |
| A relative text in a script goes by the page that runs it, which the script does not name | Scripts are not read. The answer says how many the page holds |

## Fields

A form shows the value that a browser would send: the selected option, the text of an area. An unchecked box is listed and marked. A field that names its form by `form="id"` is listed there. Fields outside a form come apart, with the `<meta>` tags that hold a token against forged requests.

`{{e412.field.NAME}}` puts such a value in a request: see [Identities](identities.md#placeholders). It leaves out what a browser would not send, comments included.
