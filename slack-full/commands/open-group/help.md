# gc slack open-group

`gc slack open-group --asked-in C123 --asked-message 1797617215.656249 --people U123,U456`

Run from the session whose agent will receive the group's messages. Use the
conversation and timestamp of the message asking for this group. Slack
identifies the asker, who must be a full member of this workspace. List
the other people by Slack user ID, including local guests if requested.
Slack limits groups to nine people counting the asker and the app.
For a reply, also supply `--thread-root <parent-ts>`. The timestamp in
`--asked-message` must still identify the reply itself.

The command binds the group before introducing the app. It returns JSON
with `conversation_id`, `permalink` and `existing`. Reusing the group
doesn't bring along earlier history or repeat the introduction.

The app needs `mpim:write` to open groups. Anyone can instead start a new
group message with the same people and the app in the **To** line.
