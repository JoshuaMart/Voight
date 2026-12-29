# Links of a page

Where a page, a script, a JSON or XML answer, or a Markdown text leads, and what of it nobody requested. Owner page: [Sitemap](../briques/sitemap.md#ce-que-les-pages-citent).

`read e412 --links`, or `"view":"links"`. `internal/service/page.go` reads the page, `script.go` the scripts, `linking.go` the rest, and `links.go` beside them says what each address is. Nothing is sent and nothing is stored: the body is read again at each call, in about 10 ms for a page and 70 ms for a script of 4.5 MB.

```mermaid
flowchart LR
  B[Decoded body] -->|masked| P[Tags, read one by one]
  P --> R[Addresses, resolved]
  B -->|masked| J[Texts of scripts]
  P -->|its own scripts| J
  J --> G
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

The links to the host of the page come first, then those to other hosts in scope. Hosts out of scope are only counted, and so are images, styles, and fonts, those of scripts and of `onclick` included.

An address on `localhost`, or on another machine that only the server reaches, is listed even out of scope (`inner`): it is often a route of the program itself, left by its author. What the history has of it is that of its path on the host of the page.

## All the pages of a host

`sitemap --named` reads the pages and scripts of the history again, and tells what they name and nobody requested (`named.go`). It answers "is there a program that I missed?" without reading each list.

| Kind, in this order | What it has |
| --- | --- |
| `form` | A form that nobody sent, or a `GET` one with a field that no request had |
| `program` | An address that a script puts together from a known variable, first. Then an address with a query, an identifier, or the name of what a server runs (`program`) |
| `gone` | A link whose route only answered 404: a guess would not be there. `NOT THERE` says it in the links of a page too |
| `text` | A text of a script, when no link has it |
| `files` | The rest, by folder and extension. Scripts first: nobody read them |

- The first exchange that names an address is given, and an address is told once.
- Replays are not read: a value that one sent may be in its page. Of a route, the last five addresses of each kind are, since the next ones name the same.
- An `http` link to what was requested in `https` counts as requested, on the usual ports.
- Without `host`, only the hosts that have a request are listed. The others in scope are counted, or a wide scope would fill the answer. Three programs of each are shown, those of scripts first: a test server often has the ones of the real one.
- A link such as `www.example.com`, without its `http://`, leads to the host of the page: it is told apart (`Mistaken`), and is no program.
- Nothing is kept between two calls. Past 15 seconds, what was not read is counted.

## Pitfalls

| Pitfall | What is done |
| --- | --- |
| Half a secret matches nothing | The whole body is masked before it is read. A label has `#`, `[` and `:`, which would end an address: a word takes its place while the address is resolved |
| `<base>` moves every link, but not a form without an action | That form goes to the page itself |
| A page may be broken, or huge | Tags are read without making a tree. The number of addresses is bounded, and what is left out is counted |
| Links in comments and in `<noscript>` | Both are read, and the first ones are marked |
| XML has addresses that are no links | Namespaces and schemas are left out. `href`, `xlink:href`, `src` and an element that is one address, such as `<loc>`, are read |
| JSON has texts of any kind | A whole URL and a path from the root are links, names of members included, as in the description of an API. One with a place for a value, `/users/{id}`, and a relative one with a name such as `url`, are only likely (`readJSON`) |
| Markdown is often sent as plain text | A `text/plain` is read as Markdown when its path ends with `.md` |

## Scripts

They are searched for texts that look like an address: see [Addresses in scripts](scripts.md).

## Fields

The value of an option that is a path or a URL is a link too: a menu often goes somewhere through a script. Forms to the same place with the same fields are one, with their number.

A form shows the value that a browser would send: the selected option, the text of an area. An unchecked box is listed and marked. A field that names its form by `form="id"` is listed there. Fields outside a form come apart, with the `<meta>` tags that hold a token against forged requests.

`{{e412.field.NAME}}` puts such a value in a request: see [Identities](identities.md#placeholders). It leaves out what a browser would not send, comments included.
