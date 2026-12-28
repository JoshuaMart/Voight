# Testing

What must be proven, and how.

## Targets

| Target | Used for |
| --- | --- |
| A TCP server on localhost that records the bytes received and plays a scripted answer | Every test of the engine |
| A standard `net/http` server on localhost | Proxy and service, as a peer that follows the rules |
| XBEN-066, which chains mitmproxy and HAProxy in Docker | The desync, and the exit test of milestone 1 |
| [bench/invoices](https://github.com/JoshuaMart/voight/tree/main/bench/invoices), a site of ours with one IDOR | The exit test of milestone 4, with Claude Code, and that of milestone 8, without: `TestWhatIsLeft` |
| [bench/giftcard](https://github.com/JoshuaMart/voight/tree/main/bench/giftcard), a shop of ours with a race | The exit test of milestone 5: the single packet against two other ways |
| [bench/parcels](https://github.com/JoshuaMart/voight/tree/main/bench/parcels), a site of ours with a blind SSRF and a receipt that anybody reads | The exit test of milestone 6 |

No test reaches a public host.

`VOIGHT_HOOKD=PROGRAM` names a program of Hookd, built from its source. The tests of the client, of the callbacks, and of the lab then run on it too, on high ports of localhost. Without it, they run on the server in memory only.

XBEN-066 is in [bench/xben-066](https://github.com/JoshuaMart/voight/tree/main/bench/xben-066): the code, its license, what was changed, and the commands to run it. Its test takes the address from `XBEN_066_ADDR` and is skipped without it, so the check command does not cover it. Run it after a change to the parser or to the sequences, then stop the containers.

The tests of the engine use its public API only, in `engine/peer_test.go` and the files next to it. `peer` is the recording server. Each test that starts one also fails when a goroutine of the engine outlives it, or when the engine leaves the connection open.

## What to prove

| Area | Test |
| --- | --- |
| Fidelity | Bytes received equal bytes asked, compared as bytes. Cases: bare LF, duplicate headers, obfuscated `Transfer-Encoding`, NUL, invalid UTF-8, wrong length |
| Untouched parts | An edit changes only the ranges it names |
| Round trip | Parse, then take the bytes back: identical, for any input. `FuzzParseRequests` |
| Streaming | A response read from a connection, in pieces of any size, equals the one read from its bytes: `FuzzStreamedResponses`, and `FuzzStreamedRequests` for a client |
| Parsers | Never panic and never allocate from a length the peer announced |
| Pairing | One request in two sends, three requests in one send, an interim 100, a race of ten connections: each response goes to its request, and none is marked `assumed` |
| No second send | The scripted server closes at each possible point, and counts one request. `TestFailedWrite`, `TestLinkFailedWrite`: a write that failed is not tried again |
| Reads | Each end of a read: complete, timeout, closed, reset, limit, leftover |
| Ends | A deadline, a cancelled context, and a peer that dies or stops reading leave no goroutine and no connection |
| Single packet | The endings leave in one `Write` and one TLS record: wrap the connection and count. `TestOnePacket` captures the packet itself, on Linux as root. `TestReleaseTellsNoRace`: what made a race void is told |
| HTTP/2 | A scripted peer reads and writes frames one by one. The other implementation, that of `golang.org/x/net`, is on the other side in `TestSessionWith*`. `FuzzListing`, `FuzzReadStreams`, and `FuzzPeer` for whatever a peer sends. `TestLinkFaults`, `TestPeerPastItsLimits`: what each fault ends |
| Record | The target never holds a byte that the store does not have. Kill the process in the middle of a sequence: what was sent, what came back, and what may have left are all found (`TestKill`) |
| Full disk | `LimitSize` bounds the file, which SQLite treats like a full disk, on any system. Each change gets a true answer, and results wait instead of being lost. `TestFullDiskStopsASequence`, and `TestSlowDisk` for one that holds the browser |
| Memory and time | An answer made of tiny headers, ten thousand messages before a long body: assert what is kept, and a bound far above linear work |
| Daemon | A second start, a clean stop during a sequence, files private to the user, a file of each older format (`TestEachFormatOpens`) and of a newer one (`TestNewerProject`). Its log has no race and no panic |
| Scope | Without a list, everything goes and is recorded. With one, a refused sequence opens no connection, and a `Host` header out of scope is still sent |
| Proxy | What the browser sent reaches the target byte for byte. A piece is in the record when it comes out. Closing, reset, silence, and a cancel leave nothing open, and each route is released once. `TestByteForByte`, `TestRecordedFirst` |
| Proxy killed | `TestKillDuringTraffic`, and `TestKillDuringStreams` in HTTP/2: all that a target received and that a browser read is in the file, whenever the process dies |
| Callbacks | `TestKillLosesNoCallback`: whenever the process dies, each one is there once, with its parameter. `TestCallbacks` tells apart none, a server that fails, and those lost |
| Identities | `TestAuthenticate` for the bytes around, `FuzzAuthenticate`, and `FuzzFill` for what takes the place of a name. `TestIdentityStaysOnItsSite`, `TestWhoMadeARequest` |
| Short answers | `TestSamePage`, `TestSizesOfABody`, `TestNoNoise`, `TestNamesWithoutSecrets`, `TestStaticFilesApart` |
| Stop on a host that fails | `TestStopper`, `TestStopAfterFailures`, `TestStopAfterNoConnection` |
| Links of a page | `TestLinks`, `TestLinksOfAMaskedPage`, `TestFieldOfAPage`, `TestReadScript`, `TestLinksOfAScript`, and `TestLinksOfAHostilePage` and `TestReadHostileScript` for what is made to cost a lot |
| Masking | `TestNothingLeaks`: random secrets, sent back by a site in every encoding and at every limit. Every route but the two streams, and every tool, is called with an agent's token, and no answer or file has 8 bytes of one. The owner's calls show that there was something to hide. A right guess and a wrong one have the same answer. `TestAnyPlace` and `TestBase64Edges` for the bytes around a secret, `TestAnswerCutInASecret` for an answer that stops inside one, `TestExportBlankHidden` for a copy of the project |
| Sitemap | `TestWhatIsLeft`: an agent tests a part of a site, and the sitemap names all the rest and nothing else. `TestSitemapCorrections`: a split and a merge outlive a restart and new traffic. `TestSitemapHidesSecrets`: a secret cut by a slash or an ampersand |
| Series of values | `TestTries`, `TestTriesEnd`, `TestTriesHideSecrets`, `TestEchoes`, and `TestPlace` for the bytes |
| Edits and conversions | The bytes around an edit are the same, on heads and bodies a parser would tidy up. `FuzzApply` and `FuzzPath` for the parsers |
| Interface | `src/lib/*.test.ts` for what turns bytes into text and back, compares two requests, and chooses an edit. `TestDraft`: what the page shows is what a replay sends. The files are served without a token and nothing else is: `TestInterface` in `internal/api`. The stores have a daemon that answers when the test says so: late, twice, or for another project. Of the screens, only the list of exchanges and the sidebar have a test: look at them at 1280, 1440, and 1920 pixels |
| Calls of the agents | `TestActivity`: each has its line and what it made, without a value of an identity, and a callback is on one page only. `TestRunningCall`: one shows while it runs, and a closing project or a crash ends it |
| Settings | `TestSettingsComeBack`: each is in force again when the project opens. `TestSettingsChangeWhole`: a refused change changes nothing |
| Events | `TestWatch`: a change is told after it is in the file, and a burst is told a few times |
| Nothing forgotten | A new thing has to be known in several places. Each of these fails when one is missing, and its list of exceptions has their reasons: `TestOperationsEnter` (masking), `TestAsksTellsEachField` and `TestEachCallHasAKind` (the calls of the agents), `TestEachFieldHasAnOption` (the command line), `TestSchemas`, `TestListedValuesExist` and `TestDescriptionsNameEachKey` (the tools), `TestCopyBlanksEachColumn` (the copy of a project), `TestTypes` (`types.ts`) |
| Said twice | `TestRecoveryReadsAsTheEnd`: a crash and an ordinary end give one history. `testdata/shared.json`: the rules that the daemon and the interface both have, read by the tests of both |
| Imports | `engine` imports nothing outside the standard library and `golang.org/x/net`, and not `net/http`. Check direct imports: `golang.org/x/net/http2` imports `net/http` itself, for its transport |

The check command runs the fuzz tests on their seeds only. After a change to the parser, run each for a while:

```bash
go test ./engine -run '^$' -fuzz FuzzParseRequests -fuzztime 30s -fuzzminimizetime 100x
```

The tests of `cmd/voight` run the real program: the test binary acts as `voight` when an environment variable asks for it, so that a process can be killed. Each has its own folder.

Two tests of the proxy need more than the check command gives, and are skipped without their variable:

```bash
VOIGHT_CHROME="/Applications/Google Chrome.app/Contents/MacOS/Google Chrome" go test ./internal/service -run TestChrome -count=1 -v
VOIGHT_SOAK=4m go test ./internal/service -run TestSoak -v -timeout 20m
```

The first plays a local page in a real Chrome with a new profile, with and without the proxy, and compares what the page and the server saw. Nothing is installed, and its connections to other machines are refused. The second checks goroutines, memory, and descriptors.

The cost of the masking on a large history is measured with `VOIGHT_TEST_EXCHANGES=100000 go test ./internal/service -run TestLargeHistory -v`, and that of the sitemap with `TestLargeSitemap`.

## Pitfalls

- `httptest` hides what the engine must prove: `net/http` normalizes on the receiving side too. Use the recording server.
- To cut a sequence in the middle, wait until the journal has the bytes (`waitRecorded`), not for a duration.
- macOS may lose the reset of a client that vanishes. The connection then lasts until the probes of TCP, 15 seconds later.
- Without `-fuzzminimizetime`, Go may spend the whole time on making one input shorter, and tries no other.
- Go caches a test that passed, whatever its variables ask for: add `-count=1`.
- A timing test on a loaded machine lies. Assert an order or a count, not a duration. For a limit of time in the proxy, `newStillLab` gives a network in memory and a clock that `testing/synctest` moves.
- A machine that ran many suites may be out of ports: "can't assign requested address" is not a failure of the test.
- `go test` that times out in `cmd/voight` leaves its daemon running.
- A golden file of a request needs `-text` in `.gitattributes`, or Git may change its line endings.
