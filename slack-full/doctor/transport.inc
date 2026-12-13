# Shared by check-env.sh and check-funnel.sh. Inspect literal assignments
# without sourcing the adapter env file or printing credential values.
default_env_file=""
if [ -n "${XDG_CONFIG_HOME:-}" ] || [ -n "${HOME:-}" ]; then
  default_env_file="${XDG_CONFIG_HOME:-${HOME:-}/.config}/gc-slack-adapter/env"
fi
env_file="${GC_SLACK_ADAPTER_ENV:-$default_env_file}"

# run.sh loads the file over the inherited environment. As in the adapter,
# auto selects Socket Mode only with a token, while on requires one.
transport_config() {
  input=/dev/null
  if [ -f "$env_file" ]; then
    input=$env_file
  fi
  awk -F= '
    BEGIN {
      mode = ENVIRON["SLACK_SOCKET_MODE"]
      token = ENVIRON["SLACK_APP_TOKEN"] ~ /[^[:space:]]/
    }
    /^[[:space:]]*(export[[:space:]]+)?SLACK_(SOCKET_MODE|APP_TOKEN)=/ {
      value = $0
      sub(/^[^=]*=/, "", value)
      sub(/[[:space:]]+#.*/, "", value)
      gsub(/^[[:space:]"\047]+|[[:space:]"\047]+$/, "", value)
      if ($1 ~ /SLACK_SOCKET_MODE$/) mode = value
      else token = (value != "")
    }
    END {
      gsub(/^[[:space:]]+|[[:space:]]+$/, "", mode)
      mode = tolower(mode)
      if (mode == "on") print (token ? "socket" : "socket-needs-token")
      else if ((mode == "" || mode == "auto") && token) print "socket"
      else print "http"
    }
  ' < "$input"
}
