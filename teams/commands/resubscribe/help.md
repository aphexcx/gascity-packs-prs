Usage: gc teams resubscribe

Ends this box's one subscription at Microsoft and makes a new one. The sign-in stays as it is.

Use it when the company's administrator has just lifted a limit on the app and messages still do not arrive. Microsoft names such a limit as a cause of notices without a proof token, and the box drops those: `gc teams status` says `not-hearing` and how many came without the proof. Whether a subscription that was made under the limit gets the proof once the limit is lifted is not known.

The running service does the work. It asks Microsoft to end the old subscription. After HTTP 204 or 404 it makes the new one, and reads the chats for what was written meanwhile and for what was dropped before. Each line comes in once. The command prints `Ended`, then `Made new` with the time until which the new subscription runs. The service renews it as before.

After any other answer nothing is changed on the box, and the command names the HTTP status. Should the old one have ended all the same, the service finds that out with its next renewal, within half an hour. When the old one has ended and Microsoft gives no new one yet, the command says so and exits 1. The service keeps trying by itself, and `gc teams status` shows when there is one.

It refuses when the box is not signed in or not enrolled, when there is no subscription, when the service is busy reading, for ten minutes after the last use, and after five new subscriptions within four hours. After the last two it names the time from which it can be used again. Nothing calls it by itself.

To see whether it helped, note two values of `gc teams status` first: `Last notice`, and the number of `dropped` in the line `Reader`. Then somebody writes one new line in a Teams chat. When the status says `ready`, `Last notice` has moved and `dropped` has not grown, the notices carry the proof. When it says `not-hearing` and `dropped` has grown, the line's notice came without it. That the line reached the agent shows nothing, because the chats' history, which the service reads after this command, brings it too.
