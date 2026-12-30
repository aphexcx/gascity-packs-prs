#!/bin/sh
# gc whatsapp status [--line clients]
#
# Enrolled or not, the last poll, the entries in flight, the keeper's last
# good window read (and the error while it fails), the window per bound
# conversation (by its last four digits) with the gateway's close time and the
# adapter's own ledger beside it when they differ, the keeper's state,
# terminal holds by rid, restore gaps by conversation, dead letters. No
# secrets, no message text, no full phone numbers.
set -eu
WA_VERB=status
. "$(dirname "$0")/common.sh"
wa_require curl
wa_require jq

if [ "${1:-}" = --line ]; then wa_line "${2:-}"; shift 2; fi

json=false
case "${1:-}" in
  -h|--help) printf '%s\n' 'Usage: gc whatsapp status [--line clients] [--json]'; exit 0 ;;
  --json) json=true; shift ;;
  '') ;;
  *) wa_die 'Usage: gc whatsapp status [--line clients] [--json]' ;;
esac
[ "$#" -eq 0 ] || wa_die 'Usage: gc whatsapp status [--line clients] [--json]'

wa_call GET /status
if [ "$WA_SERVICE" = whatsapp-clients ] && [ "$json" = false ]; then
  # The doctor's own judge, a line for each of its rows. It judges the city's
  # part also when the line's process does not answer.
  [ "$WA_STATUS" = 200 ] || WA_BODY=''
  printf '%s' "$WA_BODY" | node "$(dirname "$0")/../doctor/clients.mjs" status
  [ "$WA_STATUS" = 200 ] || exit 1
  exit
fi
[ "$WA_STATUS" = 200 ] || wa_die "adapter answered HTTP $WA_STATUS to /status"
if [ "$WA_SERVICE" = whatsapp-clients ]; then
  # Only what is named here is printed, for a gateway can send more than we know: 0
  # is one value. What the process does not tell stays away, and is not null.
  printf '%s' "$WA_BODY" | jq '
    def only($named):
      if $named == 0 then (if type == "object" or type == "array" then null else . end)
      elif type != "object" then null
      else with_entries(select(.key | in($named)) | .key as $key | .value |= only($named[$key])) end;
    only({
      line: 0, health: {ok: 0, line: 0, city: 0, gateway_auth: 0}, taking: 0, took: 0, stuck: 0,
      people: 0, unread: 0, since: 0, wake: {form: 0, last: 0, tried: 0, count: 0},
      door: {state: 0, opened_at: 0, changed_at: 0, joined_at: 0, why: 0, words: 0, dropped: 0, answers_last_day: 0,
        figures: {lines: 0, day: 0, quiet_days: 0}, no_training: 0,
        health: {checked_at: 0, fault: 0, mark: 0, card_missing: 0, last_notice_at: 0}},
      door_error: 0, waiting: {count: 0, since: 0, spent: 0, unwoken: 0, missed: 0}, owed: {count: 0, since: 0},
      owner: {road: 0, agent: 0}
    }) // {}'
  exit
fi
if [ "$json" = true ]; then
  printf '%s\n' "$WA_BODY" | jq '
    def last4: tostring | gsub("[^0-9A-Za-z]"; "") | .[-4:];
    def windows: to_entries | map({conversation_last4: (.key | last4)} +
      (.value | {window_closes_at, consent, update_day, marks_fired, lapses_7d}));
    .keeper.conversations = ((.keeper.conversations // {}) | windows) |
    .ledger.conversations = ((.ledger.conversations // {}) | windows) |
    .inbound.gaps = [.inbound.gaps[]? | {conversation_last4: (.conversation_id | last4), watermark_sequence, head_sequence}]'
  exit 0
fi
printf '%s' "$WA_BODY" | jq -r '
  def t: if . == null then "-" elif type == "number" then (. / 1000 | floor | todate) else (tostring | sub("\\.[0-9]+Z$"; "Z")) end;
  def last4: tostring | gsub("[^0-9A-Za-z]"; "") | .[-4:];
  "Enrolled:      \(if .health.gateway_auth == "ok" then "yes" else .health.gateway_auth end)",
  ((.inbound.link // {}) as $l | "Gateway link:  \($l.mode // "poll") (\($l.state // "unavailable")\(if ($l.reason // "") != "" then "; \($l.reason)" else "" end)); since \($l.since | t); last wake \($l.last_wake_at | t); wakes \($l.wakes // 0); reconnects \($l.reconnects // 0)"),
  "Last poll:     \(.inbound.last_poll_at | t)\(if (.inbound.last_poll_error // "") != "" then " (error: \(.inbound.last_poll_error))" else "" end)",
  "Entries:       \(.inbound.entries | to_entries | map("\(.key) \(.value)") | join(", ") | if . == "" then "none" else . end); acks owed \(.inbound.acks_owed)\(if (.inbound.binds_owed // 0) > 0 then " (\(.inbound.binds_owed) held for a keeper bind)" else "" end)",
  "Dead letters:  \(.inbound.dead_letters)\(if .inbound.dead_letters_newest_at then ", the newest given up \(.inbound.dead_letters_newest_at | t) (gc whatsapp inbound show)" else "" end)",
  "Never silent:  \(.never_silent.enabled // false); health \(.never_silent.health.state // "unknown") age \(.never_silent.health.age_seconds // "-")s \(.never_silent.health.reason // ""); owner lines \(.never_silent.owner_lines_seven_days // 0) (7 d)",
  (.never_silent.outages[]? | "  \(.cause) since \(.start), \(.conversations) conversations, \(.messages) messages; owners told \(.owners_told // 0); mail sent \(.mail_sent)"),
  "Terminal holds: \(.inbound.held | length)",
  (.inbound.held[] | "  \(.ref)  conversation ...\(.conversation_last4 // .wa_id_last4)  receipt \(.receipt_id)  since \(.held_at | t)  (gc whatsapp inbound resolve <ref> --delivered|--dead)"),
  "Restore gaps:  \(.inbound.gaps | length)",
  (.inbound.gaps[] | "  \(.conversation_id)  journal watermark \(.watermark_sequence) not in the gc store (store head \(.head_sequence // "unknown"))  (gc whatsapp inbound clear-gap <conversation_id>)"),
  # The keeper reads GET /v1/window once a minute; while a read is failing
  # the ladder and the lapse count wait on a fresh clock.
  ((.keeper.window_read // {}) as $w |
    "Window read:   last good \($w.ok_at | t)\(if ($w.error // "") != "" then "; failing since \($w.error_at | t) (\($w.failures // 0) attempt(s)): \($w.error)" else "" end)"),
  "Windows:",
  # The gateway close time (read by the keeper) is the authority; the
  # ledger of the adapter is shown beside it only when the two differ.
  (.ledger.conversations // {}) as $ledger |
  ((.keeper.conversations // {}) | to_entries[]? | select(.value | type == "object") |
    .key as $wa | ($ledger[$wa].window_closes_at) as $mine |
    (if $mine != null and .value.window_closes_at != null and ((.value.window_closes_at | sub("\\.[0-9]+Z$"; "Z") | fromdateiso8601) * 1000 | floor) != $mine
     then " (adapter ledger \($mine | t))" else "" end) as $differs |
    "  ...\($wa | last4)  closes \(.value.window_closes_at // "-" | t)\($differs)  keeper \(if .value.consent then "ON" else "OFF" end)  update raised \(.value.update_day // "-")  marks \((.value.marks_fired // []) | join(",") | if . == "" then "-" else . end)  lapses \(.value.lapses_7d // 0) (7 d)")'
