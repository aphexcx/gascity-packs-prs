# Pack binary releases

From the fork checkout, build both Linux architectures without publishing:

```bash
scripts/release-pack-binaries.sh gchat
scripts/release-pack-binaries.sh slack-full --commit <full-commit-sha>
```

Add `--os darwin` to build for macOS instead, Apple silicon (arm64) only:

```bash
scripts/release-pack-binaries.sh gchat --os darwin --commit <full-commit-sha>
scripts/release-pack-binaries.sh slack-full --os darwin --commit <full-commit-sha>
```

The default commit is HEAD and the default OS is `linux`. Builds use a
temporary archive of that commit, including its `pack.toml`; uncommitted edits
are excluded. Go must be installed on the build host. All binaries use
`CGO_ENABLED=0`, `-trimpath`, and stripped symbols. The Linux binaries are
static. The macOS binaries load only the system's own libraries
(`/usr/lib/libSystem.B.dylib`, `/usr/lib/libresolv.9.dylib`, and the
CoreFoundation and Security frameworks under `/System/Library/`), and the Go
linker signs them ad hoc. The script prints release, asset, SHA-256 and size
columns and writes:

| Release directory/tag | Assets (each also has `<binary>.sha256`) |
| --- | --- |
| `gchat-linux-amd64-<short-commit>` | `gc-gchat-adapter` |
| `gchat-linux-arm64-<short-commit>` | `gc-gchat-adapter` |
| `slack-full-linux-amd64-<short-commit>` | `gc-slack-adapter`, `gc-slack-cli` |
| `slack-full-linux-arm64-<short-commit>` | `gc-slack-adapter`, `gc-slack-cli` |
| `teams-linux-amd64-<short-commit>` | `gc-teams-adapter` |
| `teams-linux-arm64-<short-commit>` | `gc-teams-adapter` |
| `gchat-darwin-arm64-<short-commit>` (`--os darwin`) | `gc-gchat-adapter` |
| `slack-full-darwin-arm64-<short-commit>` (`--os darwin`) | `gc-slack-adapter`, `gc-slack-cli` |

Directories live under `dist/`. Short commits use `git rev-parse --short=8`
(longer only if necessary for uniqueness). Sidecars use `sha256sum` format
with the bare asset name; run `sha256sum -c <binary>.sha256` beside the asset.
These are the bare binary names expected by boxboxbox's image installer.
Its `PACKS_PIN`, `GCHAT_COMMIT` and `SLACK_FULL_COMMIT` must identify the source
commit used here, with the release tag's short commit for asset lookup.

After the approved PR is merged, a maintainer may add `--publish --commit
<merge-sha>` to create the releases of the chosen OS on
`aphexcx/gascity-packs-prs`: both Linux architectures, or with `--os darwin`
the one macOS release. They are prereleases titled
`<pack> <version> (<os>/<arch>)`; existing local or remote tags are refused.
A run checks only its own OS's tags, so the Linux releases of a commit do not
block its macOS release. `gh` must be authenticated for that repository.
Build-only runs need no GitHub credentials. Publishing is separate from
opening a PR. If a Linux publish stops between amd64 and arm64, delete the
first release and its tag by hand before re-running; the existing tag
otherwise blocks the retry.

Install the adapter on PATH to start either pack without Go. Each `adapter/run.sh`
loads its existing secrets configuration, then chooses the corresponding
`GC_GCHAT_ADAPTER_BIN` or `GC_SLACK_ADAPTER_BIN` exact executable path, a binary
on PATH, or the local build. An invalid explicit override fails. Relative paths
are resolved from the launch directory. Shell functions cannot shadow lookup.
Local missing/stale gchat binaries and missing Slack binaries retain their
source-build fallback.

The same prebuilt lookup covers helpers: `GC_GCHAT_ADAPTER_BIN` applies to
gchat's `adapter/run.sh`, `gc gchat auth` (including `--check`) and its doctor.
`GC_SLACK_ADAPTER_BIN` applies to Slack's adapter launcher, while
`GC_SLACK_CLI_BIN` applies to `_cli.sh` and all Slack commands routed through it
(including `import-app`). Each helper prefers its override, then the named
binary on PATH, before using or building the pack-local binary.
Empty overrides are treated as unset. The Slack doctor accepts the same
overrides and PATH binaries; a legacy `#!` wrapper named `gc-slack-cli`
anywhere on PATH is skipped, so a pack-local wrapper is rebuilt before use.

Gchat logs the selected prebuilt path and its `version` output; local and release
builds stamp `main.Version` from `gchat/pack.toml` (0.5.0). Slack's pack version is
0.0.1, but neither its adapter nor CLI has `main.Version` or a version command.
The linker flag has no effect on those binaries; Slack logs the selected path
and that version reporting is unavailable, without starting a second service.
