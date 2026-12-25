---
name: tangerine
description: Use Tangerine for properties, residents, units, calls, triage and work orders.
---

# Tangerine

Run `gc tangerine install` in the city if Tangerine is missing or the pack was updated.
A session that was already running when install ran must be restarted before it can use Tangerine.
Install makes the one organization the store needs. Never call `organization_create`:
the MCP server does not start on a store that holds more than one.
Before using any Tangerine tool, read the publisher's guide for the installed build
at `.gc/runtime/packs/tangerine/app/skills/tangerine/SKILL.md` relative to the city root.
If the guide is missing, stop and check the installation with `gc tangerine check`.
Keep settings and keys out of chat and logs.
