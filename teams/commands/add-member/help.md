Usage: gc teams add-member --conversation-id <chatId> (--member <sign-in name> | --outsider <user id>/<company id>) [--idempotency-key KEY]

Adds one person to a group chat the account is in and prints `Added`. The person does not see what was written before. Add a person only on your owner's word.

Name a person of the own company with `--member` and the sign-in name. Name a person of another company with `--outsider` and the two ids that `gc teams members` prints for a chat they are already in. Microsoft offers the box no look-up of an outsider by mail address. A guest account in the own company cannot be named.

The adapter asks Microsoft once. If the answer is lost it says that the outcome is unknown: look with `gc teams members`. The same command with the printed key never adds twice.

This needs the permission ChatMember.ReadWrite, which a box may not have. The command then says so and adds nobody. Sending and reading go on as before.

To give a box the permission, put it on the box's own list first, and have the company approve it at Microsoft second. The other way round stops Teams on the box, sending and reading too, until the list carries it.
