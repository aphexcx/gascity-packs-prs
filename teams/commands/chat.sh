#!/bin/sh
# members, start-chat and add-member. The running service does the work.
set -eu
: "${GC_PACK_DIR:?missing Gas City pack context}"
# shellcheck source-path=SCRIPTDIR source=common.sh
. "$GC_PACK_DIR/commands/common.sh"
verb=$1
shift
usage() { head -n 1 "$GC_PACK_DIR/commands/$verb/help.md"; }
invalid() { [ "$#" -eq 0 ] || printf '%s\n' "gc teams: $*" >&2; usage >&2; exit 2; }

chat='' name='' key='' group=false count=0 people='[]'
teams_init
# Each person becomes one JSON object at once, so no character of a name can
# end up as an option or as another person.
person() {
    [ "$verb" != members ] || invalid
    [ "$verb" != add-member ] || [ "$count" -eq 0 ] || invalid
    people=$(printf '%s' "$people" | jq -c --arg v "$2" "$1" 2>/dev/null) || invalid "$3"
    count=$((count + 1))
}
# shellcheck disable=SC2016 # $v and $id belong to jq
while [ "$#" -gt 0 ]; do
    case $1 in
        --help|-h) usage; exit 0 ;;
        --group) [ "$verb" = start-chat ] || invalid; group=true; shift; continue ;;
    esac
    [ "$#" -ge 2 ] && [ -n "$2" ] || invalid
    case $1 in
        --conversation-id) [ "$verb" != start-chat ] && [ -z "$chat" ] || invalid; chat=$2 ;;
        --name) [ "$verb" = start-chat ] && [ -z "$name" ] || invalid; name=$2 ;;
        --idempotency-key) [ "$verb" != members ] && [ -z "$key" ] || invalid; key=$2 ;;
        --member) person '. + [{sign_in_name: $v}]' "$2" '--member takes one sign-in name' ;;
        --outsider)
            person '($v | split("/")) as $id | if ($id | length) == 2 and all($id[]; test("^[0-9A-Fa-f-]{36}$"))
                then . + [{user_id: $id[0], company_id: $id[1]}] else error("ids") end' "$2" \
                '--outsider takes user id and company id with a slash between them, as gc teams members prints them for a chat the person is in. Microsoft offers no look-up by mail address' ;;
        *) invalid ;;
    esac
    shift 2
done
if [ "$verb" = start-chat ]; then
    [ "$count" -gt 0 ] || invalid
    [ "$count" -eq 1 ] || group=true
    [ -z "$name" ] || [ "$group" = true ] || invalid 'only a group has a name; add --group for a group with one person'
else
    case $chat in ''|.|..|*[!a-zA-Z0-9._:@+-]*) invalid ;; esac
    [ "$verb" = members ] || [ "$count" -eq 1 ] || invalid
fi
if [ "$verb" != members ] && [ -z "$key" ]; then
    key=teams-$(od -An -N16 -tx1 /dev/urandom | tr -d ' \n')
    [ "${#key}" -eq 38 ] || teams_die 'could not generate an idempotency key'
fi
[ -z "$key" ] || printf 'Idempotency key: %s\n' "$key" >&2
teams_newer_command=1
result=$(printf '%s' "$people" |
    jq -c --arg chat "$chat" --arg name "$name" --arg key "$key" --argjson group "$group" \
        '{conversation_id: $chat, people: ., name: $name, group: $group, idempotency_key: $key}' |
    teams_http --max-time 30 -H 'X-GC-Request: 1' -H 'Content-Type: application/json' --data-binary @- \
        "$teams_service_url/commands/$verb") || {
    # 4: the service has no such command, so nothing was asked of Microsoft.
    [ "$?" -ne 4 ] && [ -n "$key" ] || exit 1
    teams_die "no answer from the Teams service, so the outcome is unknown. Run the same command again with --idempotency-key $key: it never starts or adds twice"
}
# The reason can hold Microsoft's own words: keep them on one line, without
# characters that turn the reading order.
failed() {
    reason=$(printf '%s' "$result" | jq -r '.reason // "" | gsub("[[:cntrl:]\u202a-\u202e\u2066-\u2069]"; " ")') || reason=''
    teams_die "${reason:-$1}"
}
if [ "$verb" = members ]; then
    printf '%s' "$result" | jq -e '.members' >/dev/null || failed 'no list of members'
    # The name comes last and quoted: people choose their own.
    printf '%s' "$result" | jq -r '
        def field: if . == "" then "-" else gsub("[[:cntrl:]\u202a-\u202e\u2066-\u2069]"; " ") end;
        "USER ID\tCOMPANY ID\tCOMPANY\tMAIL\tNAME",
        (.members[] | [(.user_id | field), (.company_id | field), .company, (.mail | field), (.name | tojson | field)] | join("\t"))'
elif printf '%s' "$result" | jq -e '.done == true and (.chat_id | length > 0)' >/dev/null; then
    if [ "$verb" = add-member ]; then echo Added; else printf '%s' "$result" | jq -r '.chat_id'; fi
else
    failed 'no answer that names an outcome; run the same command again with the same key'
fi
