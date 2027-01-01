<p align="center">
  <img src="docs/assets/logo.svg" width="96" alt="">
</p>

<h1 align="center">Voight</h1>

<p align="center">
  <strong>An offensive HTTP proxy that your AI agent can drive.</strong><br>
  It finds, replays and compares requests. You see everything it does.
</p>

<p align="center">
  <a href="#quick-start">Quick start</a> ·
  <a href="#what-you-can-do">What you can do</a> ·
  <a href="#before-you-use-it">Before you use it</a> ·
  <a href="docs/README.md">Documentation (French)</a>
</p>

<p align="center">
  <img src="docs/assets/agent.png" width="900" alt="The page of an agent: it listed the routes, replayed four requests as bob and without an account, and noted that bob can export the invoices of alice.">
</p>

Voight sits between your browser and the site that you test. It records the traffic, and gives it to an agent such as Claude Code, or to you, to replay with changes.

For example, take a request that Alice made, and send it again as Bob, then without an account. The answer, shortened:

```console
$ voight replay e16 --as bob,anonymous
bob        e39  POST /api/exports  200  text/csv          236 B  SAME BODY as the original
anonymous  e40  POST /api/exports  401  application/json   72 B  its body differs from the original
```

Bob gets the invoices of Alice: that is a flaw. The agent runs the same command, and never sees a cookie.

## Why Voight

- **Made for a model.** About ten tools with short answers, so that a long test fits in its context.
- **Your sessions stay yours.** The agent uses cookies and tokens by name. It does not read them unless you say so.
- **Nothing is hidden from you.** Each call of the agent is recorded, and shown live in the web interface.
- **Exact bytes.** What you write is what leaves, malformed requests included, in HTTP/1.1 and HTTP/2.

## Quick start

You need Go 1.27, Node.js and pnpm.

**1. Install**

```bash
git clone https://github.com/JoshuaMart/Voight.git && cd Voight
pnpm run web:install && pnpm run web:build
go install ./cmd/voight
```

The command lands in `$(go env GOPATH)/bin`, which has to be in your `PATH`.

**2. Start it** for the site that you test, and leave it running:

```bash
voight serve --project demo --allow example.com
```

**3. Record a browser.** In another terminal, this prints the command that opens a separate Chrome through Voight:

```bash
voight proxy certificate
```

Browse the site, and watch the requests arrive with `voight ui`.

**4. Connect an agent.** This prints the command that adds Voight to Claude Code:

```bash
voight agents create claude
```

Then ask it, for example:

> With the voight tools, tell me what has not been tested on example.com yet, then test it. Prove each flaw with the number of the exchange.

Any other MCP client can run `voight mcp --agent claude`. Without an agent, all of it works from the command line and the web interface.

## What you can do

| To | Use |
| --- | --- |
| See and change the traffic of a browser, HTTPS and WebSocket included | Live proxy, with rules and breakpoints |
| Send a request again with a change, or as several accounts side by side | Repeater |
| Know what was not tested yet: routes, parameters, accounts | Sitemap |
| Test request smuggling and race conditions | Sequences of exact bytes over several connections |
| Prove a blind flaw with a DNS, HTTP or SMTP callback | Callbacks, with [Hookd](https://github.com/JoshuaMart/Hookd) |
| Send exact bytes from your own Go program | The [`engine`](engine/doc.go) package, which works alone |

`voight help` lists the commands, and `voight COMMAND --help` their options.

## Before you use it

- Use Voight only on systems that you are allowed to test.
- Without `--allow`, every host is in scope, and the agent has no other limit.
- `~/.voight` holds your projects and tokens in clear. Do not share it.

## Learn more

- [User guide](docs/utiliser.md): every command, with its common use. In French.
- [Documentation](docs/README.md): what each part does and why, and the [roadmap](docs/roadmap.md). In French.
- [AGENTS.md](AGENTS.md): to change the code, with the rules, the checks and the [technical pages](docs/agents/README.md). In English.

<!-- loc:start -->
<details>
<summary>41,543 lines of code, by part</summary>

| Part | Lines |
| --- | ---: |
| Shared: daemon, API, command line | 7,426 |
| [History](docs/briques/historique.md) | 6,077 |
| [Raw engine](docs/briques/moteur.md) | 4,850 |
| [Web interface](docs/briques/ui.md) | 4,847 |
| [Repeater](docs/briques/repeater.md) | 4,729 |
| [Live proxy](docs/briques/proxy.md) | 4,290 |
| [Identities and masking](docs/briques/identites.md) | 3,363 |
| [Sitemap](docs/briques/sitemap.md) | 2,449 |
| [Callbacks](docs/briques/oob.md) | 1,918 |
| [Agent interface](docs/briques/interface-agent.md) | 1,403 |
| [Scope and rate](docs/briques/scope.md) | 191 |

Without tests, comments, blank lines and copied components.

</details>
<!-- loc:end -->

## License

[MIT](LICENSE)
