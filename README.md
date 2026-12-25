# gascity-packs

A collection of opt-in [Gas City](https://github.com/gastownhall/gascity) packs.

Gas City is an orchestration-builder SDK for multi-agent coding workflows. A
*pack* is a unit of workspace configuration: agents, commands, services,
formulas, skills, hooks, template fragments, or any combination. Packs compose
through `pack.toml` imports, so a city can opt into any subset of the packs in
this repo without forking.

For the full model (cities, rigs, formulas, beads, runtime providers) see the
[Gas City README](https://github.com/gastownhall/gascity).

## Sponsors

<p align="center">
  <a href="https://blacksmith.sh/">
    <img src="docs/images/blacksmith-powered.png" alt="Powered by Blacksmith" height="40">
  </a>
</p>

## Start here: first build in about ten minutes

If you just installed Gas City and want a working multi-agent build factory,
this is the shortest path. Each step is copy-pasteable; swap names to taste.

1. **Install Gas City and start a city** (skip steps you have already done):

   ```sh
   brew install gascity
   gc init ~/my-city
   cd ~/my-city
   gc start
   ```

2. **Add the repository you want agents to work on as a rig:**

   ```sh
   git clone https://github.com/you/your-project
   cd your-project
   gc rig add .
   ```

3. **Import the base pack.** From the city directory:

   ```sh
   gc import add --name gc https://github.com/gastownhall/gascity-packs.git//gascity
   ```

   This writes the import, fetches the latest release, and pins it in
   `packs.lock` — no clone needed. (`gc import upgrade gc` moves the pin
   later; contributors hacking on the packs themselves can point `source`
   at a local clone instead.)

4. **Import the rig roles** in your city's `city.toml`. Rig-scoped imports
   are declared on the rig entry:

   ```toml
   [[rigs]]
   name = "your-project"

   [rigs.imports.gc]
   source = "https://github.com/gastownhall/gascity-packs.git//gascity/roles"
   ```

   The city-level import provides the workflow formulas and the `gc.mayor`
   coordinator skill; the rig-level `roles` import provides the worker agents
   (`gc.implementation-worker`, `gc.requirements-planner`, and friends) that
   the formulas route work to. Run `gc import install` after editing to
   fetch anything newly referenced.

5. **Run your first build.** Create a bead describing the goal, then launch
   the starter factory against it:

   ```sh
   gc bd create "Add a --json flag to the export command"
   gc sling gc.run-operator <bead-id> --on build-basic \
     --var artifact_root=plans/json-flag/build
   ```

   `build-basic` walks requirements → plan → plan review → decomposition →
   parallel implementation → a three-lane review fanout → finalize. Artifacts
   (requirements, plan, review reports, and a `factory-run.md` summary) land
   under `artifact_root` in your rig.

6. **Pick a methodology when you want more opinion.** The four methodology
   packs below replace `build-basic`'s stages with vendored, battle-tested
   processes while keeping the same launch shape — import one at city scope
   and sling its build formula instead (for example `--on bmad-build`):

   ```sh
   gc import add https://github.com/gastownhall/gascity-packs.git//bmad
   ```

   Each pack's README has its own quick start.

## Which build pack should I use?

| Pack | Process it runs | Reach for it when |
| ---- | --------------- | ----------------- |
| [gascity](./gascity) (`build-basic`) | Requirements → plan → review → decompose → implement → three-lane review | You want the default starter factory with the fewest moving parts. |
| [bmad](./bmad) (`bmad-build`) | PRD → architecture → epics/stories → readiness gate → story-by-story implementation with self-check and acceptance audit → adversarial review | You want disciplined document-first delivery with explicit story decomposition and readiness checks. |
| [compound-engineering](./compound-engineering) (`compound-build`) | Brainstorm/plan → plan review → implement → the widest reviewer-persona fanout → resolution | Review depth matters most: correctness, security, performance, migrations, and API contracts each get their own reviewer lane. |
| [superpowers](./superpowers) (`superpowers-build`) | Brainstorm → written spec approval → per-task test-driven development → spec-compliance then code-quality review | You want hard approval gates before code and strict TDD per task. |
| [gstack](./gstack) (`gstack-build`) | Office-hours intake → multi-perspective plan review → build → staff review → QA → security → release readiness | You want founder/PM-flavored gates and explicit QA + release-readiness stages before shipping. |

All five expose the same launch variables (`interaction_mode`, `review_mode`,
`drain_policy`, `push`, `open_pr`, …), so switching methodology is a one-word
change to the formula name.

## Using a pack

The canonical path is the import CLI — it writes the import, fetches the
latest release, and pins the commit in `packs.lock`:

```sh
gc import add https://github.com/gastownhall/gascity-packs.git//bmad
```

Which is equivalent to this in `city.toml` (or any pack's `pack.toml`),
followed by `gc import install`:

```toml
[imports.bmad]
source = "https://github.com/gastownhall/gascity-packs.git//bmad"
```

Contributors working on the packs themselves can clone this repo and point
`source` at a local path instead:

```toml
[imports.bmad]
source = "../gascity-packs/bmad"
```

Each pack documents its own prerequisites, import snippet, and usage.

## Codex code workers

A Gas City role agent, such as `implementation-worker`, runs on a provider,
such as `claude` or `codex`. The provider is a field on the agent.

A city can add a second instance of the same role on another provider using a
schema-2 agent directory: `agents/NAME/agent.toml` declares `scope`, `provider`,
and `max_active_sessions`. Its sibling `prompt.template.md` carries the role's
one-line template include: `{{ template "gc-role-worker" . }}` for an
implementation worker. Inline `[[agent]]` tables in `city.toml` are refused as
PackV1; use the agent directory for the additional role instance.

The implicit per-provider pool agents (`RIG/codex`, `RIG/codex-astra`, and
`RIG/claude`) carry the core pack's demo formula `mol-do-work`, which has no
worktree step. They must not receive code beads on a rig whose `AGENTS` rules
forbid working in the rig root. Route those beads to a role instance that
follows the rig's worktree discipline.

Dispatch a code bead with `gc sling --reassign RIG/implementation-worker-codex BEAD`.

## Layout

Each top-level directory is either a pack or a group of related packs:

- A directory containing `pack.toml` is itself a pack; import it by path.
- A directory without `pack.toml` groups related subpacks and typically ships
  an `all/` rollup that imports the group as one.

Browse the tree for the current set; each pack has its own README.

### Agent context packs

- [cass](./cass) adds a shared `cass-search` prompt fragment and Claude skill
  overlay for searching past coding-agent sessions.

### Oversight packs

- [oversight-rig](./oversight-rig) adds one rig-scoped project lead per rig and
  includes an optional `city-executive-status` skill for maintaining a
  shareable, Obsidian-compatible portfolio brief. Its status schedules are
  examples only and remain inactive until configured by the consuming city.

### Hands on a PC

- [windows-hands](./windows-hands) lets an assistant look, click and type on one
  Windows PC. Its first version is for a PC that nobody else uses meanwhile, with
  made-up data only.

### Build methodology packs

Raw-framework subagents become Gas City fanouts. The vendored methodology text
is treated as source material for behavior, not runtime authority: if a raw
skill says to spawn a subagent, dispatch a task tool, or invoke a plugin
command, the pack should model that work as formula steps, expansion children,
drains, or fanout/fanin lanes.

Use two mode concepts when comparing methodology packs:

- `interaction_mode` describes human participation in planning and gates:
  interactive, autonomous, or headless.
- `review_mode` describes whether review is report-only, machine handoff, or
  an interactive top-level review that may apply safe fixes.

- [gascity](./gascity) provides the `build-base` workflow contract, the
  default `build-basic` implementation, and the `build-from-*` continuation
  entrypoints for resuming a build from existing artifacts.
- [compound-engineering](./compound-engineering) imports `gascity` as `gc`
  and implements `build-base` with vendored Compound Engineering skills,
  agent personas, and Gas City-native review/finalization expansions.
- [superpowers](./superpowers) imports `gascity` as `gc` and implements
  `build-base` with vendored Superpowers skills and Gas City-native
  development/review expansions.
- [bmad](./bmad) imports `gascity` as `gc` and implements `build-base` with
  vendored BMAD Method skills and Gas City-native story/review expansions.
- [gstack](./gstack) imports `gascity` as `gc` and implements `build-base`
  with vendored garrytan/gstack office-hours, autoplan, review, QA, security,
  documentation, and release-readiness skills mapped to Gas City fanouts.

See the [build methodology framework audit](./docs/design/build-methodology-framework-audit.md)
for the current parity assessment and proposed beginner-friendly updates.

### Slack packs (tiered)

The Slack provider ships as three tiers — pick the smallest one that covers
your use case:

| Tier | Pack | Use it when |
| ---- | ---- | ----------- |
| 1 | [slack-mini](./slack-mini) | The mayor only needs to post status into a single channel. No bindings, no state. |
| 2 | [slack-channel](./slack-channel) | A few named sessions share channels with distinct identities — no slash commands or cross-rig routing. |
| 3 | [slack-full](./slack-full) | Slash commands, interactive modals/buttons, peer fanout, launcher-mode spawning, or multi-rig channel routing. |

See the [tiering design memo](./docs/design/slack-pack-tiering.md) for the
rationale.

### Google Chat pack

- [gchat](./gchat) is the Google Chat provider: one Workspace user identity
  speaks for the city's agents. It receives DMs, messages in joined spaces,
  edits, deletions, reactions and attachments through the Workspace Events API
  and Pub/Sub streaming pull, and sends text, files and reactions through the
  Chat API. There is no public listener or webhook; gc supervises the Go
  adapter and proxies its private Unix socket. See its README for the
  Google-side setup checklist.

### Microsoft Teams pack

- [teams](./teams) is the Microsoft Teams provider, first slice: one
  Microsoft 365 user account, signed in through the box's key holder, which
  keeps the sign-in and serves Microsoft Graph access tokens over a Unix
  socket. This version keeps the token, reports the sign-in's state
  (`gc teams status`, `gc teams auth --check`, a doctor row) and mails the
  configured agent once when the sign-in stops working. It reads and sends no
  Teams message yet; see its README for what is built and what is not.

### Contributor workflow packs

Discipline for sending good work *to* another repo — planning, building,
reviewing, and shipping the PRs your city authors.

- [pr-pipeline](./pr-pipeline) ships the author-side PR workflows as formulas
  (and four wrapper `pr` commands): plan an issue into a structured plan, map a
  change's blast radius, self-review an outgoing PR against an 11-category
  scorecard, and run a pre-push gate. None of them push or open PRs.
- [contributing-to-gascity](./contributing-to-gascity) stitches the full
  external-contributor lifecycle for `gastownhall/gascity` — write a good issue,
  find priority work, plan the implementation, fine-tune the diff, self-review —
  into one map. It is self-contained: Gas City's standards are baked into the
  skill text and it imports no other pack. Reach for `pr-pipeline` instead when
  you want the generic, standards-agnostic PR workflow.

## Contributing

Issues and pull requests are welcome. When a pack's surface changes, update
its README in the same PR so the docs stay current with the code.

### Running the tests

```sh
make test            # every pytest suite CI runs
make test-gascity    # tests/ and gascity/tests/ only
```

`make test` uses `python3 -m pytest` when pytest, PyYAML and jsonschema
import, and otherwise `uv run --with pytest --with pyyaml --with jsonschema
python3 -m pytest` (a Homebrew python3 ships no pytest). Set `PYTHON=` to
pick the interpreter and `PYTEST_ARGS=` to pass options.

Gastown's shell suite uses Bash 5, GNU sed/coreutils, Python 3.11+, jq,
and ripgrep (CI installs ripgrep explicitly). Run the same loop as CI:
`GC_NO_INSTALL=1 bash -e -c 'for test_script in gastown/tests/test_*.sh; do bash "$test_script"; done'`.
On macOS, put Homebrew Bash and the GNU tools' `libexec/gnubin` directories
first on PATH and use a physical temporary path, such as `TMPDIR=/private/tmp`,
because the artifact safety checks deliberately reject redirected roots.
The collision and redirected-root tests must reach their named safety guards;
an unrelated stub failure is not a passing refusal. No shell assertions are waived.

### Validating an upstream twin

1. Read the upstream checkout's CI and run its `python3 -m pytest` command (for a Slack-only twin, `python3 -m pytest slack-full/tests -q`); upstream at `520e95cb` has no `make test` target.
2. Reuse the cached uv environment offline: find its `pyvenv.cfg` with `rg --files --hidden --no-ignore "$(uv cache dir)" -g pyvenv.cfg`, set `TEST_PYTHON` to that environment's `bin/python3`, verify `"$TEST_PYTHON" -c 'import pytest, yaml, jsonschema'`, and `export PATH="${TEST_PYTHON%/*}:$PATH"` so subprocesses also use it; `GC_NO_INSTALL=1` rejects `uv run --with` even with `--offline`.
3. For older `run.sh` GOPATH tests, use `env -u GC_TEMPLATE GC_NO_INSTALL=1 TMPDIR="${TMPDIR%/}" "$TEST_PYTHON" -m pytest slack-full/tests -q`; after porting the normalization fix, test with and without the trailing slash.
4. Treat exit 0 from `git apply --cached --3way --check` as applicability only: read and resolve any textual conflict report, then verify the actual applied index has no unmerged entries (`git ls-files -u`) before testing.
5. Check prerequisites before transplanting: the `gp-obim` twin needed the fork's emoji-normalization helpers, generated standard-name table, and tests from `d1348d0f` before the keyed matching fixes; see its [upstream evidence](assets/pr-evidence/gp-obim/upstream-README.md).

### Publishing registry releases

Registry releases are content-addressed. Use the Make targets so the release
commit and hash are stamped by `gc` instead of hand-authored:

```sh
GC=/path/to/gc make registry-publish \
  PACK=slack-mini \
  VERSION=0.1.1 \
  DESCRIPTION="Release summary."
```

`GC` defaults to `gc`, so local testing can point it at an uninstalled build.
`REGISTRY_COMMIT` defaults to `HEAD`, and only tracked files at that commit are
hashed; commit pack content before publishing. For new packs, also pass
`PACK_DESCRIPTION="..."`. To withdraw a bad consumed release without rewriting
it:

```sh
make registry-withdraw \
  PACK=slack-mini \
  VERSION=0.1.0 \
  REASON="Superseded by 0.1.1."
```

Before opening a PR, run:

```sh
make registry-format-validate
GC=/path/to/gc make registry-validate
```

### Publishing a pack to the registry

> **`registry.toml` describes packs that live in this repository only.** Its
> `source` must be a `https://github.com/gastownhall/gascity-packs/tree/<ref>/<dir>`
> URL (or the bare repository URL for a root pack) — anything else is rejected,
> because the content hash can only be verified against this repository's own
> history. If your pack lives in **your** repo, you do not need a PR here: publish
> it directly to the Gas City registry under a scoped `<owner>/<pack>` name and you
> keep ownership of it.

`registry.toml` is the public catalog. Each `[[pack.release]]` carries a
content hash that `validate_registry.py` enforces against the pack tree at the
pinned `commit`. To register a new pack, commit it on your branch, then mint a
ready-to-paste entry with the canonical hash:

```bash
# Print just the content hash for a pack at a given commit (default: HEAD)
python3 validate_registry.py --compute <pack> --commit <ref>

# Print a full [[pack]] block to paste into registry.toml
python3 validate_registry.py --emit-entry <pack> \
  --version 0.1.0 \
  --pack-description "One-line catalog description." \
  --release-description "Initial <pack> pack release."

# Validate the catalog (default, no-arg invocation — same as CI)
python3 validate_registry.py
```

The hash is derived from a sorted manifest of each tracked file's relative
path, mode, and blob SHA-256 — so it is deterministic and reproducible. A
maintainer re-pins releases to a single published commit at release time.

### Release compatibility and inference gates

Supported pack releases are also gated by the registry-driven compatibility
smoke in `scripts/pack_release_compat.py` and the
`Pack Release Compatibility` workflow. First-class supported packs also have a
model-backed formula gate in `scripts/gascity_pack_inference_gate.py`, plus a
scheduled supported-pack nightly workflow. See
[Release Compatibility Testing](./docs/design/release-compatibility-testing.md)
for the release-time and nightly test contract.
