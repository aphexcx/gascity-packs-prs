Usage: gc teams members --conversation-id <chatId>

Lists the members of a chat the account is in: user id, company id, whether the person is of the account's `own` company or `another` one, the mail address Microsoft reports, and the name in quotes. `own, guest` is a guest account in the own company. `-` and `not known` mean Microsoft did not say. Anybody can choose a display name, so go by the ids and the mail address.

A person of another company is named to `gc teams start-chat` and `gc teams add-member` as `--outsider <user id>/<company id>`, with the two ids printed here. Microsoft lists a group's members only when somebody of the own company started the group.

It uses Chat.Read, which every Teams box has, and changes nothing.
