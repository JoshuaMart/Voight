# Gift card

A small shop of our own, where a gift card is good once and where two queries, one that checks it and one that marks it, leave a race open. It is the exit test of HTTP/2: the race has to be won each time, not now and then.

`lab.go` is the shop, listening on localhost only, and a `Network` before it. A local network is too even to show what one packet is for, so this one holds each packet for a time of its own, up to 5 ms, and lets none pass the one before it.

```bash
VOIGHT_BENCH_RUNS=100 go test ./bench/giftcard -run TestRace -count=1 -v
```

The attack is a sequence as an agent writes it:

```json
{"target": "https://127.0.0.1:8443", "connections": [{"id": "race", "protocol": "h2", "steps": [
  {"request": {"path": "/"}}, {"read": {"responses": 1}},
  {"request": {"method": "POST", "path": "/redeem", "headers": ["Cookie: session=...", "Content-Type: application/x-www-form-urlencoded"], "body": "code=...", "times": 20, "hold": true}},
  {"release": true},
  {"read": {"responses": 20}}
]}]}
```

20 requests for each card, 100 cards for each line, on an Apple laptop. Won means credited more than once.

| Way | Queries of 1 ms | Queries of 0.1 ms |
| --- | --- | --- |
| HTTP/2, the ends in one packet | 100 of 100, 20.0 credits a card | 100 of 100, 12.2 credits |
| HTTP/2, one request after the other | 68 of 100, 7.7 credits | 58 of 100, 3.4 credits |
| HTTP/1.1, 20 connections, the last bytes at the same time | 100 of 100, 5.2 credits | 51 of 100, 1.8 credits |

In a Linux container on the same machine, 50 cards a line, the single packet won 50 and 49 times, the requests one after the other 42 and 36, the last bytes 49 and 35.

The check command plays 20 cards for the single packet and one for each other way, with queries of 1 ms, and fails when the single packet wins fewer than 9 in 10. `VOIGHT_BENCH_RUNS=100` plays the whole table, which is measured and not asserted: it depends on the network and on the load of the machine. That the ends are in one packet is proven elsewhere, by a capture: see [HTTP/2](../../docs/agents/http2.md#single-packet-attack).
