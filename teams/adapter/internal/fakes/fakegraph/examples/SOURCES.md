# Where each example came from

Each file is Microsoft's own example body from the page named below, saved as
text on 2026-12-25 and cut out by a script that kept every key, value and
order. The ids and names are Microsoft's: none names a real company, user or
chat of ours.

| File | Page (learn.microsoft.com/en-us/graph/api/) | Example |
| --- | --- | --- |
| `start-one-to-one-by-sign-in-name.request.json` | `chat-post` (updated 2025-12-03) | 5, one-on-one chat using user principal name |
| `start-one-to-one-with-outsider.*.json` | `chat-post` | 7, one-on-one chat with a federated user |
| `start-group.*.json` | `chat-post` | 2, group chat |
| `add-member.request.json` | `chat-post-members` (updated 2025-07-23) | 2, sharing no chat history |
| `add-outsider.request.json` | `chat-post-members` | 6, out-of-tenant external user |
| `members.response.json` | `chat-list-members` (updated 2026-06-19) | the page's one example |

Adding a member answers 201 with a `Location` header and no body.
