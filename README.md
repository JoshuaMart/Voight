<p align="center">
  <img src="docs/assets/logo.svg" width="96" alt="">
</p>

<h1 align="center">Voight</h1>

<p align="center">
  <a href="./LICENSE"><img src="https://img.shields.io/badge/License-MIT-111111?style=for-the-badge&logo=unlicense&logoColor=FFF" alt="MIT License"></a>
  <img src="https://img.shields.io/badge/Go-1.27-111111?style=for-the-badge&logo=go&logoColor=00ADD8" alt="Go 1.27">
  <img src="https://img.shields.io/badge/SvelteKit-3-111111?style=for-the-badge&logo=svelte&logoColor=FF3E00" alt="SvelteKit 3">
  <img src="https://img.shields.io/badge/MCP-server-111111?style=for-the-badge&logo=modelcontextprotocol&logoColor=FFF" alt="MCP server">
</p>

<p align="center">
  <strong>An offensive HTTP proxy, built for an LLM first.</strong><br>
  Your agent finds, replays and compares requests. You see everything it does.
</p>

<p align="center">
  <a href="#quick-start">Quick start</a> ·
  <a href="#connect-an-agent">Connect an agent</a> ·
  <a href="#go-further">Go further</a> ·
  <a href="#lines-of-code">Lines of code</a> ·
  <a href="docs/README.md">Documentation</a>
</p>

Voight records, changes and replays HTTP traffic, and sends requests byte for byte. An LLM drives it through about ten tools with short answers, and you follow what it does in a web interface. It is one Go binary that runs on your machine.

| Part | What it does |
| --- | --- |
| Raw engine | Sends the exact bytes, malformed ones included, in HTTP/1.1 and HTTP/2: smuggling, race conditions |
| Live proxy | Records the traffic of a browser, HTTPS and WebSocket included, and changes it with rules |
| Repeater | Replays a request with changes, or as several accounts side by side |
| Agent tools | MCP or command line. Cookies and `Authorization` are masked unless you choose otherwise, and every call of an agent is recorded |
| Sitemap | Groups what it saw into routes, and says what was not tried on each: replays, parameters, accounts |
| Callbacks | Links a DNS, HTTP or SMTP callback to the request that caused it, with [Hookd](https://github.com/JoshuaMart/Hookd) |

## Quick start

You need Go 1.27, Node.js and pnpm.

```bash
git clone https://github.com/JoshuaMart/Voight.git && cd Voight
pnpm run web:install && pnpm run web:build
go install ./cmd/voight
```

The command lands in `$(go env GOPATH)/bin`, which has to be in your `PATH`.

Start Voight, and leave it running:

```bash
voight serve
```

In another terminal, open the interface and send a first request:

```bash
voight ui
voight send https://example.com
```

The answer gives the exchange a number, such as `e1`. Read it, then replay it with a change:

```bash
voight read e1
voight replay e1 --add header:X-Role=admin
```

## Record a browser

Set the HTTP and HTTPS proxy of a test browser to `127.0.0.1:8080`. To read HTTPS, it has to trust the certificate of Voight. This command says how:

```bash
voight proxy certificate
```

## Connect an agent

```bash
voight agents create claude
```

It prints the command that adds Voight to Claude Code. Any other MCP client can run `voight mcp --agent claude`.

The agent uses cookies and tokens without seeing them. To let it read them, to decode a JWT for example, run `voight agents unmask claude`.

## Go further

| To | See |
| --- | --- |
| List the commands | `voight help`, then `voight COMMAND --help`, or the [user guide](docs/utiliser.md), in French |
| Limit the hosts or the rate | `voight configure --help`. By default there is no limit |
| Send from your own Go program | The [`engine`](engine/doc.go) package, which works alone |
| Know what is built and what comes next | [Roadmap](docs/roadmap.md), in French |
| Understand each part | [Documentation](docs/README.md), in French, and its [pages for coding agents](docs/agents/README.md), in English |
| Change the code | [AGENTS.md](AGENTS.md). `pnpm run docs:install` once, then `pnpm run check` runs every check |

Voight keeps its projects and its tokens in `~/.voight`, or in the folder that `VOIGHT_HOME` names. Do not share it.

Use Voight only on systems that you are allowed to test.

## Lines of code

Without tests, comments, blank lines and copied components. A Git hook updates this table at each commit, once `pnpm run hooks` has turned it on.

<!-- loc:start -->
| Brick | Lines |
| --- | ---: |
| [Raw engine](docs/briques/moteur.md) | 4,819 |
| [Scope and rate](docs/briques/scope.md) | 132 |
| [Sitemap](docs/briques/sitemap.md) | 2,108 |
| [Callbacks](docs/briques/oob.md) | 1,993 |
| [Agent interface](docs/briques/interface-agent.md) | 1,292 |
| [Identities and masking](docs/briques/identites.md) | 3,235 |
| [Live proxy](docs/briques/proxy.md) | 4,246 |
| [Repeater](docs/briques/repeater.md) | 3,993 |
| [History](docs/briques/historique.md) | 5,637 |
| [Web interface](docs/briques/ui.md) | 4,628 |
| Shared: daemon, API, command line | 3,146 |
| Total | 35,229 |
<!-- loc:end -->

## License

[MIT](LICENSE)
