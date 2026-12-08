#!/bin/sh
# common.sh — shared by the gc line verbs (sourced, not a verb itself:
# command discovery walks directories, and this is a file).
#
# The verbs reach the running adapter through gc's /svc/line reverse proxy
# (the adapter's Unix socket), as the WhatsApp pack's verbs do;
# LINE_ADAPTER_URL overrides the base for local testing.

line_die() {
  echo "gc line ${LINE_VERB:-}: $*" >&2
  exit "${LINE_EXIT:-1}"
}

line_usage_error() {
  LINE_EXIT=2 line_die "$*"
}

line_require() {
  command -v "$1" >/dev/null 2>&1 || line_die "$1 is required"
}

line_adapter_base() {
  api_base="${GC_API_BASE_URL:-http://127.0.0.1:9443}"
  api_base="${api_base%/}"
  city="${GC_CITY_NAME:-}"
  if [ -z "${LINE_ADAPTER_URL:-}" ] && [ -z "$city" ]; then
    line_die "GC_CITY_NAME is not set"
  fi
  printf '%s' "${LINE_ADAPTER_URL:-${api_base}/v0/city/${city}/svc/line}"
}

# line_call METHOD PATH [JSON]: sets LINE_STATUS and LINE_BODY; never exits
# on a transport failure without saying so.
line_call() {
  method="$1"
  path="$2"
  data="${3:-}"
  # A jq failure inside "$(...)" yields an empty body without stopping the
  # script: never send a POST without its JSON.
  if [ "$method" = POST ] && [ -z "$data" ]; then
    line_die "internal error: the request body for $path is empty (jq failed?)"
  fi
  url="$(line_adapter_base)$path"
  rc=0
  if [ -n "$data" ]; then
    response=$(curl -sS --max-time "${LINE_MAX_TIME:-120}" -X "$method" "$url" -H 'Content-Type: application/json; charset=utf-8' -H 'X-GC-Request: gc-line' --data-binary "$data" -w '\n%{http_code}') || rc=$?
  else
    response=$(curl -sS --max-time "${LINE_MAX_TIME:-120}" -X "$method" "$url" -H 'X-GC-Request: gc-line' -w '\n%{http_code}') || rc=$?
  fi
  if [ "$rc" -ne 0 ]; then
    line_die "transport failure (curl exit $rc): is the line service running? (gc service list)"
  fi
  LINE_STATUS=$(printf '%s' "$response" | tail -n 1)
  LINE_BODY=$(printf '%s' "$response" | sed '$d')
}

line_error_of() {
  printf '%s' "$1" | jq -r '.error // empty' 2>/dev/null || true
}

line_new_key() {
  if command -v uuidgen >/dev/null 2>&1; then
    printf 'line-cli-%s' "$(uuidgen | tr '[:upper:]' '[:lower:]')"
  else
    printf 'line-cli-%s' "$(od -An -N16 -tx1 /dev/urandom | tr -d ' \n')"
  fi
}

# Prints the adapter's receipt, or its refusal on stderr with exit 1.
line_finish_send() {
  if [ "$LINE_STATUS" -ge 400 ] 2>/dev/null; then
    err=$(line_error_of "$LINE_BODY")
    echo "gc line ${LINE_VERB}: adapter answered HTTP $LINE_STATUS${err:+: $err}" >&2
    exit 1
  fi
  delivered=$(printf '%s' "$LINE_BODY" | jq -r 'if has("delivered") then .delivered else true end' 2>/dev/null || echo true)
  if [ "$delivered" = "false" ]; then
    reason=$(printf '%s' "$LINE_BODY" | jq -r '.metadata.reason // .failure_kind // "not delivered"')
    hint=$(printf '%s' "$LINE_BODY" | jq -r '.metadata.hint // empty')
    echo "gc line ${LINE_VERB}: not delivered ($reason)" >&2
    [ -n "$hint" ] && echo "gc line ${LINE_VERB}: $hint" >&2
    exit 1
  fi
  quoted=$(printf '%s' "$LINE_BODY" | jq -r '.metadata.quoted // empty')
  if [ "$quoted" = "false" ]; then
    reason=$(printf '%s' "$LINE_BODY" | jq -r '.metadata.quote_reason // "unknown"')
    echo "gc line ${LINE_VERB}: sent without the quote ($reason)" >&2
  fi
  route=$(printf '%s' "$LINE_BODY" | jq -r '.metadata.route // empty')
  case "$route" in
    *push*) echo "gc line ${LINE_VERB}: sent by push (counted against the account's monthly messages, once per person reached)" >&2 ;;
  esac
  printf '%s\n' "$LINE_BODY"
}
