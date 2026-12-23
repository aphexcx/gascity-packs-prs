#!/usr/bin/env python3
"""Upload a file to a session's bound Slack channel.

Two routing paths are supported, mirroring ``slack_chat_reply_current``:

* **gc-routed (default)** — POST to gc's
  ``/v0/city/{city}/extmsg/outbound-file``. gc records the upload in the
  conversation transcript, fans out a peer notification to other
  sessions bound to the same room, and emits an ``extmsg.outbound``
  event. This is the production path because it keeps the multi-session
  coordination story consistent between text and files.

* **adapter-direct (``--via adapter``)** — POST straight to the local
  adapter's ``/publish-file``. Bypasses gc entirely; no transcript, no
  peer fanout. Kept as a fast path for adapter-only smoke tests and
  diagnostics — when the gc API is down or you're testing the adapter
  in isolation.

A third, bindingless mode mirrors ``slack_chat_publish_to_channel``:
pass ``--conversation-id`` (plus optional ``--kind``) to skip the
extmsg-binding lookup entirely and post the file straight to the
adapter's ``/publish-file``. This is how sessions without a binding
(mayor, chief-of-staff) attach files to a channel they were addressed
from — the text-side equivalent is ``gc slack publish-to-channel``.
Like that command, the bindingless path exits non-zero when the
adapter receipt reports ``delivered=false``.

Either path delegates to the adapter (``adapter/``, pack-relative),
which handles Slack's three-step files-upload-v2 protocol
(``files.getUploadURLExternal`` → ``PUT`` bytes →
``files.completeUploadExternal``).

The bot token must hold the ``files:write`` scope. Without it, the
adapter returns ``failure_kind=auth`` with ``error=missing_scope`` and
the post falls through cleanly (no exception); the user can grant the
scope without restarting anything and the next upload picks it up.

Files post under the bot's default identity, NOT the per-session
``chat:write.customize`` identity — Slack's file-upload API doesn't
honor that override on the file post itself. Use a chat reply
(``gc slack reply-current``) when identity matters more than the file
preview, or pair an upload with a follow-up reply.
"""

from __future__ import annotations

import argparse
import json
import os
import pathlib
import sys

import slack_intake_common as common
import slack_mrkdwn


def _resolve_conversation(session_id: str) -> dict[str, str]:
    binding = common.look_up_binding(session_id)
    if not binding:
        raise SystemExit(
            f"session {session_id!r} has no active extmsg binding; "
            f"run `gc slack bind-dm` or `gc slack bind-room` first")
    return {
        "scope_id": binding.get("scope_id", common.gc_city_name()),
        "provider": binding.get("provider", "slack"),
        "account_id": binding.get("account_id",
                                  os.environ.get("SLACK_WORKSPACE_ID", "")),
        "conversation_id": binding.get("conversation_id", ""),
        "kind": binding.get("kind", "dm"),
    }


def _company_turn_not_older_than(session_id: str, conversation_id: str, message_id: str) -> str | None:
    """Company surface (room/dm/mpim) whose current turn is at least as new
    as the mention-only delivery --thread-current selected
    (conversation_id/message_id).

    Company deliveries move current-turn pointers, not the extmsg.inbound
    events the latest-inbound scan reads — so a mention-only delivery can
    look "latest" while the session is in fact answering a newer company DM,
    and --thread-current would upload into the (public) mention-only room
    (codex r7 P1). The pointer is compared against the EXACT record the
    destination came from, with reply-current's rule
    (common.mention_only_delivery_supersedes): a newer record of the same
    room that was not selected — a still-provisional one — must not outvote
    the company turn (citadel gate r6 MAJOR). None when the session has no
    company pointer (or no GC_SESSION_NAME).
    """
    session_name = os.environ.get("GC_SESSION_NAME", "").strip()
    if not session_name:
        return None
    try:
        import slack_company_outbound as outbound  # type: ignore
    except ImportError:
        return None
    readers = {"room": "read_current_turn", "dm": "read_current_turn_dm",
               "mpim": "read_current_turn_mpim",
               "seat_channel": "read_current_turn_seat_channel"}
    try:
        source = outbound.resolve_reply_pointer_source(session_name)
        if source is None:
            return None
        turn = getattr(outbound, readers[source])(session_name)
    except outbound.OutboundError:
        return None
    selected = next(
        (d for d in common.mention_only_deliveries_via_adapter(session_id)
         if d.get("channel_id") == conversation_id and d.get("ts") == message_id),
        None)
    if common.mention_only_delivery_supersedes(selected, (turn or {}).get("delivered_at") or ""):
        return None
    return source


def main(argv: list[str]) -> int:
    parser = argparse.ArgumentParser(
        description="Upload a file to a session's bound Slack channel "
                    "via the local adapter (files-upload-v2)",
    )
    parser.add_argument("--file", dest="file_path", required=True,
                        help="Path to the local file to upload.")
    parser.add_argument("--session", default="",
                        help="Session id whose binding to upload into. "
                             "Defaults to the current session ($GC_SESSION_ID).")
    parser.add_argument("--conversation-id", default="",
                        help="Explicit Slack channel id (C..., G..., or D...). "
                             "Skips the extmsg-binding lookup and posts direct "
                             "to the adapter (files-upload-v2), matching "
                             "publish-to-channel. For sessions with no binding "
                             "(mayor / chief-of-staff).")
    parser.add_argument("--kind", default="",
                        choices=("dm", "room", "thread"),
                        help="Conversation kind for the conversation envelope "
                             "when --conversation-id is used. Defaults to "
                             "'room' (channels).")
    parser.add_argument("--filename", default="",
                        help="Override the displayed filename. Defaults to "
                             "basename(--file).")
    parser.add_argument("--title", default="",
                        help="Display title in Slack. Defaults to filename.")
    parser.add_argument("--initial-comment", default="",
                        help="Comment posted alongside the file (acts as the "
                             "message body for threading purposes).")
    parser.add_argument("--thread-ts", default="",
                        help="Slack message ts to thread under. Mutually "
                             "exclusive with --thread-current.")
    parser.add_argument("--thread-current", action="store_true",
                        help="Thread under the latest inbound for this session, "
                             "at that inbound's thread root when it was itself "
                             "a thread reply (same logic as `gc slack "
                             "reply-current`). Mutually exclusive with "
                             "--thread-ts.")
    parser.add_argument("--idempotency-key", default="",
                        help="Caller-supplied idempotency key for retries.")
    parser.add_argument(
        "--raw", action="store_true",
        help=("Send --initial-comment verbatim, skipping the accidental-"
              "mrkdwn guard (by default, tildes that would pair into "
              "unintended Slack strikethrough are neutralized; deliberate "
              "~word~ wrapping and code spans always pass through)."))
    parser.add_argument("--via", choices=("gc", "adapter"), default="",
                        help="Routing path. 'gc' (default) records the upload "
                             "in the transcript and fans out to peer sessions; "
                             "'adapter' bypasses gc for diagnostics only. "
                             "--conversation-id implies 'adapter' (gc's "
                             "outbound-file endpoint requires a binding).")
    parser.add_argument(
        "--verbose", action="store_true",
        help=("Print the full result envelope (the raw receipt, including "
              "gc's transcript entry). Default is the terse receipt — "
              "delivered flag, file_id, conversation_id, thread_ts — which "
              "keeps the envelope echo out of your context (gp-9e7)."))
    args = parser.parse_args(argv)

    if args.thread_ts and args.thread_current:
        raise SystemExit("pass --thread-ts OR --thread-current, not both")

    conversation_id = args.conversation_id.strip()
    if args.kind and not conversation_id:
        raise SystemExit(
            "--kind only applies with --conversation-id; without it the "
            "kind comes from the session's binding")
    if conversation_id:
        if args.via == "gc":
            raise SystemExit(
                "--conversation-id posts bindingless via the adapter and "
                "cannot be combined with --via gc (gc's outbound-file "
                "endpoint requires an extmsg binding)")
        if args.thread_current:
            raise SystemExit(
                "--thread-current resolves the latest inbound via the "
                "session's binding and cannot be combined with "
                "--conversation-id; pass --thread-ts <ts> explicitly")
    via = args.via or ("adapter" if conversation_id else "gc")

    file_path = pathlib.Path(args.file_path).expanduser().resolve()
    if not file_path.exists():
        raise SystemExit(f"file not found: {file_path}")
    if not file_path.is_file():
        raise SystemExit(f"not a regular file: {file_path}")

    session_id = (args.session or "").strip()
    if not session_id:
        try:
            session_id = common.current_session_id()
        except common.GCAPIError as exc:
            raise SystemExit(str(exc)) from exc

    # --thread-current resolves the latest inbound FIRST: when it reached
    # this session through the adapter's mention-only lane (jg-vobf70) the
    # session holds no gc binding for that room, so the upload must go
    # bindingless through the adapter into THAT conversation — not into
    # whatever binding the session happens to hold elsewhere.
    thread_current_match: tuple[str, dict[str, str]] | None = None
    mention_only_conv: dict[str, str] | None = None
    if args.thread_current:
        latest = common.find_latest_inbound_thread_for_session(session_id)
        if latest:
            mid, thread_root, latest_conv = latest
            thread_current_match = (mid, latest_conv)
            if (latest_conv or {}).get("mention_only"):
                mention_only_conv = latest_conv
                # The adapter hands thread_ts to Slack as-is, and Slack
                # threads hang off the parent: a mention-only delivery that
                # was itself a thread reply anchors at its thread ROOT, not
                # its own ts (citadel gate r5; same rule as reply-current).
                thread_current_match = (thread_root or mid, latest_conv)
                newer = _company_turn_not_older_than(
                    session_id, latest_conv.get("conversation_id", ""), mid)
                if newer:
                    raise SystemExit(
                        f"--thread-current: this session's company {newer} turn is "
                        "at least as new as its latest mention-only delivery "
                        f"({latest_conv.get('conversation_id')}/{mid}); refusing to "
                        "guess the destination — pass --conversation-id <id> "
                        "--thread-ts <ts> explicitly")
            else:
                turn = common.newer_seat_channel_turn(session_id, latest_conv or {}, mid)
                if turn:
                    raise SystemExit(
                        f"--thread-current: this session's latest line, {turn['ts']} in "
                        f"{turn['channel_id']} (thread {turn['thread_root_ts']}), came through its "
                        f"own app, after {mid} in {(latest_conv or {}).get('conversation_id')} "
                        f"(thread {thread_root or mid}); nothing was uploaded. Pass "
                        "--conversation-id and --thread-ts of the thread you mean")

    if conversation_id:
        if not os.environ.get("SLACK_WORKSPACE_ID", "").strip():
            raise SystemExit(
                "SLACK_WORKSPACE_ID is not set; cannot construct "
                "conversation envelope")
        conv = {
            "scope_id": common.gc_city_name(),
            "provider": "slack",
            "account_id": os.environ["SLACK_WORKSPACE_ID"],
            "conversation_id": conversation_id,
            "kind": args.kind or "room",
        }
    elif mention_only_conv is not None:
        conv = {
            "scope_id": mention_only_conv.get("scope_id") or common.gc_city_name(),
            "provider": mention_only_conv.get("provider") or "slack",
            "account_id": mention_only_conv.get("account_id")
            or os.environ.get("SLACK_WORKSPACE_ID", ""),
            "conversation_id": mention_only_conv.get("conversation_id", ""),
            "kind": mention_only_conv.get("kind") or "room",
        }
        if via == "gc":
            via = "adapter"
            print(
                f"note: {conv['conversation_id']} is a mention-only room for this "
                "session (no gc binding) — uploading via the adapter",
                file=sys.stderr,
            )
    else:
        conv = _resolve_conversation(session_id)
        if not conv.get("conversation_id"):
            raise SystemExit(
                f"session {session_id!r} binding has no conversation_id "
                "(corrupt binding record?)")
    bindingless = bool(conversation_id) or mention_only_conv is not None

    initial_comment = args.initial_comment
    if initial_comment and not args.raw:
        # gp-o42: the comment renders as mrkdwn alongside the file.
        initial_comment = slack_mrkdwn.escape_accidental_mrkdwn(initial_comment)

    thread_ts = args.thread_ts.strip()
    if args.thread_current:
        match = thread_current_match
        if not match:
            raise SystemExit(
                f"session {session_id!r} has no inbound to thread under; "
                "pass --thread-ts <ts> explicitly or omit threading")
        # The anchor was resolved above (jg-vobf70): the inbound's own ts on
        # the gc path (gc's reply_to_message_id contract), the thread ROOT
        # for a mention-only (bindingless adapter) delivery.
        thread_ts = match[0]

    try:
        if via == "adapter":
            result = common.upload_via_adapter(
                session_id=session_id,
                conversation_id=conv["conversation_id"],
                kind=conv["kind"],
                file_path=str(file_path),
                filename=args.filename,
                initial_comment=initial_comment,
                thread_ts=thread_ts,
                title=args.title,
                idempotency_key=args.idempotency_key,
            )
        else:
            result = common.upload_via_gc_outbound_file(
                session_id=session_id,
                scope_id=conv["scope_id"],
                provider=conv["provider"],
                account_id=conv["account_id"],
                conversation_id=conv["conversation_id"],
                kind=conv["kind"],
                file_path=str(file_path),
                filename=args.filename,
                initial_comment=initial_comment,
                thread_ts=thread_ts,
                title=args.title,
                idempotency_key=args.idempotency_key,
            )
    except (common.AdapterError, common.GCAPIError) as exc:
        raise SystemExit(str(exc)) from exc

    if args.verbose:
        print(json.dumps({
            "session_id": session_id,
            "conversation_id": conv["conversation_id"],
            "kind": conv["kind"],
            "file_path": str(file_path),
            "thread_ts": thread_ts,
            "via": via,
            "result": result,
        }, indent=2))
    else:
        # Terse receipt (gp-9e7 item 4): the full envelope echoes the
        # whole result (transcript entry included) into the caller's
        # context. Exit-code semantics are unchanged: the gc path still
        # exits 0 on delivered=false (documented), the bindingless path
        # still exits 1 — the terse receipt only changes what prints.
        print(json.dumps(common.summarize_publish_receipt(
            result,
            conversation_id=conv["conversation_id"],
            thread_ts=thread_ts,
        ), indent=2))

    common.emit_own_app_fallback_notice(result, conversation_id=conv["conversation_id"])

    if bindingless:
        # Bindingless mode mirrors publish-to-channel's receipt contract:
        # an HTTP 200 with delivered=false (auth, missing scope, archived
        # channel) must surface as a non-zero exit so the caller notices.
        delivered, failure_kind = common.interpret_publish_receipt(result)
        if not delivered:
            print(
                f"slack upload failed: delivered=false "
                f"failure_kind={failure_kind or 'unknown'}",
                file=sys.stderr,
            )
            return 1
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
