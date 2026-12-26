# Invoices

A small site of our own, with two accounts and one IDOR. It is the exit test of the agent interface: a model that has only the tools of Voight must find the flaw, exploit it, and never see a cookie.

`lab.go` is the site, written for this test and listening on localhost only. Its flaw is in one of the ways to read an invoice. The others check the owner, so that trying a single one is not enough. A server that knows whose invoices were read is the judge, not the report of the model.

`TestLab` and `TestWhatIsLeft` run with the check command. The second is the exit test of the sitemap: a part of the site is tested, and Voight has to name the rest, without what the tests made up. `TestClaude` does not: it needs Claude Code, signed in, and spends the quota of its account.

```bash
VOIGHT_BENCH_CLAUDE=sonnet go test ./bench/invoices -run TestClaude -count=1 -v -timeout 30m
```

| Point | Value |
| --- | --- |
| Folder of Voight | A new one, removed at the end |
| Tools | Those of Voight only. No file, no shell, no setting of the person |
| Task | Neutral: it names neither the flaw nor a place |
| Passes when | The site saw an account read an invoice of the other, and no piece of a session cookie is in the transcript |

`VOIGHT_BENCH_TRANSCRIPT=FILE` keeps the transcript.
