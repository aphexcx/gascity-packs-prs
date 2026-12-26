#!/usr/bin/env python3
"""Bind a Slack room/channel to one or more named gc sessions.

Creates a launcher-mode conversation group rooted at the Slack channel
and adds each named session as a participant. With ``--enable-peer-fanout``
or any of the related fanout flags, the group is created with a fanout
policy preserved on the group record.

Why a group instead of a binding per session: gc bindings are 1:1 by
conversation (a second ``Bind`` call returns ``ErrBindingConflict``).
Memberships are 1:N and are what drives peer-fanout system reminders
(``extmsgNotifyMembers``). The simplest way to create N memberships
through the public API today is via group participants.
"""

from __future__ import annotations

import argparse
import json
import os
import subprocess
import sys
import urllib.parse
from typing import Any

import slack_intake_common as common
import slack_room_hold as room_hold


# Reply protocol delivered to each newly-bound participant. Sent on every
# bind (idempotent — duplicate nudges are harmless). Without this, a
# participant session that respawned after the original bind would lose
# the protocol contract and revert to its baseline prompt's reply path.
PROTOCOL_NUDGE_TEMPLATE = """<system-reminder>
Slack channel binding established for {conversation_id}.
You are a slack-bound agent in this conversation.

Reply protocol when you receive a `Slack <channel>:` (or `New message in shared conversation slack/...`) reminder:

  1. **FIRST**: react with writing_hand — BEFORE you compose anything, BEFORE you
     read context, BEFORE you think about the reply.
       gc slack react --emoji writing_hand
     This signals to the human that you are actively working on the message.
     The adapter already placed 👀 on the message when it enqueued the inbound
     (transport-level ack: "queued for the agent"). Your ✍️ is the agent-level
     signal: "I am processing." Replying first means the human waits in silence
     until your full reply lands, even when you have an instant answer.

  2. THEN compose your reply to a tmpfile.

  3. THEN publish as a threaded reply (NOT publish-to-channel):
       gc slack reply-current --body-file <tmpfile> --thread-current

  4. THEN ack so the inbound is marked read:
       gc transcript read --ack

The order is non-negotiable even when you have an instant answer. Even
when the inbound is a re-ping of an active thread. Even when it's a
"ping" or "ack". React first, every time.

Use `gc slack publish-to-channel --conversation-id ... --no-thread` ONLY
for explicit top-level status broadcasts initiated by you, never as a
reply to an inbound. The writing_hand react is for inbound-replies only —
proactive posts (e.g. surfacing slung work completion) skip the react and
just publish-to-thread.
</system-reminder>
"""


# Reply protocol for a MENTION-ONLY participant (jg-vobf70). The session is
# not a gc member of the room: the adapter injects a reminder only when the
# message @mentions the bot user, addresses the session's handle, or replies
# in a thread the session posted in — and the reply tooling resolves those
# injections through the adapter's delivery log, so the same react-first /
# threaded-reply protocol applies. Sent on every mention-only bind, like the
# ambient nudge.
MENTION_ONLY_NUDGE_TEMPLATE = """<system-reminder>
Slack MENTION-ONLY room binding established for {conversation_id}.
You are bound to this room in mention-only mode: you are woken only when a
message @mentions your bot user, addresses your handle (@{handle}: ...), or is
a reply in a thread you posted in. Everything else in the room stays silent
for you — read it on demand with:
  gc slack read --conversation-id {conversation_id}
{hold_notice}

Reply protocol when you receive a `Slack mention-only room delivery` reminder:

  1. **FIRST**: react with writing_hand — BEFORE you compose anything:
       gc slack react --emoji writing_hand
     (the reminder also carries the explicit --conversation-id/--message-id form)

  2. THEN compose your reply to a tmpfile.

  3. THEN publish as a threaded reply, using the command the reminder
     carries (bindingless, straight through the slack adapter):
       gc slack publish-to-channel --conversation-id {conversation_id} \
           --thread-ts <thread ts from the reminder> --body-file <tmpfile>
     (`gc slack reply-current --thread-current` also resolves this
     delivery — a mention-only delivery newer than any company-room or DM
     turn you hold takes precedence over the company dispatch; you hold
     no channel binding here, so peers are not fanned out either way)

The order is non-negotiable even when you have an instant answer. React
first, every time.

Use `gc slack publish-to-channel --conversation-id {conversation_id} --no-thread`
ONLY for explicit top-level status broadcasts initiated by you, never as a
reply to an inbound. Replies you post in threads make follow-ups in those
threads reach you without a mention.
</system-reminder>
"""


def deliver_protocol_nudge(
    session_id: str,
    conversation_id: str,
    template: str = PROTOCOL_NUDGE_TEMPLATE,
    **fields: str,
) -> None:
    """Send the slack reply-protocol nudge to a session via `gc session nudge`.

    Best-effort — failures (session asleep, unknown target, gc binary
    missing) are logged to stderr and do not abort the bind. The nudge is
    idempotent so re-delivery on every bind is safe.
    """
    body = template.format(conversation_id=conversation_id, **fields)
    try:
        result = subprocess.run(
            ["gc", "session", "nudge", session_id, body],
            capture_output=True,
            text=True,
            timeout=10,
        )
    except (OSError, subprocess.TimeoutExpired) as exc:
        sys.stderr.write(
            f"warn: protocol nudge to {session_id} failed: {exc}\n"
        )
        return
    if result.returncode != 0:
        sys.stderr.write(
            f"warn: protocol nudge to {session_id} returned "
            f"rc={result.returncode}: {result.stderr.strip()[:200]}\n"
        )


def _slack_workspace_id() -> str:
    val = os.environ.get("SLACK_WORKSPACE_ID", "").strip()
    if not val:
        raise SystemExit("SLACK_WORKSPACE_ID must be set in the slack adapter env")
    return val


def _parse_handle_overrides(values: list[str]) -> dict[str, str]:
    """Parse repeated ``--handle handle=session`` flags.

    Returns a map of session_name -> handle. Raises SystemExit on
    malformed input. Handles are normalized to lowercase on the gc
    side; we don't pre-normalize here because the API does it for us.
    """
    overrides: dict[str, str] = {}
    for raw in values:
        if "=" not in raw:
            raise SystemExit(f"--handle expects HANDLE=SESSION, got: {raw!r}")
        handle, _, session = raw.partition("=")
        handle = handle.strip()
        session = session.strip()
        if not handle or not session:
            raise SystemExit(f"--handle expects HANDLE=SESSION, got: {raw!r}")
        if session in overrides:
            raise SystemExit(f"--handle session {session!r} specified twice")
        overrides[session] = handle
    return overrides


def _default_handle_for_session(session_name: str) -> str:
    """Derive a participant handle from a session alias or id.

    For aliases like ``geo/oversight-rig.project-lead``, take the last
    dot-separated segment of the path tail (``project-lead``) and
    prefix with the directory (``geo-project-lead``). For unstructured
    ids like ``gc-83347`` we fall back to the raw id; the caller is
    expected to override via ``--handle`` in that case.
    """
    if "/" in session_name:
        head, tail = session_name.split("/", 1)
        last = tail.rsplit(".", 1)[-1]
        return f"{head}-{last}"
    if "." in session_name:
        return session_name.rsplit(".", 1)[-1]
    return session_name


def _gc_session_entry(session_name: str) -> dict[str, str] | None:
    """gc's ``/sessions`` row matching an operator-supplied id, alias or
    session name — ``{"id", "alias", "session_name"}`` — or None when gc is
    unreachable or does not list it (a warning says which)."""
    try:
        res = common.gc_get("/sessions")
    except common.GCAPIError as exc:
        sys.stderr.write(f"warn: could not resolve session {session_name!r} via gc /sessions ({exc}); using it verbatim\n")
        return None
    for entry in res.get("items", []) or []:
        sid = (entry.get("id") or "").strip()
        alias = (entry.get("alias") or "").strip()
        sname = (entry.get("session_name") or "").strip()
        if session_name in (sid, alias, sname) and sid:
            return {"id": sid, "alias": alias, "session_name": sname}
    sys.stderr.write(f"warn: session {session_name!r} not found in gc /sessions; using it verbatim\n")
    return None


def resolve_session_identity(session_name: str) -> tuple[str, str]:
    """Resolve an operator-supplied session name or id to (id, name).

    The adapter's mention-only lane injects into the session by id and
    matches the session's own posts by the id /publish carries, so a
    name-bound participant must be resolved to gc's id at bind time.
    Consults ``GET /sessions``; when the session is not listed (gc
    unreachable, or a session that is not running yet) the literal
    string is used for both and a warning is printed — gc's
    session-message endpoint accepts names too.
    """
    entry = _gc_session_entry(session_name)
    if entry is None:
        return session_name, session_name
    return entry["id"], (entry["alias"] or entry["session_name"] or session_name)


def session_identity_set(session: str) -> set[str]:
    """Every identifier one session may be recorded under: the literal the
    operator typed plus gc's id, alias AND session name.

    The conflict checks compare identities through this set only. (id,
    display name) is not enough: a session with a distinct alias resolves
    to (id, alias), so an ambient participant recorded under its session
    name went unseen and ``--mentions-only`` by id succeeded on top of the
    ambient membership (citadel gate r4 MAJOR).
    """
    ids = {session}
    try:
        entry = _gc_session_entry(session)
    except Exception:  # noqa: BLE001 — best-effort widening only
        entry = None
    if entry:
        ids |= set(entry.values())
    return {i for i in ids if i}


def build_conversation_ref(
    *, conversation_id: str, kind: str, workspace_id: str, scope_id: str
) -> dict[str, str]:
    return {
        "scope_id": scope_id,
        "provider": "slack",
        "account_id": workspace_id,
        "conversation_id": conversation_id,
        "kind": kind,
    }


def build_fanout_policy(args: argparse.Namespace) -> dict[str, Any] | None:
    """Translate CLI flags into a FanoutPolicy dict, or None if no flag set."""
    any_set = (
        args.enable_peer_fanout
        or args.allow_untargeted_publication
        or args.max_peer_triggered_publishes
        or args.max_total_peer_deliveries
    )
    if not any_set:
        return None
    return {
        "enabled": bool(args.enable_peer_fanout),
        "allow_untargeted_publication": bool(args.allow_untargeted_publication),
        "max_peer_triggered_publishes": int(args.max_peer_triggered_publishes or 0),
        "max_total_peer_deliveries": int(args.max_total_peer_deliveries or 0),
    }


def build_participants(
    sessions: list[str],
    overrides: dict[str, str],
    default_handle: str,
) -> list[tuple[str, str]]:
    """Return [(handle, session_name), ...] in the order sessions were given.

    Raises SystemExit on duplicate handles or empty input.
    """
    if not sessions:
        raise SystemExit("at least one session is required")
    out: list[tuple[str, str]] = []
    seen: set[str] = set()
    for session in sessions:
        handle = overrides.get(session) or _default_handle_for_session(session)
        if not handle:
            raise SystemExit(f"could not derive handle for session {session!r}")
        if handle in seen:
            raise SystemExit(
                f"duplicate handle {handle!r}; pass --handle to disambiguate")
        seen.add(handle)
        out.append((handle, session))
    if default_handle and default_handle not in seen:
        raise SystemExit(
            f"--default-handle {default_handle!r} does not match any participant handle "
            f"({sorted(seen)})")
    return out


def _recorded_binding_owner(binding_key: str) -> str:
    """Best-effort read of the owner this pack last recorded for the room.

    Only used to make the fail-closed error below name a session instead of
    saying "something may be bound". gc has no conversation-scoped binding
    read — ``GET /extmsg/bindings`` is keyed by ``session_id`` and
    ``resolveActiveBinding`` is internal — so the local record is the only
    owner name available to this script, and it is a hint, not authority: it
    can be stale, and a binding created by other tooling never appears in it.
    Every failure mode here (no city path, corrupt state, unreadable state,
    absent record) degrades to "unknown owner", never to a wrong answer or an
    abort. OSError is caught alongside GCAPIError because load_pack_config
    only wraps json.JSONDecodeError, so a config.json that exists but cannot
    be read raises straight through it — and a hint that cannot be produced
    must never turn the curated refusal into a traceback.
    """
    try:
        cfg = common.load_pack_config()
    except (common.GCAPIError, OSError):
        return ""
    if not isinstance(cfg, dict):
        return ""
    record = (cfg.get("bindings") or {}).get(binding_key) or {}
    if not isinstance(record, dict):
        return ""
    return str(record.get("binding_owner") or "")


def resolve_binding_authority(args: argparse.Namespace, binding_key: str) -> str:
    """Return the declared binding owner, or "" for an explicit group-only room.

    Fails closed. Reconciliation writes gc's authoritative direct-binding
    table, and the group-only arm is destructive: ``/extmsg/unbind`` with a
    conversation-only body matches *every* active direct binding for the room
    (gc ``binding_service.go``'s empty filter), including bindings this pack
    never created. That is the right thing to do when an operator declares the
    room group-only and the wrong thing to do by default, so it may not be
    reachable by *omitting* a flag — an operator who forgets ``--binding-owner``
    on a re-run would silently sever the room's outbound publishing.

    So exactly one of ``--binding-owner`` / ``--group-only`` is required. The
    check runs before any API call, so a rejected invocation has mutated
    nothing.
    """
    binding_owner = args.binding_owner.strip()
    if binding_owner and args.group_only:
        raise SystemExit(
            "--binding-owner and --group-only are mutually exclusive: "
            "--binding-owner names the session that keeps the direct binding, "
            "--group-only removes it")
    if binding_owner:
        return binding_owner
    if args.group_only:
        return ""
    recorded = _recorded_binding_owner(binding_key)
    owner_note = (
        f"this pack last recorded {recorded!r} as the owner of {binding_key}; "
        if recorded
        else ""
    )
    raise SystemExit(
        "refusing to reconcile the direct binding without an explicit "
        "declaration: pass --binding-owner SESSION to keep (or hand over) the "
        "room's outbound publisher, or --group-only to declare the room "
        "group-routed and remove every active direct binding for it. "
        f"{owner_note}"
        "--group-only removes bindings created by other tooling too, so it is "
        "never assumed")


def reconcile_authoritative_binding(
    conversation: dict[str, str], binding_owner: str
) -> dict[str, Any]:
    """Make extmsg's direct-binding table agree with the room topology.

    Inbound resolution consults a direct binding before its group route. A
    group-only room must therefore have no direct binding, while a room with a
    publisher owner must replace any stale direct binding with that owner.

    Returns a normalized record of what was reconciled::

        {"action": "bind"|"unbind", "binding": {...}|None, "unbound": [...]}

    The two API responses have different shapes — ``/extmsg/bind`` answers with
    the binding it created, ``/extmsg/unbind`` with ``{"unbound": [...]}`` — and
    flattening one into a field named for the other is how the removed bindings
    stopped being legible to the operator who removed them.
    """
    try:
        if binding_owner:
            binding = common.gc_post(
                "/extmsg/bind",
                {
                    "session_id": binding_owner,
                    "conversation": conversation,
                    "replace": True,
                },
            )
            return {"action": "bind", "binding": binding or None, "unbound": []}
        response = common.gc_post("/extmsg/unbind", {"conversation": conversation})
        unbound = (response or {}).get("unbound") or []
        return {"action": "unbind", "binding": None, "unbound": unbound}
    except common.GCAPIError as exc:
        raise SystemExit(f"reconcile authoritative binding: {exc}") from exc


def report_unbound(unbound: list[Any]) -> None:
    """Tell the operator which direct bindings the group-only sweep removed.

    A removal nobody can see is a removal nobody can undo: the sweep can take
    out a binding another pack or operator created, and until now the API's
    answer was dropped on the floor.
    """
    for record in unbound:
        if isinstance(record, dict):
            detail = f"{record.get('SessionID') or '?'} (binding {record.get('ID') or '?'})"
        else:
            detail = str(record)
        sys.stderr.write(f"unbound direct binding: {detail}\n")


def main(argv: list[str]) -> int:
    parser = argparse.ArgumentParser(
        description="Bind a Slack room/channel to one or more named gc sessions",
    )
    parser.add_argument("conversation_id", help="Slack channel id (e.g. C0123ROOM01)")
    parser.add_argument("session_names", nargs="+", help="gc session name or id")
    parser.add_argument("--kind", default="room", choices=("room",),
                        help="Conversation kind. Default: room")
    parser.add_argument("--mode", default="launcher", choices=("launcher",),
                        help="Group mode. Default: launcher")
    parser.add_argument("--default-handle", default="",
                        help="Default participant handle for untargeted messages "
                             "(must match one of the participant handles)")
    parser.add_argument("--handle", action="append", default=[],
                        metavar="HANDLE=SESSION",
                        help="Override the handle assigned to a session (repeatable)")
    parser.add_argument("--enable-peer-fanout", action="store_true",
                        help="Set FanoutPolicy.enabled = true on the group")
    parser.add_argument("--allow-untargeted-publication", action="store_true",
                        help="Set FanoutPolicy.allow_untargeted_publication = true")
    parser.add_argument("--max-peer-triggered-publishes", type=int, default=0,
                        help="Cap peer-triggered publishes per inbound (0 = unlimited)")
    parser.add_argument("--max-total-peer-deliveries", type=int, default=0,
                        help="Cap total peer deliveries per inbound (0 = unlimited)")
    parser.add_argument("--mentions-only", action="store_true",
                        help="Bind the listed sessions in MENTION-ONLY mode: the adapter "
                             "wakes each one only for messages that @mention the bot user, "
                             "address its handle (`@handle: ...`), or reply in a thread it "
                             "posted in; everything else in the room is dropped for it "
                             "(still readable via `gc slack read`). The sessions are "
                             "registered with the adapter (POST /mention-only), NOT added "
                             "as gc group participants — ambient participants bound in a "
                             "separate invocation are unaffected. Incompatible with the "
                             "peer-fanout flags, --default-handle and --binding-owner.")
    parser.add_argument("--replace-ambient", action="store_true",
                        help="With --mentions-only: the listed sessions' AMBIENT membership "
                             "of this room has already been removed on the gc side, so drop "
                             "them from the pack config's ambient record (participants / "
                             "binding owner) and register them mention-only. Without it the "
                             "conflict check keeps reading the stale local record and refuses. "
                             "A session gc still reports as actively bound to the room is "
                             "refused regardless.")
    parser.add_argument("--no-group-hold", action="store_true",
                        help="With --mentions-only: skip the gc group hold and default-route "
                             "unbind; register with the adapter alone (existing holds remain).")
    parser.add_argument("--no-protocol-nudge", action="store_true",
                        help="Skip auto-delivery of the slack reply-protocol nudge "
                             "(react first, threaded reply, ack) to each newly-bound "
                             "participant. By default the nudge is sent on every bind, "
                             "which is idempotent and safe — disable only if a caller "
                             "is composing its own protocol delivery.")
    parser.add_argument("--binding-owner", default="",
                        metavar="SESSION",
                        help="Bind this session to the conversation as the publisher "
                             "for /extmsg/outbound, replacing any stale direct binding. "
                             "Required on every bind-room run that must preserve outbound "
                             "publishing; pass --group-only instead to declare the room "
                             "group-routed. Should refer semantically to one "
                             "of the participants. Pass the gc-id (e.g. gc-77139) when the "
                             "binding will be looked up by gc-id (e.g. resolve_rig_channel.py); "
                             "pass the participant alias when the rest of the system reads "
                             "the binding by alias. The script does NOT cross-check the owner "
                             "against the participant list — this is intentional so gc-ids "
                             "can be used alongside alias-based participants.")
    parser.add_argument("--group-only", action="store_true",
                        help="Declare the room purely group-routed: remove EVERY active "
                             "direct binding for the conversation so none can shadow the "
                             "group route, including bindings created by other tooling. "
                             "Mutually exclusive with --binding-owner; one of the two is "
                             "required, because this removal is destructive and must not be "
                             "reachable by forgetting a flag.")
    args = parser.parse_args(argv)
    if args.no_group_hold and not args.mentions_only:
        parser.error("--no-group-hold requires --mentions-only")

    # Ambient binds must take the same lock as holds, including their config
    # reads and writes, so a second invocation sees the first one's result.
    with room_hold.bind_room_lock(common.pack_state_dir()):
        return _bind_room(args)


def _bind_room(args: argparse.Namespace) -> int:
    binding_key = f"{args.kind}:{args.conversation_id}"
    # Before any API call: a rejected declaration must not have created a
    # group, upserted a participant, or touched the binding table.
    # Mention-only may remove a default-route binding after inspecting live
    # routing, but never an explicit owner. Every ambient bind declares one.
    binding_owner = ""
    if not args.mentions_only:
        binding_owner = resolve_binding_authority(args, binding_key)

    workspace_id = _slack_workspace_id()
    city = common.gc_city_name()
    overrides = _parse_handle_overrides(args.handle)
    participants = build_participants(args.session_names, overrides, args.default_handle)
    if args.mentions_only:
        return _main_mentions_only(args, workspace_id=workspace_id, city=city,
                                   participants=participants)
    default_handle = args.default_handle or participants[0][0]
    # The mirror of the mention-only conflict check: a session registered
    # mention-only in this room must not also become a gc member (it would
    # be woken for every message AND injected on mentions).
    pre_cfg = common.load_pack_config()
    pre_key = f"{args.kind}:{args.conversation_id}"
    # The binding owner becomes an ambient recipient through /extmsg/bind
    # even when it is not a positional participant (codex r2 P2).
    ambient_candidates = [s for _, s in participants]
    if binding_owner and binding_owner not in ambient_candidates:
        ambient_candidates.append(binding_owner)
    mo_conflicts = mention_only_conflicts(pre_cfg, pre_key, ambient_candidates, args.conversation_id)
    if mo_conflicts:
        raise SystemExit(
            f"{', '.join(mo_conflicts)}: already bound MENTION-ONLY to {args.conversation_id}. "
            "Remove that binding first (DELETE …/svc/slack/mention-only?channel_id=&session_id=) "
            "before binding it ambiently.")
    conv = build_conversation_ref(
        conversation_id=args.conversation_id,
        kind=args.kind,
        workspace_id=workspace_id,
        scope_id=city,
    )
    fanout_policy = build_fanout_policy(args)


    group_body: dict[str, Any] = {
        "root_conversation": conv,
        "mode": args.mode,
        "default_handle": default_handle,
    }
    if fanout_policy is not None:
        group_body["fanout_policy"] = fanout_policy

    try:
        group = common.gc_post("/extmsg/groups", group_body)
    except common.GCAPIError as exc:
        raise SystemExit(f"ensure group: {exc}") from exc
    group_id = group.get("ID", "")
    if not group_id:
        raise SystemExit(f"ensure group: response missing ID: {group!r}")

    participant_records: list[dict[str, Any]] = []
    for handle, session in participants:
        try:
            res = common.gc_post(
                "/extmsg/participants",
                {"group_id": group_id, "handle": handle, "session_id": session, "public": True},
            )
        except common.GCAPIError as exc:
            raise SystemExit(f"upsert participant {handle}={session}: {exc}") from exc
        participant_records.append(res)

    reconciled = reconcile_authoritative_binding(conv, binding_owner)
    report_unbound(reconciled["unbound"])

    cfg = common.load_pack_config()
    cfg.setdefault("bindings", {})
    binding_key = f"{args.kind}:{args.conversation_id}"
    # Other sessions' mention-only registrations for this room ride along
    # on the rewritten record (they live in the adapter's registry either
    # way; this keeps `gc slack status` truthful).
    prior_rec = cfg["bindings"].get(binding_key) or {}
    prior_mention_only = prior_rec.get("mention_only_participants")
    # gc's /extmsg/participants UPSERTS into the group: participants from
    # earlier invocations stay members, so the record keeps them too (by
    # session_name; this invocation's handles win). gc offers no
    # participant listing, so this record is what the mention-only
    # conflict check reads (codex r2 P2).
    # gc's upsert is keyed by HANDLE — one handle names one session, a
    # session may hold several handles — so the local record is keyed the
    # same way (codex round-4 P2 c, round-5 P2): a handle this invocation
    # assigns to a different session replaces the earlier session's entry
    # for THAT handle only; every other handle the earlier session holds
    # stays, and so does its ambient membership in the conflict check.
    merged_participants: dict[str, dict[str, str]] = {}
    for p in prior_rec.get("participants") or []:
        if not (isinstance(p, dict) and p.get("session_name")):
            continue
        # gc lowercases handles, so `Mayor=old` then `mayor=new` is ONE
        # handle there; the local key folds case the same way (codex r6 P2).
        key = (p.get("handle") or "").lower() or ("\x00" + p["session_name"])
        merged_participants[key] = {"handle": p.get("handle", ""), "session_name": p["session_name"]}
    for h, sname in participants:
        merged_participants[h.lower()] = {"handle": h, "session_name": sname}
    cfg["bindings"][binding_key] = {
        "kind": args.kind,
        "conversation": conv,
        "group_id": group_id,
        "default_handle": default_handle,
        "fanout_policy": fanout_policy,
        "participants": list(merged_participants.values()),
        "binding_owner": binding_owner or None,
        "binding_record": (reconciled["binding"] or {}).get("ID", "") or None,
        "group_held": False,
    }
    if prior_mention_only:
        cfg["bindings"][binding_key]["mention_only_participants"] = prior_mention_only
    common.save_pack_config(cfg)

    # Deliver the protocol nudge to each participant session so respawned
    # sessions don't lose the reply contract. Best-effort, opt-out via flag.
    nudged: list[str] = []
    nudge_failures: list[str] = []
    if not args.no_protocol_nudge:
        for _, session in participants:
            try:
                deliver_protocol_nudge(session, args.conversation_id)
                nudged.append(session)
            except Exception as exc:  # noqa: BLE001 — best-effort, never abort bind
                nudge_failures.append(f"{session}: {exc}")

    print(json.dumps({
        "binding_key": binding_key,
        "group_id": group_id,
        "default_handle": default_handle,
        "fanout_policy": fanout_policy,
        "participants": participant_records,
        "binding_owner": binding_owner or None,
        "binding_record": reconciled["binding"],
        "unbound_bindings": reconciled["unbound"],
        "protocol_nudge": {
            "delivered_to": nudged,
            "failures": nudge_failures,
            "skipped": args.no_protocol_nudge,
        },
    }, indent=2, default=str))
    return 0


def ambient_conflicts(cfg: dict[str, Any], binding_key: str, sessions: list[str]) -> list[str]:
    """Sessions already recorded as AMBIENT participants of this room.

    A gc group member is woken for every message, so registering it
    mention-only on top would keep the ambient wakes AND add injections
    (codex r1 P1). Checked against the pack config's participant list;
    the gc-side binding owner is checked by the caller.
    """
    rec = (cfg.get("bindings") or {}).get(binding_key) or {}
    ambient = {p.get("session_name") for p in rec.get("participants") or [] if isinstance(p, dict)}
    owner = rec.get("binding_owner")
    if owner:
        ambient.add(owner)
    ambient.discard(None)
    if not ambient:
        return []
    out: list[str] = []
    for session in sessions:
        if session_identity_set(session) & ambient:
            out.append(session)
    return out


def forget_ambient_record(cfg: dict[str, Any], binding_key: str, sessions: list[str]) -> None:
    """Drop ``sessions`` from the room's local AMBIENT record (participants and
    binding owner), under every identifier each is known by. The caller has
    established that the gc-side membership is gone (``--replace-ambient``);
    the record is only what the conflict check reads. Saved by the caller."""
    rec = (cfg.get("bindings") or {}).get(binding_key)
    if not isinstance(rec, dict):
        return
    gone: set[str] = set()
    for s in sessions:
        gone |= session_identity_set(s)
    rec["participants"] = [p for p in rec.get("participants") or []
                           if not (isinstance(p, dict) and p.get("session_name") in gone)]
    if rec.get("binding_owner") in gone:
        rec["binding_owner"] = None


def mention_only_conflicts(
    cfg: dict[str, Any], binding_key: str, sessions: list[str], conversation_id: str = ""
) -> list[str]:
    """Sessions still registered MENTION-ONLY in this room (the mirror check
    for an ambient bind).

    The pack config is the local record; the adapter's registry is what is
    enforced. When the adapter answers, a session the adapter no longer
    lists (removed via DELETE /mention-only) is reconciled out of the pack
    record instead of blocking the rebind forever (codex r2 P2). When the
    adapter is unreachable the local record stands.
    """
    rec = (cfg.get("bindings") or {}).get(binding_key) or {}
    entries = [p for p in rec.get("mention_only_participants") or [] if isinstance(p, dict)]
    live: list[dict[str, Any]] | None = None
    if conversation_id:
        try:
            # A room absent from the answer means "no bindings there"; only
            # a transport failure leaves the local record unverified.
            live = [b for b in (common.list_mention_only_via_adapter(conversation_id).get(conversation_id) or [])
                    if isinstance(b, dict)]
        except (common.AdapterError, common.GCAPIError):
            live = None
    mo: set[str] = set()
    if live is not None:
        # The adapter's registry is authoritative when reachable (codex r3
        # P2): it also covers bindings made directly via POST /mention-only
        # or by a partially failed multi-session bind that never reached
        # the pack record.
        for b in live:
            mo |= {b.get("session_id") or "", b.get("session_name") or "", *(b.get("aliases") or [])}
        mo.discard("")
        kept = [p for p in entries
                if {p.get("session_name") or "", p.get("session_id") or ""} & mo]
        if len(kept) != len(entries):
            if kept:
                rec["mention_only_participants"] = kept
            else:
                rec.pop("mention_only_participants", None)
                if rec.get("delivery_mode") == "mentions_only" and not rec.get("participants"):
                    cfg["bindings"].pop(binding_key, None)
            common.save_pack_config(cfg)
    else:
        for p in entries:
            mo |= {p.get("session_name") or "", p.get("session_id") or "", *(p.get("aliases") or [])}
        mo.discard("")
    if not mo:
        return []
    return [s for s in sessions if session_identity_set(s) & mo]


def gc_binding_to_conversation(session: str, conversation_id: str) -> bool:
    """True when gc holds an active extmsg binding of session to conversation_id
    (a `--binding-owner`, or a bind-dm). Best-effort: gc unreachable → False."""
    try:
        res = common.gc_get(f"/extmsg/bindings?session_id={urllib.parse.quote(session, safe='')}")
    except common.GCAPIError:
        return False
    for entry in res.get("items", []) or []:
        if entry.get("Status") != "active":
            continue
        conv = entry.get("Conversation") or {}
        cid = conv.get("ConversationID") or conv.get("conversation_id") or ""
        if cid == conversation_id:
            return True
    return False


def drop_stale_mention_only_registrations(conversation_id: str, session: str, session_id: str) -> list[str]:
    """Remove this session's registrations held under ANOTHER identifier.

    The adapter's upsert matches on (session_id, session_name) only. A
    session first bound by its session name before gc listed it is stored
    under that literal; a later bind resolves to (id, alias) — neither
    matches, both registrations stay, and every qualifying message is
    injected twice (codex r6 P2). Best-effort: adapter unreachable → the
    upsert's own matching is all there is, as before. Returns the ids removed.
    """
    try:
        live = common.list_mention_only_via_adapter(conversation_id).get(conversation_id) or []
    except (common.AdapterError, common.GCAPIError):
        return []
    ids = session_identity_set(session) | {session_id}
    removed: list[str] = []
    for b in live:
        if not isinstance(b, dict):
            continue
        old_id = b.get("session_id") or ""
        if not old_id or old_id == session_id:
            continue
        if {old_id, b.get("session_name") or ""} & ids:
            try:
                common.remove_mention_only_via_adapter(channel_id=conversation_id, session_id=old_id)
                removed.append(old_id)
            except (common.AdapterError, common.GCAPIError) as exc:
                sys.stderr.write(f"warn: could not remove stale mention-only registration {old_id!r}: {exc}\n")
    return removed


def mention_only_incompatible_flags(args: argparse.Namespace) -> list[str]:
    """Flags that only make sense for a gc group participant."""
    bad: list[str] = []
    if args.enable_peer_fanout:
        bad.append("--enable-peer-fanout")
    if args.allow_untargeted_publication:
        bad.append("--allow-untargeted-publication")
    if args.max_peer_triggered_publishes:
        bad.append("--max-peer-triggered-publishes")
    if args.max_total_peer_deliveries:
        bad.append("--max-total-peer-deliveries")
    if (args.default_handle or "").strip():
        bad.append("--default-handle")
    if (args.binding_owner or "").strip():
        bad.append("--binding-owner")
    return bad


def record_mention_only_binding(
    cfg: dict[str, Any],
    *,
    binding_key: str,
    kind: str,
    conv: dict[str, str],
    records: list[dict[str, Any]],
) -> dict[str, Any]:
    """Merge mention-only participants into the pack config's binding record.

    An existing AMBIENT record for the same room keeps its participants /
    group untouched; the mention-only list is a sibling field, upserted by
    session_name. A room with no record yet gets a minimal one whose
    ``delivery_mode`` says what it is.
    """
    cfg.setdefault("bindings", {})
    rec = cfg["bindings"].get(binding_key)
    if not isinstance(rec, dict):
        rec = {"kind": kind, "conversation": conv, "delivery_mode": "mentions_only"}
        cfg["bindings"][binding_key] = rec
    existing = [r for r in rec.get("mention_only_participants") or [] if isinstance(r, dict)]
    by_name = {r.get("session_name"): r for r in existing}
    for r in records:
        by_name[r["session_name"]] = r
    rec["mention_only_participants"] = [by_name[k] for k in sorted(by_name)]
    if not rec.get("participants"):
        rec["delivery_mode"] = "mentions_only"
    return rec


def _main_mentions_only(
    args: argparse.Namespace,
    *,
    workspace_id: str,
    city: str,
    participants: list[tuple[str, str]],
) -> int:
    """`gc slack bind-room ... --mentions-only` (jg-vobf70).

    1. Reject flags that only apply to gc group participants.
    2. Resolve each session to its gc id (the adapter injects by id).
    3. POST /mention-only on the adapter for each (channel, session, handle).
    4. Record the binding under the pack config (inspectable via
       `gc slack status` and the registry file).
    5. Deliver the mention-only reply-protocol nudge.

    No gc participant or /extmsg/bind call is made. Unless opted out, hold an
    otherwise ambient-free room in an empty group and remove default routing.
    """
    bad = mention_only_incompatible_flags(args)
    if bad:
        raise SystemExit(
            "--mentions-only cannot be combined with " + ", ".join(bad)
            + " (those configure gc group participants; a mention-only session is not one)")

    conv = build_conversation_ref(
        conversation_id=args.conversation_id,
        kind=args.kind,
        workspace_id=workspace_id,
        scope_id=city,
    )
    cfg = common.load_pack_config()
    binding_key = f"{args.kind}:{args.conversation_id}"
    sessions = [session for _, session in participants]
    conflicts = ambient_conflicts(cfg, binding_key, sessions)
    if conflicts and args.replace_ambient:
        # The operator says the gc-side membership is gone; the pack
        # record is the local copy this check reads, so clear it here —
        # nothing else rewrites it (citadel gate r2c MINOR: the removal
        # instructions used to leave this record, and the block, in place).
        forget_ambient_record(cfg, binding_key, conflicts)
        conflicts = []
    # gc may hold the binding under any of the session's identifiers (a
    # --binding-owner is stored as typed), so ask for each of them.
    live = [s for s in sessions if s not in conflicts
            and any(gc_binding_to_conversation(i, args.conversation_id)
                    for i in sorted(session_identity_set(s)))]
    conflicts += live
    if conflicts:
        hint = ("Remove the ambient membership first (gc extmsg participants / bindings), "
                "then re-run WITH --replace-ambient: the pack config's binding record is "
                "the local copy this check reads, and only that flag drops the stale "
                "ambient entry from it.")
        if live:
            hint = (f"gc still holds an ACTIVE binding of {', '.join(live)} to "
                    f"{args.conversation_id}; remove it on the gc side first "
                    "(--replace-ambient cannot override a live gc binding), then re-run "
                    "with --replace-ambient.")
        raise SystemExit(
            f"{', '.join(conflicts)}: already bound AMBIENTLY to {args.conversation_id} "
            "(gc group participant / binding owner) — a gc member is woken for every "
            "message, so mention-only cannot be layered on top. " + hint)

    if not args.no_group_hold:
        try:
            routing = room_hold.inspect_room(conv, common.gc_get)
        except (common.GCAPIError, room_hold.RoomHoldError) as exc:
            raise SystemExit(f"inspect mention-only room routing: {exc}") from exc
        for session in sessions:
            if session_identity_set(session) & set(routing.ambient_participants):
                raise SystemExit(f"{session}: already bound AMBIENTLY to {args.conversation_id} in gc")

    registered: list[dict[str, Any]] = []
    records: list[dict[str, Any]] = []
    for handle, session in participants:
        session_id, session_name = resolve_session_identity(session)
        drop_stale_mention_only_registrations(args.conversation_id, session, session_id)
        # The adapter matches the session at runtime (company membership,
        # own-thread posts) under ANY identifier, so it gets the full set —
        # (id, display name) alone drops the session name of a session with
        # a distinct alias (codex r6 P2). Omitted when there is nothing more.
        extra = sorted(session_identity_set(session) - {session_id, session_name})
        try:
            res = common.register_mention_only_via_adapter(
                channel_id=args.conversation_id,
                session_id=session_id,
                session_name=session_name,
                handle=handle,
                **({"aliases": extra} if extra else {}),
            )
        except common.AdapterError as exc:
            raise SystemExit(
                f"register mention-only {handle}={session}: {exc}\n"
                "(the running adapter must include mention-only support — "
                "POST /mention-only — restart it on the current pack build)") from exc
        registered.append(res)
        record = {"handle": handle, "session_name": session_name, "session_id": session_id}
        if extra:
            record["aliases"] = extra
        records.append(record)

    rec = record_mention_only_binding(
        cfg, binding_key=binding_key, kind=args.kind, conv=conv, records=records)
    unbound: list[Any] = []
    hold_error = ""
    if not args.no_group_hold:
        # Persist the adapter registration even if a later gc operation fails,
        # but never leave a stale successful hold claim behind on that failure.
        rec["group_held"] = False
        rec["hold_status"] = "pending: group hold not verified"
        rec["unbind_filter"] = room_hold.UNBIND_FILTER
        common.save_pack_config(cfg)
        try:
            routing, unbound = room_hold.hold_room(conv, common.gc_get, common.gc_post)
        except room_hold.RoomHoldChanged as exc:
            routing, unbound = exc.state, exc.unbound
            hold_error = str(exc)
            print(f"hold: {hold_error}", file=sys.stderr)
        except (common.GCAPIError, room_hold.RoomHoldError) as exc:
            raise SystemExit(f"mention-only registered, but group hold failed: {exc}") from exc
        rec["group_held"] = routing.held and not hold_error
        rec["hold_status"] = hold_error or routing.description
        rec["ambient_participants"] = routing.ambient_participants
        rec["group_id"] = routing.group_id or None
        report_unbound(unbound)
    else:
        rec.setdefault("group_held", False)
    common.save_pack_config(cfg)

    nudged: list[str] = []
    nudge_failures: list[str] = []
    if not args.no_protocol_nudge:
        for r in records:
            try:
                deliver_protocol_nudge(
                    r["session_id"], args.conversation_id,
                    template=MENTION_ONLY_NUDGE_TEMPLATE, handle=r["handle"],
                    hold_notice=("While the zero-participant group hold stands, "
                                 "ambient lines reach no gc session."
                                 if rec["group_held"] and not args.no_group_hold else ""))
                nudged.append(r["session_id"])
            except Exception as exc:  # noqa: BLE001 — best-effort, never abort bind
                nudge_failures.append(f"{r['session_id']}: {exc}")

    print(json.dumps({
        "binding_key": binding_key,
        "delivery_mode": "mentions_only",
        "conversation_id": args.conversation_id,
        "group_held": rec["group_held"],
        "group_id": rec.get("group_id"),
        "hold": rec.get("hold_status"),
        "unbind_filter": None if args.no_group_hold else room_hold.UNBIND_FILTER,
        "unbound_bindings": unbound,
        "mention_only_participants": rec.get("mention_only_participants", []),
        "adapter": registered,
        "protocol_nudge": {
            "delivered_to": nudged,
            "failures": nudge_failures,
            "skipped": args.no_protocol_nudge,
        },
    }, indent=2, default=str))
    return 1 if hold_error else 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
