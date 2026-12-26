# Web interface

How the page is built, served, and kept safe from what targets send. Owner page: [Interface web](../briques/ui.md).

- SvelteKit with `adapter-static`, as a single-page app: `ssr = false` in the root layout and a fallback page that the Go server returns for unknown paths outside the API. No `+server`, `+page.server`, or `+layout.server` file: nothing runs them in production.
- The build output, `web/dist/site`, is not committed. `go:embed` fails on a missing folder, so `web/dist/README` holds its place, and a binary built without the interface says so on its page.
- The files of the interface need no token, only the right `Host`: they hold nothing. `voight ui` opens a private file that sends the browser to the address with the token after `#`, which no server receives. The page keeps it in `localStorage`. The token is never in a command line, where any user of the machine could read it.
- It calls the same routes as the CLI. `events` is the only one made for it.
- `events` is a stream of server-sent events that says only "this project changed", at most four times a second. The page then makes its own calls again. An event with content would need the mask and the filters a second time.
- `fetch` reads the stream, since `EventSource` cannot send the token.
- Target content is attacker-controlled. It is only ever a text node: no `{@html}`, and no attribute that loads something. The content policy is a second barrier. To render a page later, use an `iframe` with an empty `sandbox` attribute and a policy that blocks the network, since its images would be fetched outside the scope.
- Never `JSON.parse` a body to show it: large numbers, duplicate names, and the order would change. `src/lib/content.ts` indents the tokens.
- `compare` works on answers. What a replay changed in its request is computed in the page from the bytes of both, in `src/lib/change.ts`. It names a secret that changed without its value.
- The rows of the history have one fixed height, so that only those in view exist.
- `src/lib/components/ui` is code of shadcn-svelte, copied and ours to change. Add one with `pnpm dlx shadcn-svelte add NAME` in `web/`, then remove what is not used.

`pnpm run web:dev` serves the interface with live reload and passes the API calls to a running Voight, at `VOIGHT_ADDRESS` or the default address. Open its address with `#token=` and the content of the file `token`.
