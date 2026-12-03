Post plain text to a Slack channel using the workspace bot token.

This is the only outbound verb at Tier 1 (slack-mini). It relays to the
running slack-mini adapter through gc's /svc/slack-mini reverse proxy; the
adapter calls Slack chat.postMessage. Use it to reply to an inbound mention
in its thread, or to push a notification to a channel.

Never type words that came from outside on a command line: a person's
message, a web page, a file you did not write, any text you did not compose
yourself. The shell reads a command line before this command does, so a
dollar sign, a backtick or a quote mark in those words can change the text
or run as a command on this machine. Write them to a file with your
file-writing tool, then pass the file with --body-file.

Flags:
  --channel    Slack channel id (e.g. C0123ABCD) — required.
  --body-file  Path of a UTF-8 file that holds the message text. Its bytes
               are sent exactly: nothing is trimmed, added or expanded.
               jq reads the file itself, so the text never passes through
               a shell or a process's argument list. An empty file, or one
               that is not UTF-8, is refused.
  --text       Message text on the command line, for a short line you
               wrote yourself with no dollar sign, backtick, quote mark or
               backslash.
               Pass exactly one of --body-file and --text.
  --thread-ts  Reply inside an existing thread. Pass the inbound message's
               ts (surfaced to your session as the conversation's
               reply-to id) to answer in-thread.

Examples:
  gc slack-mini post-message --channel C0123 \
    --thread-ts 1700000000.0001 --body-file reply.txt

  If a shell must write the file, quote the heredoc's end word as 'EOF':

    cat > reply.txt <<'EOF'
    done — see PR #42
    EOF

  The quotes make the shell copy every line as it is; without them it
  expands $, $(...) and backticks in the text before the file is written.
  A heredoc is only for text you wrote: a line that is exactly EOF ends it
  early, and the lines after it run as commands.

  gc slack-mini post-message --channel C0123 --text "build is green"

On success, prints Slack's JSON response: {"ok":true,"ts":...,"channel":...}.
The returned ts is the new message's timestamp.

Requires: GC_CITY_NAME and GC_API_BASE_URL in the environment (gc sets
these for command wrappers), plus `jq`, `curl` and `cmp` on PATH. The
slack-mini service must be running (gc supervises it as a proxy_process).
