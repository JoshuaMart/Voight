# Web interface

How the page is built, served, and kept safe from what targets send. Owner page: [Interface web](../briques/ui.md).

- SvelteKit with `adapter-static`, as a single-page app: `ssr = false` in the root layout and a fallback page that the Go server returns for unknown paths outside the API. No `+server`, `+page.server`, or `+layout.server` file: nothing runs them in production.
- The build output, `web/dist/site`, is not committed. `go:embed` fails on a missing folder, so `web/dist/README` holds its place, and a binary built without the interface says so on its page.
- The files of the interface need no token, only the right `Host`: they hold nothing. `voight ui` opens a private file that sends the browser to the address with the token after `#`, which no server receives. The page keeps it in `localStorage`. The token is never in a command line, where any user of the machine could read it.
- It calls the same routes as the CLI. `events`, `hold` and `release` are the only ones made for it.
- `events` is a stream of server-sent events that says only "this project changed", at most four times a second. The page then makes its own calls again. An event with content would need the mask and the filters a second time.
- A hidden page drops `events` and takes it again once seen: a browser opens six connections to one address for all its tabs, and streams that never end would use them up.
- `src/lib/project.svelte.ts` holds that stream, the scope and the accounts. Each project numbers its exchanges from 1, so a store says there what it forgets (`onOpen`), and a page what it leaves (`onLeave`). A test fails for a store that does neither that nor compare the name of the project.
- An event gives new objects for what did not change, so what costs a call depends on values: see `Side` and `Differences`.
- `hold` is a stream too, and has content: only the owner gets it. The page ends it on `pagehide`, since a browser may keep a page and its connections for the back button. See [Breakpoints](breakpoints.md).
- `fetch` reads both streams, since `EventSource` cannot send the token.
- `activity` is asked again at each event, for the state of the agents, and for the calls of one while its page is open. A callback stands at its own time, so the two lists are merged in `src/lib/activity.svelte.ts`. Several calls may run at once.
- The rows of an agent wrap, since a note or a refusal is read whole. The view keeps to a page of calls, and reads on when scrolled.
- The list of sequences leaves out those of one request and one read on one connection: every plain send is one (`Store.Played`). The page of a sequence takes any of them.
- All the bars of a sequence share one axis, from its start. With several connections, the answers come first and together, since a race is read by comparing them (`src/lib/sequence.ts`). The bar of a request goes to its last byte, so one held until a release is long.
- The steps and the answers of a running sequence are recorded at its end, and shown then.
- The page of a route has the identifier of any of its exchanges, and the list finds its row by the example of both answers. An event makes the list read again at most every 1.5 seconds, and never while an answer is on its way: it is computed over the whole history (`src/lib/sitemap.svelte.ts`). What was asked stays from one screen to the other, until the project changes.
- The settings page asks `configure` and `proxy` again every 3 seconds: a host out of the scope changes nothing in the project, so no event tells it. It asks `oob` only once, since that reads the Hookd server.
- `configure` replaces a whole list. A field therefore says when its value changed since it was entered, and the page drops an answer that left before its own last change (`src/lib/settings.svelte.ts`).
- Each project numbers its rules from 1, so `Settings.change` refuses what was typed for another one.
- To change a rule is to remove it and add another in one call, all or none.
- `takable` in `src/lib/settings.ts` only guesses which parts of an exchange sign it in, to tick them. The page sends their names, and the daemon takes the values from the exchange.
- Target content is attacker-controlled. It is only ever a text node: no `{@html}`, and no attribute that loads something. The content policy is a second barrier. To render a page later, use an `iframe` with an empty `sandbox` attribute and a policy that blocks the network, since its images would be fetched outside the scope.
- Never `JSON.parse` a body to show it: large numbers, duplicate names, and the order would change. `src/lib/content.ts` indents the tokens.
- `compare` works on answers. What a replay changed in its request is computed in the page from the bytes of both, in `src/lib/change.ts`. It compares values as they are written, those given twice by rank, and names a secret that changed without its value.
- The page never changes the bytes of a request itself: it asks `draft`, which has the rules of [Conversions](conversions.md). `src/lib/draft.ts` only chooses the edit.
- A tab of the repeater is an exchange with a list of edits, sent as edits: hooks are then renewed and an account can be applied. Once typed in the raw view, it is bytes, and an edit is folded into them at once.
- The changes of a tab go one after the other: each one starts from the result of the one before. After a refused one, the first send stops (`Tab.ready`): what would leave is not what was typed.
- A text area turns every line end into LF. `lineEnds` shows the unusual ones as `␊` and `␍`, and `fromLineEnds` reads them back. A request that would not come back the same cannot be typed: it stays in the structured view.
- The tabs are in `sessionStorage`, one entry per project. They hold cookies, which the token kept beside them gives too.
- A component of a tab keeps its tab in a constant: a field tells that it changed when it leaves the page, and the open tab is then another.
- The top of `src/app.css` says what each colour means. `--radius` is 0, so the `rounded-*` classes of shadcn-svelte do nothing. An open row has the class `chosen` in place of its hover class, which would win over it.
- The logo has three drawings: `Logo.svelte`, `docs/assets/logo.svg` with a ground for a light page, and `static/favicon.svg`, simpler, for 16 pixels.
- The address of the proxy is asked once for each `events` stream: it only changes with the daemon, which ends the stream.
- The rows of the history have one fixed height, so that only those in view exist.
- Effects do nothing in a test, whose code is made for a server. `// @vitest-environment effects` runs them, without a page: see `src/lib/split.svelte.test.ts`.
- `src/lib/components/ui` is code of shadcn-svelte, copied and ours to change. Add one with `pnpm dlx shadcn-svelte add NAME` in `web/`, then remove what is not used.

`pnpm run web:dev` serves the interface with live reload and passes the API calls to a running Voight, at `VOIGHT_ADDRESS` or the default address. Open its address with `#token=` and the content of the file `token`.
