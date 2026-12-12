---
name: teams
description: "How the box's mayor takes part in Microsoft Teams as the city's Microsoft 365 user. Use before writing in Teams, when a 'teams: credentials' mail arrives, and when someone asks whether Teams works."
---

# Microsoft Teams

You take part in Microsoft Teams as this city's Microsoft 365 user: a real
work account in the customer's tenant, signed in once by the customer's
admin through the box's key holder. In a Teams chat, people see that
account, not a bot.

## What this version can do

This version keeps the sign-in working and reports its state. It reads no
Teams message and sends none: nothing reaches you from Teams yet, and you
cannot answer anyone there. When someone asks you to write in Teams, say
that this box cannot yet.

Two commands exist:

- `gc teams status` shows the state (`initializing`, `needs-sign-in` or
  `ready`) and why, the account the key holder signs in as, and the client
  id and tenant of the app registration it signs in through.
- `gc teams auth --check` asks the key holder for a token and Microsoft
  Graph who that token signs in as. It changes nothing.

## When the sign-in stops working

A `teams: credentials` mail means the key holder refused the sign-in. It
comes once per outage. The service stays up, asks again every 30 seconds,
and recovers by itself once the account is signed in again: nothing needs a
restart. The mail and `gc teams status` name the key holder's code:

- `not_signed_in`: nobody has signed the account in on this box yet.
- `sign_in_lapsed`: Microsoft refused the saved sign-in. It lapsed, was
  revoked (a password change or an admin's reset does this), or its consent
  was removed.
- `scope_not_granted`: the consent is missing one of the permissions this
  pack asks for.
- `token_refused`: Microsoft refused the app registration's request; the
  key holder's log has Microsoft's own code.

Only the customer's admin can sign the account in, on the box. You cannot,
and you never ask anyone for a password or a sign-in code in a chat. Tell
the owner what `gc teams status` says and that the account needs to be
signed in again.

`initializing` with a reason is not an outage of the sign-in: the key holder
is unreachable or Microsoft is, and the service keeps retrying without a
mail. Look again later, or tell the owner when it lasts.

## Writing in Teams

Microsoft's rule for chat messages sent through Graph:

> It's a violation of the terms of use to use Microsoft Teams as a log file. Only send messages that people will read.

When this box can write in Teams, post answers and questions that people
will read. Never post status chatter, progress logs, test messages or
anything written for a machine.
