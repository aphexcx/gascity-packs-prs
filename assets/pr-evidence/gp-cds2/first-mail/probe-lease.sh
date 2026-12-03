#!/bin/bash
# After the role's give-back (status open, assignee cleared), can the next actor claim at once?
set -u
W=<scratch>
cd "$W/rigA"
a() { env -i PATH="$PATH" HOME="$W/home" BEADS_ACTOR=zzworker bd "$@"; }
o() { env -i PATH="$PATH" HOME="$W/home" BEADS_ACTOR=zznext bd "$@"; }
T=$(a create "lease probe" -t task -p 2 --json | jq -r .id)
echo "ticket=$T"
echo '$ worker claims'; a update "$T" --claim --json | jq -c '.[0] | {status, assignee}'
echo '$ worker blocks it (human gate) then gives it back'
G=$(a gate create --blocks "$T" --title "waits for card 1" --json | jq -r .id)
a update "$T" --set-metadata wait.gate="$G" --set-metadata wait.since=2026-12-03T07:30:00Z >/dev/null
a update "$T" --status open --assignee "" --json | jq -c '.[0] | {status, assignee}'
echo '$ ready while gated?'; o ready --json | jq -r --arg t "$T" '[.[] | select(.id==$t)] | length'
echo '$ event: gate resolved'; a gate resolve "$G" --reason "card answered" >/dev/null
echo '$ ready now?'; o ready --json | jq -r --arg t "$T" '[.[] | select(.id==$t)] | length'
echo '$ next actor claims at once (inside the old lease window)'
o update "$T" --claim --json | jq -c '.[0] | {status, assignee}'; echo "exit=${PIPESTATUS[0]}"
echo '$ next actor heartbeat'; o heartbeat "$T"; echo "exit=$?"
echo '$ old worker heartbeat'; a heartbeat "$T"; echo "exit=$?"
