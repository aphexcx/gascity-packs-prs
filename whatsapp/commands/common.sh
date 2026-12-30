#!/bin/sh
# common.sh — shared by the gc whatsapp verbs (sourced, not a verb itself:
# command discovery walks directories, and this is a file).
#
# The verbs reach the running adapter through gc's /svc/whatsapp reverse
# proxy (the adapter's Unix socket), as wecom's publish.sh does;
# WHATSAPP_ADAPTER_URL overrides the base for local testing.

# The gc service a command talks to: the Dynasty number's, or the clients' line's.
WA_SERVICE=whatsapp
# Set by a command that sends to a person outside: when the answer does not come,
# nobody knows whether it went out, and that is what it says (wa_unsure).
WA_SENDS=""

wa_die() {
  echo "gc whatsapp ${WA_VERB:-}: $*" >&2
  exit "${WA_EXIT:-1}"
}

wa_usage_error() {
  WA_EXIT=2 wa_die "$*"
}

wa_require() {
  command -v "$1" >/dev/null 2>&1 || wa_die "$1 is required"
}

# wa_line NAME: the value of --line, which a command takes as its first words.
# A command that only the clients' line has calls `wa_line clients` itself.
wa_line() {
  [ "$1" = clients ] || wa_usage_error "--line takes clients (without it the command is for the Dynasty number)"
  WA_SERVICE=whatsapp-clients
  # In this environment it is the address of the Dynasty number's adapter.
  unset WHATSAPP_ADAPTER_URL
}

# wa_words MOST LIMIT FORM: sets WA_WORDS to what stands on standard input, MOST bytes of
# it at most; LIMIT says it in characters, as the adapter counts. The words of a client's
# session come this way and never by a file's name, so that a text cannot be any file of
# this box. (send-file takes files, from the one media folder.)
# The shell takes every newline off the end of what it reads, and drops NUL bytes. So one
# sign stands behind the words until they are counted, and a NUL is a space: what is cut
# off at the most would else look like a text that is short enough. One newline, the
# here-document's own, does not count.
wa_words() {
  # A keyboard, or an input that is closed: neither ends by itself.
  if [ -t 0 ] || ! (: 3<&0) 2>/dev/null; then wa_usage_error "there are no words on standard input: $3"; fi
  WA_WORDS=$({ head -c "$(($1 + 2))" && printf x; } | LC_ALL=C tr '\000' ' ')
  [ "${WA_WORDS%x}" != "$WA_WORDS" ] || wa_usage_error "the words could not be read to their end: $3"
  WA_WORDS=${WA_WORDS%x}
  WA_WORDS=${WA_WORDS%"
"}
  [ "$(printf '%s' "$WA_WORDS" | wc -c)" -le "$1" ] || wa_usage_error "the words are too long: $2 at most, make it shorter (nothing went out)"
  WA_WORDS=$(printf '%s' "$WA_WORDS")
  [ -n "$WA_WORDS" ] || wa_usage_error "there are no words on standard input: $3"
}

# For what is the owner's word or the set-up of the clients' line: the session that
# strangers write to does none of it. It keeps an honest session from a mistake. A
# caller that changes its environment is not held here (README, "The session").
wa_not_for_clients() {
  case "${GC_TEMPLATE:-}" in
    clients | *[./]clients) wa_usage_error "this is the owner's to say, by their own assistant, and never the session clients'. When a client asks for it, hand them over: gc whatsapp handover p-KEY --lang en|pt|es --matter - (nothing was done)" ;;
  esac
}

wa_adapter_base() {
  api_base="${GC_API_BASE_URL:-http://127.0.0.1:9443}"
  api_base="${api_base%/}"
  city="${GC_CITY_NAME:-}"
  if [ -z "${WHATSAPP_ADAPTER_URL:-}" ] && [ -z "$city" ]; then
    wa_die "GC_CITY_NAME is not set"
  fi
  printf '%s' "${WHATSAPP_ADAPTER_URL:-${api_base}/v0/city/${city}/svc/${WA_SERVICE}}"
}

# wa_call METHOD PATH [JSON]: sets WA_STATUS and WA_BODY; never exits on a
# transport failure without saying so.
wa_call() {
  method="$1"
  path="$2"
  data="${3:-}"
  # A jq failure inside "$(...)" yields an empty body without stopping the
  # script: never send a POST without its JSON.
  if [ "$method" = POST ] && [ -z "$data" ]; then
    wa_die "internal error: the request body for $path is empty (jq failed?)"
  fi
  url="$(wa_adapter_base)$path"
  rc=0
  if [ -n "$data" ]; then
    response=$(curl -sS --max-time "${WA_MAX_TIME:-120}" -X "$method" "$url" -H 'Content-Type: application/json' -H 'X-GC-Request: gc-whatsapp' -d "$data" -w '\n%{http_code}') || rc=$?
  else
    response=$(curl -sS --max-time "${WA_MAX_TIME:-120}" -X "$method" "$url" -H 'X-GC-Request: gc-whatsapp' -w '\n%{http_code}') || rc=$?
  fi
  if [ "$rc" -ne 0 ]; then
    # 7: nobody was there to take the request.
    if [ -n "$WA_SENDS" ] && [ "$rc" -ne 7 ]; then wa_unsure "curl exit $rc"; fi
    wa_die "transport failure (curl exit $rc): is the ${WA_SERVICE} service running? (gc service list)${WA_SENDS:+ (nothing sent)}"
  fi
  WA_STATUS=$(printf '%s' "$response" | tail -n 1)
  WA_BODY=$(printf '%s' "$response" | sed '$d')
}

wa_error_of() {
  printf '%s' "$1" | jq -r '.error // empty' 2>/dev/null || true
}

wa_unsure() {
  echo "UNSURE: the line gave no answer ($1), so nobody can say yet whether it went out. Run the same command again in a minute: it asks what became of it, and nothing goes twice. When it goes on, look whether the line runs: gc service list"
  exit 5
}

# wa_verb METHOD PATH [JSON]: a command of the clients' line whose lines the
# adapter makes (adapter/src/door.js). Prints them, and sets WA_DONE to the exit
# code that comes with them. Output that nobody takes ends the command here: the
# last line goes by itself, a moment later, so that a reader who left after the
# first ones (`| head`) is noticed.
wa_verb() {
  wa_call "$@"
  if [ "$WA_STATUS" != 200 ]; then
    # An error of the line itself comes with 200 and its lines; this one is gc's.
    case "$WA_SENDS$WA_STATUS" in yes5*) wa_unsure "HTTP $WA_STATUS" ;; esac
    wa_die "the clients' line does not run, or does not know this command (gc service list) (HTTP $WA_STATUS)${WA_SENDS:+ (nothing sent)}"
  fi
  if [ "$(printf '%s' "$WA_BODY" | jq '.out | length')" -gt 1 ]; then
    printf '%s' "$WA_BODY" | jq -r '.out[:-1][]'
    sleep 0.2
  fi
  printf '%s' "$WA_BODY" | jq -r '.out[-1]'
  WA_DONE=$(printf '%s' "$WA_BODY" | jq -r '.exit')
  # What went out stands before the reader now. Until the line knows that, its
  # next command says it once more; so nothing hangs on this call.
  told=$(printf '%s' "$WA_BODY" | jq -c 'select(.told) | {key: .told}')
  if [ -n "$told" ]; then (WA_SENDS="" && WA_MAX_TIME=10 && wa_call POST /verb/told "$told") > /dev/null 2>&1 || true; fi
}

# Use the same resolver as startup and diagnostics; never source the env here.
wa_env_file() {
  GC_SERVICE_NAME="$WA_SERVICE" sh "$(dirname "$0")/../adapter/env-file.sh"
}
