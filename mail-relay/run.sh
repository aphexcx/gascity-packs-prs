#!/usr/bin/env bash
# Start script of the mail-relay service (pack.toml). gc runs it from this
# pack's folder with GC_SERVICE_STATE_ROOT, GC_SERVICE_SECRETS_DIR and
# GC_SERVICE_SOCKET set, and the agent takes its folders and health socket
# from those. This script only finds two files and hands over to the agent:
#
#   program   $GC_MAIL_RELAY_BIN if set, else $GC_SERVICE_STATE_ROOT/gc-mail-relay,
#             else gc-mail-relay on PATH
#   settings  $GC_MAIL_RELAY_SETTINGS if set, else $GC_SERVICE_STATE_ROOT/settings.toml
#
# A variable that is set is the only place looked, and must be a full path.
#
# With both found it replaces itself with "gc-mail-relay run --config
# <settings>", environment untouched. With either missing it prints one line
# to stderr naming what is missing, where it looked and the README.md section
# that says how to put it there, and exits 1, so gc shows the service as not
# ready. It writes no file and reads no setting.

set -u

root=${GC_SERVICE_STATE_ROOT:-}
missing=

add_missing() {
  missing="${missing:+$missing; }$1"
}

build='see README.md "Build the program"'
write='see README.md "Write the settings file"'

if [[ -n ${GC_MAIL_RELAY_BIN:-} ]]; then
  program=$GC_MAIL_RELAY_BIN
  if [[ $program != /* ]]; then
    add_missing "GC_MAIL_RELAY_BIN is not a full path: $program; $build"
  elif [[ ! -e $program && ! -L $program ]]; then
    add_missing "no program at $program (GC_MAIL_RELAY_BIN); $build"
  elif [[ ! -f $program || ! -x $program ]]; then
    # Something is there (a folder, a broken link, a plain file): name it.
    add_missing "the program at $program (GC_MAIL_RELAY_BIN) is not an executable file; $build"
  fi
elif [[ -n $root && ( -e $root/gc-mail-relay || -L $root/gc-mail-relay ) ]]; then
  # A program in the service's folder is the one meant: if it cannot run,
  # say so rather than start some other copy from PATH.
  program=$root/gc-mail-relay
  if [[ ! -f $program || ! -x $program ]]; then
    add_missing "the program at $program is not an executable file; $build"
  fi
else
  # type -P searches PATH only: no alias, function or builtin can stand in.
  # With no executable match it can still name a plain file, hence -x again.
  program=$(type -P gc-mail-relay) || program=
  [[ -n $program && -f $program && -x $program ]] || program=
  if [[ -z $program ]]; then
    looked="gc-mail-relay on PATH"
    [[ -n $root ]] && looked="$root/gc-mail-relay or $looked"
    add_missing "no program at $looked; $build"
  fi
fi

if [[ -n ${GC_MAIL_RELAY_SETTINGS:-} ]]; then
  settings=$GC_MAIL_RELAY_SETTINGS
  if [[ $settings != /* ]]; then
    add_missing "GC_MAIL_RELAY_SETTINGS is not a full path: $settings; $write"
  elif [[ ! -f $settings ]]; then
    add_missing "no settings file at $settings (GC_MAIL_RELAY_SETTINGS); $write"
  fi
elif [[ -n $root ]]; then
  settings=$root/settings.toml
  if [[ ! -f $settings ]]; then
    add_missing "no settings file at $settings; $write"
  fi
else
  add_missing "no settings file: GC_SERVICE_STATE_ROOT and GC_MAIL_RELAY_SETTINGS are both unset; $write"
fi

if [[ -n $missing ]]; then
  line="mail-relay: not starting: $missing"
  printf '%s\n' "${line//[$'\n\r']/ }" >&2
  exit 1
fi

exec "$program" run --config "$settings"
