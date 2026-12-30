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


def _records(verb: str) -> tuple[Any, list[str], list[tuple[str, dict[str, Any], int]]]:
    """The folder of the receipts, all names in it, and each receipt with its id and age.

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
        raise AdminError(f"{verb}: cannot read the receipts in {folder}: {exc.strerror}") from exc
    now = outbound._now()
    found = []
    for name in names:
        receipt = outbound._read_json(folder / name)
        if receipt is None and not os.path.lexists(folder / name):
            continue  # the adapter removed it meanwhile
        received = outbound._parse_rfc3339((receipt or {}).get("received_at", ""))
        if receipt is None or received is None:
            raise AdminError(f"{verb}: cannot read the receipt {folder / name}")
        found.append((receipt.get("id", name[:-5]), receipt, int((now - received).total_seconds() // 60)))
    return folder, entries, found


def _seat_names(row: dict[str, Any]) -> list[str]:
    """The names of the line that a copy is owed for, a handle with its sign."""
    names = []
    for ask in row.get("names") or []:
        name = ("@" if ask.get("handle") else "") + (ask.get("name") or ask.get("record") or "")
        if name not in names:
            names.append(name)
    return names


def _seat_selector(word: dict[str, Any]) -> str:
    """What --question takes for a word of the line, as the adapter spells it (SeatWord.selector)."""
    at = int(word.get("at") or 0)
    return f"m{-at}" if at < 0 else f"w{at}"


def _seat_words(receipt: dict[str, Any]) -> list[str]:
    """The words that gc has not placed yet. "" stands for every word of a line that an older
    adapter wrote on record: it has no places before the adapter has read the line again."""
    if receipt.get("seat_asked_all") or any(not row.get("session") for row in receipt.get("seat_rows") or []):
        return [""]
    return [_seat_selector(word) for word in receipt.get("seat_asked") or []]


_SEAT_STATES = {
    "not_posted": "not posted yet",
    "refused": "refused, tried again",
    "posted": "nobody knows whether it landed",
    "typed": "typed, not read yet",
}


def _open_lines() -> dict[str, Any]:
    """The lines on record that the adapter is not done with, oldest first."""
    folder, entries, records = _records("company-status")
    found: list[dict[str, Any]] = []
    for receipt_id, receipt, age in records:
        def add(road: str, session: str, state: str) -> None:
            found.append({"receipt": receipt_id, "road": road,
                          "session": session, "state": state, "age_minutes": age})

        if receipt.get("status") in ("received", "routing"):
            targets = [t for t in (receipt.get("targets") or {}).values() if t.get("status") == "pending"]
            for target in sorted(targets, key=lambda t: t.get("session") or ""):
                add("company", target.get("session") or "", _open_target_state(target))
            if not receipt.get("targets"):
                add("company", "", "no session chosen yet")
        for row in receipt.get("seat_rows") or []:
            if row.get("session"):
                add("named seat", row["session"], _SEAT_STATES.get(row.get("held") or "", "not posted yet"))
        for word in _seat_words(receipt):
            add("named seat", "", f"word {word or '(all)'}: {receipt.get('seat_open') or 'nobody has said yet whose the name is'}")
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


# --- seat-copies -----------------------------------------------------------

def cmd_seat_copies(argv: list[str]) -> int:
    parser = argparse.ArgumentParser(prog="slack seat-copies")
    parser.add_argument("--set-aside", action="store_true",
                        help="List the copies that were set aside, with the reason, and not the owed ones")
    parser.add_argument("--end", default="", metavar="RECEIPT", help="Set one owed copy of this receipt aside")
    parser.add_argument("--session", default="", help="With --end: the session that the copy is owed to")
    parser.add_argument("--question", default="", metavar="WORD[:SESSION]",
                        help="With --end: a word that is asked, as the listing has it. With a session behind it, "
                             "that registration alone is taken away from the word")
    args = parser.parse_args(argv)
    if args.end:
        which = {"session": args.session, "question": args.question}
        which = {field: value for field, value in which.items() if value}
        if len(which) != 1 or args.set_aside:
            parser.error("--end takes one of --session and --question")
        body = {"receipt": args.end, **which}
        status, data = _internal_request("POST", "/internal/company/seat-copy", body)
        if status != 200:
            reason = _redrive_reason(data, "")
            print(f"seat-copies: HTTP {status}{f': {reason}' if reason else ''}", file=sys.stderr)
            return 1
        print(json.dumps(data, indent=2, sort_keys=True))
        return 0
    if args.session or args.question:
        parser.error("--session and --question go with --end")

    folder, _, records = _records("seat-copies")
    copies = []
    for receipt_id, receipt, age in records:
        origin = receipt.get("origin") or {}
        line = {"receipt": receipt_id, "channel": origin.get("channel_id", ""), "ts": origin.get("ts", ""), "age_minutes": age}
        for row in receipt.get("seat_rows_done" if args.set_aside else "seat_rows") or []:
            if args.set_aside and row.get("end") != "set_aside" or not args.set_aside and not row.get("session"):
                continue
            copy = {**line, "names": _seat_names(row), "state": row.get("end") or row.get("held") or ""}
            for field in ("session", "why", "to", "detail"):
                if row.get(field):
                    copy[field] = row[field]
            if row.get("word"):
                copy["question"] = _seat_selector(row["word"])
            copies.append(copy)
        for word in [] if args.set_aside else _seat_words(receipt):
            copy = {**line, "state": "asked"}
            if word:
                copy["question"] = word
            if receipt.get("seat_open"):
                copy["detail"] = receipt["seat_open"]
            copies.append(copy)
    print(json.dumps({"folder": str(folder), "count": len(copies),
                      "copies": sorted(copies, key=lambda c: -c["age_minutes"])}, indent=2))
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
    parser.add_argument("--target", action="append", default=[], metavar="[CITY/]SESSION",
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
              "(company-status | seat-copies | company-redrive | company-redact | inbound-redrive)",
              file=sys.stderr)
        return 2
    sub, rest = argv[0], argv[1:]
    try:
        if sub == "inbound-redrive":
            return cmd_inbound_redrive(rest)
        if sub == "company-status":
            return cmd_company_status(rest)
        if sub == "seat-copies":
            return cmd_seat_copies(rest)
        if sub == "company-redrive":
            return cmd_company_redrive(rest)
        if sub == "company-redact":
            return cmd_company_redact(rest)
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
