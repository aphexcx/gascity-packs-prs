#!/bin/bash
# Q4: what a new session finds in a lane after the last one ended, using the pack's
# own pre_start (worker-worktree.sh) on a scratch rig. Never touches a live lane.
set -u
SCRIPT=$1
W=<scratch>$(date -u +%H%M%S)
mkdir -p "$W"
step() { printf '\n$ %s\n' "$*"; }
export GIT_AUTHOR_NAME=probe GIT_AUTHOR_EMAIL=probe@example.invalid GIT_COMMITTER_NAME=probe GIT_COMMITTER_EMAIL=probe@example.invalid
git init -q --bare "$W/remote.git"
git init -q -b main "$W/seed" && cd "$W/seed" && echo base > a.txt && git add a.txt && git commit -qm base && git remote add origin "$W/remote.git" && git push -q origin main
git clone -q "$W/remote.git" "$W/rig"
LANE="$W/lanes/lane-probe"; mkdir -p "$W/lanes"
pre() { (cd "$W/lanes" && sh "$SCRIPT" --workdir "$LANE" --rig-root "$W/rig" --bead "$1" 2>&1); }

step "session 1 claims zz-wait: pre_start"
pre zz-wait
cd "$LANE"
echo "committed work" > done.txt && git add done.txt && git commit -qm "zz-wait: committed work"
echo "tracked edit, never committed" >> a.txt
echo "untracked scratch" > notes.txt
step "session 1 ends with: committed done.txt, an uncommitted edit to a.txt, untracked notes.txt"
git status --short

step "case A: the same ticket is claimed again in the same lane (event came, nothing else ran)"
pre zz-wait | sed "s#$W#<W>#g"
step "what the new session finds in the lane"
cd "$LANE" && git branch --show-current && git log --oneline -1 && git status --short && ls
step "the aside"
for d in "$W"/lanes/lane-probe.aside-*; do [ -e "$d" ] && { echo "$d" | sed "s#$W#<W>#"; git -C "$d" status --short; git -C "$d" branch --show-current; git -C "$d" rev-parse --short HEAD; }; done

step "case B: another ticket ran in the lane in between, then zz-wait comes back"
cd "$LANE" && echo "uncommitted again" >> a.txt && echo "untracked again" > notes2.txt
pre zz-other | sed "s#$W#<W>#g"
cd "$LANE" && echo "lane now on: $(git branch --show-current)"; ls
pre zz-wait | sed "s#$W#<W>#g"
cd "$LANE" && echo "lane now on: $(git branch --show-current)"; git log --oneline -1; git status --short; ls
echo "W=$W"
