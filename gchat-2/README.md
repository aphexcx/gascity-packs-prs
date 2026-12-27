# gchat-2

A second Google Chat account for a city that already runs the
[gchat](../gchat) pack: one more Workspace user, with its own sign-in, its own
messages and its own spaces.

The pack holds one service and no commands. The service runs the adapter of the
`gchat` pack beside it, from its own folder `<city>/.gc/services/gchat-2`.
`gc gchat` stays the one command; `--account NAME` picks the account where a
message or a space does not already say it.

Import it from the same commit as `gchat`. The steps, and what the two accounts
share, are in the gchat README under
["A second account"](../gchat/README.md#a-second-account). A city that does not
import this pack is not changed by it.
