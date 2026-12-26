# Breakpoints

A request of the browser held until the owner lets it go. Owner page: [Interface web](../briques/ui.md#les-requetes-retenues).

| Step | Where |
| --- | --- |
| The page calls `hold` with its conditions, and reads a stream of events | `Service.Hold` |
| A request that matches is read whole, goes through the [rules](proxy.md#rules), then waits | `client.forward` and `stream.serve` |
| The page gets the request as it would leave, and calls `release`, with other bytes or none | `Service.Release` |
| The request leaves and is recorded. Both the event and the answer give its exchange | `Released.Done` |

- A breakpoint is not a setting. It lasts as long as the `hold` call, and what waits leaves unchanged when that call ends. Nobody finds a proxy that still holds requests for a page closed the day before.
- An agent is refused: it would wait for a page that waits for it. `voight proxy` tells it when the owner holds requests, since a page it drives then looks stuck.
- The wait is a minute by default and five at most, when browsers give up. A request that expires leaves unchanged.
- A body follows the limits of the rules. Past them, the request leaves at once, and the exchange says why.
- What leaves has to be one whole request (`CheckRequest`). The browser waits for one answer on its connection, and would take a second one for that of its next request. Malformed framing is for the repeater.
- The bytes leave as given: a name such as `{{bob.cookie}}` is not replaced.
- Responses are not held.

## While it waits

- In HTTP/1.1 nobody reads the connection of the browser meanwhile, so `client.pause` watches it. A browser that leaves ends the wait: nothing goes to the target, and the request is recorded as unsent. With a pipelined request already received, its end cannot be seen.
- Many targets close a connection after a few idle seconds. In HTTP/1.1, the proxy then opens another one for the held request (`client.reopen`). This is not a retry, since nothing of it had left. In HTTP/2 the connection is shared, and a target that closes it takes the request along: the browser sends it again itself.
- In HTTP/2 the other streams pass meanwhile, so the target may get them in another order.

The history has both forms of a request that was changed, as after a rule, and a sentence with the time it waited.
