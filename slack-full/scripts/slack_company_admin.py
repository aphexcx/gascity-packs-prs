#!/usr/bin/env python3
"""Company-rooms operator verbs for the slack-full pack (company rooms 3c).

Two receipt-native operator surfaces layered on the adapter's internal
listener:

  * ``gc slack company-status`` — one view of a wedged flow end to end:
    Python-owned reads (delegation records grouped by synthesis group with
    S10-normalized snapshots, plus stale ``posting`` intents) joined with the
    adapter's receipt/park/target state (``GET /internal/company/receipts``).
  * ``gc slack company-redrive`` — reset selected receipt targets (or a
    target-less parked receipt) and re-trigger delivery
    (``POST /internal/company/redrive``), reusing the recorded idempotency
    keys — never reposting to Slack.

One verb is a seat's own: ``gc slack hand-over-thread`` gives a thread's untagged
lines to another seat (``POST /internal/company/thread-handover``).

The Go adapter owns the receipt store. Commands use the private city service
proxy unless an explicit adapter socket or listener selects a direct connection.
"""

from __future__ import annotations

import argparse
import http.client
import json
import os
import socket
import sys
import time
import urllib.parse
from typing import Any

import slack_company_outbound as outbound

DEFAULT_INTERNAL_LISTEN = "127.0.0.1:8766"

# 409 = the receipt's single-flight is held elsewhere (a concurrent delivery or
# redrive); the verb retries a bounded number of times.
_REDRIVE_MAX_RETRIES = 5
_REDRIVE_RETRY_DELAY = 0.25

# Seam so tests can drive the 409 retry loop without real sleeping.
_sleep = time.sleep


class AdminError(RuntimeError):
    """Raised on invalid operator input or an unrecoverable admin failure."""


class AdminConnectionError(AdminError):
    """The adapter could not be reached. Local status is still available."""


# --- internal listener client (UDS / TCP) ----------------------------------

class _UnixHTTPConnection(http.client.HTTPConnection):
    """``HTTPConnection`` that dials a Unix domain socket instead of TCP."""

    def __init__(self, socket_path: str, *, timeout: float | None = None) -> None:
        eff = timeout if timeout is not None else socket._GLOBAL_DEFAULT_TIMEOUT
        super().__init__("localhost", timeout=eff)
        self._unix_socket_path = socket_path

    def connect(self) -> None:
        sock = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
        if self.timeout is not None and self.timeout is not socket._GLOBAL_DEFAULT_TIMEOUT:
            sock.settimeout(self.timeout)
        self.sock = sock
        sock.connect(self._unix_socket_path)


def internal_connection(*, timeout: float = 15.0) -> http.client.HTTPConnection:
    """Factory for a connection to the adapter's internal listener.

    ``GC_SERVICE_SOCKET`` (a UDS path) wins when set; otherwise TCP to
    ``LISTEN_INTERNAL`` (default ``127.0.0.1:8766``). The connection is lazy —
    it does not dial until the first request is issued.
    """
    socket_path = os.environ.get("GC_SERVICE_SOCKET", "").strip()
    if socket_path:
        return _UnixHTTPConnection(socket_path, timeout=timeout)
    addr = os.environ.get("LISTEN_INTERNAL", "").strip() or DEFAULT_INTERNAL_LISTEN
    host, sep, port = addr.rpartition(":")
    if not sep:
        host, port = addr, "8766"
    try:
        port_num = int(port)
    except ValueError as exc:
        raise AdminError(f"LISTEN_INTERNAL {addr!r} is not host:port: {exc}") from exc
    return http.client.HTTPConnection(host or "127.0.0.1", port_num, timeout=timeout)


def _admin_target() -> tuple[http.client.HTTPConnection, str]:
    """Return the connection and the prefix for the adapter's internal routes."""
    city = os.environ.get("GC_CITY_NAME", "").strip()
    api_socket = os.environ.get("GC_API_SOCKET", "").strip()
    base = os.environ.get("GC_API_BASE_URL", "").strip()
    if (os.environ.get("GC_SERVICE_SOCKET", "").strip()
            or os.environ.get("LISTEN_INTERNAL", "").strip()
            or not (api_socket or base)):
        return internal_connection(), ""
    if not city:
        raise AdminError("GC_CITY_NAME is missing. Run gc slack status from the target city.")
    prefix = "/v0/city/" + urllib.parse.quote(city, safe="") + "/svc/slack"
    if api_socket:
        return _UnixHTTPConnection(api_socket, timeout=15), prefix
    try:
        url = urllib.parse.urlsplit(base)
        if (url.scheme not in ("http", "https") or not url.hostname
                or url.username is not None or url.query or url.fragment):
            raise ValueError
        factory = http.client.HTTPSConnection if url.scheme == "https" else http.client.HTTPConnection
        return factory(url.hostname, url.port, timeout=15), url.path.rstrip("/") + prefix
    except ValueError as exc:
        raise AdminError("Invalid GC_API_BASE_URL. Run gc slack status from the target city.") from exc


def _internal_request(
    method: str, path: str, body: dict[str, Any] | None = None,
) -> tuple[int, Any]:
    """Issue one request to the internal listener; return (status, parsed_json)."""
    conn, prefix = _admin_target()
    try:
        headers = {"Accept": "application/json"}
        if prefix:
            headers["X-GC-Request"] = "gc-slack-admin"
        payload = None
        if body is not None:
            payload = json.dumps(body).encode("utf-8")
            headers["Content-Type"] = "application/json"
        conn.request(method, prefix + path, body=payload, headers=headers)
        resp = conn.getresponse()
        status = resp.status
        raw = resp.read()
    except (OSError, http.client.HTTPException) as exc:
        raise AdminConnectionError(
            f"adapter internal listener unreachable ({type(exc).__name__}). "
            "Run gc slack status in the target city and check the Slack service before retrying."
        ) from exc
    finally:
        conn.close()
    data: Any = None
    if raw:
        try:
            data = json.loads(raw.decode("utf-8"))
        except (UnicodeDecodeError, json.JSONDecodeError):
            data = None
    return status, data


# --- argument parsing helpers ----------------------------------------------

def _parse_triple(value: str, *, what: str) -> tuple[str, str, str]:
    parts = value.split(":")
    if len(parts) != 3 or not all(parts):
        raise AdminError(
            f"--{what} must be <team>:<channel>:<ts>, got {value!r}")
    return parts[0], parts[1], parts[2]


def _extract_receipts(data: Any) -> list[dict[str, Any]]:
    if isinstance(data, dict) and isinstance(data.get("receipts"), list):
        return [r for r in data["receipts"] if isinstance(r, dict)]
    if isinstance(data, list):
        return [r for r in data if isinstance(r, dict)]
    return []


# --- company-status --------------------------------------------------------

def _collect_local_state(
    *, root_filter: tuple[str, str, str] | None,
    origin_filter: tuple[str, str, str] | None,
) -> dict[str, Any]:
    """Python-owned reads: delegation groups (with normalized snapshots) and
    stale ``posting`` intents. Snapshot scans tolerate concurrent deletion."""
    groups: dict[tuple[str, ...], list[dict[str, Any]]] = {}
    ungrouped: list[dict[str, Any]] = []
    for path, record in outbound.list_delegations():
        triple = (record.get("team_id"), record.get("channel_id"), record.get("thread_root_ts"))
        if root_filter is not None and triple != root_filter:
            continue
        origin_triple = (record.get("team_id"), record.get("channel_id"), record.get("ts"))
        if origin_filter is not None and origin_triple != origin_filter:
            continue
        summary = {
            "delegation_key": path.name,
            "ts": record.get("ts"),
            "status": record.get("status"),
            "room": record.get("room"),
            "expected_responder_agent": record.get("expected_responder_agent"),
            "requester_agent": record.get("requester_agent"),
            "synthesis": outbound.synthesis_state(record),
        }
        grp = outbound.synthesis_group(record)
        if grp is None:
            ungrouped.append(summary)
        else:
            groups.setdefault(grp, []).append(summary)

    group_list: list[dict[str, Any]] = []
    for grp in sorted(groups):
        dels = sorted(groups[grp], key=lambda d: (d.get("ts") or ""))
        group_list.append({
            "group": list(grp),
            "room": dels[0].get("room"),
            "delegations": dels,
        })

    now = outbound._now()
    stale_intents: list[dict[str, Any]] = []
    for intent in outbound.list_intents():
        if intent.get("status") != "posting":
            continue
        deadline = outbound._parse_rfc3339(intent.get("retry_deadline", ""))
        if deadline is None or now <= deadline:
            continue
        if root_filter is not None and (
            intent.get("team_id"), intent.get("channel_id"), intent.get("human_root_ts"),
        ) != root_filter:
            continue
        stale_intents.append({
            "nonce": intent.get("nonce"),
            "op": intent.get("op"),
            "target_agent": intent.get("target_agent"),
            "retry_deadline": intent.get("retry_deadline"),
            "age_seconds": int((now - deadline).total_seconds()),
        })

    return {
        "groups": group_list,
        "ungrouped_delegations": ungrouped,
        "stale_posting_intents": stale_intents,
    }


# The adapter takes no mention-only line up again after a day
# (companyMentionOnlyReplayMaxAge).
_MENTION_ONLY_MAX_AGE_MINUTES = 24 * 60


def _typed_line_state(target: dict[str, Any]) -> str:
    """Where a line is that gc typed and no turn was seen to be given
    (company_typed.go)."""
    detail = target.get("detail")
    if detail == "waits_for_the_next_tool_call":
        return "waits for the session's next tool call"
    if detail == "given_to_a_conversation_on_its_way_out":
        return "given to a conversation on its way out"
    if detail == "waits_in_gcs_queue":
        return "waits in gc's own queue"
    if not target.get("at_session"):
        return "typed, no live session is known to have it"
    if detail == "typed_and_the_transcript_is_silent":
        return "typed into a live session that writes no transcript"
    return "typed into a live session, not read yet"


def _open_target_state(target: dict[str, Any]) -> str:
    """What a pending target waits for. The adapter keeps it in these fields
    (``TargetDelivery``)."""
    if target.get("may_be_in_pane"):
        return "may stand in the input line"
    if target.get("typed_at"):
        return _typed_line_state(target)
    if target.get("posted_at"):
        if target.get("refused_at"):
            return "refused, looked for first"
        if target.get("request_id") and not target.get("retry_at"):
            return "accepted, no result yet"
        return "nobody knows whether it landed"
    if target.get("retry_at"):
        if target.get("detail") == "waiting_behind_an_older_line":
            return "waits behind an older line"
        return "refused, tried again"
    return "not posted yet"


def _open_lines() -> dict[str, Any]:
    """The lines on record that the adapter is not done with, oldest first.

    Read from the receipts themselves, so that it also answers while the
    adapter is stopped. A receipt that cannot be read is an error: an empty list
    has to mean that nothing is open. The answer names the folder, because the
    adapter can have been given another one than this shell.
    """
    folder = outbound.ingress_dir()
    try:
        entries = os.listdir(folder)
        names = sorted(name for name in entries if name.endswith(".json"))
    except OSError as exc:
        raise AdminError(f"company-status: cannot read the receipts in {folder}: {exc.strerror}") from exc
    now = outbound._now()
    found: list[dict[str, Any]] = []
    for name in names:
        receipt = outbound._read_json(folder / name)
        if receipt is None and not os.path.lexists(folder / name):
            continue  # the adapter removed it meanwhile
        received = outbound._parse_rfc3339((receipt or {}).get("received_at", ""))
        if receipt is None or received is None:
            raise AdminError(f"company-status: cannot read the receipt {folder / name}")
        age = int((now - received).total_seconds() // 60)

        def add(road: str, session: str, state: str) -> None:
            found.append({"receipt": receipt.get("id", name[:-5]), "road": road,
                          "session": session, "state": state, "age_minutes": age})

        if receipt.get("status") in ("received", "routing"):
            targets = [t for t in (receipt.get("targets") or {}).values() if t.get("status") == "pending"]
            for target in sorted(targets, key=lambda t: t.get("session") or ""):
                add("company", target.get("session") or "", _open_target_state(target))
            if not receipt.get("targets"):
                add("company", "", "no session chosen yet")
        if age > _MENTION_ONLY_MAX_AGE_MINUTES:
            continue
        for entry in receipt.get("mention_only_pending") or []:
            state = "nobody knows whether it landed"
            if entry.get("not_there"):
                state = "refused or waiting, tried again"
            elif entry.get("typed_at"):
                state = "typed, not read yet"
            add("mention-only", entry.get("session_id") or "", state)
        if receipt.get("mention_only_lane"):
            add("mention-only", "", "no session chosen yet")
    return {"folder": str(folder), "count": len(found),
            "open": sorted(found, key=lambda line: -line["age_minutes"]),
            "set_aside": sum(".json-" in name and name.endswith(".corrupt") for name in entries)}


def cmd_company_status(argv: list[str]) -> int:
    parser = argparse.ArgumentParser(prog="slack company-status")
    parser.add_argument("--open", action="store_true",
                        help="List only the lines the adapter is not done with, without their text")
    parser.add_argument("--receipt", default="", help="Scope receipts to one receipt id")
    parser.add_argument("--origin", default="", help="<team>:<channel>:<ts>")
    parser.add_argument("--root", default="", help="<team>:<channel>:<root_ts>")
    parser.add_argument("--status", default="", help="Filter receipts by status")
    args = parser.parse_args(argv)
    if args.open:
        if args.receipt or args.origin or args.root or args.status:
            parser.error("--open takes no filter: it answers for all lines of this adapter")
        print(json.dumps(_open_lines(), indent=2))
        return 0

    origin_filter = _parse_triple(args.origin, what="origin") if args.origin else None
    root_filter = _parse_triple(args.root, what="root") if args.root else None

    local = _collect_local_state(root_filter=root_filter, origin_filter=origin_filter)

    params: list[tuple[str, str]] = []
    if args.origin:
        params.append(("origin", args.origin))
    if args.root:
        params.append(("root", args.root))
    if args.status:
        params.append(("status", args.status))
    path = "/internal/company/receipts"
    if params:
        path += "?" + urllib.parse.urlencode(params)

    receipts: list[dict[str, Any]] = []
    receipts_error: str | None = None
    try:
        status, data = _internal_request("GET", path)
        if status == 200:
            receipts = _extract_receipts(data)
        else:
            receipts_error = f"receipts endpoint returned HTTP {status}"
    except AdminConnectionError as exc:
        receipts_error = str(exc)

    if args.receipt:
        receipts = [r for r in receipts if r.get("id") == args.receipt]

    # Each bound seat's prompt check: a seat whose prompt lacks the slack-v0
    # reply command gets the whole Reply command on every reminder.
    reply_command: dict[str, Any] | None = None
    try:
        status, data = _internal_request("GET", "/reply-check")
        if status == 200 and isinstance(data, dict):
            reply_command = data.get("company") or {}
    except AdminConnectionError:
        pass

    out: dict[str, Any] = dict(local)
    out["receipts"] = receipts
    if receipts_error:
        out["receipts_error"] = receipts_error
    if reply_command is not None:
        out["reply_command"] = reply_command
    print(json.dumps(out, indent=2, sort_keys=True))
    return 0


# --- company-redrive -------------------------------------------------------

def _redrive_reason(data: Any, default: str) -> str:
    """The machine-readable reason from an error response body.

    The endpoint returns a structured ``reason`` (preferred) and/or a
    human-readable ``error``; fall back to ``default`` when neither is present.
    """
    if isinstance(data, dict):
        for key in ("reason", "error"):
            val = data.get(key)
            if isinstance(val, str) and val.strip():
                return val
    return default


def _format_unresolvable(entry: Any) -> str:
    """One readable line for a still-unbound redrive target."""
    if isinstance(entry, dict):
        who = entry.get("agent") or entry.get("session") or entry.get("target") or "?"
        detail = entry.get("reason") or entry.get("detail") or ""
        return f"{who}: {detail}" if detail else str(who)
    return str(entry)


def _warn_unresolvable_targets(unresolvable: Any) -> None:
    """Warn (to stderr) about targets a 2xx redrive could not resolve.

    Still-unbound targets are reported per-target by the endpoint alongside the
    reset it *did* apply; the redrive is a partial success, so we surface them
    clearly and leave the exit code at 0.
    """
    if not isinstance(unresolvable, list) or not unresolvable:
        return
    print(
        f"company-redrive: warning: {len(unresolvable)} target(s) still "
        "unresolvable (no current company binding); repair the binding and "
        "re-run:", file=sys.stderr)
    for entry in unresolvable:
        print(f"  - {_format_unresolvable(entry)}", file=sys.stderr)


def cmd_company_redrive(argv: list[str]) -> int:
    parser = argparse.ArgumentParser(prog="slack company-redrive")
    selector = parser.add_mutually_exclusive_group(required=True)
    selector.add_argument("--receipt", default="", help="Receipt id to redrive")
    selector.add_argument("--origin", default="", help="<team>:<channel>:<ts>")
    parser.add_argument("--target", action="append", default=[],
                        help="Restrict to this target session (repeatable)")
    parser.add_argument("--include-failed", action="store_true",
                        help="Also redrive targets whose detail begins attempts_exhausted")
    args = parser.parse_args(argv)

    body: dict[str, Any] = {
        "targets": list(args.target),
        "include_failed": bool(args.include_failed),
    }
    if args.receipt:
        body["receipt"] = args.receipt
    else:
        team, channel, ts = _parse_triple(args.origin, what="origin")
        body["origin"] = {"team_id": team, "channel_id": channel, "ts": ts}

    attempt = 0
    while True:
        status, data = _internal_request("POST", "/internal/company/redrive", body)
        if status == 200:
            print(json.dumps(data if data is not None else {}, indent=2, sort_keys=True))
            # Partial success: the reset landed, but some targets are still
            # unbound. Surface them and keep exit 0.
            _warn_unresolvable_targets(data.get("unresolvable") if isinstance(data, dict) else None)
            return 0
        if status == 404:
            target = args.receipt or args.origin
            print(
                f"company-redrive: receipt {target!r} is gone — terminal and "
                "swept past the 7-day retention horizon; nothing to redrive",
                file=sys.stderr)
            return 1
        if status == 409:
            attempt += 1
            if attempt <= _REDRIVE_MAX_RETRIES:
                _sleep(_REDRIVE_RETRY_DELAY)
                continue
            print(
                "company-redrive: the receipt's single-flight is held elsewhere "
                f"(HTTP 409) after {_REDRIVE_MAX_RETRIES} retries; try again",
                file=sys.stderr)
            return 1
        if status == 422:
            # The effective selection was empty (no eligible failed target, or
            # every selected target is still unbound) — the endpoint returns a
            # machine-readable reason instead of a success-shaped no-op.
            print(
                "company-redrive: empty effective selection — "
                f"{_redrive_reason(data, 'no eligible targets to redrive')}",
                file=sys.stderr)
            return 1
        reason = _redrive_reason(data, "")
        suffix = f": {reason}" if reason else ""
        print(f"company-redrive: unexpected HTTP {status}{suffix}", file=sys.stderr)
        return 1


# --- company-redact --------------------------------------------------------

def cmd_company_redact(argv: list[str]) -> int:
    parser = argparse.ArgumentParser(prog="slack company-redact")
    selector = parser.add_mutually_exclusive_group(required=True)
    selector.add_argument("--receipt", default="", help="Receipt id whose body to redact")
    selector.add_argument("--origin", default="", help="<team>:<channel>:<ts>")
    args = parser.parse_args(argv)

    body: dict[str, Any] = {}
    if args.receipt:
        body["receipt"] = args.receipt
    else:
        team, channel, ts = _parse_triple(args.origin, what="origin")
        body["origin"] = {"team_id": team, "channel_id": channel, "ts": ts}

    attempt = 0
    while True:
        status, data = _internal_request("POST", "/internal/company/redact", body)
        if status == 200:
            print(json.dumps(data if data is not None else {}, indent=2, sort_keys=True))
            return 0
        if status == 404:
            target = args.receipt or args.origin
            print(
                f"company-redact: receipt {target!r} is gone — terminal and "
                "swept past the 7-day retention horizon; nothing to redact",
                file=sys.stderr)
            return 1
        if status == 409:
            # Either a held single-flight or a legacy embedded receipt (no
            # separable body). The endpoint's reason distinguishes them; retry
            # only makes sense for a held claim, so surface and stop.
            reason = _redrive_reason(data, "")
            if "single-flight" in reason:
                attempt += 1
                if attempt <= _REDRIVE_MAX_RETRIES:
                    _sleep(_REDRIVE_RETRY_DELAY)
                    continue
            suffix = f": {reason}" if reason else ""
            print(f"company-redact: HTTP 409{suffix}", file=sys.stderr)
            return 1
        reason = _redrive_reason(data, "")
        suffix = f": {reason}" if reason else ""
        print(f"company-redact: unexpected HTTP {status}{suffix}", file=sys.stderr)
        return 1


# --- hand-over-thread ------------------------------------------------------

def cmd_hand_over_thread(argv: list[str]) -> int:
    parser = argparse.ArgumentParser(prog="slack hand-over-thread")
    parser.add_argument("--conversation-id", required=True, help="The channel's id (Cxxx)")
    parser.add_argument("--thread-ts", required=True,
                        help="The thread: its thread= value, or the ts of any message in it")
    parser.add_argument("--to", required=True,
                        help="Who takes the thread: an agent of the directory or, in a channel "
                             "that is no company room, a session")
    args = parser.parse_args(argv)
    session = os.environ.get("GC_SESSION_NAME", "").strip()
    if not session:
        raise AdminError("GC_SESSION_NAME is not set: the seat that leaves the thread runs this command itself")

    try:
        status, data = _internal_request("POST", "/internal/company/thread-handover", {
            "session": session,
            "city": os.environ.get("GC_CITY_NAME", "").strip(),
            "channel_id": args.conversation_id,
            "thread_ts": args.thread_ts,
            "to": args.to,
        })
    except AdminConnectionError as exc:
        return _hand_over_not_known(str(exc))
    if status == 404 and data is None:
        return _hand_over_refused("the running Slack adapter is older than this command")
    if 400 <= status < 500:
        return _hand_over_refused(_redrive_reason(data, f"HTTP {status}"))
    if status != 200:
        return _hand_over_not_known(_redrive_reason(data, f"HTTP {status}"))
    done = data if isinstance(data, dict) else {}
    # A channel that is no company room has no room: its answer names the session.
    side = "room" if done.get("room") else "to_session"
    names = {key: done.get(key) for key in ("channel_id", "thread_ts", "from", "to", side)}
    if (not all(isinstance(name, str) and name for name in names.values())
            or names["channel_id"] != args.conversation_id or names["to"] != args.to):
        return _hand_over_not_known("the adapter's answer does not name this thread and both seats")
    names["conversation_id"] = names.pop("channel_id")
    order = ("room", "conversation_id", "thread_ts", "from", "to", "to_session")
    print(json.dumps({key: names[key] for key in order if key in names}, indent=2))
    return 0


def _hand_over_refused(reason: str) -> int:
    print(f"hand-over-thread: nothing was changed: {reason}", file=sys.stderr)
    return 1


def _hand_over_not_known(reason: str) -> int:
    print(f"hand-over-thread: the outcome is not known: {reason.rstrip('.')}. Run the same command again: "
          "a hand-over that is already on record stays as it is.", file=sys.stderr)
    return 1


# --- CLI entry point -------------------------------------------------------

def cmd_inbound_redrive(argv: list[str]) -> int:
    parser = argparse.ArgumentParser(prog="slack inbound-redrive")
    parser.add_argument("--conversation-id", required=True)
    mode = parser.add_mutually_exclusive_group()
    mode.add_argument("--acknowledge", metavar="MESSAGE_TS")
    mode.add_argument("--include-older", action="store_true")
    args = parser.parse_args(argv)
    payload = {"conversation_id": args.conversation_id}
    if args.acknowledge:
        payload["acknowledge"] = args.acknowledge
    else:
        if args.include_older:
            payload["include_older"] = True
        status, data = _internal_request("POST", "/internal/inbound/redrive",
                                         {**payload, "preview": True})
        if status != 200:
            raise AdminError(f"inbound-redrive preview: HTTP {status}: {data}")
        print(json.dumps(data, sort_keys=True), flush=True)
    status, data = _internal_request("POST", "/internal/inbound/redrive",
                                     payload)
    if status != (200 if args.acknowledge else 202):
        raise AdminError(f"inbound-redrive: HTTP {status}: {data}")
    print(json.dumps(data, sort_keys=True))
    return 0


def main(argv: list[str]) -> int:
    if not argv:
        print("error: expected a subcommand "
              "(company-status | company-redrive | company-redact | hand-over-thread | inbound-redrive)",
              file=sys.stderr)
        return 2
    sub, rest = argv[0], argv[1:]
    try:
        if sub == "inbound-redrive":
            return cmd_inbound_redrive(rest)
        if sub == "company-status":
            return cmd_company_status(rest)
        if sub == "company-redrive":
            return cmd_company_redrive(rest)
        if sub == "company-redact":
            return cmd_company_redact(rest)
        if sub == "hand-over-thread":
            return cmd_hand_over_thread(rest)
        print(f"error: unknown subcommand {sub!r}", file=sys.stderr)
        return 2
    except AdminError as exc:
        print(f"error: {exc}", file=sys.stderr)
        return 1
    except outbound.OutboundError as exc:
        print(f"error: {exc}", file=sys.stderr)
        return 1


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
