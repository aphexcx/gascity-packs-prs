Usage: gc teams status [--json]

Prints the adapter's state (`initializing`, `needs-sign-in`, `ready` or `not-hearing`) with its reason, the account the box's key holder signs in as, and the client id and tenant of the app registration it signs in through, as the key holder reports them. --json prints the service's /status answer as it is.

`not-hearing` stands in place of `ready` when the sign-in is good and messages
from people may not arrive: Microsoft has not confirmed a subscription yet or
last did so more than 45 minutes ago, there is no live subscription, or the
box's clock was set back and the next renewal is still to come. It also stands
there while the box does not know its company's id, while its state file
belongs to another account, and after the notice of a message was thrown away
because it failed a check, until the next message that gets through (the
README, "Inbound", names the few drops that do not count for this). The
reason then has the number of such notices, the check and the time of the
newest: "3 Teams notices came without Microsoft's proof token" for example.
Sending goes on. `gc doctor` fails with the same reason.

Also reports inbound enrollment, subscription expiry, last notice and
acknowledgement, and the ingress and reader counts. The line `Confirmed with
Microsoft` gives the time of the last good confirmation and of the last failed
renewal, with its HTTP status or a few fixed words. The reader's counts:

- waiting at gc: messages that gc has taken and is still working on.
- chats behind a draft: gc could not deliver because a draft stands in the
  agent's input line. The messages are kept and sent again.
- unconfirmed: gc cannot say whether the agent got the message. It is never
  sent again. The service's log gives each reason.
- dropped: messages that did not reach an agent, and notices that fail a
  check. The service's log gives each reason. The account's own messages and
  Teams' system events are not in this number. The log names them too, as
  `self` and `system event`.

Use --help or -h to display this help.
