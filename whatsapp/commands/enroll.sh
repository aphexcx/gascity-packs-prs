#!/bin/sh
# gc whatsapp enroll [--line clients --gateway <url>] --code <enrollment code> --name <city name>
#
# Enrolls this city with the Dynasty WhatsApp gateway ONCE, on an
# enrollment code an operator minted for it, and writes the per-city
# credential the gateway returns into the adapter's env file as
# WHATSAPP_GATEWAY_CREDENTIAL (mode 0600). Prints nothing secret. Restart
# the whatsapp service afterwards so the adapter picks the credential up.
# With --line clients it is the clients' line that is enrolled, at a gateway of
# its own; that gateway, the city's name and gc's address go into its file too.
set -eu
WA_VERB=enroll
. "$(dirname "$0")/common.sh"
wa_require curl
wa_require jq

if [ "${1:-}" = --line ]; then wa_line "${2:-}"; shift 2; fi

code=""
name=""
gateway="${WHATSAPP_GATEWAY_URL:-}"
if [ "$WA_SERVICE" = whatsapp-clients ]; then gateway=""; fi
while [ "$#" -gt 0 ]; do
  case "$1" in
    --code) [ "$#" -ge 2 ] || wa_usage_error "--code needs a value"; code="$2"; shift 2 ;;
    --code=*) code="${1#*=}"; shift ;;
    --name) [ "$#" -ge 2 ] || wa_usage_error "--name needs a value"; name="$2"; shift 2 ;;
    --name=*) name="${1#*=}"; shift ;;
    -h|--help) sed -n '2,10p' "$0"; exit 0 ;;
    --gateway|--gateway=*)
      [ "$WA_SERVICE" = whatsapp-clients ] || wa_usage_error "unknown argument $1"
      case "$1" in --gateway=*) gateway="${1#*=}"; shift; continue ;; esac
      [ "$#" -ge 2 ] || wa_usage_error "--gateway needs a value"; gateway="$2"; shift 2 ;;
    *) wa_usage_error "unknown argument $1" ;;
  esac
done
[ -n "$code" ] && [ -n "$name" ] || wa_usage_error "usage: gc whatsapp enroll [--line clients --gateway <url>] --code <enrollment code> --name <city name>"

env_file="$(wa_env_file)"
if [ -z "$gateway" ] && [ -f "$env_file" ]; then
  gateway=$(sed -n 's/^[[:space:]]*\(export[[:space:]]\{1,\}\)\{0,1\}WHATSAPP_GATEWAY_URL=//p' "$env_file" | tail -n 1 | tr -d "\"'")
fi
if [ "$WA_SERVICE" = whatsapp-clients ]; then
  [ -n "$gateway" ] || wa_usage_error "--gateway <url> is required: the clients' line has a gateway of its own"
  # run.sh sources the file that this address and the two values below go into.
  case "$gateway" in
    *[!A-Za-z0-9.:/_-]*) wa_die "the gateway must be a plain https address" ;;
    https://*|http://127.0.0.1:*) ;;
    *) wa_die "the gateway must be a plain https address" ;;
  esac
  case "$(printf '%s' "$gateway" | tr '[:upper:]' '[:lower:]')/" in
    *://whatsapp.dynasty.computer[./:]*) wa_die "$gateway is the Dynasty number's gateway; the clients' line has one of its own" ;;
  esac
  for value in "${GC_CITY_NAME:-}" "${GC_API_BASE_URL:-}"; do
    case "$value" in ''|*[!A-Za-z0-9.:/_-]*) wa_die "GC_CITY_NAME and GC_API_BASE_URL must be set, as gc sets them" ;; esac
  done
fi
gateway="${gateway:-https://whatsapp.dynasty.computer}"
gateway="${gateway%/}"

if [ -f "$env_file" ] && grep -q '^[[:space:]]*\(export[[:space:]]\{1,\}\)\{0,1\}WHATSAPP_GATEWAY_CREDENTIAL=..*' "$env_file"; then
  wa_die "$env_file already holds WHATSAPP_GATEWAY_CREDENTIAL; this city is enrolled (ask the operator to revoke it before re-enrolling)"
fi

rc=0
response=$(curl -sS --max-time 60 -X POST "$gateway/v1/enroll" -H 'Content-Type: application/json' \
  -d "$(jq -n --arg code "$code" --arg name "$name" '{code: $code, name: $name}')" -w '\n%{http_code}') || rc=$?
[ "$rc" -eq 0 ] || wa_die "transport failure reaching $gateway (curl exit $rc)"
status=$(printf '%s' "$response" | tail -n 1)
payload=$(printf '%s' "$response" | sed '$d')
if [ "$status" != 200 ]; then
  wa_die "the gateway answered HTTP $status: $(printf '%s' "$payload" | jq -r '.error // "enrollment refused"' 2>/dev/null)"
fi
credential=$(printf '%s' "$payload" | jq -r '.credential // empty')
city_id=$(printf '%s' "$payload" | jq -r '.city_id // empty')
[ -n "$credential" ] || wa_die "the gateway answered without a credential"
# run.sh sources this file: accept only a token-shaped credential.
case "$credential" in
  *[!A-Za-z0-9._~+/=-]*) wa_die "the gateway answered a credential with unexpected characters; refusing to write it" ;;
esac

umask 077
mkdir -p "$(dirname "$env_file")"
tmp="$env_file.tmp.$$"
if [ -f "$env_file" ]; then
  grep -v '^[[:space:]]*\(export[[:space:]]\{1,\}\)\{0,1\}WHATSAPP_GATEWAY_CREDENTIAL=' "$env_file" > "$tmp" || true
else
  : > "$tmp"
fi
if [ "$WA_SERVICE" = whatsapp-clients ]; then
  # The credential is good at this gateway alone, and gc knows the other two.
  grep -Ev '^[[:space:]]*(export[[:space:]]+)?(WHATSAPP_GATEWAY_URL|GC_CITY_NAME|GC_API_BASE_URL)=' "$tmp" > "$tmp.2" || true
  mv "$tmp.2" "$tmp"
  printf '%s\n' "WHATSAPP_GATEWAY_URL=$gateway" "GC_CITY_NAME=$GC_CITY_NAME" "GC_API_BASE_URL=$GC_API_BASE_URL" >> "$tmp"
fi
grep -q '^[[:space:]]*\(export[[:space:]]\{1,\}\)\{0,1\}WHATSAPP_GATEWAY_URL=' "$tmp" || printf 'WHATSAPP_GATEWAY_URL=%s\n' "$gateway" >> "$tmp"
printf "WHATSAPP_GATEWAY_CREDENTIAL='%s'\n" "$credential" >> "$tmp"
chmod 600 "$tmp"
mv "$tmp" "$env_file"
echo "Enrolled as city $city_id at $gateway; WHATSAPP_GATEWAY_CREDENTIAL written to $env_file (0600)."
echo "Restart the $WA_SERVICE service so the adapter reads it."
