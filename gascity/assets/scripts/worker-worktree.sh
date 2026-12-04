#!/bin/sh
# worker-worktree.sh — make a worker session's working directory a git
# worktree of its rig, before the first turn.
#
# Built to run as a Gas City agent `pre_start` command. gc creates `work_dir`
# and stages start files BEFORE pre_start runs with cwd = $GC_DIR. Later
# pre_start commands materialize skills/hooks before starting the provider.
#
#   # agents/<name>/agent.toml (or a [[patches.agent]] entry)
#   work_dir  = ".worktrees/{{.Rig}}/lane-{{.AgentBase}}"
#   pre_start = ["sh {{.CityRoot}}/.gc/scripts/worker-worktree.sh"]
#
# Inputs (flags win over environment):
#   --workdir DIR    directory to turn into a worktree   (default $GC_DIR, else $PWD)
#   --rig-root DIR   the rig checkout whose repository to use (default $GC_RIG_ROOT)
#   --bead ID        bead whose branch to reuse or create (default $GC_TRIGGER_BEAD_ID;
#                    empty leaves the worktree detached at --base; only an open ticket
#                    of this lane gets its branch, see "Trigger bead" below)
#   --base REF       start point for a new branch (default <remote>/HEAD, else <remote>/main)
#   --remote NAME    remote to fetch and match branches on (default origin)
#   --no-fetch       do not fetch before resolving refs
#   WORKER_WORKTREE_LOCK_WAIT  seconds to wait for another run on the same repository (default 120)
#   WORKER_WORKTREE_GC  the gc that reads the trigger bead (default: gc on PATH)
#   WORKER_WORKTREE_BEAD_READ_WAIT  whole seconds the bead read may take (default 2, at least 1)
#   GC_SESSION_ID, GC_SESSION_NAME, GC_ALIAS, GC_AGENT, GC_TEMPLATE  this lane's identities
#                    (gc exports them to the session's pre_start)
#
# Contract:
#   * One path, serialized. Every run on a repository takes the lock
#     <git common dir>/worker-worktree.lock (mkdir) before it reads or changes
#     anything and releases it on exit. A stale lock (owner dead or a zombie, or
#     no owner published for two minutes) is cleared only under a second,
#     atomic reclaim lock and only after re-checking it is still the same stale
#     lock, so two contenders cannot both clear it and a live lock is never
#     removed; a reclaim lock stuck for two minutes fails the run closed. Two
#     sessions preparing lanes at once therefore cannot race on branch
#     creation, on the same lane, or on the aside destination.
#   * The work dir is resolved on the real filesystem: it must exist, or its
#     parent must exist and its last component must be a plain name (no `.`,
#     `..`, or deeper missing levels). Symlinks resolve. The rig root itself,
#     anything inside it, and any ancestor of it are refused before any change.
#   * The rig root's working tree is never touched: the script only reads
#     refs, fetches, and registers worktrees from it.
#   * Nothing is deleted. A non-empty work dir that is not a git checkout is
#     moved to <workdir>.aside-<utc stamp>, unless it contains only gc's known
#     staged start files (kept in place); a worktree of this repository with
#     tracked modifications is moved aside the same way (through `git worktree
#     move`, so registration follows; if git refuses, e.g. locked, the script
#     fails in place); a branch switch that would overwrite an ignored file
#     (`git switch --no-overwrite-ignore`) moves the worktree aside instead. A
#     checkout of ANOTHER repository at the work dir is refused, not moved.
#     Untracked files (staged skills, hooks, node_modules) do not count as
#     modifications and ride along on a branch switch.
#     After an aside, copy regular, untracked files at gc's managed startup
#     destinations into the fresh lane before the checkout collision check.
#   * Trigger bead: gc can hand a start the id of a ticket that has since
#     closed (a session keeps its last trigger stamp), and a lane on that
#     ticket's branch makes the claim bind to it and skip the ticket the lane
#     was woken for. So the bead is read once, before the lock
#     (`gc bd show BEAD --json`, cwd = the rig root, python3 kills it after
#     WORKER_WORKTREE_BEAD_READ_WAIT seconds), and its branch is reused or
#     created only when its status is open or in_progress AND it is this
#     lane's: its assignee is $GC_SESSION_ID, $GC_SESSION_NAME, $GC_ALIAS or
#     $GC_AGENT, or its gc.routed_to is $GC_TEMPLATE. Otherwise (another
#     status, another lane's ticket, or a read that failed: no gc, no python3,
#     a timeout, or an answer that is not that one bead) the start takes the
#     no-bead path below, makes no branch for the bead, and prints one WARN
#     naming the bead and why. A worktree of this repository with tracked
#     modifications is then left exactly where it is (no switch, no aside)
#     and the one WARN also names the bead's status and the count of modified
#     files. Untracked files never count. After the claim, the worker takes
#     the claimed bead's branch as it does with no trigger bead.
#   * Bead branch: exactly one branch (local or on the remote) whose name
#     contains the bead id as a whole token — `gp-abc1`, `fix/gp-abc1-x`, never
#     `gp-abc10` — is reused. None: a new branch named <bead id> is created
#     from --base. Several: keep a clean lane's current candidate, else use
#     the exact bead name, else fail closed and list them. Log the chosen rule.
#   * If this run just moved the lane aside on its bead branch, detach that
#     aside at the same commit and list its tracked edits for recovery. The
#     restarted lane takes the branch. For any other holder, or if the aside
#     cannot detach safely, leave the lane detached at the tip and name the
#     holder so the worker can follow the role's held-branch rule.
#   * No bead: the work dir is detached at --base, whatever branch it was on
#     (the branch itself is kept; nothing is deleted).
#   * Idempotent for a clean work dir already on the requested branch (or
#     detached at the requested commit): re-running changes nothing besides
#     the fetch (and reads the bead). The result is verified before the script
#     reports success.
#   * On success prints one line: WORKTREE <dir> <branch|detached> <head sha>.

set -eu

log() { printf 'worker-worktree: %s\n' "$*" >&2; }
warn() { printf 'worker-worktree: WARN %s\n' "$*" >&2; }
die() { printf 'worker-worktree: ERROR %s\n' "$*" >&2; exit 1; }

WORKDIR="${GC_DIR:-}"
RIG_ROOT="${GC_RIG_ROOT:-}"
BEAD="${GC_TRIGGER_BEAD_ID:-}"
BASE=""
REMOTE="origin"
FETCH=1
LOCK_WAIT="${WORKER_WORKTREE_LOCK_WAIT:-120}"
GC_BIN="${WORKER_WORKTREE_GC:-}"
READ_WAIT="${WORKER_WORKTREE_BEAD_READ_WAIT:-2}"

while [ "$#" -gt 0 ]; do
    case "$1" in
        --workdir) [ "$#" -ge 2 ] || die "--workdir needs a value"; WORKDIR="$2"; shift 2 ;;
        --workdir=*) WORKDIR="${1#--workdir=}"; shift ;;
        --rig-root) [ "$#" -ge 2 ] || die "--rig-root needs a value"; RIG_ROOT="$2"; shift 2 ;;
        --rig-root=*) RIG_ROOT="${1#--rig-root=}"; shift ;;
        --bead) [ "$#" -ge 2 ] || die "--bead needs a value"; BEAD="$2"; shift 2 ;;
        --bead=*) BEAD="${1#--bead=}"; shift ;;
        --base) [ "$#" -ge 2 ] || die "--base needs a value"; BASE="$2"; shift 2 ;;
        --base=*) BASE="${1#--base=}"; shift ;;
        --remote) [ "$#" -ge 2 ] || die "--remote needs a value"; REMOTE="$2"; shift 2 ;;
        --remote=*) REMOTE="${1#--remote=}"; shift ;;
        --no-fetch) FETCH=0; shift ;;
        -h|--help) sed -n '2,/^$/p' "$0" | sed 's/^# \{0,1\}//'; exit 0 ;;
        *) die "unknown argument: $1" ;;
    esac
done

[ -n "$WORKDIR" ] || WORKDIR="$PWD"
[ -n "$RIG_ROOT" ] || die "no rig root: pass --rig-root or set GC_RIG_ROOT"
[ -d "$RIG_ROOT" ] || die "rig root is not a directory: $RIG_ROOT"
command -v git >/dev/null 2>&1 || die "git is required on PATH"

# abs DIR: absolute, symlink-resolved path of an existing directory, with `..`
# resolved physically (cd -P), so "<symlink>/.." lands where the kernel puts it.
# Callers check the exit status; a failure is never silently folded into a path.
abs() { (cd -P "$1" 2>/dev/null && pwd -P); }

# --- resolve and check paths, before anything else --------------------------------

RIG_ROOT="$(abs "$RIG_ROOT")" || die "cannot enter rig root: $RIG_ROOT"

case "$WORKDIR" in
    /*) ;;
    *) WORKDIR="$PWD/$WORKDIR" ;;
esac
while [ "${WORKDIR%/}" != "$WORKDIR" ] && [ "$WORKDIR" != "/" ]; do WORKDIR="${WORKDIR%/}"; done
if [ -d "$WORKDIR" ]; then
    WORKDIR="$(abs "$WORKDIR")" || die "cannot enter work dir: $WORKDIR"
else
    leaf="${WORKDIR##*/}"
    parent="${WORKDIR%/*}"
    [ -n "$parent" ] || parent="/"
    case "$leaf" in
        ""|.|..) die "work dir must end in a plain directory name: $WORKDIR" ;;
    esac
    [ -d "$parent" ] || die "parent of work dir does not exist: $parent (gc creates work_dir before pre_start; create the parent first)"
    parent="$(abs "$parent")" || die "cannot enter parent of work dir: $parent"
    WORKDIR="$parent/$leaf"
fi

[ "$WORKDIR" != "$RIG_ROOT" ] || die "work dir is the rig root; give the agent a work_dir outside it"
case "$WORKDIR/" in
    "$RIG_ROOT"/*) die "work dir $WORKDIR is inside the rig root $RIG_ROOT" ;;
esac
case "$RIG_ROOT/" in
    "$WORKDIR"/*) die "work dir $WORKDIR is an ancestor of the rig root $RIG_ROOT" ;;
esac

RIG_COMMON="$(git -C "$RIG_ROOT" rev-parse --git-common-dir 2>/dev/null)" \
    || die "rig root is not a git repository: $RIG_ROOT"
case "$RIG_COMMON" in
    /*) ;;
    *) RIG_COMMON="$RIG_ROOT/$RIG_COMMON" ;;
esac
RIG_COMMON="$(abs "$RIG_COMMON")" || die "cannot resolve the rig's git dir"

git_rig() { git -C "$RIG_ROOT" "$@"; }

# --- the trigger bead: read it once, before the lock (gp-9jdf) ------------------------
# The read touches no repository, so it runs before the lock and never holds
# another lane's start. python3 runs gc in its own session and kills that
# process group at the deadline. It prints three lines: the verdict (ours,
# other or unread), the bead's status (unknown when unread) and why. Only
# `ours` lets the bead choose the branch; the decision is made here alone.
BEAD_READER='
import json, os, signal, subprocess, sys, tempfile
gc, bead, rig, wait = sys.argv[1], sys.argv[2], sys.argv[3], int(sys.argv[4])
def say(verdict, status, why):
    sys.stdout.write("%s\n%s\n%s\n" % (verdict, " ".join(str(status).split()) or "unknown", " ".join(why.split())))
    sys.exit(0)
# gc writes into unlinked files, and the read waits for gc itself to exit: a
# bd child that gc starts in its own session may keep its output open long
# after gc has answered, and pipes would make the answer wait for that child.
out_f, err_f = tempfile.TemporaryFile(), tempfile.TemporaryFile()
try:
    p = subprocess.Popen([gc, "bd", "show", bead, "--json"], cwd=rig, stdin=subprocess.DEVNULL,
                         stdout=out_f, stderr=err_f, start_new_session=True)
except OSError as e:
    say("unread", "unknown", "cannot run %s: %s" % (gc, e.strerror or e))
try:
    p.wait(timeout=wait)
except subprocess.TimeoutExpired:
    try:
        os.killpg(p.pid, signal.SIGKILL)
    except OSError:
        pass
    p.wait()
    say("unread", "unknown", "gc bd show took over %d s" % wait)
out_f.seek(0)
err_f.seek(0)
out, err = out_f.read(), err_f.read()
if p.returncode != 0:
    lines = [l.strip() for l in err.decode("utf-8", "replace").splitlines() if l.strip()]
    told = [l for l in lines if not l.startswith(("gc bd: ", "Hint:"))]
    say("unread", "unknown", "gc bd show exited %d%s" % (p.returncode, (": " + told[0][:200]) if told else ""))
try:
    d = json.loads(out)
except ValueError:
    say("unread", "unknown", "gc bd show printed no JSON")
if isinstance(d, list) and len(d) == 1:
    d = d[0]
if not isinstance(d, dict) or d.get("id") != bead:
    got = d.get("id") if isinstance(d, dict) else None
    say("unread", "unknown", "gc bd show answered %s, not the one bead %s" % (got if isinstance(got, str) else "no single bead", bead))
status, assignee, meta = d.get("status"), d.get("assignee") or "", d.get("metadata") or {}
routed = meta.get("gc.routed_to") or "" if isinstance(meta, dict) else None
if not isinstance(status, str) or not status.strip() or not isinstance(assignee, str) or not isinstance(routed, str):
    say("unread", "unknown", "gc bd show answered a bead without a usable status, assignee or gc.routed_to")
status, assignee, routed = status.strip(), assignee.strip(), routed.strip()
if status not in ("open", "in_progress"):
    say("other", status, "it is %s, not open or in_progress" % status)
mine = set(os.environ.get(k, "").strip() for k in ("GC_SESSION_ID", "GC_SESSION_NAME", "GC_ALIAS", "GC_AGENT")) - {""}
template = os.environ.get("GC_TEMPLATE", "").strip()
if assignee in mine or (routed and routed == template):
    say("ours", status, "")
say("other", status, "it is %s but assigned to %s and routed to %s, not to this lane" % (status, assignee or "nobody", routed or "nowhere"))
'
BEAD_VERDICT=""
BEAD_WHY=""
read_trigger_bead() {
    BEAD_VERDICT=unread
    py="$(command -v python3 2>/dev/null || true)"
    # The read runs from the rig root; a relative gc path names one from
    # where this start began (the lane, gc's cwd for pre_start).
    case "$GC_BIN" in
        '')  GC_BIN="$(command -v gc 2>/dev/null || true)" ;;
        /*)  ;;
        */*) GC_BIN="$PWD/$GC_BIN" ;;
        *)   GC_BIN="$(command -v "$GC_BIN" 2>/dev/null || printf '%s' "$GC_BIN")" ;;
    esac
    if [ -z "$py" ]; then BEAD_WHY="no python3 on PATH"; return 0; fi
    if [ -z "$GC_BIN" ]; then BEAD_WHY="no gc on PATH; WORKER_WORKTREE_GC names one"; return 0; fi
    wait_ok=0
    case "$READ_WAIT" in
        ''|*[!0-9]*) ;;
        *) if [ "$READ_WAIT" -gt 0 ] 2>/dev/null; then wait_ok=1; fi ;;
    esac
    if [ "$wait_ok" -eq 0 ]; then
        log "WORKER_WORKTREE_BEAD_READ_WAIT=$READ_WAIT is not a whole number of seconds from 1; using 2"
        READ_WAIT=2
    fi
    rb="$("$py" -I -c "$BEAD_READER" "$GC_BIN" "$BEAD" "$RIG_ROOT" "$READ_WAIT" 2>&1)" || true
    BEAD_VERDICT="$(printf '%s\n' "$rb" | sed -n 1p)"
    BEAD_WHY="$(printf '%s\n' "$rb" | sed -n 3p)"
    case "$BEAD_VERDICT" in
        ours|other|unread) ;;
        *) BEAD_VERDICT=unread
           BEAD_WHY="the bead reader failed: $(printf '%s\n' "$rb" | grep . | tail -1 | cut -c1-200)" ;;
    esac
}
[ -z "$BEAD" ] || read_trigger_bead

# --- lock: one run per repository at a time -----------------------------------------
# mkdir is the atomic acquire. A stale lock (owner pid dead or a zombie, or no
# owner published for over two minutes) is cleared only by the contender that
# wins a second mkdir, the reclaim lock, and only after it re-reads the lock
# and finds it still stale: a contender that observed the stale lock, lost the
# race, and arrives late finds a live owner (or no lock) under the reclaim lock
# and does nothing. So a live lock is never removed by a late contender. A
# reclaim lock left by a crash is never removed automatically (removing it by
# age would reopen the same race one level down): after two minutes the script
# fails closed and names the directory for an operator. Test-only pauses
# (WORKER_WORKTREE_TEST_PAUSE_BEFORE_RECLAIM / _AFTER_ACQUIRE, seconds) exist so
# the two-contender interleavings can be exercised deterministically.

LOCK="$RIG_COMMON/worker-worktree.lock"
LOCKED=0
release_lock() {
    if [ "$LOCKED" -eq 1 ]; then
        rm -f "$LOCK/pid" 2>/dev/null || true
        rmdir "$LOCK" 2>/dev/null || true
        LOCKED=0
    fi
}

# lock_is_stale: the lock at $LOCK has a dead/zombie owner, or no owner for
# over two minutes (a run died between mkdir and the pid write; a live run
# publishes within milliseconds). Sets `owner`.
lock_is_stale() {
    [ -d "$LOCK" ] || return 1
    owner="$(cat "$LOCK/pid" 2>/dev/null || true)"
    if [ -n "$owner" ]; then
        ! kill -0 "$owner" 2>/dev/null || owner_is_zombie "$owner"
    else
        [ -n "$(find "$LOCK" -maxdepth 0 -mmin +2 2>/dev/null)" ]
    fi
}

RECLAIM="$LOCK.reclaim"
# reclaim_stale_lock: clear $LOCK if, under the reclaim lock, it is still stale.
# Returns 0 when something was cleared, 1 otherwise (lost the reclaim race, the
# lock turned out live or gone, or the reclaim lock itself is stuck).
reclaim_stale_lock() {
    if ! mkdir "$RECLAIM" 2>/dev/null; then
        # Someone else is reclaiming. A reclaim lock older than two minutes is a
        # crash residue; it is not removed here (two contenders removing it would
        # race exactly like the primary lock) — fail closed and name it.
        if [ -n "$(find "$RECLAIM" -maxdepth 0 -mmin +2 2>/dev/null)" ]; then
            die "stale reclaim lock $RECLAIM is older than two minutes; remove it by hand after checking no worker-worktree run is alive"
        fi
        return 1
    fi
    cleared=1
    if lock_is_stale; then
        warn "clearing stale lock $LOCK (owner pid ${owner:-none})"
        rm -f "$LOCK/pid" 2>/dev/null || true
        rmdir "$LOCK" 2>/dev/null && cleared=0
    fi
    rmdir "$RECLAIM" 2>/dev/null || true
    return "$cleared"
}
trap 'release_lock' EXIT
trap 'release_lock; exit 129' HUP
trap 'release_lock; exit 130' INT
trap 'release_lock; exit 143' TERM

owner_is_zombie() {
    case "$(ps -o stat= -p "$1" 2>/dev/null | tr -d ' ')" in
        Z*) return 0 ;;
        *) return 1 ;;
    esac
}

waited=0
while :; do
    if mkdir "$LOCK" 2>/dev/null; then
        LOCKED=1
        printf '%s\n' "$$" > "$LOCK/pid"
        [ -z "${WORKER_WORKTREE_TEST_PAUSE_AFTER_ACQUIRE:-}" ] || sleep "$WORKER_WORKTREE_TEST_PAUSE_AFTER_ACQUIRE"
        break
    fi
    if lock_is_stale; then
        if [ -n "${WORKER_WORKTREE_TEST_PAUSE_BEFORE_RECLAIM:-}" ]; then
            log "TEST pausing before reclaim"
            sleep "$WORKER_WORKTREE_TEST_PAUSE_BEFORE_RECLAIM"
        fi
        if reclaim_stale_lock; then
            continue
        fi
    fi
    # Live lock, or a reclaim that did not clear anything: bounded wait.
    [ "$waited" -lt "$LOCK_WAIT" ] || die "another worker-worktree run (pid ${owner:-unknown}) has held $LOCK for ${LOCK_WAIT}s"
    [ "$waited" -gt 0 ] || log "waiting for another run on this repository (pid ${owner:-unknown})"
    sleep 1
    waited=$((waited + 1))
done

# --- refs -------------------------------------------------------------------------------

if [ "$FETCH" -eq 1 ]; then
    if ! git_rig fetch --quiet --prune "$REMOTE" 2>/dev/null; then
        warn "fetch from $REMOTE failed; continuing with the refs already present"
    fi
fi

# A generated base is a FULL ref: git resolves a bare `origin/main` tag-first,
# so a tag named `origin/main` would move every new branch's base. An explicit
# --base REF is the operator's and is taken as given.
if [ -z "$BASE" ]; then
    if BASE="$(git_rig symbolic-ref --quiet "refs/remotes/$REMOTE/HEAD" 2>/dev/null)"; then
        :
    elif git_rig show-ref --verify --quiet "refs/remotes/$REMOTE/main"; then
        BASE="refs/remotes/$REMOTE/main"
    elif git_rig show-ref --verify --quiet "refs/remotes/$REMOTE/master"; then
        BASE="refs/remotes/$REMOTE/master"
    else
        BASE="HEAD"
        warn "no $REMOTE/HEAD, $REMOTE/main or $REMOTE/master; new branches start at the rig root's HEAD"
    fi
fi
# Pin the base to a commit once, in the rig: a symbolic name such as HEAD would
# otherwise be re-read inside the lane, where it means something else.
BASE_SHA="$(git_rig rev-parse --verify --quiet "$BASE^{commit}")" || die "base ref does not resolve: $BASE"

# --- helpers ------------------------------------------------------------------------------

# bead_branches: every branch name (local, and remote with the remote prefix
# stripped) containing BEAD as a whole token, one per line, de-duplicated.
# Full ref names with exactly one namespace prefix removed: `%(refname:short)`
# abbreviates to `heads/x` when a tag `x` exists, and would mis-name the branch.
bead_branches() {
    # Escape the id for an ERE, then require a non-alphanumeric boundary (or
    # the string edge) on both sides so gp-abc1 never matches gp-abc10.
    id_re="$(printf '%s' "$BEAD" | sed 's/[][\\.^$*+?(){}|/]/\\&/g')"
    {
        git_rig for-each-ref --format='%(refname)' refs/heads \
            | while IFS= read -r ref; do
                printf '%s\n' "${ref#refs/heads/}"
            done
        git_rig for-each-ref --format='%(refname)' "refs/remotes/$REMOTE" \
            | while IFS= read -r ref; do
                ref="${ref#"refs/remotes/$REMOTE/"}"
                [ "$ref" != "HEAD" ] || continue
                printf '%s\n' "$ref"
            done
    } | grep -E -- "(^|[^A-Za-z0-9])${id_re}([^A-Za-z0-9]|\$)" | sort -u || true
}

# checked_out_at BRANCH: the worktree path holding BRANCH, if any. Paths may
# contain spaces, so keep the whole line after the "worktree " key.
checked_out_at() {
    git_rig worktree list --porcelain | awk -v want="refs/heads/$1" '
        /^worktree / { wt = $0; sub(/^worktree /, "", wt) }
        $1 == "branch" && $2 == want { print wt }
    '
}

# is_our_worktree DIR: DIR is a git checkout whose common dir is this rig's.
is_our_worktree() {
    [ -e "$1/.git" ] || return 1
    c="$(git -C "$1" rev-parse --git-common-dir 2>/dev/null)" || return 1
    case "$c" in
        /*) ;;
        *) c="$1/$c" ;;
    esac
    c="$(abs "$c")" || return 1
    [ "$c" = "$RIG_COMMON" ]
}

# current_branch: the branch WORKDIR is on, by full symbolic ref with exactly
# `refs/heads/` removed, or HEAD when detached. `rev-parse --abbrev-ref HEAD`
# would print `heads/x` when a tag `x` exists and mis-report a good checkout.
current_branch() {
    if ref="$(git -C "$WORKDIR" symbolic-ref --quiet HEAD 2>/dev/null)"; then
        printf '%s\n' "${ref#refs/heads/}"
    else
        echo HEAD
    fi
}

# move_aside DIR REASON: relocate DIR out of the way without deleting anything.
# A worktree of this repository goes through `git worktree move` so its
# registration follows it; if git refuses (locked, or otherwise), fail closed.
# Anything else that is a git checkout belongs to another repository and is
# refused. Plain content is moved with mv.
move_aside() {
    stamp="$(date -u +%Y%m%dT%H%M%SZ)"
    aside="$1.aside-$stamp"
    n=0
    while [ -e "$aside" ]; do n=$((n + 1)); aside="$1.aside-$stamp-$n"; done
    if is_our_worktree "$1"; then
        moved_worktree="$aside"
    elif [ -e "$1/.git" ]; then
        die "$1 is a git checkout of another repository; refusing to move or replace it ($2)"
    fi
    (
        # Finish copying before moving the original. A read or copy failure
        # leaves a complete lane for the next start to retry.
        pending="$(mktemp -d "$1.prepare-XXXXXX")" || exit 1
        trap 'rm -rf -- "$pending"' EXIT
        copy_start_files "$1" "$pending/files" || die "cannot copy staged start files from $1"
        if [ -n "$moved_worktree" ]; then
            if ! out="$(git_rig worktree move "$1" "$aside" 2>&1)"; then
                die "git refused to move the worktree $1 aside ($2): $out"
            fi
        else
            mv "$1" "$aside" || exit 1
        fi
        if [ -d "$pending/files" ]; then mv "$pending/files" "$1" || exit 1; fi
    ) || exit 1
    # A same-ticket restart may detach this aside during branch resolution.
    # Only a registered worktree can identify the branch it was preserving.
    if [ -n "$moved_worktree" ] && ref=$(git -C "$aside" symbolic-ref --quiet HEAD 2>/dev/null); then
        case "$ref" in refs/heads/*) aside_branch=${ref#refs/heads/} ;; esac
    fi
    if [ -d "$1" ]; then HAS_START_FILES=1; fi
    warn "moved aside $1 -> $aside ($2); nothing was deleted"
}

# Release only the registered holder moved by this invocation. A directory
# name resembling an aside is insufficient authority to change its HEAD.
detach_moved_holder() (
    [ -n "$moved_worktree" ] && [ "$moved_worktree" = "$elsewhere" ] || return 1
    [ "$(abs "$elsewhere")" = "$moved_worktree" ] || return 1
    ref="refs/heads/$TARGET"
    [ "$(git -C "$elsewhere" symbolic-ref --quiet HEAD)" = "$ref" ] || return 1
    tip="$(git_rig rev-parse --verify "$ref^{commit}")" || return 1
    [ "$(git -C "$elsewhere" rev-parse --verify HEAD)" = "$tip" ] || return 1
    edits="$(git --no-optional-locks -C "$elsewhere" status --porcelain --untracked-files=no)" || return 1
    # A post-checkout hook must not rewrite files in the preserved worktree.
    git -C "$elsewhere" -c core.hooksPath=/dev/null switch --quiet \
        --no-overwrite-ignore --no-recurse-submodules --detach || return 1
    warn "detached $elsewhere at $tip; preserved tracked edits:
$edits"
)

# gc does not pass the per-start CopyFiles or overlay manifest to pre_start.
# Use the same managed destinations for initial staging and aside recovery.
# Enumerated from gc 72aeaaffa (the installed build): cmd/gc/template_resolve.go
# (settings/scripts), cmd_start.go (stageHookFiles/claudeSettingsSource),
# skill_integration.go (skillSnapshotFilePath), and the core pack's
# overlay/per-provider files (including Kiro's AGENTS.md and agent JSON).
# The catalog's *.tmp is an incomplete write, not a staged snapshot. Skills
# and MCP config are materialized by LATER pre_start commands. Arbitrary
# user/pack overlays are not identifiable here and retain the aside safety.
# Do not follow symlinks or accept unexpected empty directories. Relative
# find patterns keep glob characters in the lane's path literal.
walk_start_files() (
    cd "$1" || exit 1
    shift
    # Descend through containers. Apply the caller's find action to the
    # scripts tree and managed files. Print and prune unexpected entries.
    find . -mindepth 1 \
        -name .git -prune -print -o \
        -type d -exec sh -c 'test -e "$1/.git"' sh {} \; -prune -print -o \
        -type d \( \
            -path './.gc' -o -path './.gc/tmp' -o -path './hooks' -o \
            -path './.gemini' -o -path './.codex' -o -path './.agents' -o \
            -path './.opencode' -o -path './.opencode/plugins' -o \
            -path './.mimocode' -o -path './.mimocode/plugin' -o \
            -path './.github' -o -path './.github/hooks' -o -path './.cursor' -o \
            -path './.pi' -o -path './.pi/extensions' -o \
            -path './.omp' -o -path './.omp/hooks' -o \
            -path './.kimi' -o -path './.kimi/hooks' -o \
            -path './.kiro' -o -path './.kiro/agents' \
        \) -o \
        \( -type d -path './.gc/scripts' -o \
            \( -type d -o -type f \) -path './.gc/scripts/*' -o \
            -type f \( \
                -path './.gc/settings.json' -o \
                -path './.gc/tmp/skill-catalog-?*.b64' -o -path './hooks/claude.json' -o \
                -path './.gemini/settings.json' -o -path './.codex/hooks.json' -o \
                -path './.agents/hooks.json' -o -path './.opencode/plugins/gascity.js' -o \
                -path './.mimocode/plugin/gascity.js' -o -path './.github/hooks/gascity.json' -o \
                -path './.github/copilot-instructions.md' -o -path './.cursor/hooks.json' -o \
                -path './.pi/extensions/gc-hooks.js' -o -path './.omp/hooks/gc-hook.ts' -o \
                -path './.kimi/config.toml' -o -path './.kimi/hooks/gascity-session-start.py' -o \
                -path './.kiro/agents/gascity.json' -o -path './AGENTS.md' \
            \) \
        \) "$@" -o -prune -print
)

only_staged_start_files() {
    unexpected="$(walk_start_files "$WORKDIR")" || die "cannot inspect staged start files in $WORKDIR"
    [ -z "$unexpected" ]
}

copy_start_files() (
    walk_start_files "$1" -exec sh -ec '
        destination=$1
        worktree=$2
        shift 2
        for file do
            if [ -d "$file" ]; then
                mkdir -p "$destination/$file"
                continue
            fi
            if [ -n "$worktree" ]; then
                # Include ignored startup files, exclude paths in either the
                # index or HEAD (also covers a staged deletion with new bytes).
                other=$(git --literal-pathspecs ls-files --others --with-tree=HEAD -- "$file")
                [ -n "$other" ] || continue
            fi
            mkdir -p "$destination/${file%/*}"
            cp -p "$file" "$destination/$file"
        done
    ' sh "$2" "$moved_worktree" {} + >/dev/null || return 1
    [ -d "$2" ] || return 0
    # Keep the copies private while Git populates tracked siblings. The
    # replacement restores each directory's source mode before running hooks.
    cd "$2" || return 1
    find . -depth -type d ! -name . -exec chmod 700 {} +
)

# --- a trigger bead that is not this lane's open ticket (gp-9jdf) ---------------------------
# Decided before the work dir is classified, so a dirty lane is neither moved
# aside nor switched for a bead that does not own it.
if [ -n "$BEAD" ] && [ "$BEAD_VERDICT" != ours ]; then
    if [ "$BEAD_VERDICT" = unread ]; then
        about="bead $BEAD not read ($BEAD_WHY), status unknown"
    else
        about="bead $BEAD is not an open ticket of this lane: $BEAD_WHY"
    fi
    if [ -d "$WORKDIR" ] && is_our_worktree "$WORKDIR"; then
        modified="$(git -C "$WORKDIR" status --porcelain --untracked-files=no)" \
            || die "cannot read the status of $WORKDIR"
        if [ -n "$modified" ]; then
            n="$(printf '%s\n' "$modified" | grep -c .)"
            files="modified files"
            [ "$n" -ne 1 ] || files="modified file"
            branch="$(current_branch)"
            binds=""
            if [ "$branch" = "HEAD" ]; then
                branch="detached"
            else
                binds="; until those edits are committed or set aside by hand, a claim in this lane binds to the bead that $branch names"
            fi
            warn "$about; the lane has $n $files, so it stays exactly where it is ($branch) and nothing was switched or moved aside$binds"
            printf 'WORKTREE %s %s %s\n' "$WORKDIR" "$branch" "$(git -C "$WORKDIR" rev-parse --short HEAD)"
            exit 0
        fi
    fi
    warn "$about; the lane is left detached at the base $BASE_SHA and no branch is made for the bead; after the claim, take the claimed bead's branch"
    BEAD=""
fi

# --- classify the work dir ------------------------------------------------------------------
IS_WORKTREE=0
HAS_START_FILES=0
aside=""
aside_branch=""
moved_worktree=""
if [ -d "$WORKDIR" ]; then
    if is_our_worktree "$WORKDIR"; then
        IS_WORKTREE=1
        if [ -n "$(git -C "$WORKDIR" status --porcelain --untracked-files=no 2>/dev/null)" ]; then
            move_aside "$WORKDIR" "tracked modifications present"
            IS_WORKTREE=0
        fi
    elif [ -n "$(ls -A "$WORKDIR" 2>/dev/null)" ]; then
        if only_staged_start_files; then
            HAS_START_FILES=1
        else
            move_aside "$WORKDIR" "not a worktree of $RIG_ROOT"
        fi
    fi
fi

# --- resolve what the work dir should have checked out --------------------------------------
# Resolve holders after classification, when the exact path of any worktree
# moved by this invocation is known. Older asides may still be in use.
# MODE: local (check out TARGET), remote (track TARGET from the remote),
# new (create TARGET from BASE_SHA), detached (detach at DETACH_AT, a commit).
MODE=""
TARGET=""
DETACH_AT=""
if [ -z "$BEAD" ]; then
    MODE="detached"
    DETACH_AT="$BASE_SHA"
else
    candidates="$(bead_branches)"
    count="$(printf '%s\n' "$candidates" | grep -c . || true)"
    if [ "$count" -gt 1 ]; then
        current=""
        [ "$IS_WORKTREE" -eq 0 ] || current="$(current_branch)"
        if [ -n "$current" ] && printf '%s\n' "$candidates" | grep -q -x -F -- "$current"; then
            candidates="$current"
            log "selected $current: clean lane candidate"
        elif printf '%s\n' "$candidates" | grep -q -x -F -- "$BEAD"; then
            candidates="$BEAD"
            log "selected $BEAD: exact bead branch"
        else
            die "several branches name bead $BEAD; pass --bead with a unique id, or --base and no bead: $(printf '%s\n' "$candidates" | tr '\n' ' ')"
        fi
    fi
    if [ "$count" -eq 0 ]; then
        MODE="new"
        TARGET="$BEAD"
    else
        TARGET="$candidates"
        if git_rig show-ref --verify --quiet "refs/heads/$TARGET"; then
            elsewhere="$(checked_out_at "$TARGET" | grep -v -x -F -- "$WORKDIR" || true)"
            if [ -n "$elsewhere" ] && ! detach_moved_holder; then
                MODE="detached"
                DETACH_AT="$(git_rig rev-parse --verify "refs/heads/$TARGET^{commit}")"
                warn "branch $TARGET is checked out at $elsewhere; leaving $WORKDIR detached at its tip. Do not create a second branch naming the bead. Follow the worker role's held-branch rule."
            else
                MODE="local"
            fi
        else
            MODE="remote"
        fi
    fi
fi

# --- act --------------------------------------------------------------------------------------
replacement_checkout_hook() (
    cd "$WORKDIR" || exit 1
    head="$(git rev-parse --verify HEAD)" || exit 1
    null_oid="$(printf '%s' "$head" | tr '0-9a-f' '0')" || exit 1
    if git --list-cmds=builtins | grep -qx hook; then
        git hook run --ignore-missing post-checkout -- "$null_oid" "$head" 1
    else
        # Before git hook run, hooks were executables in the resolved hooks directory.
        hook="$(git rev-parse --git-path hooks/post-checkout)" || exit 1
        [ ! -x "$hook" ] || "$hook" "$null_oid" "$head" 1
    fi
)

populate_worktree() {
    [ -d "$WORKDIR" ] || mkdir -p "$WORKDIR"
    add_dir="$WORKDIR"
    set --
    if [ "$HAS_START_FILES" -eq 1 ]; then
        # Git refuses a nonempty destination even with --no-checkout. Register
        # an empty temporary worktree, then move ONLY its .git pointer into the
        # lane and repair the back-pointer with git's supported repair command.
        # The lane inode (pre_start's cwd), seeds and their modes never move.
        add_dir="$(mktemp -d "$WORKDIR.prepare-XXXXXX")" || return 1
        set -- --no-checkout
    fi
    added=0
    case "$MODE" in
        local)    git_rig worktree add --quiet "$@" "$add_dir" "$TARGET" && added=1 ;;
        remote)   git_rig worktree add --quiet "$@" --track -b "$TARGET" "$add_dir" "refs/remotes/$REMOTE/$TARGET" && added=1 ;;
        new)      git_rig worktree add --quiet "$@" -b "$TARGET" "$add_dir" "$BASE_SHA" && added=1 ;;
        detached) git_rig worktree add --quiet "$@" --detach "$add_dir" "$DETACH_AT" && added=1 ;;
    esac
    if [ "$added" -eq 0 ]; then
        [ "$add_dir" = "$WORKDIR" ] || rmdir "$add_dir" 2>/dev/null || true
        return 1
    fi
    if [ "$HAS_START_FILES" -eq 1 ]; then
        mv "$add_dir/.git" "$WORKDIR/.git" || return 1
        rmdir "$add_dir" || return 1
        git_rig worktree repair "$WORKDIR" || return 1
        # Load the index without touching files, then populate only absent
        # paths. Unlike read-tree -m -u, checkout-index without --force refuses
        # even IGNORED existing files. A collision fails in place with all
        # seeds intact; never reset --hard or force checkout over the payload.
        git -C "$WORKDIR" read-tree HEAD || return 1
        git -C "$WORKDIR" checkout-index --all || return 1
    fi
}

add_worktree() (
    if [ -z "$aside" ] || [ "$HAS_START_FILES" -eq 0 ]; then
        populate_worktree
        return
    fi
    cd "$WORKDIR" || return 1
    dirs=$(mktemp "${TMPDIR:-/tmp}/worker-start-dirs.XXXXXX") || return 1
    trap 'rm -f -- "$dirs"' EXIT
    # Record only the directories the copy made, before Git adds any others.
    find . -depth -type d ! -name . -print0 > "$dirs" || return 1
    rc=0
    populate_worktree || rc=$?
    # Restore the modes even if checkout refused a collision. Apply restrictive
    # parents last, then run the usual replacement hook in the finished lane.
    xargs -0 sh -ec '
        source_dir=$1
        shift
        for dir do
            [ -d "$dir" ] && [ ! -L "$dir" ] || exit 1
            mode=$(stat -c %a "$source_dir/$dir" 2>/dev/null) || mode=$(stat -f %Lp "$source_dir/$dir")
            chmod "$mode" "$dir"
        done
    ' sh "$aside" < "$dirs" || return 1
    [ "$rc" -eq 0 ] || return "$rc"
    replacement_checkout_hook
)

# A tracked start point (add_worktree and switch_worktree, mode remote) is the
# FULL remote ref: a `--track` start point is a commit-ish, not a branch lookup,
# and a tag named `<remote>/<branch>` makes the bare form fail "ambiguous
# object name" instead of resuming the bead's branch.
# switch_worktree: change what a clean worktree of ours has checked out. Never
# overwrite an ignored file the target tracks; on any refusal the caller moves
# the worktree aside and adds a fresh one.
switch_worktree() {
    case "$MODE" in
        local)    git -C "$WORKDIR" switch --quiet --no-overwrite-ignore "$TARGET" ;;
        remote)   git -C "$WORKDIR" switch --quiet --no-overwrite-ignore -c "$TARGET" --track "refs/remotes/$REMOTE/$TARGET" ;;
        new)      git -C "$WORKDIR" switch --quiet --no-overwrite-ignore -c "$TARGET" "$BASE_SHA" ;;
        detached) git -C "$WORKDIR" switch --quiet --no-overwrite-ignore --detach "$DETACH_AT" ;;
    esac
}

if [ "$IS_WORKTREE" -eq 1 ]; then
    current="$(current_branch)"
    need_switch=1
    case "$MODE" in
        local)    [ "$current" != "$TARGET" ] || need_switch=0 ;;
        detached) if [ "$current" = "HEAD" ] && [ "$(git -C "$WORKDIR" rev-parse HEAD)" = "$DETACH_AT" ]; then
                      need_switch=0
                  fi ;;
    esac
    if [ "$need_switch" -eq 1 ]; then
        if ! out="$(switch_worktree 2>&1)"; then
            printf '%s\n' "$out" >&2
            move_aside "$WORKDIR" "branch switch refused (ignored files in the way, or the git error above)"
            IS_WORKTREE=0
        fi
    fi
fi
if [ "$IS_WORKTREE" -eq 0 ]; then
    out="$(add_worktree 2>&1)" || die "could not create the worktree at $WORKDIR: $out"
fi

# --- verify before reporting ----------------------------------------------------------------
is_our_worktree "$WORKDIR" || die "$WORKDIR is not a worktree of $RIG_ROOT after preparation"
branch="$(current_branch)"
case "$MODE" in
    local|remote|new) [ "$branch" = "$TARGET" ] || die "$WORKDIR is on $branch, expected $TARGET" ;;
    detached)         [ "$branch" = "HEAD" ] || die "$WORKDIR is on $branch, expected a detached HEAD"
                      [ "$(git -C "$WORKDIR" rev-parse HEAD)" = "$DETACH_AT" ] || die "$WORKDIR is detached at $(git -C "$WORKDIR" rev-parse --short HEAD), expected $DETACH_AT" ;;
esac
[ "$branch" != "HEAD" ] || branch="detached"
sha="$(git -C "$WORKDIR" rev-parse --short HEAD 2>/dev/null || echo unknown)"
if [ -n "$aside" ]; then
    # gc retains a tail of pre_start output. Keep this after the tracked-edit list.
    ownership="another ticket's work"
    if [ -n "$aside_branch" ] && [ "$aside_branch" = "$TARGET" ]; then
        ownership="own ticket's work"
    fi
    warn "Recovery: $ownership at $aside (branch: ${aside_branch:-unknown})"
fi
printf 'WORKTREE %s %s %s\n' "$WORKDIR" "$branch" "$sha"
