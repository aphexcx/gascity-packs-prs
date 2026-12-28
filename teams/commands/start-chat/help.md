Usage: gc teams start-chat (--member <sign-in name> | --outsider <user id>/<company id>)... [--name TEXT] [--group] [--idempotency-key KEY]

Starts a chat and prints its id. One person makes a one-to-one chat, several make a group. `--group` makes a group with one person too, and `--name` names a group. The account itself is always in the chat. Start a chat only on your owner's word.

Name a person of the own company with `--member` and the sign-in name. Name a person of another company with `--outsider` and the two ids that `gc teams members` prints for a chat they are already in. Microsoft offers the box no look-up of an outsider by mail address. A guest account in the own company cannot be named.

Two people have only one one-to-one chat, so asking for it again gives the same chat back, with everything already written in it. Every request for a group makes a new group. The adapter therefore asks Microsoft once. If the answer is lost it says that the outcome is unknown and how to look. The same command with the printed key gives a started chat's id back and never starts a second group.

This needs the permission Chat.Create, which a box may not have. The command then says so and starts nothing. Sending and reading go on as before.

To give a box the permission, put it on the box's own list first, and have the company approve it at Microsoft second. The other way round stops Teams on the box, sending and reading too, until the list carries it.
