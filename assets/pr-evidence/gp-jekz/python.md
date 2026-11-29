# Python suites that read the Google Chat skill

Run in a clean clone of the branch at cd961b2e with the round-1 files copied in (inbound.go, own_thread_test.go, SKILL.md). The lane worktree holds another ticket's ignored scratch under .gc/, and tests/test_default_branch_resolution.py sweeps that scratch, so the clone is the honest checkout. Python 3.12.13, pytest 9.2.0, Node 24 on PATH.

```
$ verify python3 -m pytest tests gchat/tests -q -p no:cacheprovider
609 passed, 128 skipped, 263 subtests passed in 77.52s (0:01:17)
exit=0
```
