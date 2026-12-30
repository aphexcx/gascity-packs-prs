#!/bin/sh
# Which Google Chat account a command is for. A city can run a second account
# as a second service (the pack gchat-2); the running services then describe
# themselves in <city>/.gc/gchat-accounts, by name and id, never with a secret.
# A city with one account has no such folder, and every command goes to gchat.
set -eu

gchat_service=gchat
gchat_accounts_dir=${GC_CITY_PATH:+$GC_CITY_PATH/.gc/gchat-accounts}

gchat_no_account() { printf '%s\n' "gc gchat: $*" >&2; exit 1; }

# One line for each account: its service, a tab, its name, and after another tab
# "idle" when it does not run. The first account (the service gchat) sorts first
# and always counts. A second one keeps its line when it was refused, still waits
# for the first, or has said nothing for some minutes, as after a crash: then it
# is meant only by its name, by a message it told, or by a space it is in.
# $1 is a space it must be in, or empty.
gchat_accounts() {
    [ -n "$gchat_accounts_dir" ] && [ -d "$gchat_accounts_dir" ] || return 0
    gchat_read_accounts "$1" | LC_ALL=C sort
}
gchat_account_lines() {
    jq -r --arg space "$gchat_space_asked" --arg fresh "$gchat_fresh" '
        . as $a | select(($a.service | test("^[A-Za-z0-9][A-Za-z0-9_-]*$")) and (input_filename | endswith("/" + $a.service + ".json"))) |
        select($space == "" or ((.spaces // []) | index($space))) |
        [.service, .account, (if .service == "gchat" or ((.idle // "") == "" and ($fresh | split("\n") | index(input_filename) != null)) then "" else "idle" end)] | @tsv' "$@" 2>/dev/null
}
gchat_read_accounts() {
    gchat_space_asked=$1
    gchat_fresh=$(find "$gchat_accounts_dir" -maxdepth 1 -name '*.json' -mmin -3)
    set -- "$gchat_accounts_dir"/*.json
    if [ ! -f "$1" ]; then
        :
    elif gchat_lines=$(gchat_account_lines "$@"); then
        [ -z "$gchat_lines" ] || printf '%s\n' "$gchat_lines"
    else
        # A stray file that is no account ends the one call: read each alone.
        for gchat_file do gchat_account_lines "$gchat_file" || :; done
    fi
    # The first service writes its file within seconds of its start. Until
    # then it counts as one that can be meant, under its service's name.
    if [ -d "$GC_CITY_PATH/.gc/services/gchat" ] && [ ! -f "$gchat_accounts_dir/gchat.json" ]; then
        printf 'gchat\tgchat\t\n'
    fi
}
gchat_count() { printf '%s\n' "$1" | grep -c . || :; }
gchat_names() { printf '%s\n' "$1" | cut -f2 | paste -sd, - | sed 's/,/, /g'; }
gchat_line() { printf '%s\n' "$gchat_all" | awk -F '\t' -v column="$1" -v value="$2" '$column == value'; }
gchat_running() { printf '%s\n' "$1" | awk -F '\t' '$1 != "" && $3 == ""'; }

# The account that told the city of message $1, or nothing.
gchat_teller() {
    case $1 in *..*) return 0 ;; spaces/*/messages/*) ;; *) return 0 ;; esac
    gchat_told=${1%%/messages/*}
    gchat_told=$gchat_accounts_dir/told/${gchat_told#spaces/}/${1##*/messages/}
    if [ -f "$gchat_told" ]; then gchat_line 1 "$(cat "$gchat_told")"; fi
}

# gchat_pick send|other ACCOUNT MESSAGE SPACE sets gchat_service. The account
# given wins; then the one that told the city of the message; then the only
# one in the space; then, for a space that none is known in, the only one that
# runs. A send that could still mean two is refused. Every other command then
# means the first account, as when the city had one, and says so.
gchat_pick() {
    gchat_all=$(gchat_accounts '')
    if [ -z "$gchat_all" ]; then
        [ -z "$2" ] || gchat_no_account "--account $2: this city runs one Google Chat account, or its services have not started; leave --account out"
        return 0
    fi
    gchat_message=${3#gchat:}
    gchat_message=${gchat_message%%#*}
    gchat_message=${gchat_message%%/reactions/*}
    gchat_space=$4
    case $gchat_message in spaces/*/messages/*) gchat_space=${gchat_message%%/messages/*} ;; esac
    if [ -n "$2" ]; then
        gchat_found=$(gchat_line 2 "$2")
        [ -n "$gchat_found" ] || gchat_no_account "no Google Chat account is called $2 here; the accounts are: $(gchat_names "$gchat_all")"
        # A refused service can hold the name of the one that runs.
        [ "$(gchat_count "$gchat_found")" -eq 1 ] || gchat_found=$(gchat_running "$gchat_found")
    else
        gchat_found=$(gchat_teller "$gchat_message")
        gchat_in=0
        if [ -z "$gchat_found" ] && [ -n "$gchat_space" ]; then
            gchat_found=$(gchat_accounts "$gchat_space")
            gchat_in=$(gchat_count "$gchat_found")
            [ "$gchat_in" -eq 1 ] || gchat_found=
        fi
        if [ -z "$gchat_found" ] && [ "$gchat_in" -eq 0 ]; then
            gchat_found=$(gchat_running "$gchat_all")
            [ "$(gchat_count "$gchat_found")" -eq 1 ] || gchat_found=
        fi
        if [ -z "$gchat_found" ]; then
            [ "$1" != send ] || gchat_no_account "this could go out as any of these accounts: $(gchat_names "$gchat_all"). Nothing was sent; add --account NAME"
            gchat_found=$(gchat_line 1 gchat)
            [ -n "$gchat_found" ] || gchat_no_account "add --account NAME, one of: $(gchat_names "$gchat_all")"
            printf '%s\n' "gc gchat: this is about the account $(gchat_names "$gchat_found"); for another add --account NAME ($(gchat_names "$gchat_all"))" >&2
        fi
    fi
    [ "$(gchat_count "$gchat_found")" -eq 1 ] || gchat_no_account "two services use this account name; give each its own"
    # shellcheck disable=SC2034 # read by the script that sources this file
    gchat_service=$(printf '%s\n' "$gchat_found" | cut -f1)
}
