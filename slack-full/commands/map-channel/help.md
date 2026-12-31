Bind a Slack channel to a gc session for slash-command routing.

Persists a (workspace_id, channel_id) → session record at
<cityPath>/.gc/slack/channel_mappings.json. The slack-full adapter
reads this file at startup and routes incoming /slack/interactions
slash-command requests for the channel to the bound session.

Examples:
  gc slack map-channel C0123 --workspace-id T0123 --session gc-83347
  gc slack map-channel C0123 --workspace-id T0123 --remove

The binding is idempotent: re-binding the same channel preserves the
original CreatedAt and overwrites the target fields. --remove without
--rig and --session exits 0 also when no binding exists (a no-op).

Write --session, --rig and --remove behind the command. A --rig in front
of it (gc --rig NAME slack map-channel ...) is gc's own flag. A gc that
keeps a --rig in front of the command for itself does not hand it on, so
that --rig binds nothing and does not stop --remove: the binding is
removed. An older gc hands it on: --remove is then refused, and the
binding stays. Behind the command, --rig with --remove is an error and
nothing is removed.

To bind a rig, use 'gc slack map-rig'. The --rig flag of this command is
deprecated.

Routes to: gc-slack-cli map-channel
