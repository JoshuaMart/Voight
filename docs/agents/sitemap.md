# Sitemap

The routes of a target and what was tried on them. Owner page: [Sitemap](../briques/sitemap.md).

```mermaid
flowchart LR
  S[Exchanges in the store] -->|new ones, before each answer| X[Index in memory]
  F[Corrections, in the settings] --> V
  X --> V[View: routes and coverage]
  V -->|masked for an agent| A[API, CLI, tool, screen]
```

`internal/sitemap` groups and counts, without bytes nor database. `internal/service/surface.go` reads the exchanges for it, and `sitemap.go` and `mapped.go` beside it write the answers. Only the corrections are stored: a better rule then applies to old projects.

## Routes

A route is an origin, a method, and a template. It has no identifier of its own: any of its exchanges names it (`sitemap e412`), and still does after a correction or new traffic.

A segment becomes a parameter when:

| Rule | Example |
| --- | --- |
| Its shape is an identifier: digits, UUID, ULID, 16 hexadecimal digits or more. An extension stays | `/users/12`, `/invoices/12.pdf` |
| Or 40 values were seen at that place, with the same method, statuses, types, and rest of the path | `/blog/my-first-post` |

Prefer splitting too much to merging too much: a merged route looks tested when one of its members never was. Hence:

- A segment followed by an identifier names a collection, and is never a value. Nor is the last one of a path when another path goes on after it.
- A word seen next to identifiers (`/users/me`) stays a route.
- What a replay puts in place of an identifier is a value of it, whatever its shape: `/users/1'` is a test of `/users/{id}`. A word that a replay finds, answered with a 2xx, becomes a route.

### Why 40

Siblings counted at one place, with one method, status, and type:

| Names, to keep apart | Values, to group |
| --- | --- |
| 3 at most in the labs of `bench/` | 65 and 67 files with a hash in their name, in the site of this documentation |
| 17 pages in one folder of this documentation | |
| 17 calls in the API of Voight, all `POST` with a JSON answer | |

40 is between the two. The 25 hashed files of the web interface of Voight stay apart: that is the side to be wrong on, and `merge` groups them.

## Coverage

| Question | Answer |
| --- | --- |
| Compared with what | The first exchange of the chain of replays: a replay of a replay keeps the change of the one before |
| What counts | Another value at the place of the parameter, or a parameter that the original lacks |
| What does not | A removed parameter, the same value moved by a conversion, the authentication that `as` puts, and a header or a cookie: these are listed with the replays |
| A request without a base | A try of a named parameter when its value is not the first that the route had (`Route.compare`), counted apart as `sent`. Never one of the path: going from `/orders/1` to `/orders/2` may only be following links, and the access would look tested. The first value of a parameter is no try, since it may be the normal one |
| A request that did not leave | Nothing, only counted, under the filters on the host and the method. It has no route: a filter on the path or the type leaves the count out. After a crash, one that may not have left is not known to have |

A route that only tries made up, and that answered nothing but 404 or 405, is set apart (`Route.Probed`): a `DELETE` on an invoice, a guessed path. Else each guess would add to what is left to test. No number of the coverage has it but `probed`, no question lists it, and `--probed` does. A dead link of the target may be among them: `--named` tells it from a guess, see [Links](links.md#all-the-pages-of-a-host). A server may say it with a 200: a page that two paths got, and whose title says that nothing is there, counts as a 404 (`surface.look`). The same page alone is not enough, since one that asks to log in is the same for real routes. Such a route goes back among the others by itself once the browser asks for it or once something else answers, a 403 included. A try without an answer says nothing either way.

A route that only tries made up, and that got nothing more than a success without a body, is marked `EMPTY` (`Route.Empty`). Some servers answer so for any path, but so does a program that lacks a parameter: it stays in the list and in the coverage. A made-up name beside it tells which.

Styles, scripts, images and fonts are set apart too (`Route.Static`), by their extension and the type of every answer. A filter on the path or the type lists them. One with an identifier in its path, or a parameter that does not name a version, stays in the list: `/users/7.png` is a test of access. So does one that somebody replayed.

A route whose every answer redirects to one other host says which (`Route.Leads`), and the coverage counts them. It is a login, or a site that moved: nothing tells one from the other, so they stay in the list.

An array counts as one parameter, `items[].id`. The output says "tried", never "safe".

An exchange belongs to the identities whose values its bytes have, past ones included, whoever sent it (`surface.accounts`):

| Case | Answer |
| --- | --- |
| An identity has a session or a key, by its name, and ordinary cookies too | Only the first tells it: anybody may have the language of alice |
| It has none, but a value of 16 bytes or more | That value tells it |
| It has only short values | Any of them does, if no other identity has the same |
| Several identities have the value that tells them | All of them, unless it is a short one: nobody then |
| Something looks like a session, and no identity declares it | `undeclared`: declare it, and the whole history follows |
| A token against forged requests alone, or an empty session | `anonymous`: anybody gets the first, and the second is over |
| A cookie that measures an audience, by its name and the format of its value (`edit.Analytics`) | It says nothing, declared or not. Both have to match: a session taken for one would hide that nobody tried the route without an account |
| The identity was removed | Its requests are nobody's again |

A search `as` an identity goes by the same rule, and has the requests that did not leave too (`project.madeAs`). `sequence.sent_as` keeps what a replay was asked as. Only `anonymous` is used here: a cookie that stays may look like a session.

## Corrections

A setting `route N` each, so they have an actor and a history, and go with an export of the owner. The most precise one wins, then the last one. A correction removes those that it covers.

## Masking

An agent gets a template, not a path, so the [mask](masking.md) cannot work on the answer alone.

| Pitfall | What is done |
| --- | --- |
| A secret with a slash gives segments that no longer match | Each whole path of the route is masked, and a segment that a secret touches is shown as its label |
| A secret with `&` or `=` gives names of parameters | A name is shown only if the masked request still has it, else `(hidden)` |
| A filter on a path would confirm a guess | It works on the masked route |
| A correction has the segments one by one | The history of the settings leaves its path out for an agent, and an agent's export has no correction |

## Cost

On 100,000 exchanges of 143 routes, on a laptop: 1.1 s for the first answer, 0.2 s after new traffic, a few milliseconds when nothing changed, 60 MB in memory. The slowest of 800 sends during the first answer took 3.3 ms, against 2.1 ms alone. Measure again with `VOIGHT_TEST_EXCHANGES=100000 go test ./internal/service -run TestLargeSitemap -count=1 -v`.

All is read again when an identity gets a new value or goes away, since who made each request may change, and after `rebuild`.

A target chooses its paths, and one may have a hundred thousand segments: nothing here may write again, for each segment, what comes before it (`chain`).
