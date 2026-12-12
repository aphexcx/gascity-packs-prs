Usage: gc teams auth --check

Asks the box's key holder for a Microsoft Graph token, then asks Graph who it signs in as, and prints `ready` with the account's id and principal name (and the client id and tenant the key holder reports), or the key holder's refusal code in plain words. Exit 0 only when both steps work.

The sign-in itself belongs to the box's key holder: this pack never signs in and never holds a refresh token.

Use --help or -h to display this help.
