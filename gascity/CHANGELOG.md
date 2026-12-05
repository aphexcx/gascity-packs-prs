# Changelog

## Unreleased

- `worker-worktree.sh`: a trigger bead chooses the lane's branch only when it is an open or in-progress ticket of this lane (assigned to one of the session's identities, or routed to its template). A closed ticket, another lane's ticket, or a failed bead read leaves the lane detached at the base with one WARN and no new branch, so the claim no longer binds to a closed ticket and skips the work the lane was woken for. A lane with tracked modifications is left where it is. Update the city's copy of the script to apply this (gp-9jdf).
- Add the `guard-block` fragment (`template-fragments/guard-block.template.md`), which every role prompt that composes `gc-role-worker` now reads: at a shell guard block an agent reaches the goal a safer way, never disguises the act or asks a person to run the command, and reports the act it could not do in its READY or close reason (never a file or comment a step publishes), with any secret or private message text in the command or a quoted error written as a placeholder (the bounded wait does not apply to a guard block, and one the ticket cannot finish without closes `blocked` after a single mail to the mayor).
- Update the pack's worker role and the city's copy of `worker-worktree.sh` together to recover work from a dirty lane on restart.
- `github-app-token.sh`: token charset fix (GitHub tokens contain `-`/`.`); whitespace and control characters remain rejected.
- Add `github-app-token.sh` to mint GitHub App installation tokens from environment variables or Infisical, with JSON, Git credential helper, and repository check modes; credentials remain in memory.
- Harden the helper with isolated Python imports, a reset Git credential-helper chain, scrubbed OpenSSL/curl environments, JSON-first Infisical exports with dotenv fallback, a 20-second noninteractive identity-login timeout, and a 10-minute JWT claim interval. Add offline command-flow regression coverage for these boundaries.
