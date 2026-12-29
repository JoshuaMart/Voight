# Links of a page

Where a page, a script, an XML answer or a Markdown text leads, and what of it nobody requested. Owner page: [Sitemap](../briques/sitemap.md#ce-que-les-pages-citent).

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

The links to the host of the page come first, then those to other hosts in scope. Hosts out of scope are only counted, and so are images, styles, and fonts.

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
- Without `host`, only the hosts that have a request are listed. The others in scope are counted, or a wide scope would fill the answer.
- Nothing is kept between two calls. Past 15 seconds, what was not read is counted.

## Pitfalls

| Pitfall | What is done |
| --- | --- |
| Half a secret matches nothing | The whole body is masked before it is read. A label has `#`, `[` and `:`, which would end an address: a word takes its place while the address is resolved |
| `<base>` moves every link, but not a form without an action | That form goes to the page itself |
| A page may be broken, or huge | Tags are read without making a tree. The number of addresses is bounded, and what is left out is counted |
| Links in comments and in `<noscript>` | Both are read, and the first ones are marked |
| XML has addresses that are no links | Namespaces and schemas are left out. `href`, `xlink:href`, `src` and an element that is one address, such as `<loc>`, are read |
| Markdown is often sent as plain text | A `text/plain` is read as Markdown when its path ends with `.md` |

## Scripts

A script is searched, not understood: `readScript` keeps the texts that look like an address, by their form and by the call around them. They are a list apart, only likely. A folder, a name and a query with a value is an address without any call (`queried`).

| Case | What is done |
| --- | --- |
| `A.post("/login")`, `x.open("PUT", ...)`, `fetch(url, {method})`, `{type:"POST",url:...}` | The method is given. Without a call, there is none, and any method counts as requested |
| `base + "/users/" + id + "/orders?all=" + x` | `.../users/.../orders?all=...`: the dots are what the script adds. The parts are read to the end of the sum, or of its `concat` (`chain`) |
| `HOST + API + "users/"`, where both hold a text with a slash | They are put in front, from the last one to the first that is not known (`lead`). A name with two texts is not known, since a minified script uses the same names again. One that is given anything else elsewhere is not seen: the start may be wrong |
| The start is not known, or the address is relative | A route that ends the same is enough |
| A value stands for a segment | Only a parameter of a route takes it, so a route seen once may still read `NEVER` |
| `'<a href="/x?id=' + id` | A text ends at any quote. The parts between two strings are tried too, since a quote in a regular expression would shift all that follows |
| `./module`, `/usr/share/...`, `text/css`, `LAYERS/ADD`, XML namespaces | Left out: in a large bundle, most texts with a slash are one of these |

### An address in two parts

Many programs have one address and do something else for each value of a parameter: `PAGE + "&c=list"` (`added.go`). The route is then known, and says nothing.

- The variable is that of the page, or, in `sitemap --named`, that of a page that has the script. One with two addresses is not known.
- The address is compared by its values, with the queries and the forms of the last requests of the route (`closest`): `e12 NEVER WITH c=list`. A replay is compared by its query only.
- When the variable is not known, the query is listed as `...&c=list`, and only when it starts an argument of a call. The other ones are most often the fields of one form, added one by one.

What the call sends is not read. A syntax tree gives it, at the cost of seconds and gigabytes on a large bundle: for that, save the body with `--body --out` and give it to a tool made for it.

## Fields

The value of an option that is a path or a URL is a link too: a menu often goes somewhere through a script. Forms to the same place with the same fields are one, with their number.

A form shows the value that a browser would send: the selected option, the text of an area. An unchecked box is listed and marked. A field that names its form by `form="id"` is listed there. Fields outside a form come apart, with the `<meta>` tags that hold a token against forged requests.

`{{e412.field.NAME}}` puts such a value in a request: see [Identities](identities.md#placeholders). It leaves out what a browser would not send, comments included.
