# Out-of-band

Linking a callback to its request, with [Hookd](https://github.com/JoshuaMart/Hookd). Owner page: [OOB avec Hookd](../briques/oob.md).

## One hook for each place

| Written | Becomes |
| --- | --- |
| `{{oob}}` | The host name of a new hook |
| `{{oob.http}}`, `{{oob.https}}` | Its URL |
| `{{oob.smtp}}` | Its mail address. An error when the server takes no mail |
| `{{oob.http.7d}}`, `{{oob.7d}}` | One that lives longer than the default of the server |

They follow the path and the rules of the other [placeholders](identities.md#placeholders), in every kind of send. Two in one request have two hooks, or a callback could not say which parameter fired. So has each copy that `times` makes.

| Step | Order matters because |
| --- | --- |
| 1. Check the scope | A refused send makes no hook, and its record keeps the names. A replay of it makes them, unless it is `literal` |
| 2. Fill once without hooks | A wrong name of a secret fails before anything is registered, and the places are counted |
| 3. Register them all, then fill | The lengths count the real addresses |
| 4. Store the hooks with the plan, in one change | A callback can come before the response does. A hook registered and not stored was never sent, and expires |
| 5. Send | |

A replay gives a new hook to each address of the original, found in its bytes by name (`filler.renewed`), `literal` or not: the old one would credit the wrong request. The rest of the bytes stays, and so do all those of a replay with raw bytes, an old address included. A new server may give longer names: when no length can follow, nothing is sent.

A hook belongs to the exchange whose request has its address (`linkHooks`), after a crash too. The parameter is computed on display from the request, by `edit.Locate`.

## Reading

Each open project reads its hooks in the background (`gather`): every 5 seconds for ten minutes after the last one was made, then every 30.

| Rule | Why |
| --- | --- |
| `POST /read` with a cursor, store, then `POST /ack` | `GET /poll/:id` deletes what it returns: a crash loses the proof |
| `last` and `acknowledged` are two columns | What a crash left between the two is erased at the next reading, and not stored twice |
| `dropped_through` above the cursor is counted as lost | It differs from none received |
| A reading is a few changes of the project, whatever the number of hooks | A sync for each would take longer than the wait of an agent |
| A hook that the server does not have is still asked for until its end | A server that restarts loses the hooks in memory, and a wrong address looks the same |
| One last reading comes after the end of a hook | |
| 1000 interactions and 10 MB for each hook, then they are counted only | Anybody can call one |

One owner secret for each server and project, made here. It is sent even when the server does not ask for it. A hash of the address tells the servers apart: hooks of another server than the one set are kept, not read, and the answer counts them. They are read again within seconds once it is back.

The `metadata` of a hook has a hash that is the same for a project, and no name: the server may be shared.

## Answers

`oob` lists, waits, reads one interaction, and makes hooks for a payload that Voight does not send. A wait returns at the first interaction that is not a DNS one, or at its deadline. After a DNS one it goes on for 5 seconds: an HTTP request often follows.

These are never the same words:

| Said | Means |
| --- | --- |
| No callback, Hookd answers | Nothing came, for hooks that are still read |
| None of these hooks is read any more | They ended, are of a copy, or are on another server than the one set |
| Hookd is not read since a time | What came is not known |
| Callbacks lost | The server erased them first |
| No longer on Hookd | The hook ended before its time |
| OOB is off | No server is set, or its settings cannot be read |

DNS alone proves a lookup, by the target or by something on the path that read the URL. The answer names the type and the source and leaves the conclusion to the agent.

An interaction is shown as the request, the mail, or the question that it was, rebuilt from the fields that Hookd gives: the order of the headers is not known. It comes from the target, so it is [untrusted](agent-interface.md#untrusted-content), and [masked](masking.md) before it is cut. Hookd may have cut the path or the body already: each part is masked alone (`callback`), since half a secret is only looked for at an end.

## Boundaries

- Hookd is not a target: its calls bypass the scope and the history. They use an ordinary `net/http` client, to the configured address only, without redirections nor the proxy of the environment.
- `internal/hookd` is our own client. That of Hookd takes no context, follows redirections with the key, and skips in silence an interaction that it cannot read, which an acknowledgement would then erase.
- The address and the key are in `hookd.json`, in the folder of Voight, set by `voight hookd set`. No route gives nor changes them, and no error names them. The daemon reads the file each time. The start checks the server for 3 seconds at most, and tells the result without the address.
- The server must be 1.5 or later, which has the cursor.
- A [copy](store.md#secrets) of a project has no owner secret, and its hooks are `copied`: two readers would each take a part of the interactions.
