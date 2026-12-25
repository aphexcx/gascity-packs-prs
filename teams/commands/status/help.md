Usage: gc teams status [--json]

Prints the adapter's state (`initializing`, `needs-sign-in` or `ready`) with its reason, the account the box's key holder signs in as, and the client id and tenant of the app registration it signs in through, as the key holder reports them. --json prints the service's /status answer as it is.

Also reports inbound enrollment, subscription expiry, last notice and
acknowledgement, and the ingress and reader counts. The reader's counts:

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
