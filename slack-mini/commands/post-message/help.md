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

Use a new file for each reply, in a directory only you can read (mktemp -d
makes one), pass its absolute path, and remove it once the reply is posted:
a reused or relative name can post an older reply, and a file others can
read shows them the reply.

Flags:
  --channel    Slack channel id (e.g. C0123ABCD) — required.
  --body-file  Absolute path of a UTF-8 file that holds the message text.
               Its bytes are sent exactly: nothing is trimmed, added or
               expanded. The file is read once, through stdin, so the text
               never passes through a shell, a process's argument list or
               environment, or a shell trace. An empty file is refused, and
               so is one that is not UTF-8 or holds U+FFFD (the mark jq
               puts in place of bytes that are not UTF-8), and a text
               longer than Slack's 40,000 characters (counted in UTF-16, so
               most emoji count as two), which Slack would cut short: split
               a longer reply. At most 120,001 bytes are read; a longer
               file is refused without being read whole.
  --text       Message text on the command line, for a short line you
               wrote yourself with no dollar sign, backtick, quote mark or
               backslash.
               Pass exactly one of --body-file and --text.
  --thread-ts  Reply inside an existing thread. Pass the inbound message's
               ts (surfaced to your session as the conversation's
               reply-to id) to answer in-thread.

Examples:
  gc slack-mini post-message --channel C0123 \
    --thread-ts 1700000000.0001 --body-file /absolute/path/to/reply-1.txt

  If a shell must write the file, quote the heredoc's end word as 'EOF',
  and keep every line of it at the left margin as shown: the end line must
  be EOF alone, with nothing before or after it.

cat > /absolute/path/to/reply-2.txt <<'EOF'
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
these for command wrappers), plus `jq` (1.6 or later for --body-file),
`head`, `cat` and `curl` on PATH. The slack-mini service must be running (gc
supervises it as a proxy_process).
