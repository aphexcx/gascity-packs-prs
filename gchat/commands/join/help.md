Usage: gc gchat join [--account NAME] --space spaces/ID
       gc gchat join --space spaces/ID --request
       gc gchat join --space spaces/ID --yes spaces/DM/messages/ID
       gc gchat join --check

Use --help or -h to display this help.

Name exactly one room by its id from the invitation, never its display name.

This command does not open a person's first direct chat with this identity.
Measured on 2026-12-30 with two accounts of one Workspace: Google refused the
read of the identity's own membership there (403), where this command stops,
and also the join itself (400, "Can't create memberships in direct messages
between human users or with an app.").

What opens such a chat is one press on Accept in Google Chat, signed in as
this identity. Before the press, check the person's address; for a person
outside the organization, ask the owner and press only after a clear yes. The
steps are in the google-chat skill, under "A person's first direct chat".

The command keeps a rule for such a chat, should Google ever show this
identity invited to it. By the answer above, Google would refuse that join too.
--space alone then tries the join with a person of this organization, with no
code and no owner's yes, when all of these hold: Google shows this identity
invited; Google types the conversation a direct message; its one other member
is a person; that person's Google Workspace domain id, as Google gives it, is
this identity's own, as the adapter learned it from Google. Google's domain id
alone decides; no mail domain and no setting does. If Google shows this
identity invited but any other of these does not hold, or the adapter has not
learned this identity's domain id yet, the chat needs the owner's code like
any room, and --space alone says so. On such a
direct chat, --request and --yes change nothing and answer no_code_needed.
UNPROVEN: that Google lists an invited identity's chat members with their
domain ids, and that a box has learned its own domain id.

--request checks the invitation and permission, then returns a one-time code
valid for 24 hours. A new request for this room replaces its previous code.
Ask the owner in a direct message, naming the room, its exact id and inviter,
and explaining that everyone in the room can write to the identity.
To say yes, the owner must reply with the code alone, nothing else (letter
case and surrounding whitespace do not matter). With the owner's yes,
pass the name of that direct message to --yes; the adapter verifies its sender,
time, direct-message space, and code for this room. A used approval is dead.

--check only checks the permission; it touches no room and needs no approval.
Desktop sign-in is not supported. The write permission is requested only by
this command; updating the pack alone does not change standing permissions.

A retry reads membership first. An already joined room needs no approval or
write token. After a failed write, request a new code and approval if the room
is still invited. Do not ask again after a no or silence unless the owner
raises the room. For a room, the actual Google self-join behavior remains
UNPROVEN; the implementation has been exercised only against fakes.

In a city with two Google Chat accounts --account NAME picks one; see "A second account" in the pack's README.
