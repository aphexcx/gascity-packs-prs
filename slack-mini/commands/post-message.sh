#!/bin/sh
# gc slack-mini post-message — post plain text to a Slack channel/thread.
#
# Tier 1 has no operator CLI binary: this wrapper relays to the running
# slack-mini adapter through gc's /svc/slack-mini reverse proxy. The
# adapter holds SLACK_BOT_TOKEN and calls Slack chat.postMessage, so the
# token never has to be present in the command environment.
#
# Usage:
#   gc slack-mini post-message --channel C0123 \
#       --thread-ts 1700000000.0001 --body-file /absolute/path/to/reply-1.txt
#   gc slack-mini post-message --channel C0123 --text "build is green"
#
# Never type words that came from outside on a command line: a person's
# message, a web page, a file you did not write, any text you did not
# compose yourself. The shell reads the line before this command does, so a
# dollar sign, a backtick or a quote mark in those words can change the text
# or run as a command. Write them to a file with your file-writing tool,
# then pass the file with --body-file. Use a new file for each reply, in a
# directory only you can read (mktemp -d makes one), pass its absolute path,
# and remove it once the reply is posted: a reused or relative name can post
# an older reply. The file's bytes are the message exactly: the file is
# read once, so no shell parses the text and no process receives it as an
# argument, in its environment or in a trace. A text longer than Slack's
# 40,000 characters is refused, since Slack would cut it short. --text is
# for a short line you wrote yourself with no dollar sign, backtick, quote
# mark or backslash.

# Shell state the caller hands down must not carry the reply out of this
# script: allexport (set -a, or SHELLOPTS for a Bash-backed sh) would export
# every assignment, xtrace (set -x) would print every value to stderr, and a
# variable the caller exported keeps its export when assigned here.
set +a +x
set -eu
unset channel text text_set body_file body_file_set thread_ts \
  api_base city url request tool capture newline body \
  response http_code payload

channel=""
text=""
text_set=false
body_file=""
body_file_set=false
thread_ts=""

require_value() {
  # $1 = flag name, $2 = arg count remaining (including the flag itself)
  if [ "$2" -lt 2 ]; then
    echo "gc slack-mini post-message: $1 requires a value" >&2
    exit 2
  fi
}

while [ $# -gt 0 ]; do
  case "$1" in
    --channel)    require_value "$1" "$#"; channel="$2"; shift 2 ;;
    --text)       require_value "$1" "$#"; text="$2"; text_set=true; shift 2 ;;
    --body-file)  require_value "$1" "$#"; body_file="$2"; body_file_set=true; shift 2 ;;
    --thread-ts)  require_value "$1" "$#"; thread_ts="$2"; shift 2 ;;
    --channel=*)   channel="${1#*=}"; shift ;;
    --text=*)      text="${1#*=}"; text_set=true; shift ;;
    --body-file=*) body_file="${1#*=}"; body_file_set=true; shift ;;
    --thread-ts=*) thread_ts="${1#*=}"; shift ;;
    -h|--help)
      cat "$(dirname "$0")/post-message/help.md"
      exit 0
      ;;
    *)
      echo "gc slack-mini post-message: unknown argument: $1" >&2
      exit 2
      ;;
  esac
done

if [ -z "$channel" ]; then
  echo "gc slack-mini post-message: --channel is required" >&2
  exit 2
fi
if [ "$text_set" = true ] && [ "$body_file_set" = true ]; then
  echo "gc slack-mini post-message: pass --body-file or --text, not both" >&2
  exit 2
fi
if [ "$text_set" = false ] && [ "$body_file_set" = false ]; then
  echo "gc slack-mini post-message: --body-file or --text is required" >&2
  exit 2
fi
if [ "$text_set" = true ] && [ -z "$text" ]; then
  echo "gc slack-mini post-message: --text is required" >&2
  exit 2
fi

body_file_error() {
  printf 'gc slack-mini post-message: body file %s: %s\n' "$1" "$body_file" >&2
  exit 2
}

if [ "$body_file_set" = true ]; then
  if [ -z "$body_file" ]; then
    echo "gc slack-mini post-message: --body-file requires a value" >&2
    exit 2
  fi
  if [ ! -e "$body_file" ]; then
    body_file_error "not found"
  elif [ ! -f "$body_file" ]; then
    body_file_error "is not a regular file"
  elif [ ! -r "$body_file" ]; then
    body_file_error "is not readable"
  fi
fi

api_base="${GC_API_BASE_URL:-http://127.0.0.1:9443}"
api_base="${api_base%/}"
city="${GC_CITY_NAME:-}"
if [ -z "$city" ]; then
  echo "gc slack-mini post-message: GC_CITY_NAME is not set" >&2
  exit 1
fi

# Resolve the adapter endpoint: gc proxies /svc/slack-mini/* to the
# adapter's UDS. SLACK_MINI_ADAPTER_URL overrides for local testing.
url="${SLACK_MINI_ADAPTER_URL:-${api_base}/v0/city/${city}/svc/slack-mini/post-message}"

# Build the request body with jq so channel/text/thread_ts are correctly
# JSON-escaped (text may contain quotes, newlines, etc.). With --body-file,
# the file is read once, through stdin: the text is never parsed by the shell
# and never becomes a process argument, and every check below is of the
# bytes that are sent, never of a second read of the path.
request='{channel: $channel, text: $text} + (if $thread_ts == "" then {} else {thread_ts: $thread_ts} end)'
if [ "$body_file_set" = true ]; then
  for tool in cat head jq; do
    if ! command -v "$tool" >/dev/null 2>&1; then
      echo "gc slack-mini post-message: $tool is not on PATH" >&2
      exit 127
    fi
  done
  # The shell opens the path once; head passes at most 120,001 bytes to jq,
  # which reads them from its stdin (--rawfile /dev/stdin). A text Slack
  # accepts is at most 40,000 UTF-16 units, and valid UTF-8 spends at most
  # three bytes on one unit, so 120,000 bytes hold any text that can be sent
  # and a longer file is refused without being read whole.
  #
  # A read error after part of the file must not post that part as the
  # whole reply, so head's own result comes back too, on fd 3, as the first
  # line of the capture: the group around head holds the pipe open until
  # that line is written, and jq prints nothing before its input ends.
  # (POSIX sh before 2024, dash among them, has no pipefail.) The capture
  # ends in cat: ksh93 runs a command substitution in-process, and with fd 3
  # joined to its output it deadlocks once the reply fills a pipe buffer.
  capture=$( {
    { head -c 120001 && printf 'read\n' >&3 || printf 'failed\n' >&3; } | jq -n \
      --arg channel "$channel" \
      --rawfile text /dev/stdin \
      --arg thread_ts "$thread_ts" \
      "$request"
  } 3>&1 < "$body_file" | cat) || body_file_error "could not be read"
  newline='
'
  case $capture in
    "read$newline"*) body=${capture#"read$newline"} ;;
    read) body_file_error "could not be read by jq (1.6 or later)" ;;
    *) body_file_error "could not be read to its end" ;;
  esac
  # Slack cuts a text past 40,000 characters short and still answers ok, so a
  # longer one is refused; a character past U+FFFF counts as two, its length
  # in UTF-16, so no reading of "characters" lets a cut through. jq turns
  # every byte sequence that is not UTF-8 into U+FFFD, so a text holding
  # U+FFFD may not be the file's bytes: send them exactly or nothing. Any
  # 120,001 bytes are either past 40,000 units or hold U+FFFD.
  case $(printf '%s' "$body" | jq -r '
      (.text | explode) as $points
      | if ($points | length) == 0 then "empty"
        elif ($points | length) + ([$points[] | select(. > 65535)] | length) > 40000
        then "too-long"
        elif any($points[]; . == 65533) then "not-utf8"
        else "ok" end') in
    ok) ;;
    empty) body_file_error "is empty" ;;
    too-long) body_file_error "is longer than Slack's 40000 characters; split the reply" ;;
    not-utf8) body_file_error "is not UTF-8 text (or holds U+FFFD)" ;;
    *) body_file_error "could not be checked by jq" ;;
  esac
else
  body=$(jq -n \
    --arg channel "$channel" \
    --arg text "$text" \
    --arg thread_ts "$thread_ts" \
    "$request")
fi

# Capture status and body separately so the adapter's JSON error payload
# ({"ok":false,"error":...}) reaches the operator instead of being swallowed
# by `curl -f`. -w writes the HTTP status on its own trailing line. The
# body goes to curl on stdin, never as an argument, so a --body-file text
# is in no process's argument list and has no size limit from one.
response=$(printf '%s' "$body" | curl -sS -X POST "$url" \
  -H 'Content-Type: application/json' \
  -H 'X-GC-Request: gc-slack-mini' \
  --data-binary @- \
  -w '\n%{http_code}') || {
  echo "gc slack-mini post-message: request to adapter failed" >&2
  echo "$response" >&2
  exit 1
}

http_code=$(printf '%s\n' "$response" | tail -n1)
payload=$(printf '%s\n' "$response" | sed '$d')

printf '%s\n' "$payload"
case "$http_code" in
  2*) exit 0 ;;
  *)
    echo "gc slack-mini post-message: adapter returned HTTP $http_code" >&2
    exit 1
    ;;
esac
