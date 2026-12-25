# Out-of-band

Linking a callback to its request, with [Hookd](https://github.com/JoshuaMart/Hookd). Owner page: [OOB avec Hookd](../briques/oob.md).

## One hook per send

`{{oob}}` registers a hook, writes its host name, and links hook and exchange. `{{oob.http}}`, `{{oob.https}}`, and `{{oob.smtp}}` write the full forms. Several placeholders in one request get one hook each, or a callback could not say which parameter fired.

| Step | Order matters because |
| --- | --- |
| 1. Register the hook | |
| 2. Store hook, secret, and exchange | A callback can come before the response does |
| 3. Send | |

A replay of an exchange that held `{{oob}}` gets a new hook. Keep the template: replaying the old bytes would fire the old hook and credit the wrong request.

## Reading

| Rule | Why |
| --- | --- |
| Read with a cursor (`after`), store, then acknowledge (`through`) | `GET /poll/:id` without a cursor deletes what it returns: a crash loses the proof |
| Report `dropped_through` above the cursor | Interactions were lost, which differs from none received |
| Keep the `secret` of a registration in the project | With owner secrets enabled, a hook cannot be read without it |
| Put project and exchange identifiers in `metadata`, no target name | The server may be shared |
| Read hooks still alive in the background, not only during a wait | A stored payload can fire hours later |

Interactions are kept one hour by default and a hook 24 hours. A late payload needs a hook registered with a longer `ttl`.

## Waiting

The wait tool returns at the first interaction or at its deadline, with what arrived. A DNS lookup is often followed by an HTTP request: after a DNS interaction, keep reading for a few seconds before answering.

DNS alone proves a lookup, by the target or by something on the path that read the URL. The answer names the type and the source address and leaves the conclusion to the agent.

## Boundaries

- Hookd is not a target: its calls bypass the scope and the history. They use an ordinary `net/http` client, to the configured address only.
- The API key stays in the daemon's configuration.
- An interaction's content comes from the target. It is [untrusted](agent-interface.md#untrusted-content) like a response.
