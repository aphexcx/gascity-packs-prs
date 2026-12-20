Usage: gc teams status [--json]

Prints the adapter's state (`initializing`, `needs-sign-in` or `ready`) with its reason, the account the box's key holder signs in as, and the client id and tenant of the app registration it signs in through, as the key holder reports them. --json prints the service's /status answer as it is.

Also reports inbound enrollment, subscription expiry, last notice and
acknowledgement, and the ingress and reader counts.

Use --help or -h to display this help.
