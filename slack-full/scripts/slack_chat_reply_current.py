#!/usr/bin/env python3
"""Reply to the latest Slack inbound event seen by the current session.

The lookup order:

1. If --conversation-id is supplied, reply to that conversation.
2. Otherwise, scan recent extmsg.inbound events for one targeting the
   current session, and reply to the same conversation.
3. If neither yields a target, fall back to the session's saved
   extmsg binding.

Threading: when the latest inbound routed to this session was a thread
reply, the reply inherits its thread_ts and lands in the same thread —
including when --conversation-id names the same conversation explicitly
(gp-i62). --reply-to / --thread-current still override the anchor, and
--no-thread forces a channel-level post.

--reply-to <ts> is the anchor of record in delivery reminders: use the
inbound's thread root, or its own timestamp to start a thread under a
top-level message. This also works for older members of a coalesced batch.
--turn-ts <ts> (gp-6j3) is the older form kept for compatibility. It resolves
the inbound in the transcript and replies at its thread root when threaded,
or at channel level otherwise; an unresolved timestamp fails fast.
"""

from __future__ import annotations

import argparse
import hashlib
import json
import os
import pathlib
import sys
import urllib.parse
from typing import Any

import slack_intake_common as common
import slack_mrkdwn


def _derive_idempotency_key(
    *, session_id: str, conversation_id: str, reply_to: str, body: str
) -> str:
    """Derive a stable idempotency key from the reply's identifying fields.

    When the caller does not pass ``--idempotency-key``, a retry of the
    *same* logical reply (same session, conversation, thread anchor and
    body) must reuse the same key so the adapter replays the original
    receipt instead of posting a duplicate after a delivered-but-timed-out
    POST (gpk-lbhl). The answer to a company turn has the turn's reference in its
    thread anchor. The fingerprint is deterministic, matching the bead's
    "client-supplied idempotency key / message fingerprint" contract.
    """
    fingerprint = "\x00".join((session_id, conversation_id, reply_to, body))
    digest = hashlib.sha256(fingerprint.encode("utf-8")).hexdigest()
    return f"reply-current:{digest}"


def _print_failure_envelope(
    *,
    stage: str,
    error: str,
    conversation_id: str = "",
    session_id: str = "",
    via: str = "",
) -> int:
    """Emit a machine-readable failure envelope on stdout, return exit 1.

    A send-pipeline failure used to surface as a bare SystemExit message
    on stderr with an EMPTY stdout — "non-JSON (empty/error)" to the
    calling agent, indistinguishable from a crashed script
    (pc_7fe644e666a6). Failures now keep the exit code and a stderr line
    but always leave a JSON envelope on stdout, mirroring the
    delivered=false receipt shape interpret_publish_receipt consumes.
    Argument-validation and company-turn contract errors still raise
    SystemExit: those are caller errors whose message IS the product.
    """
    print(json.dumps({
        "delivered": False,
        "stage": stage,
        "error": error,
        "conversation_id": conversation_id,
        "session_id": session_id,
        "via": via,
    }, indent=2))
    print(f"slack reply-current {stage} failed: {error}", file=sys.stderr)
    return 1


def _load_body(args: argparse.Namespace) -> str:
    if args.body and args.body_file:
        raise SystemExit("pass --body OR --body-file, not both")
    body = ""
    if args.body:
        body = args.body
    elif args.body_file:
        body = pathlib.Path(args.body_file).read_text(encoding="utf-8")
    else:
        raise SystemExit("either --body or --body-file is required")
    if not args.raw:
        # gp-o42: tilde pairs render as strikethrough in Slack mrkdwn.
        # The guard is cosmetic — a crash inside it must never block a
        # send (pc_7fe644e666a6 suspected exactly that): fail OPEN to
        # the unguarded body with a stderr warning.
        try:
            body = slack_mrkdwn.escape_accidental_mrkdwn(body)
        except Exception as exc:  # noqa: BLE001 — any guard fault fails open
            print(
                f"warning: accidental-mrkdwn guard failed ({exc!r}); "
                f"sending body unguarded",
                file=sys.stderr,
            )
    return body


def _slack_kind_from_channel_id(cid: str, fallback: str = "dm") -> str:
    """Map a Slack channel id prefix to gc's conversation kind.

    Public channels are "C", private channels and multi-party DMs are
    "G", direct messages are "D". Anything else falls back to the
    user-supplied default (usually "dm"). Mirrors the adapter's
    slackKindFromChannelType in main.go.
    """
    if not cid:
        return fallback
    head = cid[:1].upper()
    if head in ("C", "G"):
        return "room"
    if head == "D":
        return "dm"
    return fallback


def _resolve_conversation(
    args: argparse.Namespace, session_id: str
) -> dict[str, str]:
    """Pick which Slack conversation to publish into."""
    explicit = (args.conversation_id or "").strip()
    user_set_kind = args.kind is not None
    if explicit:
        workspace = os.environ.get("SLACK_WORKSPACE_ID", "").strip()
        if not workspace:
            raise SystemExit("SLACK_WORKSPACE_ID must be set when using --conversation-id")
        kind = args.kind if user_set_kind else _slack_kind_from_channel_id(explicit, _DEFAULT_KIND)
        return {
            "scope_id": common.gc_city_name(),
            "provider": "slack",
            "account_id": workspace,
            "conversation_id": explicit,
            "kind": kind,
        }
    event = common.find_latest_inbound_for_session(session_id)
    if event is not None:
        payload = event.get("payload") or {}
        cid = (payload.get("conversation_id") or "").strip()
        if cid:
            kind = args.kind if user_set_kind else _slack_kind_from_channel_id(cid, _DEFAULT_KIND)
            conv = {
                "scope_id": common.gc_city_name(),
                "provider": "slack",
                "account_id": os.environ.get("SLACK_WORKSPACE_ID", ""),
                "conversation_id": cid,
                "kind": kind,
            }
            if payload.get("mention_only"):
                # Reached this session through the adapter's mention-only
                # lane (jg-vobf70): no gc binding exists for it, so the
                # publish must go through the adapter — see main().
                conv["mention_only"] = "1"
            return conv
    binding = common.look_up_binding(session_id)
    if binding:
        return {
            "scope_id": binding.get("scope_id", common.gc_city_name()),
            "provider": binding.get("provider", "slack"),
            "account_id": binding.get("account_id", os.environ.get("SLACK_WORKSPACE_ID", "")),
            "conversation_id": binding.get("conversation_id", ""),
            "kind": binding.get("kind", _DEFAULT_KIND),
        }
    raise SystemExit(
        "no inbound event and no binding found for this session; "
        "pass --conversation-id explicitly")


_DEFAULT_KIND = "dm"


def _resolve_turn_anchor(conv: dict[str, str], turn_ts: str, session_id: str = "") -> str:
    """Resolve --turn-ts to its thread anchor via the transcript (gp-6j3).

    Returns the triggering inbound's thread root ("" when it was a
    top-level message). A lookup miss is a hard error, not a fallback to
    channel level: posting top-level when the triggering inbound was
    threaded is exactly the misfire --turn-ts exists to prevent, and the
    caller has the thread ts in its reminder to pass explicitly.

    A mention-only delivery (jg-vobf70) has no transcript entry; the
    lookup falls through to the adapter's delivery log for session_id
    and, on a hit, marks conv as mention-only so the publish routes via
    the adapter.
    """
    try:
        match = common.find_inbound_thread_by_ts(conv, turn_ts)
        if match is None and session_id:
            match = common.mention_only_delivery_by_ts(session_id, conv.get("conversation_id", ""), turn_ts)
    except common.GCAPIError as exc:
        raise SystemExit(
            f"--turn-ts {turn_ts}: transcript lookup failed ({exc}); "
            "re-run with --reply-to <thread ts> (from your delivery "
            "reminder) or --no-thread for a top-level post") from exc
    if match is None:
        raise SystemExit(
            f"--turn-ts {turn_ts}: no matching inbound in the transcript for "
            f"conversation {conv.get('conversation_id', '')} (an older member "
            "of a coalesced batch has no entry of its own). Pass --reply-to "
            "<thread ts> (shown next to the message in your delivery "
            "reminder) to thread, or --no-thread for a top-level post.")
    thread_root, matched_conv = match
    if matched_conv.get("mention_only"):
        conv["mention_only"] = "1"
    return thread_root


# Company current-turn pointer readers by the source name
# resolve_reply_pointer_source returns.
_COMPANY_POINTER_READERS = {
    "room": "read_current_turn",
    "dm": "read_current_turn_dm",
    "mpim": "read_current_turn_mpim",
}


def _mention_only_delivery_superseding_company(
    args: argparse.Namespace, session_name: str, outbound: Any, source: str
) -> dict[str, Any] | None:
    """The mention-only delivery that must win over the company pointer, or None.

    jg-vobf70 round 4 (citadel gate MAJOR on PR #35): a session can hold a
    live company room/DM pointer AND receive newer injections through the
    adapter's mention-only lane, which never touches the company pointers.
    ``reply-current`` used to divert to the company dispatch on the mere
    presence of a pointer, so ``--thread-current`` answered the OLD company
    conversation instead of the mention-only message being replied to.

    Resolution, before any company dispatch:

    * ``--turn-ts <ts>`` naming a mention-only delivery for this session →
      that delivery (the legacy path anchors on it via the adapter log).
    * otherwise the newest mention-only delivery, when it is strictly newer
      than the selected company pointer's ``delivered_at``.

    Anything else (no deliveries, an older/equal delivery, unparseable
    timestamps) returns None and the company dispatch runs unchanged. Ties
    keep the company surface — never auto-route a private reply into a
    public room when both are just as current. Best-effort: an unreachable
    adapter yields no deliveries, hence no change in behaviour.
    """
    identities: list[str] = []
    explicit = (getattr(args, "session", "") or "").strip()
    if explicit:
        identities.append(explicit)
    else:
        try:
            identities.append(common.current_session_id())
        except common.GCAPIError:
            pass
    if session_name and session_name not in identities:
        # Fallback only: the id query already merges gc-reported identity
        # candidates (incl. the name) when gc is reachable.
        identities.append(session_name)
    deliveries: dict[tuple[str, str], dict[str, Any]] = {}
    for ident in identities:
        for d in common.mention_only_deliveries_via_adapter(ident):
            deliveries.setdefault((d["channel_id"], d["ts"]), d)
        if deliveries:
            break
    if not deliveries:
        return None
    turn_ts = (getattr(args, "turn_ts", "") or "").strip()
    if turn_ts:
        for d in deliveries.values():
            if d.get("ts") == turn_ts:
                return d
        return None
    reader = getattr(outbound, _COMPANY_POINTER_READERS.get(source, ""), None)
    turn = None
    if reader is not None:
        try:
            turn = reader(session_name)
        except outbound.OutboundError:
            turn = None
    # One selection and one comparison, shared with upload --thread-current
    # (common.select_mention_only_delivery / mention_only_delivery_supersedes):
    # the newest CONFIRMED delivery, and only when strictly newer than the
    # pointer at whole-second precision. A provisional record is not
    # concluded by gc yet — the session has not seen it, so it cannot be the
    # turn being answered (explicit --turn-ts above still resolves it).
    newest = common.select_mention_only_delivery(list(deliveries.values()))
    if not common.mention_only_delivery_supersedes(newest, (turn or {}).get("delivered_at") or ""):
        return None
    return newest


def _session_participates_in_group(identities: set[str], conv: dict[str, str]) -> bool:
    """Check gc's live participant records, including name-bound room members."""
    if conv.get("kind") != "room":
        return False
    group = common.gc_get("/extmsg/groups?" + urllib.parse.urlencode(conv))
    group_id = group.get("ID")
    if not group_id or group.get("RootConversation") != conv:
        return False
    # bind-room POSTs /extmsg/participants, which gc stores as labeled beads.
    # There is no participant-list endpoint. Read the same live records that
    # gc's group outbound resolver uses, rather than the local config mirror
    # (which can retain participants removed directly through gc).
    query = {"label": f"extmsg:group:participant:v1:{group_id}"}
    seen_cursors: set[str] = set()
    while True:
        page = common.gc_get("/beads?" + urllib.parse.urlencode(query))
        for entry in page.get("items", []) or []:
            if entry.get("status") == "closed" or "gc:extmsg-participant" not in (entry.get("labels") or []):
                continue
            metadata = entry.get("metadata") or {}
            if (metadata.get("group_id") == group_id
                    and identities & {metadata.get("session_id"), metadata.get("session_name")}):
                return True
        cursor = page.get("next_cursor")
        if not cursor:
            return False
        if cursor in seen_cursors:
            raise common.GCAPIError("group participant lookup repeated a page cursor")
        seen_cursors.add(cursor)
        query["cursor"] = cursor


def _explicit_target_uses_ordinary_route(
    args: argparse.Namespace, turn: dict[str, Any],
    superseding: dict[str, Any] | None,
) -> bool:
    """Keep a live company pointer from capturing an explicit bound target."""
    channel = (args.conversation_id or "").strip()
    reply_to = (args.reply_to or "").strip()
    turn_ts = (args.turn_ts or "").strip()
    company_channel = turn["channel_id"]
    company_root = turn["thread_root_ts"]
    # Company DM/MPIM root turns post top-level. Naming that message with
    # --reply-to requests a new thread, so it needs the ordinary route too.
    if turn["kind"] in ("dm", "mpim") and company_root == turn["ts"]:
        company_root = ""
    if (not channel or channel == company_channel) and not turn_ts:
        if args.no_thread:
            if not company_root and not reply_to and not args.thread_current:
                return False  # The company DM/MPIM route already posts top-level.
        elif not reply_to or reply_to == company_root:
            return False  # Explicit selectors agree with the company route.

    requested = f"{channel or '(resolved conversation)'}/{reply_to or turn_ts or '(current thread)'}"
    company_target = f"{company_channel}/{company_root or '(top-level)'}"

    def refuse(reason: str) -> None:
        raise SystemExit(
            f"explicit target {requested} conflicts with live company turn "
            f"{company_target}: {' '.join(reason.split())}; use a bound "
            "conversation or --turn-ref from the company reminder")

    try:
        session_id = (args.session or "").strip() or common.current_session_id()
        conv = _resolve_conversation(args, session_id)
        requested = f"{conv['conversation_id']}/{reply_to or turn_ts or '(current thread)'}"
        # A selected mention-only delivery is already a session-scoped route.
        mention_only = bool(superseding and superseding["channel_id"] == conv["conversation_id"])
        if not mention_only:
            mention_only = common.session_is_mention_only_in(session_id, conv["conversation_id"])
        if not mention_only:
            bindings = []
            identities = common.session_identity_candidates(session_id)
            for identity in sorted(identities):
                query = urllib.parse.urlencode({"session_id": identity})
                bindings.extend(common.gc_get(f"/extmsg/bindings?{query}").get("items", []))
            # A session can be bound to several channels; checking only its
            # most recent binding or one identity would reject an active target.
            bound = any(
                entry.get("Status") == "active"
                and all((entry.get("Conversation") or {}).get(key) == conv.get(key)
                        for key in ("scope_id", "provider", "account_id", "conversation_id", "kind"))
                for entry in bindings
            )
            if not bound:
                bound = _session_participates_in_group(identities, conv)
    except (common.GCAPIError, SystemExit) as exc:
        refuse(str(exc))
    if not mention_only and not bound:
        refuse("no active binding for this session and target")
    # Pin the resolved channel so the ordinary path cannot pick up an inbound
    # that arrived in a different channel during the binding check.
    args.conversation_id = conv["conversation_id"]
    return True


def _answer_as_mention_only(
    args: argparse.Namespace, outbound: Any, session_name: str,
    origin_ts: str, turn_ref: str,
) -> bool:
    """Send the answer to a room's turn the way of the mention-only lane.

    A seat that the roster lacks gets the turn in the session it is bound to for
    direct messages, and no binding of the room lets that session answer. When it
    is also registered mention-only in the channel, it may post there through the
    adapter all the same, as it answers a line that the lane brought it.
    """
    turn = outbound.room_turn_without_binding(session_name, origin_ts, turn_ref)
    if turn is None:
        return False
    try:
        if not common.session_is_mention_only_in(turn["session"], turn["channel_id"], must_know=True):
            return False
    except (common.AdapterError, common.GCAPIError, OSError, ValueError) as exc:
        print(f"note: the adapter did not say whether this session is mention-only in "
              f"{turn['channel_id']} ({exc}); if the reply is refused, try again", file=sys.stderr)
        return False
    # Under the name that the turn went to: the adapter counts the line as answered
    # by that one.
    args.session, args.via = turn["session"], "adapter"
    args.conversation_id, args.reply_to = turn["channel_id"], turn["thread_root_ts"]
    args.kind, args.thread_current, args.no_thread = "room", False, False
    return True


def _maybe_company_reply(args: argparse.Namespace) -> int | None:
    """Company-context path: post via the acting agent's own token.

    Additive and inert for non-company sessions. Whenever this session has an
    active company current-turn pointer we divert by the turn ``kind``:

      * ``peer_delegation`` → post a delegation result into the human root
        thread (``gc_delegation_result`` gate, behind a mention of the requester);
      * ``peer_result`` → post a synthesis into the root;
      * ``ambient`` / ``thread_ambient`` / ``targeted`` / ``peer_input`` →
        post an ordinary reply into the room's thread root. Where the room binds
        nobody to the seat, a session registered mention-only in the channel
        posts it through the adapter.

    Explicit targets outside that pointer use ordinary resolution when bound
    to this session, and fail with both destinations otherwise. Implicit
    replies retain the company/mention-only newest-turn selection.
    """
    session_name = os.environ.get("GC_SESSION_NAME", "").strip()
    if not session_name:
        if (getattr(args, "turn_ref", "") or "").strip():
            raise SystemExit(
                "--turn-ref requires GC_SESSION_NAME so the immutable company "
                "turn can be verified against its bound agent session")
        return None
    try:
        import slack_company_outbound as outbound  # type: ignore
    except ImportError:
        return None
    # `--kind room|dm|mpim` overrides which pointer this reply acts on when more
    # than one turn is live; anything else (thread / unset) leaves the
    # newest-by-delivered-at default. A non-company value is ignored here and
    # left to the legacy conversation-kind path.
    kind_override = args.kind if args.kind in ("room", "dm", "mpim") else ""
    origin_ts = (getattr(args, "origin_ts", "") or "").strip()
    turn_ref = (getattr(args, "turn_ref", "") or "").strip()
    try:
        source = outbound.resolve_reply_pointer_source(
            session_name, kind_override=kind_override, turn_ref=turn_ref)
        if source is None:
            return None  # no company pointer — fall through to the legacy path
        superseding = None
        if not (turn_ref or origin_ts or kind_override):
            # An explicit company selector (--turn-ref / --origin-ts /
            # --kind room|dm|mpim) pins the company turn. Otherwise a
            # mention-only delivery newer than the pointer (or the one
            # --turn-ts names) is the inbound being answered: resolve
            # it BEFORE the company dispatch (jg-vobf70 round 4).
            superseding = _mention_only_delivery_superseding_company(
                args, session_name, outbound, source)
        if (superseding is not None and (args.turn_ts or "").strip()
                and not (args.conversation_id or "").strip()):
            args.conversation_id = superseding["channel_id"]
        if any((args.conversation_id, args.reply_to, args.turn_ts)):
            turn = (outbound.read_turn_ref(session_name, turn_ref) if turn_ref else
                    getattr(outbound, _COMPANY_POINTER_READERS[source])(session_name))
            if turn is None:
                raise SystemExit("company turn disappeared before explicit target validation; retry")
            if _explicit_target_uses_ordinary_route(args, turn, superseding):
                # The ordinary route cannot honor company pins. Do not discard
                # them just because the conflicting target has an active binding.
                selectors = [flag for flag, value in (
                    ("--turn-ref", turn_ref), ("--origin-ts", origin_ts),
                    ("--kind", kind_override),
                ) if value]
                if selectors:
                    anchor = ((args.reply_to or "").strip()
                              or (args.turn_ts or "").strip() or "(current thread)")
                    raise SystemExit(
                        f"company selectors {', '.join(selectors)} conflict with "
                        f"explicit target {args.conversation_id}/{anchor}; "
                        "drop the company selectors or the explicit target")
                return None
            # A later wake must not move a matching explicit target after the
            # comparison. Company verbs verify this timestamp before posting.
            origin_ts = origin_ts or turn["ts"]
        elif superseding is not None:
            print(
                f"note: mention-only delivery {superseding['channel_id']}/"
                f"{superseding['ts']} is newer than the company {source} "
                "turn — resolving it instead of the company dispatch",
                file=sys.stderr,
            )
            return None
        if source == "room" and _answer_as_mention_only(
                args, outbound, session_name, origin_ts, turn_ref):
            return None
        body = _load_body(args)
        if source == "dm":
            result = outbound.post_company_dm_reply(
                body=body, origin_ts=origin_ts, session_name=session_name,
                turn_ref=turn_ref)
        elif source == "mpim":
            result = outbound.post_company_mpim_reply(
                body=body, origin_ts=origin_ts, session_name=session_name,
                turn_ref=turn_ref)
        else:
            turn = (outbound.read_turn_ref(session_name, turn_ref)
                    if turn_ref else outbound.read_current_turn(session_name))
            kind = turn.get("kind") if turn is not None else None
            if kind == "peer_delegation":
                result = outbound.post_peer_result(
                    body=body, origin_ts=origin_ts, session_name=session_name,
                    turn_ref=turn_ref)
            elif kind == "peer_result":
                result = outbound.post_peer_synthesis(
                    body=body, origin_ts=origin_ts, session_name=session_name,
                    allow_partial=bool(getattr(args, "allow_partial", False)),
                    turn_ref=turn_ref)
            else:  # ambient / thread_ambient / targeted / peer_input → root reply
                result = outbound.post_company_root_reply(
                    body=body, origin_ts=origin_ts, session_name=session_name,
                    turn_ref=turn_ref)
    except (outbound.OutboundError, outbound.TransientPostError,
            outbound.DefinitivePostError) as exc:
        raise SystemExit(f"company reply failed: {exc}") from exc
    # Same terse-default / --verbose-full receipt contract as the legacy
    # path (gp-9e7 item 4, company gap closed in the fix round, 4a): the
    # default receipt carries the delivered flag, message_id,
    # conversation_id, and thread_ts; --verbose restores the full
    # company report (status/kind/nonce/delegation_key/allow_partial).
    # A parked report (transient failure held by a durable intent) is
    # delivered=false — exit 1 with a stderr line, mirroring the legacy
    # delivered=false handling; a retry is safe (the durable intent
    # reconciles instead of reposting) and the receipt's error text says
    # recovery is automatic.
    if getattr(args, "verbose", False):
        print(json.dumps(result, indent=2, sort_keys=True))
    else:
        print(json.dumps(common.summarize_company_post_report(result), indent=2))
    delivered = isinstance(result, dict) and result.get("status") == "posted"
    if not delivered:
        print(
            "slack publish failed: delivered=false failure_kind="
            f"{(result.get('status') if isinstance(result, dict) else '') or 'unknown'}",
            file=sys.stderr,
        )
        return 1
    return 0


def main(argv: list[str]) -> int:
    parser = argparse.ArgumentParser(
        description="Reply to the latest Slack inbound event seen by the current session",
    )
    parser.add_argument("--session", default="", help="Override session id")
    parser.add_argument("--conversation-id", default="",
                        help="Override Slack channel/DM id")
    parser.add_argument("--kind", default=None,
                        help=("Conversation kind (dm/room/thread). When omitted, "
                              "auto-detected from channel id prefix (C/G=room, "
                              "D=dm; default fallback dm). Company rooms: on a "
                              "session with more than one live current-turn "
                              "pointer, 'room'/'dm'/'mpim' overrides which the "
                              "reply acts on (default: newest by delivered-at)."))
    parser.add_argument("--reply-to", default="",
                        help="Slack message ts to reply to (threaded reply)")
    parser.add_argument(
        "--turn-ts", default="",
        help=("Older transcript-based anchor, kept for compatibility: replies "
              "at the named inbound's thread root when threaded, or at channel "
              "level otherwise. Fails if the ts is absent from the transcript "
              "(e.g. an older coalesced member). Prefer --reply-to <ts>, the "
              "delivery reminder's anchor of record: the inbound's thread root "
              "or its own ts for a top-level message."))
    parser.add_argument(
        "--origin-ts", default="",
        help=("Company rooms: pin a specific turn ts when a newer wake has "
              "overwritten the current-turn pointer (mismatch is a hard error)."))
    parser.add_argument(
        "--turn-ref", default="",
        help=("Company messages: immutable turn reference from the authenticated "
              "Slack reminder. Selects that exact channel/thread even when a "
              "newer message woke the same session."))
    parser.add_argument(
        "--allow-partial", action="store_true",
        help=("Company rooms: on a peer_result (synthesis) turn, synthesize the "
              "currently-materialized compatible delegations even when the "
              "frozen snapshot is not ready (records allow_partial in the "
              "report). Ignored for non-synthesis turns."))
    parser.add_argument(
        "--thread-current",
        action="store_true",
        help=(
            "Thread the reply under the latest inbound message in the "
            "conversation this session last heard from (resolved via gc "
            "transcript; a thread-reply inbound anchors at its thread "
            "root). Cannot be combined with --reply-to. If no recent "
            "inbound is found, fails fast."
        ),
    )
    parser.add_argument(
        "--no-thread",
        action="store_true",
        help=(
            "Force a channel-level post even when the latest inbound was a "
            "thread reply (by default the reply inherits that thread_ts). "
            "Cannot be combined with --reply-to or --thread-current."
        ),
    )
    parser.add_argument("--idempotency-key", default="",
                        help=("Caller-supplied idempotency key. When omitted, a "
                              "deterministic key is derived from the session, "
                              "conversation, thread anchor, --turn-ref and body so a retry of "
                              "the same reply dedupes instead of double-posting."))
    parser.add_argument("--body", default="")
    parser.add_argument("--body-file", default="")
    parser.add_argument(
        "--raw", action="store_true",
        help=("Send the body verbatim, skipping the accidental-mrkdwn guard "
              "(by default, tildes that would pair into unintended Slack "
              "strikethrough are neutralized; deliberate ~word~ wrapping and "
              "code spans always pass through)."))
    parser.add_argument(
        "--via",
        choices=("gc", "adapter"),
        default="gc",
        help=("Publish through gc /extmsg/outbound (default) so peer fanout "
              "+ transcript recording fire, or directly to the local adapter "
              "(adapter-only diagnostics; peers in a bind-room won't see "
              "the message)."),
    )
    parser.add_argument(
        "--verbose", action="store_true",
        help=("Print the full result envelope (the raw receipt, including "
              "gc's transcript entry). Default is the terse receipt — "
              "delivered flag, message_id, conversation_id, thread_ts — "
              "which keeps the echo of your own outbound text out of your "
              "context (gp-9e7)."))
    args = parser.parse_args(argv)

    company_rc = _maybe_company_reply(args)
    if company_rc is not None:
        return company_rc

    body = _load_body(args)

    session_id = (args.session or "").strip()
    if not session_id:
        try:
            session_id = common.current_session_id()
        except common.GCAPIError as exc:
            return _print_failure_envelope(
                stage="session-resolution",
                error=str(exc),
                conversation_id=(args.conversation_id or "").strip(),
                via=args.via,
            )

    conv = _resolve_conversation(args, session_id)
    if not conv.get("conversation_id"):
        raise SystemExit("could not resolve a target conversation_id")
    if not conv.get("account_id"):
        raise SystemExit("missing slack account_id (SLACK_WORKSPACE_ID env)")

    reply_to = (args.reply_to or "").strip()
    turn_ts = (args.turn_ts or "").strip()
    if args.no_thread and (reply_to or args.thread_current):
        raise SystemExit(
            "--no-thread cannot be combined with --reply-to or --thread-current")
    if args.thread_current:
        if reply_to:
            raise SystemExit("pass --reply-to OR --thread-current, not both")
        if turn_ts:
            # Thread under the turn's own inbound: its root when it was a
            # thread reply, the message itself when top-level.
            thread_root = _resolve_turn_anchor(conv, turn_ts, session_id)
            reply_to = thread_root or turn_ts
        else:
            match = common.find_latest_inbound_thread_for_session(session_id)
            if match is None:
                raise SystemExit(
                    "no recent inbound transcript entry for this session; "
                    "cannot thread without --reply-to <ts>"
                )
            mid, thread_root, inbound_conv = match
            # A thread-reply inbound anchors at its thread ROOT, not its own
            # ts — Slack threads hang off the parent message, and a thread_ts
            # pointing at a child strands the reply outside the conversation.
            reply_to = thread_root or mid
            if inbound_conv.get("mention_only") and inbound_conv.get("conversation_id") == conv["conversation_id"]:
                conv["mention_only"] = "1"
    elif turn_ts and not reply_to and not args.no_thread:
        # gp-6j3: the caller named the exact inbound this reply answers
        # (the ts every delivery reminder carries). Anchor there — its
        # thread root when threaded, channel level when not — and never
        # scan for the latest inbound, whose thread context under
        # coalesced delivery + interleaved traffic is routinely NOT the
        # message being answered.
        reply_to = _resolve_turn_anchor(conv, turn_ts, session_id)
    elif not reply_to and not args.no_thread:
        # gp-i62: a threaded inbound means the human is talking to this
        # session IN that thread — "reply to the latest inbound" must land
        # there, not at channel level. Inherit the inbound's thread_ts,
        # including when --conversation-id names the conversation
        # explicitly. Guard on conversation match so an explicit target
        # pointing elsewhere never borrows a foreign thread anchor, and
        # stay best-effort: no inbound / unthreaded inbound / transcript
        # miss / gc outage (--via adapter still works then) all keep the
        # channel-level behavior.
        try:
            match = common.find_latest_inbound_thread_for_session(session_id)
        except common.GCAPIError as exc:
            print(f"warning: thread-inheritance lookup failed, posting at "
                  f"channel level: {exc}", file=sys.stderr)
            match = None
        if match is not None:
            mid, thread_root, inbound_conv = match
            if thread_root and inbound_conv.get("conversation_id") == conv["conversation_id"]:
                reply_to = thread_root
                # The degraded path warns, but the success path rewrites
                # the reply target silently. Say which anchor was
                # inherited and which inbound donated it: the lookup takes
                # the conversation's newest inbound, not provably the one
                # being answered (see find_latest_inbound_thread_for_session),
                # so this line is what makes a misthreaded reply
                # reproducible from a field report.
                print(f"inheriting thread {thread_root} from inbound {mid}",
                      file=sys.stderr)
            if inbound_conv.get("mention_only") and inbound_conv.get("conversation_id") == conv["conversation_id"]:
                conv["mention_only"] = "1"

    # Route through the adapter when the inbound being answered came via
    # the mention-only lane. (An explicit --conversation-id naming a
    # mention-only room is handled below: gc is tried first and the
    # adapter takes over only when gc refuses AND the adapter lists this
    # session as mention-only there — no extra call on the healthy path.)
    via = args.via
    if via == "gc" and conv.get("mention_only"):
        via = "adapter"
        print(
            f"note: {conv['conversation_id']} is a mention-only room for this "
            "session (no gc binding) — publishing via the adapter",
            file=sys.stderr,
        )

    idempotency_key = args.idempotency_key.strip()
    if not idempotency_key:
        idempotency_key = _derive_idempotency_key(
            session_id=session_id,
            conversation_id=conv["conversation_id"],
            # The same words to two lines of a thread are two answers, and a company
            # turn that comes here says which line it is (_answer_as_mention_only).
            reply_to=" ".join(filter(None, (reply_to, args.turn_ref.strip()))),
            body=body,
        )

    publish_kwargs = dict(
        session_id=session_id,
        scope_id=conv["scope_id"],
        provider=conv["provider"],
        account_id=conv["account_id"],
        conversation_id=conv["conversation_id"],
        kind=conv["kind"],
        text=body,
        reply_to_message_id=reply_to,
        idempotency_key=idempotency_key,
    )
    try:
        if via == "adapter":
            result = common.publish_via_adapter(**publish_kwargs)
        else:
            # gc refuses an unbound (session, conversation) either as an
            # HTTP error or — its normal shape — as a 200 whose receipt
            # says Delivered=false / FailureKind=auth (codex r5 P2).
            # A mention-only listing alone cannot prove refusal. Even
            # without a direct binding, gc can publish for a group member.
            refusal = ""
            try:
                result = common.publish_via_gc_outbound(**publish_kwargs)
                if not common.has_publish_receipt(result):
                    raise common.GCAPIResponseLost("missing outbound receipt")
            except common.GCAPIResponseLost:
                # The original POST may still land, so a mention-only listing
                # alone never starts another send here. Read its receipt once:
                # only gc's settled refusal opens the fallback below.
                result = {"Receipt": common.lookup_outbound_receipt(session_id, idempotency_key)}
            except common.GCAPIError as gc_exc:
                refusal = str(gc_exc)
                result = None
            if result is not None:
                delivered, kind = common.interpret_publish_receipt(result)
                if delivered is False and kind == "auth":
                    refusal = "receipt: not delivered, failure_kind=auth"
            if refusal:
                if not common.session_is_mention_only_in(session_id, conv["conversation_id"]):
                    if result is None:
                        if (args.conversation_id and conv["kind"] == "room"
                                and "extmsg-group-not-found" in refusal):
                            refusal += (
                                " For a company room, use gc slack reply-current --turn-ref <ref> "
                                "with the ref from that room's reminder. A company binding alone "
                                "does not create a gc messaging group."
                            )
                        raise common.GCAPIError(refusal)
                    # Not a mention-only room: the auth receipt stands as
                    # gc's answer (reported below like any failed receipt).
                else:
                    print(
                        f"note: gc refused ({refusal}); {conv['conversation_id']} is a "
                        "mention-only room for this session — publishing via the adapter",
                        file=sys.stderr,
                    )
                    via = "adapter"
                    result = common.publish_via_adapter(**publish_kwargs)
        if via == "adapter" and not common.has_publish_receipt(result):
            raise common.AdapterResponseLost("missing adapter receipt")
    except common.AdapterResponseLost:
        # Direct publishes have no receipt lookup. Never make a second send.
        result = {"delivered": None, "failure_kind": "unknown", "idempotency_key": idempotency_key}
    except (common.AdapterError, common.GCAPIError) as exc:
        return _print_failure_envelope(
            stage="publish",
            error=str(exc),
            conversation_id=conv["conversation_id"],
            session_id=session_id,
            via=via,
        )

    if args.verbose:
        print(json.dumps({
            "conversation_id": conv["conversation_id"],
            "session_id": session_id,
            # Empty for a channel-level post; the anchor is reported whether it
            # came from --reply-to, --thread-current, --turn-ts or inheritance.
            "reply_to_message_id": reply_to,
            "via": via,
            "result": result,
        }, indent=2))
    else:
        # Terse receipt (gp-9e7 item 4): the full envelope echoes the
        # entire outbound text back into the sender's context.
        print(json.dumps(common.summarize_publish_receipt(
            result,
            conversation_id=conv["conversation_id"],
            thread_ts=reply_to,
            idempotency_key=idempotency_key,
        ), indent=2))

    common.emit_own_app_fallback_notice(result, conversation_id=conv["conversation_id"])
    return common.publish_receipt_exit_code(result)


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
