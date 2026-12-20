#!/usr/bin/env python3
"""Read-only diagnostics for the slack pack: adapters, bindings, recent traffic.

Replaces the curl-jq one-liners that pile up while debugging:

    GET /extmsg/adapters
    GET /extmsg/bindings?session_id=...
    GET /events?type=extmsg.inbound
    GET /events?type=extmsg.outbound

Default output is a human-readable summary. ``--json`` prints the same
data as a single object for scripting. ``--session`` narrows the
binding + recent-activity views to one session.
"""

from __future__ import annotations

import argparse
import json
import os
import pathlib
import sys
import urllib.parse
import urllib.request
from datetime import datetime, timezone
from typing import Any

import slack_intake_common as common
import slack_room_hold as room_hold


# Every read below returns (items, error). Returning a bare [] for both "the
# city has none of these" and "the read failed" is what made dr-3lhmr's outage
# unreadable from its own output: a status tool reported zero inbound events
# while the events endpoint had not answered at all, and zero is a measurement
# nobody took. The two answers are kept apart from here to the rendered line.


def _read(fetch) -> tuple[list[dict[str, Any]], str]:
    """Run one API read. Returns (items, "") or ([], why it could not be read)."""
    try:
        res = fetch()
    except common.GCAPIError as exc:
        return [], str(exc)
    items = res.get("items", ()) if isinstance(res, dict) else ()
    if items is None:
        items = []
    if not isinstance(items, list) or not all(isinstance(item, dict) for item in items):
        return [], f"unexpected response shape: {json.dumps(res)[:200]}"
    return list(items), ""


def _events(event_type: str, limit: int, since: str) -> tuple[list[dict[str, Any]], str]:
    """Fetch a slice of events. Returns (items, "") or ([], reason unreadable)."""
    qs = [f"type={event_type}", f"limit={limit}"]
    if since:
        qs.append(f"since={since}")
    url = f"{common.gc_api_base()}/v0/city/{common.gc_city_name()}/events?" + "&".join(qs)
    return _read(lambda: common._request("GET", url, csrf=False))


def _adapters() -> tuple[list[dict[str, Any]], str]:
    return _read(lambda: common.gc_get("/extmsg/adapters"))


def _bindings_for_session(session_id: str) -> tuple[list[dict[str, Any]], str]:
    return _read(lambda: common.gc_get(f"/extmsg/bindings?session_id={session_id}"))


def _mention_only_bindings(session: str) -> list[dict[str, Any]]:
    """Mention-only room bindings (jg-vobf70), from the pack config record
    written by `gc slack bind-room --mentions-only` merged with the
    adapter's registry file (what the adapter actually enforces). Routing hold
    state is read live from gc; failures are shown as unknown, never held."""
    rows: dict[tuple[str, str], dict[str, Any]] = {}
    try:
        bindings = common.load_pack_config().get("bindings") or {}
    except common.GCAPIError:
        bindings = {}
    for key, rec in bindings.items():
        if not isinstance(rec, dict):
            continue
        conv = rec.get("conversation") or {}
        cid = conv.get("conversation_id") or key.split(":", 1)[-1]
        for p in rec.get("mention_only_participants") or []:
            if not isinstance(p, dict):
                continue
            rows[(cid, p.get("session_id") or p.get("session_name") or "")] = {
                "conversation_id": cid,
                "session_id": p.get("session_id") or "",
                "session_name": p.get("session_name") or "",
                "handle": p.get("handle") or "",
                "source": "pack-config",
            }
    live = common.load_mention_only_registry_file()
    for cid, entries in (live or {}).items():
        for b in entries or []:
            if not isinstance(b, dict):
                continue
            k = (cid, b.get("session_id") or "")
            # The registry is what the adapter enforces, so its values win
            # over a matching pack-config row (a handle changed through the
            # adapter used to keep showing the recorded one — citadel gate
            # r4 MINOR); the config row only fills what the registry omits.
            prior = rows.pop(k, None) or rows.pop((cid, b.get("session_name") or ""), None) or {}
            rows[k] = {
                "conversation_id": cid,
                "session_id": b.get("session_id") or prior.get("session_id") or "",
                "session_name": b.get("session_name") or prior.get("session_name") or "",
                "handle": b.get("handle") or prior.get("handle") or "",
                "source": "pack-config+registry" if prior else "registry",
            }
    # A row the pack config still lists after `DELETE …/mention-only`
    # removed it from the registry is not enforced by anything; say so
    # instead of presenting it as a current binding (codex r6 P2). Only
    # when the registry file is there to be read.
    reg_path = common.mention_only_registry_path()
    if reg_path is not None and reg_path.exists():
        for row in rows.values():
            if row["source"] == "pack-config":
                row["source"] = "pack-config only — NOT in the adapter registry (stale)"
    out = [rows[k] for k in sorted(rows)]
    if session:
        out = [r for r in out if session in (r["session_id"], r["session_name"])]
    holds: dict[str, dict[str, Any]] = {}
    for row in out:
        cid = row["conversation_id"]
        if cid not in holds:
            rec = bindings.get("room:" + cid) or {}
            try:
                conv = {
                    "scope_id": common.gc_city_name(), "provider": "slack",
                    "account_id": os.environ.get("SLACK_WORKSPACE_ID", ""),
                    "conversation_id": cid, "kind": "room",
                    **(rec.get("conversation") or {}),
                }
                routing = room_hold.inspect_room(conv, common.gc_get)
                holds[cid] = {"group_held": routing.held,
                              "ambient_participants": routing.ambient_participants,
                              "explicit_agent_bindings": routing.explicit_agents,
                              "hold_status": routing.description}
            except (common.GCAPIError, room_hold.RoomHoldError) as exc:
                holds[cid] = {"group_held": None, "hold_status": f"unknown: {exc}",
                              "hold_error": str(exc)}
        row.update(holds[cid])
    return out


def collect_status(*, session: str, since: str, limit: int) -> dict[str, Any]:
    """Gather the read-only state used by both human and JSON renderers."""
    unreadable: dict[str, str] = {}

    def _section(name: str, result: tuple[list[dict[str, Any]], str]) -> list[dict[str, Any]]:
        items, error = result
        if error:
            unreadable[name] = error
        return items

    # Each section is read and recorded independently, so one endpoint that
    # cannot answer costs its own line and nothing else. Before dr-3lhmr the
    # events read raised straight out of here: the adapters result was already
    # in hand, the bindings read below was never reached, and the caller saw a
    # traceback instead of either. Note the order -- adapters, inbound,
    # outbound, bindings -- since it decides which sections a mid-walk failure
    # discards and which it never attempts.
    adapters = _section("adapters", _adapters())
    inbound = _section("events.inbound", _events("extmsg.inbound", limit, since))
    outbound = _section("events.outbound", _events("extmsg.outbound", limit, since))

    if session:
        inbound = [
            e for e in inbound
            if (e.get("payload") or {}).get("target_session") == session
        ]
        outbound = [
            e for e in outbound
            if (e.get("payload") or {}).get("session") == session
        ]
        bindings = _section("bindings", _bindings_for_session(session))
    else:
        bindings = []

    mention_only = _mention_only_bindings(session)
    for row in mention_only:
        if row.get("hold_error"):
            unreadable["mention_only_bindings." + row["conversation_id"]] = row["hold_error"]

    return {
        "adapters": adapters,
        "never_silent": _never_silent_status(),
        "reply_command": _reply_check_status(),
        "session": session,
        "bindings": bindings,
        "mention_only_bindings": mention_only,
        "events": {
            "since": since or None,
            "limit": limit,
            "inbound": inbound,
            "outbound": outbound,
        },
        "unreadable": unreadable,
    }


def _never_silent_status() -> dict[str, Any]:
    try:
        result = common._adapter_json("GET", "/never-silent/status")
        if "enabled" in result and "health" in result:
            return result
    except (common.AdapterError, common.GCAPIError):
        pass
    return {"enabled": os.environ.get("NEVER_SILENT") == "on",
            "health": {"state": "unknown", "reason": "adapter status unavailable"},
            "outages": [], "owner_lines_seven_days": None}


def _fmt_event(direction: str, evt: dict[str, Any]) -> str:
    payload = evt.get("payload") or {}
    ts = (evt.get("ts") or evt.get("emitted_at") or evt.get("created_at") or "")[11:19]
    conv = payload.get("conversation_id") or "?"
    if direction == "in":
        target = payload.get("target_session") or payload.get("actor") or "?"
        return f"in   {ts:>8}  {conv}  → {target}"
    target = payload.get("session") or evt.get("subject") or "?"
    return f"out  {ts:>8}  {conv}  ← {target}"


def _reply_check_status() -> dict[str, Any]:
    """GET /reply-check: the per-message Reply line the adapter registered
    and each agent it checked for the slack-v0 reply command (channel
    recipients learned from gc's receipts, company seats from their
    bindings)."""
    try:
        result = common._adapter_json("GET", "/reply-check")
        if isinstance(result, dict) and "registered" in result:
            return result
    except (common.AdapterError, common.GCAPIError):
        pass
    return {"unavailable": "adapter reply-check unavailable"}


def reply_check_lacking(rc: dict[str, Any]) -> list[str]:
    """The "<path> <agent>" of every checked agent without the command."""
    out = []
    for path in ("channel", "company"):
        for agent, res in sorted((rc.get(path) or {}).items()):
            if not (isinstance(res, dict) and res.get("has_command")):
                out.append(f"{path} {agent}")
    return out


def format_reply_check(rc: dict[str, Any]) -> list[str]:
    if rc.get("unavailable"):
        return [f"Reply command: ({rc['unavailable']})"]
    head = f"Reply command: registered {rc.get('registered') or '?'}"
    if rc.get("fell_back"):
        head += " (fell back to the whole line this run: an agent lacks the command)"
    lines = [head]
    for path in ("channel", "company"):
        # A company seat without the command always gets the whole command.
        # A channel recipient gets the line registered for every session:
        # the whole one, unless the compact one is registered (the fallback
        # failed), when its reminders carry only reply-to <ts>.
        carries = "its reminders carry the whole Reply command"
        if path == "channel" and rc.get("registered") == "compact":
            carries = "its reminders carry only reply-to <ts> (the whole line could not be registered)"
        for agent, res in sorted((rc.get(path) or {}).items()):
            res = res if isinstance(res, dict) else {}
            if res.get("has_command"):
                state = "has the slack-v0 reply command"
            elif res.get("error"):
                state = f"check failed ({res['error']}): {carries}"
            else:
                state = f"LACKS the slack-v0 reply command: {carries}"
            lines.append(f"  {path} {agent}: {state}")
    return lines


def format_status(status: dict[str, Any]) -> str:
    lines: list[str] = []
    if "never_silent" in status:
        lines.append("Never silent: " + json.dumps(status["never_silent"], sort_keys=True))
    if "reply_command" in status:
        lines.extend(format_reply_check(status["reply_command"]))
    unreadable = status.get("unreadable") or {}

    adapters = status["adapters"]
    if "adapters" in unreadable:
        lines.append(f"Adapters:  (UNREADABLE: {unreadable['adapters']})")
    elif adapters:
        lines.append("Adapters:")
        for a in adapters:
            provider = a.get("provider") or "?"
            account = a.get("account_id") or "?"
            name = a.get("name") or ""
            tail = f" (name={name})" if name else ""
            lines.append(f"  {provider}/{account}{tail}")
    else:
        lines.append("Adapters:  (none registered — slack inbound + outbound publishing won't work)")

    events = status["events"]
    inbound = events["inbound"]
    outbound = events["outbound"]
    window = events["since"] or f"last {events['limit']}"
    lines.append("")
    lines.append(f"Events ({window}):")
    for label, key, items in (("inbound: ", "events.inbound", inbound),
                              ("outbound:", "events.outbound", outbound)):
        if key in unreadable:
            lines.append(f"  {label} (UNREADABLE: {unreadable[key]})")
        else:
            lines.append(f"  {label} {len(items)}")

    if status["session"]:
        lines.append("")
        lines.append(f"Session {status['session']}:")
        bindings = status["bindings"]
        if "bindings" in unreadable:
            lines.append(f"  bindings: (UNREADABLE: {unreadable['bindings']})")
        elif not bindings:
            lines.append("  bindings: (none)")
        else:
            lines.append("  bindings:")
            for b in bindings:
                conv = b.get("Conversation") or {}
                cid = conv.get("conversation_id") or "?"
                kind = conv.get("kind") or "?"
                bstatus = b.get("Status") or "?"
                lines.append(f"    {cid}  kind={kind}  status={bstatus}")

    mention_only = status.get("mention_only_bindings") or []
    if mention_only:
        lines.append("")
        lines.append("Mention-only room bindings (adapter lane, not gc members):")
        for m in mention_only:
            who = m.get("session_name") or m.get("session_id") or "?"
            sid = m.get("session_id") or ""
            tail = f" ({sid})" if sid and sid != who else ""
            lines.append(f"  {m.get('conversation_id')}  → {who}{tail}  handle=@{m.get('handle') or '?'}  [{m.get('source')}]")
            lines.append(f"    {m.get('hold_status', 'unknown: hold not inspected')}")

    recent = []
    for evt in inbound[-5:]:
        recent.append(("in", evt))
    for evt in outbound[-5:]:
        recent.append(("out", evt))
    recent.sort(key=lambda pair: pair[1].get("ts")
                or pair[1].get("emitted_at")
                or pair[1].get("created_at") or "")
    if recent:
        lines.append("")
        lines.append("Recent activity:")
        for direction, evt in recent[-10:]:
            lines.append("  " + _fmt_event(direction, evt))

    return "\n".join(lines)


def _fetch_unacked_status(session: str) -> dict[str, Any]:
    """Read unacked guaranteed deliveries from GET /internal/inbound/unacked
    (with a fast local-ledger fallback if the adapter is unreachable). Zero
    Slack API calls and zero message text."""
    path = "/internal/inbound/unacked"
    if session:
        path += "?" + urllib.parse.urlencode({"session": session})
    adapter_url = os.environ.get("SLACK_ADAPTER_URL", "").strip()
    if adapter_url:
        url = adapter_url.rstrip("/") + path
        req = urllib.request.Request(
            url,
            method="GET",
            headers={"Accept": "application/json", "X-GC-Request": "gc-slack-status"},
        )
        try:
            with urllib.request.urlopen(req, timeout=5.0) as resp:
                data = json.loads(resp.read().decode("utf-8"))
                if isinstance(data, dict):
                    return data
        except Exception:  # noqa: BLE001
            pass
    else:
        try:
            data = common._adapter_json("GET", path)
            if isinstance(data, dict) and "unacked" in data:
                return data
        except (common.AdapterError, common.GCAPIError):
            pass

    # Local read-only fallback (<100 ms, zero Slack scan, zero message text).
    city_path = os.environ.get("GC_CITY_PATH", "").strip()
    counts = {"in_turn": 0, "idle": 0, "stopped": 0, "no_session": 0}
    rows: list[dict[str, Any]] = []
    health: dict[str, Any] = {"state": "unknown", "unacked_count": 0, "overdue_count": 0}
    enabled = os.environ.get("SLACK_ACKED_DELIVERY") == "on"
    bound_sec = 180
    if city_path:
        slack_dir = pathlib.Path(city_path) / ".gc" / "slack"
        health_file = slack_dir / "never-silent-health.json"
        if health_file.is_file():
            try:
                loaded_health = json.loads(health_file.read_text(encoding="utf-8"))
                if isinstance(loaded_health, dict):
                    health = loaded_health
                    bound_sec = int(loaded_health.get("bound_seconds") or bound_sec)
                    enabled = True
            except Exception:  # noqa: BLE001
                pass
        ledger_file = slack_dir / "acked-delivery" / "ledger.json"
        if ledger_file.is_file():
            try:
                doc = json.loads(ledger_file.read_text(encoding="utf-8"))
                if isinstance(doc, dict):
                    enabled = True
                    for k, v in (doc.get("overdue_counts") or {}).items():
                        if k in counts:
                            counts[k] = int(v)
                    now = datetime.now(timezone.utc)
                    for e in (doc.get("entries") or {}).values():
                        if not isinstance(e, dict) or e.get("state") == "acked":
                            continue
                        target = str(e.get("target_session") or "")
                        if session and target != session:
                            continue
                        age = 0
                        created_raw = str(e.get("created_at") or "")
                        if created_raw:
                            try:
                                dt = datetime.fromisoformat(created_raw.replace("Z", "+00:00"))
                                age = max(0, int((now - dt).total_seconds()))
                            except ValueError:
                                age = 0
                        attempts = e.get("attempts") or []
                        last_inc = attempts[-1].get("incarnation_key", "") if attempts and isinstance(attempts[-1], dict) else ""
                        rows.append({
                            "delivery_id": e.get("delivery_id", ""),
                            "channel": e.get("channel", ""),
                            "message_ts": e.get("message_ts", ""),
                            "thread_ts": e.get("thread_ts", ""),
                            "slack_seq": e.get("slack_seq", 0),
                            "author_id": e.get("author_id", ""),
                            "priority_class": e.get("priority_class", ""),
                            "target_session": target,
                            "state": e.get("state", ""),
                            "created_at": created_raw,
                            "age_seconds": age,
                            "attempt_count": len(attempts),
                            "last_incarnation": last_inc,
                        })
            except Exception:  # noqa: BLE001
                pass
    rows.sort(key=lambda r: (int(r.get("slack_seq") or 0), str(r.get("channel") or ""), str(r.get("message_ts") or "")))
    return {
        "enabled": enabled,
        "bound_seconds": bound_sec,
        "health": health,
        "unacked": rows,
        "overdue_episodes_by_session_state": counts,
    }


def format_unacked_status(data: dict[str, Any]) -> str:
    health = data.get("health") or {}
    state = health.get("state") or ("ok" if data.get("enabled") else "disabled")
    bound = int(data.get("bound_seconds") or health.get("bound_seconds") or 180)
    rows = data.get("unacked") or []
    unacked_count = int(health.get("unacked_count") if health.get("unacked_count") is not None else len(rows))
    overdue_count = int(health.get("overdue_count") or 0)
    lines = [
        f"Acknowledged delivery: state={state} enabled={bool(data.get('enabled'))} bound={bound}s unacked={unacked_count} overdue={overdue_count}",
    ]
    if health.get("oldest_age_seconds"):
        lines.append(f"Oldest unacked age: {int(health['oldest_age_seconds'])}s")
    counts = data.get("overdue_episodes_by_session_state") or {}
    lines.append("")
    lines.append("Overdue episodes by session state:")
    for st in ("in_turn", "idle", "stopped", "no_session"):
        lines.append(f"  {st:10s} {int(counts.get(st) or 0)}")
    lines.append("")
    if not rows:
        lines.append("Unacked deliveries: (none)")
    else:
        lines.append("Unacked deliveries:")
        for r in rows:
            lines.append(
                f"  {r.get('delivery_id', '?')}  state={r.get('state', '?')}  age={int(r.get('age_seconds') or 0)}s  "
                f"chan={r.get('channel', '?')}  ts={r.get('message_ts', '?')}  target={r.get('target_session', '?')}"
            )
    return "\n".join(lines)


def main(argv: list[str]) -> int:
    parser = argparse.ArgumentParser(
        description="Show slack pack status: adapters, bindings, recent traffic",
    )
    parser.add_argument("--session", default="",
                        help="Restrict bindings + activity to a single session id")
    # Bounded by default: the events endpoint walks newest-first and stops only
    # at --limit matches, which rare Slack traffic never reaches, so an empty
    # window read the whole history and every archive past the client timeout.
    parser.add_argument("--since", default="168h",
                        help="Event window (e.g. 5m, 1h). Default: 168h. "
                             "Pass --since '' to read the full history.")
    parser.add_argument("--limit", type=int, default=50,
                        help="Max events to scan per direction. Default: 50")
    parser.add_argument("--unacked", action="store_true",
                        help="Show unacknowledged guaranteed deliveries and overdue counts by session state")
    parser.add_argument("--reply-check", action="store_true",
                        help="Show which Slack-bound agents' prompts carry the slack-v0 reply command; exit 1 when one lacks it")
    parser.add_argument("--json", dest="as_json", action="store_true",
                        help="Emit machine-readable JSON")
    args = parser.parse_args(argv)

    if args.reply_check:
        rc = _reply_check_status()
        if args.as_json:
            print(json.dumps(rc, indent=2, sort_keys=True))
        else:
            print("\n".join(format_reply_check(rc)))
        return 1 if reply_check_lacking(rc) else 0

    if args.unacked:
        unacked = _fetch_unacked_status(args.session.strip())
        if args.as_json:
            print(json.dumps(unacked, indent=2, sort_keys=True))
        else:
            print(format_unacked_status(unacked))
        return 0

    if args.limit < 1:
        raise SystemExit("--limit must be a positive integer")

    try:
        status = collect_status(
            session=args.session.strip(),
            since=args.since.strip(),
            limit=args.limit,
        )
    except common.GCAPIError as exc:
        raise SystemExit(str(exc)) from exc

    if args.as_json:
        print(json.dumps(status, indent=2, sort_keys=True))
    else:
        print(format_status(status))

    # 0 every section was read, 2 at least one could not be. A status tool that
    # exits 0 while blind to a section is asserting a state it never observed;
    # the sections it DID read are still printed above, because the failure of
    # one read is not a reason to withhold the others.
    return 2 if status.get("unreadable") else 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
