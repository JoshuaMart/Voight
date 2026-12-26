# Parcels

A small site of our own, with two accounts and two flaws that no single answer shows. It is the exit test of OOB and of the identities.

| Flaw | Shows only with |
| --- | --- |
| The logo of a label is fetched later, in the background. The answer is the same for any address, reachable or not | A callback |
| The receipt of a parcel is given to anybody who is signed in | Two accounts |

Two traps go with them: the website of a profile is a URL that is checked and never fetched, and the rates are the same for everybody.

`lab.go` is the site, listening on localhost only. It records what it fetched and whose receipts were read by another account, and is the judge.

`TestSolve` has the operations of an agent and knows nothing of the site. It makes an identity from each exchange that sets a cookie, without reading a value. It replays what an account read and the other never saw, as both and as nobody. Then it puts `{{oob.http}}` in every string of every request but those that sign in, and waits.

```bash
go test ./bench/parcels -count=1 -v
```

This uses a server in memory that does what the documentation of Hookd says. To play it on the real one, build Hookd from its source and name the program. It runs on high ports of localhost, with a key and a configuration made for the test:

```bash
VOIGHT_HOOKD=/path/to/hookd go test ./bench/parcels -count=1 -v
```
