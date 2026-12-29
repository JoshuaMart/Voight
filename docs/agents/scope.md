# Scope

An optional host filter, in the manner of Burp. Owner page: [Scope et débit](../briques/scope.md).

## Not a safety policy

Voight is a tool and sends what it is asked. The scope tells which hosts the owner works on; it does not judge a request. Do not add a check on the payload, the `Host` header, the number of requests in the bytes, or the address behind a name. The owner turned these down: they belong to the caller. A caller with a policy uses the engine with its own dialer and its own checks.

## The check

| Rule | Detail |
| --- | --- |
| What is matched | The host the connection goes to, and nothing else. `Host`, `:authority`, SNI, and an absolute URL in the request line may name any host: routing tests need it |
| No list at all | Every host is in scope, and recorded |
| Allowed list empty, excluded list not | Every host but the excluded ones |
| Both match | The exclusion wins |
| Match | Exact name, or `*.example.com` for its subdomains and not the apex. Compare lower case, without a trailing dot, in Punycode |
| Sends out of scope | `service` checks every connection of a sequence before opening the first. A refusal is recorded with its reason |
| Browser out of scope | Tunnelled, neither decrypted nor recorded. Count the connections per host, so that the interface and the CLI can offer to add it |

A change of scope applies to new connections. It neither cuts an open tunnel nor removes what was recorded. A browser keeps its connections for minutes, so the answer to the change counts those that still follow the former scope. `voight proxy` lists the hosts ignored, with the command that adds one.

## Dialing

- No proxy from the environment. Voight might be `HTTP_PROXY` itself.
- Voight's own ports are refused whatever the scope, to the browser too ([Local API](structure.md#local-api)). The dialer checks the address once resolved, since any name may lead there.
- A Unicode name is checked, recorded, and dialed in the same Punycode form.
- Record the address used: a name may resolve to another one the next time.
- The dialer of Go gives the error of one address, whatever it tried. `alsoTried` adds the others, or an agent takes them for not tried.

## Rate

Off by default. When set, one limiter per host name, shared by every sender of the daemon.

| Case | Cost |
| --- | --- |
| Sequence | One per request read in its bytes, reserved before the first one leaves, so that the limiter never waits in the middle of a race |
| Browser through the proxy | None: a slowed page breaks in ways that look like bugs of the target |

The bucket holds one second of the rate, and at least one request. A sequence larger than the bucket is allowed once the bucket is full, and leaves it in debt.

The wait comes before the record: a caller that gives up has sent nothing, and the history stays silent.

## Stopping on a host that fails

Off by default (`stop_after`). When set, a host that fails that many times in a row gets nothing more from Voight. An agent that sends a series does not see the first refusal before the next ones leave. This is a brake that the caller sets, not a judgement on a request.

| Point | Detail |
| --- | --- |
| A failure | No connection, no answer to a request that left, or a 429, 502, 503, or 504 (`failure`, `unreachable`) |
| Any other 5xx | Neither a failure nor a success: a test gets a 500 from a program that works, and a host in trouble may give some between its 503 |
| None | A target that does not speak HTTP/2, a connection that the caller stopped, or a refusal of Voight itself |
| Start again from zero | An answer below 500 other than a 429, a 404 included |
| Said | In the answer that stops the host (`Sequence.Stopped`, or the error when nothing left), then in each refusal and in `configure`, which says "none" too |
| Before the last one | The answer says that one more failure stops the host (`Sequence.Warning`), so that the caller sends a request that worked, and not a new one. It says so when the history has none for this host |
| Lift it | Set the number again, the same one or another. It lifts every host. Nothing prevents an agent from doing it: the messages say that the owner decides |
| In scope still | The links of its pages are listed as before, with a line that says why nothing leaves (`Links.Stopped`) |
| Browser | It neither counts nor is stopped |
| What is kept | The setting is in the project. The counts are in memory: a restart lifts the stops |

A refusal is recorded like one of the scope. What is on its way when the host stops still ends, so a race may add failures. A send that waited for the rate is checked again before it leaves, without a record then.
