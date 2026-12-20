# Recovering a late WhatsApp inbound response

All inputs are synthetic. Both HTTP servers run on loopback. Run these commands from `whatsapp/adapter/test` with Node 24.

## Real deadline

```sh
node ../../../assets/pr-evidence/gp-e99y/deadline.mjs
```

The fake server records the first paste immediately and answers its POST after 31 seconds. Every session list would take 16 seconds. The script requires the real client to hit its 30-second deadline, the fourth POST to start in under ten seconds, all four messages to be posted and pasted exactly once in order, four acknowledgements, zero session lists and zero dead letters.

| gc capability | Fourth POST after enqueue | All acknowledged |
| --- | ---: | ---: |
| Single-session lookup | 2.527 s | 40.474 s |
| Message receipts | 8.763 s | 40.910 s |

These are observations from one run. The fake-clock checks below make the scheduling assertions independent of machine load.

## Regression cases

```sh
node --test --test-concurrency=2 --test-reporter=tap --test-name-pattern='^late inbound'
```

All eight named cases in `late-inbound.test.js` failed with the production modules from `8070999546590cc3c3ef3ec2642870f787389bb4` and passed with the change. The comparison used the same test and fakes on both runs. A Node load hook supplied only the base versions of `src/gc.js` and `src/inbound.js` for the failing run.

- An old server returns 404 for the receipt lookup. Recovery resolves one agent and probes its session log.
- A failed route lookup leaves the fourth POST within four seconds on the fake clock.
- A keyed receipt releases four ordered messages within two seconds without a session probe.
- A recovered pending receipt waits for submit confirmation without a marked copy.
- A conversation row alone cannot release the next message on an older server.
- Messages arriving during a five-second recovery backoff get through within two seconds.
- A receipt with no usable verdict directs the probe to the original session even if the default route changed.
- A terminal hold survives recovery without polling or reposting. The next message can proceed.
