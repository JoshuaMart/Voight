# Voight

An offensive HTTP proxy built for an LLM first: raw request engine, live proxy, history, repeater, web interface. One Go binary, and an engine other Go projects import. The documentation is the spec: [docs/README.md](docs/README.md) (French, for the owner), [docs/agents/README.md](docs/agents/README.md) (English, for you).

## Before a change

1. Read the brick's page in `docs/briques/`, then its page in `docs/agents/`.
2. `docs/decisions.md` is binding. When a request conflicts with it, or touches an open question of `docs/a-trancher.md`, ask the owner, then record the answer there.
3. `docs/roadmap.md` says what exists. Everything else describes the target.
4. Update the docs in the same commit as the code they describe.

## Rules

- Send traffic only to targets the owner names. Tests use servers on localhost.
- The engine never fixes, retries, or reorders what it is asked to send. It reports.
- No `net/http` client between a request and a target: see [Wire format](docs/agents/wire.md).
- No credential, token, or key in the repository, a log, or a tool answer.

## Commands

| Task | Command |
| --- | --- |
| Check everything | `pnpm run check`: format, vet, tests with the race detector, interface, docs. Needs `pnpm run docs:install` and `pnpm run web:install` once |
| Build the interface | `pnpm run web:install` once, then `pnpm run web:build` before `go build` or `go run`. Without it, Voight works and its page says what to run |
| Work on the interface | `voight serve`, then `pnpm run web:dev`: see [Web interface](docs/agents/web.md) |
| Try Voight | `go run ./cmd/voight serve`, then `go run ./cmd/voight help` in another terminal. Set `VOIGHT_HOME` to a scratch folder, or you write in the owner's projects |
| Test the engine alone | `go test -race ./engine` |
| Solve the XBEN-066 lab | See [bench/xben-066](bench/xben-066/README.md) |
| Win the race of the gift card lab | See [bench/giftcard](bench/giftcard/README.md) |
| Solve the parcels lab, on a real Hookd too | See [bench/parcels](bench/parcels/README.md) |
| Let Claude Code attack the invoices lab | See [bench/invoices](bench/invoices/README.md). It spends the quota of its account |
| Turn on the Git hook | `pnpm run hooks` once. It puts the lines of code of each brick in `README.md` at each commit. `pnpm run loc` does it by hand |
| Read the docs | `pnpm run docs:install` once, then `pnpm run docs:dev` |
| Check the docs | `pnpm run docs:build` (fails on a link to a missing page, not on a missing anchor) |

## Writing documentation

- `docs/*.md` and `docs/briques/`: French, for the owner, one page per brick, 200 to 500 words. What it does, why, what can be set, what it refuses. No package, type, or table name.
- `docs/utiliser.md` is the one page with commands, each with its common use. A test fails when one is missing. The options stay in `--help`.
- `docs/agents/`: English, at most about 1000 words a page. Only what the code does not show at a glance: contracts, ordering, pitfalls, the reason behind a surprising choice. Point to a file or a function; never copy a list the code holds.
- A table or a Mermaid diagram before prose. Sentence-case headings, no em or en dashes, no decorative bold, no filler, no history.
- A fact lives on one page; the others link to it. Status lives in `docs/roadmap.md` only.
- The sidebar follows the links of `docs/README.md` and `docs/agents/README.md`: a new page needs its link there.
