# Changelog

## Unreleased

- The worker prompt (`gc-role-worker`) says what gc's exit 4 to a `gc mail send --notify` or `gc mail reply --notify` means: the mail is stored and only the recipient's wake was not queued. A worker never sends it again and never records it as failed; it runs the nudge command from gc's last line once. Each of the five places that tell a worker what to do when a send fails now leaves exit 4 out.
- The worker's postmortem note names first, under RULE, the check that now fails on the mistake (`CHECK:` with its path, a city file as `$GC_CITY_PATH/<path>` and never the expanded path), and proposes a written rule only when no check can catch it, with `JUDGMENT:` why on its own line.
- Add the `guard-block` fragment (`template-fragments/guard-block.template.md`), which every role prompt that composes `gc-role-worker` now reads: at a shell guard block an agent reaches the goal a safer way, never disguises the act or asks a person to run the command, and reports the act it could not do in its READY or close reason (never a file or comment a step publishes), with any secret or private message text in the command or a quoted error written as a placeholder (the bounded wait does not apply to a guard block, and one the ticket cannot finish without closes `blocked` after a single mail to the mayor).
- Update the pack's worker role and the city's copy of `worker-worktree.sh` together to recover work from a dirty lane on restart.
- `github-app-token.sh`: token charset fix (GitHub tokens contain `-`/`.`); whitespace and control characters remain rejected.
- Add `github-app-token.sh` to mint GitHub App installation tokens from environment variables or Infisical, with JSON, Git credential helper, and repository check modes; credentials remain in memory.
- Harden the helper with isolated Python imports, a reset Git credential-helper chain, scrubbed OpenSSL/curl environments, JSON-first Infisical exports with dotenv fallback, a 20-second noninteractive identity-login timeout, and a 10-minute JWT claim interval. Add offline command-flow regression coverage for these boundaries.
