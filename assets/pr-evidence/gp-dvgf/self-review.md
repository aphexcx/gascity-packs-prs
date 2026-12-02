# Self-review of gp-dvgf (round 1), one outcome per finding

A fresh reviewer on the lane's own model read the whole diff against main at
66d54c2b, ran the start script against the agent built at the fork commit the
page names, and ran 14 mutants of run.sh against the tests. Counts: BLOCKER 0,
MAJOR 0, MINOR 5, NIT 11. Every finding was fixed in adcefc1c. That commit's
message says "nine notes"; it is all eleven.

| # | Grade | Where (at 66d54c2b) | Finding | Outcome |
|---|---|---|---|---|
| 1 | MINOR | README.md:114-131 | The shell guard many mayors run refuses step 3's truncating redirect to a computed path (`cat > "$SVC/settings.toml"`), so a mayor following the page alone stops there. | FIXED adcefc1c: the block appends after a check that no settings file is there; every block of the page passes the guard's own tester (a5-page-blocks.txt). |
| 2 | MINOR | README.md:56-57, 74 | "In one shell, so SVC keeps its value": a mayor's command tool keeps no variables between calls, so step 2 would build to `/gc-mail-relay`. | FIXED adcefc1c: every block sets SVC itself. |
| 3 | MINOR | README.md:151-158 | The page told the reader to set variables "in the supervisor's environment", which a service only gets through the supervisor's launchd or systemd file, against the page's own promise, and machine-wide. | FIXED adcefc1c: the page says the install sets no variable, and that the variables need the supervisor's own environment, outside the page, reaching every city on it. |
| 4 | MINOR | README.md:183-188 | The ready check was the agent's start line, printed before the relay has the key statement. | FIXED adcefc1c: the ready check is the `published key-id=` line; `publish-failed` is named as the line that says why not. |
| 5 | MINOR | README.md:51-52, 62 | Nothing checked the build's needs before the pack is added; a mayor stopping part-way leaves a service that refuses on every try. | FIXED adcefc1c: a tool check before step 1, and a line to take the pack out when stopping before step 5. |
| 6 | NIT | tests:165-236 | The refusal tests did not check that nothing was written; four mutants survived (write on refusal, refuse with both variables and no state root, `-e` for `-f`, a bare name). | FIXED adcefc1c: every refusal asserts nothing was written; new tests for each case; 20 of 20 mutants killed (mutations.txt). |
| 7 | NIT | README.md:208-209 | `gc mail inbox` with no argument reads "human" from a plain shell. | FIXED adcefc1c: `gc mail inbox mayor`. |
| 8 | NIT | README.md:119, 124 | `alpha` for both the relay id and the gc name hides that they differ. | FIXED adcefc1c: `alpha` on the relay, `alpha-city` in gc, and the table says the relay id is the one the signing key is registered under. |
| 9 | NIT | README.md:42-43 | "`gc service list` answers with a table" checks nothing. | FIXED adcefc1c: `gc supervisor status` in the tool check. |
| 10 | NIT | run.sh:35-46 | A non-executable program in the service's folder fell through to PATH, or was reported missing. | FIXED adcefc1c: named as "not an executable file", never bypassed; tested as a plain file and as a folder. |
| 11 | NIT | README.md:77-78 | The doctor's `State Root:` line has more spaces than the page quoted. | FIXED adcefc1c: "the line ends in .gc/services/mail-relay". |
| 12 | NIT | README.md:84 | `tail` can run before gc first starts the service. | FIXED adcefc1c: "Within a minute". |
| 13 | NIT | README.md:49-50 | A peer key must be one base64 line; a PEM key fails only at step 5. | FIXED adcefc1c: the `.pub` form is spelled out. |
| 14 | NIT | run.sh:28-29, 50-51 | A relative path in either variable resolves inside gc's pack cache. | FIXED adcefc1c: a relative path is refused. |
| 15 | NIT | run.sh:70 | The agent's own GC_MAIL_RELAY_CONFIG is overridden by `--config` without a word. | FIXED adcefc1c: the page says so. |
| 16 | NIT | pack.toml:5 | "Outbound HTTPS calls only", while the agent also calls the city's API over HTTP on this machine. | FIXED adcefc1c: both named. |

The reviewer's line on each STOP: none applies. It ran the agent through the
start script and saw `/healthz` answer 200 on gc's socket within gc's ready
window (STOP 2), and found no step that needs an admin password or a
ready-made program (STOP 5).
