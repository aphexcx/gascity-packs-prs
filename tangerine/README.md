# Tangerine

Agents can use Tangerine over stdio MCP to look up properties, residents and
units, triage calls and manage work orders. The store stays on this box.

We maintain this pack. [Tangerine](https://github.com/madebywelch/tangerine)
is published by madebywelch. The pack builds and runs the publisher's code
unchanged under AGPL-3.0 at v0.1.0, commit `7e95d142`.
[The source pin](assets/source.pin) gives the full commit ID.

## Install and check

After importing the pack as `tangerine`, run these commands in the city.

```sh
gc tangerine install
gc tangerine check
```

Installation needs Git, curl, tar and a SHA-256 utility on Linux or macOS.
It verifies the source commit and the Node.js 24.22.3 download, builds with
the locked dependencies and sets up the local store. Run install again after
a pack update. It skips the build when the same commit is already installed.
The check prints the installed version and lists the MCP tools.

A session that was already running when install ran must be restarted before it
can use Tangerine.

If the store has no organization, install makes one named `Default organization`
and keeps no copy of its API key. Do not make a second one: the MCP server
does not start on a store that holds more than one.

## Settings

The city keeps the app, runtime, store and settings in `.gc/runtime/packs/tangerine/`.
Installation creates an empty `tangerine.env` there with mode 0600.
Local lookups and the check need no keys. For triage, set `TANGERINE_LLM_PROVIDER`
and the matching `ANTHROPIC_API_KEY`, `OPENAI_API_KEY` or `OPENROUTER_API_KEY`
in that file. Keep values out of chat and logs.
