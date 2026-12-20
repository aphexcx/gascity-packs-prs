# Where each fixture came from

Every fixture is Microsoft's own example payload, taken from the page named below. Each page was
saved as text on 2026-12-11, and a script took the first JSON block after the sentence quoted
here. The script re-indented the JSON; it kept every key, value and order as the page printed them.
The placeholders (`<<--SpecifiedClientState-->>`, `<secretClientState>`, `{subscription_guid}`)
and the GUIDs are Microsoft's, not ours: no fixture names a real tenant, user, chat or
subscription.

A test that needs a different clientState or resource id changes it on a copy. The shape (which
keys exist, their nesting and their types) stays Microsoft's.

| Fixture | Page | The example |
|---|---|---|
| `chat-message-created.json` | https://learn.microsoft.com/en-us/graph/teams-changenotifications-chatmessage (updated 2026-04-03) | "Notifications with resource data": "For notifications with resource data, the payload looks like the following. This payload is for a message sent in a chat." It is the encrypted notification a box's chat subscription receives: `encryptedContent` holds the message, and `validationTokens` sits beside `value`. |
| `lifecycle.json` | https://learn.microsoft.com/en-us/graph/change-notifications-lifecycle-events (updated 2026-04-07) | "Structure of a lifecycle notification". The page writes `lifecycleEvent` as the literal text "subscriptionRemoved or missed or reauthorizationRequired", and the fixture keeps it. |
| `message-basic.json` | https://learn.microsoft.com/en-us/graph/change-notifications-delivery-webhooks (updated 2026-04-22) | "Change notification example": a notification without resource data (an Outlook message), with the optional `id`. |

The decrypted chatMessage that the chat page also shows is not a fixture. The Worker never sees
the decrypted form, and that example names a person.

No test calls Microsoft. A test plays Graph by posting these payloads to the Worker.
