# Addresses in scripts

What [the links of a page](links.md) take from its scripts, or from a JavaScript file (`internal/service/script.go`).

A script is searched, not understood: `readScript` keeps the texts that look like an address, by their form and by the call around them. They are a list apart, only likely. A folder, a name and a query with a value is an address without any call (`queried`).

| Case | What is done |
| --- | --- |
| `A.post("/login")`, `x.open("PUT", ...)`, `fetch(url, {method})`, `{type:"POST",url:...}` | The method is given. Without a call, there is none, and any method counts as requested. An address put in a variable takes that of the first close call that has it (`laterMethod`): `var e = B + "/x"; go.post(e)` |
| `base + "/users/" + id + "/orders?all=" + x` | `.../users/.../orders?all=...`: the dots are what the script adds. The parts are read to the end of the sum, or of its `concat` (`chain`) |
| `HOST + API + "users/"`, where both hold a text with a slash | They are put in front, from the last one to the first that is not known (`lead`). A name with two texts is not known, since a minified script uses the same names again. One that is given anything else elsewhere is not seen: the start may be wrong |
| The start is not known, or the address is relative | A route that ends the same is enough |
| `` `/a/${b.join("&")}/c` `` | An expression with a quote or a brace is written as dots (`templateAt`) |
| `new Worker("x.js")`, `importScripts`, `serviceWorker.register` | A name without a folder counts too. `import()` does not: a bundle has hundreds |
| `window.open(...)`, `location = ...`, `location.assign(...)` | A call too, a `GET` (`opens`) |
| A value stands for a segment | Only a parameter of a route takes it, so a route seen once may still read `NEVER` |
| `'<a href="/x?id=' + id` | A text ends at any quote. The parts between two strings are tried too, since a quote in a regular expression would shift all that follows |
| `./module`, `/usr/share/...`, `text/css`, `LAYERS/ADD`, XML namespaces | Left out: in a large bundle, most texts with a slash are one of these. `./` is kept for a call, a file of a server, a data file with a value in its name (`"./data/" + day + ".csv"`), and any file in an attribute such as `onclick`, which names no module |

## An address in two parts

Many programs have one address and do something else for each value of a parameter: `PAGE + "&c=list"` (`added.go`). The route is then known, and says nothing.

- The variable is that of the page, or, in `sitemap --named`, that of a page that has the script. One with two addresses is not known.
- The address is compared by its values, with the queries and the forms of the last requests of the route (`closest`): `e12 NEVER WITH c=list`. A replay is compared by its query only.
- When the variable is not known, the query is listed as `...&c=list`, and only when it starts an argument of a call. The other ones are most often the fields of one form, added one by one.

What the call sends is not read. A syntax tree gives it, at the cost of seconds and gigabytes on a large bundle: for that, save the body with `--body --out` and give it to a tool made for it.
