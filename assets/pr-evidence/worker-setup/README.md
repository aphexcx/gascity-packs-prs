# Worker setup verification

## Guard decisions

Each line was supplied as data on standard input to `dcg test --stdin --explain`
with dcg 0.17.2. Repeating the run with `--dialect posix` gave the same
decisions and rule IDs. Explain mode returned zero even on denial, so the
excerpts below use its decision field. Timing and pipeline traces are omitted.

### Previous commands

The first input reproduces the variadic Python helper used for lane checks.
The second redirects to a path containing a shell variable. Both were refused.

```text
Input:      python3 -I -c 'import os, subprocess; lane = os.environ["GC_DIR"]; git = lambda *args: subprocess.check_output(["git", "-C", lane, *args], text=True).strip(); print(git("rev-parse", "--show-toplevel"), git("rev-parse", "--git-common-dir"), git("branch", "--show-current"))'
Decision: DENY
Rule ID:    heredoc.python:subprocess_check_output.argv_unverified

Input:      gc bd show "$CLAIMED_BEAD_ID" --json > "$EVIDENCE_DIR/claim.json"
Decision: DENY
Rule ID:    core.filesystem:redirect-truncate-dynamic-path
```

### Rendered commands

All eight were allowed. Each input below matches a line from the strict
`gc prime` render of `fixture/gc.implementation-worker` in the integration
fixture. The first five lines come from Workspace and the last three from Claim.

```text
Input:      printf '%s\n' "$GC_DIR" "$GC_RIG_ROOT"
Decision: ALLOW

Input:      pwd -P
Decision: ALLOW

Input:      git -C /work/lane rev-parse --show-toplevel
Decision: ALLOW

Input:      git -C /work/lane rev-parse --git-common-dir
Decision: ALLOW

Input:      git -C /work/lane branch --show-current
Decision: ALLOW

Input:      mkdir -p /abs/literal
Decision: ALLOW

Input:      gc bd show ID --json | dcg create-new /abs/literal/claim.json
Decision: ALLOW

Input:      jq -er '.[0] | select(.id == "ID") | .description' /abs/literal/claim.json
Decision: ALLOW
```

## Rendered worker excerpts

### Workspace

```bash
printf '%s\n' "$GC_DIR" "$GC_RIG_ROOT"
pwd -P
git -C /work/lane rev-parse --show-toplevel
git -C /work/lane rev-parse --git-common-dir
git -C /work/lane branch --show-current
```

### Claim

```bash
mkdir -p /abs/literal
gc bd show ID --json | dcg create-new /abs/literal/claim.json
jq -er '.[0] | select(.id == "ID") | .description' /abs/literal/claim.json
```

With the actual lane path substituted, the physical directory and Git
top level matched. The lane was outside the rig root, the common directory
was the rig's `.git`, and the final command printed the expected branch.
The capture created a new file and the ID filter returned the claimed
description. A second create on the same path exited 1 and left the bytes
unchanged. With a different ID, jq exited 4 and printed nothing. Live
status and comment reads still go to the store.

## Regression tests

```sh
GC_TEST_BIN="$(command -v gc)" make test-gascity PYTEST_ARGS="-q -k 'test_session_outside_a_lane or test_claim_evidence_uses or test_role_prompts_render_public_worker_fragment'"
```

Before the fragment change, all ten failed. Both static checks failed and
the eight real renders lacked the literal command block. After the change,
all ten passed with 1,426 deselected. The broader worker run also passed.

```sh
GC_TEST_BIN="$(command -v gc)" make test-gascity PYTEST_ARGS="-q -k 'test_gc_role_worker_fragment or test_role_prompts_render_public_worker_fragment'"
```

```text
75 passed, 1361 deselected in 22.76s
```
