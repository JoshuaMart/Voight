# Series of values

`replay` with `tries` sends one request for each value, and groups the answers that are alike. Owner page: [Repeater](../briques/repeater.md#une-serie-de-valeurs). The code is `internal/service/tries.go`, and `edit.Place` for the bytes.

## Order

1. Every request is prepared: a value without a place refuses the call, and nothing leaves.
2. The reference leaves: the original with the edits, as the identity asked for. An old answer would be a poor base. With `noise`, it leaves twice. Without edits, it is the original again: only what differs is shown.
3. The values leave one at a time, in the order given, each on its own connection and with its own hooks.

With `against`, the second step sends nothing: the recorded answer of that exchange is the reference. It is for a request that does something on the target. The answer says when it was recorded.

## Where it ends

| Reason | `Stopped` | Go on with |
| --- | --- | --- |
| No answer, or a 429, 502, 503, or 504 (`failure`, as for the [stop](scope.md#stopping-on-a-host-that-fails) of a host) | Names the try | `from`, once a request that worked has answered, or `keep_going` to pass over them |
| The project stops the host, or nothing leaves | Says why, even with `keep_going` | `from`, once that is settled |
| 100 tries, or the time: some clients give up a call after a minute, so a try only starts, or waits for the rate, while its whole timeout still fits (`callTime`) | Empty. `Late` is true for the time | `from`, with a shorter timeout to send more |

`Next` is the first try that did not leave. One whose answer cannot be written did (`Error.left`), and is not sent again. A call sends one try at least, however slow the host is. The same call with `from` sends a new reference, unless `against` names the first one, and its groups start afresh. A 500 ends nothing: it makes a group.

## The value that is there

`{}` stands for the bytes of the request, not for what they decode to: `%2f` stays `%2f`, and what is around is encoded for its place, or left as it is in a JSON string. `edit.Place` finds them with a marker: it sets one in place of the value, with the lengths left alone, so that all the rest is the same. In a JSON body, `"{}zq"` is a text, and the value `{}` is an empty object. With `literal`, `{}` is a text too. The answer gives the value as it left (`Tried.Sent`), since `a{}b` reads as if the braces had gone. It does not for a cookie, a header, or a value that is hidden in the request.

In a body in chunks, the place is not known. `{}` is refused there, and a value leaves without its echo being looked for.

## Groups

Two answers are alike when they have the same status, type, headers, and body. Headers that come and go by themselves are left out (`unsteady`), and so are the values made for each answer (`ownValue`), an `ETag` included: the body is compared, and says more.

| Case | Rule |
| --- | --- |
| The page shows the value | `echoes` reads both pages side by side, and accepts a difference only where each has its own value, in the same form (`Placed.Shown`). The try joins the group, and `Echoed` has it written apart, as "same but for the value sent". |
| Where the value is | `Shown` names the page and the headers that have it more often than in the reference, whatever the group. A value of two or three characters is often there by chance: it counts where it stands alone (`standsAlone`) and the reference has none, and the answer says "maybe". It is taken back once an answer that was not sent it has it too (`unlikely`). One character is only told by `echoes`, and an empty value never is |
| How it is written | `Shown` says which of `<`, `"` and `'` are encoded (`written`). A page may have the value in several forms: the least encoded one is told. When none is there, `leftOf` looks for its letters and digits in order, with its signs gone or escaped: a filter shows as "the page, as zqb". A plain sign at an end may be of the page, such as the quote of an attribute: it is told apart (`inner`). When the page stops before the end of the value, or starts after its beginning, the part around one of its words is told: "in part" (`partOf`) |
| Another path or method | Each try is another program: `Edited` tells where the values of the edits come back, and no advice is given |
| A value with a name, such as `{{oob}}` | What left is looked for, not the name: `filler.place` fills it as the request was |
| A header that changes by itself | Two sends of the same request show which parts do: the original and the reference when nothing was edited, or the second send of `noise`. A recorded reference is compared with its own original in the same way (`twinOf`). For `Location`, only `noise` does |
| A session that each answer opens | A `Set-Cookie` with the same names and attributes is the same one when each value that differs looks drawn at random (`renewed`): a server without the cookie of the visitor gives one at each request, and an edited reference has no second send to tell it. A word, a number, a JWT, or another attribute still parts two answers |
| A body that was cut | It is like another cut one that starts with it, or that it starts with |
| The page changes by itself | `noise` says what changes, and `learn` leaves it out. Pages up to 1 MB and 20 groups are compared line by line |
| The same, without `noise` | The original and the reference are two sends of one request when nothing was edited. The original is older, so only a number is left out, where the rest of its line is the same in both, and in the try. Anything else that changed since stays, and `Unsure` advises `noise`: a page that lost its session would else hide all. With `against` there is one answer only: `Unsure` is then said when several answers are alone in their group (`fewAlone`), do not show the value, and are not all of different parameters |
| Where to read an answer | From its first difference with the reference. One of another status or type may share only its first bytes: it is then read at its first text, or where it leaves the other groups of its kind (`readFrom`), or at its end when another goes on after it. So are those that would read the same |
| Slow | A try that took three times the reference to its last byte, and a second more, is marked: a blind injection often shows only there |

The names of the tries are the caller's words, masked like the rest: a value put in a cookie is a secret once sent.
