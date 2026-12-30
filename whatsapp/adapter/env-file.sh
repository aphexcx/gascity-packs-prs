#!/bin/sh
# The shared env-file resolver for enrollment, startup and diagnostics.
# Pack commands get the city path; the supervisor supplies its secrets directory.
# An explicit service path must never fall through to another city's file,
# even when the selected file does not exist yet.
# A clients' line has one file, in its own service's folder: the variables below
# can name the Dynasty number's, so none of them is read for it.
if [ "${GC_SERVICE_NAME:-}" = whatsapp-clients ]; then
  env_file="${GC_CITY_PATH:?GC_CITY_PATH is not set}/.gc/services/whatsapp-clients/secrets/env"
elif [ -n "${GC_WHATSAPP_ADAPTER_ENV:-}" ]; then
  env_file="$GC_WHATSAPP_ADAPTER_ENV"
elif [ -n "${GC_SERVICE_SECRETS_DIR:-}" ]; then
  env_file="$GC_SERVICE_SECRETS_DIR/env"
elif [ -n "${GC_CITY_PATH:-}" ]; then
  env_file="$GC_CITY_PATH/.gc/services/whatsapp/secrets/env"
else
  env_file="$HOME/.config/gc-whatsapp-adapter/env"
fi

# Startup has always sourced relative paths after changing to the adapter
# directory. Anchor them here so every caller reads that same existing file.
case "$env_file" in
  /*) printf '%s' "$env_file" ;;
  *) printf '%s/%s' "$(CDPATH= cd "$(dirname "$0")" && pwd)" "$env_file" ;;
esac
