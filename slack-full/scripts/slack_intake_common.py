"""Shared helpers for the slack pack scripts.

Mirrors the role of ``discord_intake_common`` in the upstream discord
pack but kept intentionally small for the v0 scaffold. Only the
helpers actually consumed by ``slack_chat_bind`` and
``slack_chat_reply_current`` live here.
"""

from __future__ import annotations

import http.client
import datetime
import json
import os
import pathlib
import re
import sys
import urllib.error
import urllib.parse
import urllib.request
from typing import Any


CSRF_HEADER = "X-GC-Request"
DEFAULT_GC_API = "http://127.0.0.1:8372"
_LEGACY_ADAPTER_PUBLISH = "http://127.0.0.1:8766/publish"  # legacy nohup mode (pre gc-5rz Phase A)
DEFAULT_ADAPTER_ENV = pathlib.Path.home() / ".config" / "gc-slack-adapter" / "env"
# The live env file is written shell-style (`export KEY=value`, sourced by the
# adapter's run.sh), so the prefix is not part of the key.
_ENV_ASSIGNMENT_RE = re.compile(r"(?:export[ \t]+)?([A-Za-z_][A-Za-z0-9_]*)=")
_UNQUOTED_SHELL_SYNTAX = frozenset(";&|<>(){}$`")


def _adapter_env_path() -> pathlib.Path | None:
    """Resolve the adapter env file the same way adapter/run.sh does.

    Non-empty GC_SLACK_ADAPTER_ENV is authoritative (no fallback if missing).
    Unset or empty GC_SLACK_ADAPTER_ENV falls back to
    ${XDG_CONFIG_HOME:-$HOME/.config}/gc-slack-adapter/env, or None when
    neither XDG_CONFIG_HOME nor HOME is set.
    """
    explicit = os.environ.get("GC_SLACK_ADAPTER_ENV", "")
    if explicit.strip():
        return pathlib.Path(explicit)
    xdg = os.environ.get("XDG_CONFIG_HOME", "")
    if xdg:
        return pathlib.Path(xdg) / "gc-slack-adapter" / "env"
    home = os.environ.get("HOME", "")
    if home:
        return pathlib.Path(home) / ".config" / "gc-slack-adapter" / "env"
    return None


def _parse_env_value(raw: str) -> str | None:
    """Parse one shell assignment RHS, honoring quotes and inline comments.

    Matches how bash ``source`` in ``adapter/run.sh`` reads plain env lines:
    unquoted ``#`` starts a comment only after whitespace (including directly
    after ``=`` as ``KEY= # comment``), ``#`` inside quotes or adjacent to
    unquoted text stays literal, and adjacent quoted segments concatenate.
    Returns None when the value is not one whole word on this line, or when
    bash would expand or run any of it.
    """
    out: list[str] = []
    i = 0
    n = len(raw)
    quote: str | None = None
    while i < n:
        ch = raw[i]
        if quote is None:
            if ch in (" ", "\t"):
                rest = raw[i:].lstrip(" \t")
                if not rest or rest.startswith("#"):
                    break
                return None
            if ch in ("'", '"'):
                quote = ch
                i += 1
                continue
            if ch == "\\":
                if i + 1 == n:  # the next line continues this one
                    return None
                out.append(raw[i + 1])
                i += 2
                continue
            if ch in _UNQUOTED_SHELL_SYNTAX:
                return None
            if ch == "~" and (i == 0 or raw[i - 1] == ":"):  # a home directory
                return None
            out.append(ch)
            i += 1
        elif quote == "'":
            if ch == "'":
                quote = None
            else:
                out.append(ch)
            i += 1
        else:  # quote == '"'
            if ch == '"':
                quote = None
                i += 1
            elif ch == "\\" and i + 1 < n and raw[i + 1] in ('"', "\\", "$", "`"):
                out.append(raw[i + 1])
                i += 2
            elif ch in "$`":
                return None
            else:
                out.append(ch)
                i += 1
    if quote is not None:
        return None
    return "".join(out)


def _parse_adapter_env(text: str) -> dict[str, str] | None:
    """Return the file's settings, or None when any line is not plain.

    run.sh sources the file, so one line that only bash can read (a branch, a
    function, a command) can decide whether the lines around it count at all.
    Plain is an empty line, a comment, or one ``[export] NAME=value``. The
    doctor holds the file to the same rule before it trusts an address.
    """
    settings: dict[str, str] = {}
    # Bash ends a line only at "\n"; splitlines() would also end a comment at
    # a form feed or a carriage return and read the rest as a setting.
    for raw in text.split("\n"):
        line = raw.lstrip(" \t")
        if not line or line.startswith("#"):
            continue
        assignment = _ENV_ASSIGNMENT_RE.match(line)
        if assignment is None or "\r" in line or "\0" in line:
            return None
        value = _parse_env_value(line[assignment.end():])
        if value is None:
            return None
        settings[assignment[1]] = value
    return settings


_refused_env_told = False


def _tell_refused_env(path: pathlib.Path) -> None:
    """Say once per process that the settings file was refused.

    Names the path only: a line, name or value of the file may be a secret.
    """
    global _refused_env_told
    if _refused_env_told or sys.stderr is None:  # print() would use stdout
        return
    _refused_env_told = True
    print(f"slack settings file {str(path)!r} was not used: "
          "it has a line that is not a comment or a plain NAME=value",
          file=sys.stderr)


def _maybe_load_adapter_env() -> bool:
    """Load SLACK_* keys from the adapter's env file if not in os.environ.

    The adapter's run.sh reads ${GC_SLACK_ADAPTER_ENV:-${XDG_CONFIG_HOME:-$HOME/.config}/gc-slack-adapter/env}.
    Pack commands are invoked from inside agent sessions that don't inherit
    that file, so opportunistically read it here.

    Returns False when the file was refused because it is not plain
    NAME=value lines. None of it is used then, as if it were missing, and
    one line on stderr says so.
    """
    needed = {"SLACK_WORKSPACE_ID", "SLACK_BOT_TOKEN", "SLACK_SIGNING_SECRET",
              "GC_API_BASE_URL"}
    if not needed - os.environ.keys():
        return True
    env_path = _adapter_env_path()
    if env_path is None:
        return True
    try:
        if not env_path.is_file():
            return True
        text = env_path.read_bytes().decode("utf-8")
    except (OSError, UnicodeDecodeError):
        return True
    settings = _parse_adapter_env(text)
    if settings is None:
        _tell_refused_env(env_path)
        return False
    for key, value in settings.items():
        if key not in os.environ:
            os.environ[key] = value
    return True


_maybe_load_adapter_env()


class GCAPIError(RuntimeError):
    """Raised when a gc API call fails."""


class GCAPIResponseLost(GCAPIError):
    """The request may have taken effect without a usable response."""


class GCAPITimeout(GCAPIResponseLost):
    """The deadline expired without a response confirming the outcome."""


class AdapterError(RuntimeError):
    """Raised when the local Slack adapter rejects a publish."""


class AdapterTimeout(AdapterError):
    """The adapter may have published before its response timed out."""


# --- environment / config -------------------------------------------------

def gc_api_base() -> str:
    return os.environ.get("GC_API_BASE_URL", DEFAULT_GC_API).rstrip("/")


def gc_city_name() -> str:
    name = os.environ.get("GC_CITY_NAME", "").strip()
    if not name:
        raise GCAPIError("GC_CITY_NAME is not set")
    return name


def adapter_publish_url() -> str:
    """Resolve the URL the slack adapter listens on for /publish calls.

    Order of resolution:
      1. ``SLACK_ADAPTER_PUBLISH_URL`` env override (any value, including the
         legacy ``http://127.0.0.1:8766/publish``).
      2. Proxy URL derived from ``GC_API_BASE_URL`` and ``GC_CITY_NAME``:
         ``${GC_API_BASE_URL}/v0/city/${city}/svc/slack/publish``. This is
         the gc-5rz Phase A path: the adapter is supervised as
         proxy_process and listens on a UDS, so adapter-direct TCP is gone.
         Calls to private mutation paths (/publish, /publish-file, /react,
         /identity, /handle-alias) require the ``X-GC-Request`` CSRF header
         on the proxied request — see ``_adapter_csrf_headers``.
      3. Legacy fallback (``http://127.0.0.1:8766/publish``) only when the
         derivation fails (e.g. ``GC_CITY_NAME`` unset). Lets unit-test
         scripts and ad-hoc curls that set ``SLACK_ADAPTER_PUBLISH_URL``
         keep working.
    """
    override = os.environ.get("SLACK_ADAPTER_PUBLISH_URL", "").strip()
    if override:
        return override
    try:
        return f"{gc_api_base()}/v0/city/{gc_city_name()}/svc/slack/publish"
    except GCAPIError:
        return _LEGACY_ADAPTER_PUBLISH


def _adapter_csrf_headers(extra: dict[str, str] | None = None) -> dict[str, str]:
    """Headers to send to the slack adapter via the gc /svc proxy.

    Includes the ``X-GC-Request`` CSRF token gc enforces on private
    service mutation endpoints. Harmless when the override points at a
    legacy ``127.0.0.1:8766`` adapter — that adapter ignores the header.
    """
    headers = {
        "Accept": "application/json",
        "Content-Type": "application/json",
        CSRF_HEADER: "1",
    }
    if extra:
        headers.update(extra)
    return headers


def pack_state_dir() -> pathlib.Path:
    """Per-pack state directory inside the active city.

    Falls back to the GC_CITY_PATH-rooted .gc/services/slack/data/ tree.
    """
    base = os.environ.get("GC_CITY_PATH", "").strip()
    if not base:
        raise GCAPIError("GC_CITY_PATH is not set; cannot resolve pack state")
    return pathlib.Path(base) / ".gc" / "services" / "slack" / "data"


def load_pack_config() -> dict[str, Any]:
    path = pack_state_dir() / "config.json"
    if not path.exists():
        return {"version": 1, "bindings": {}}
    try:
        return json.loads(path.read_text(encoding="utf-8"))
    except json.JSONDecodeError as exc:
        raise GCAPIError(f"corrupt pack state at {path}: {exc}") from exc


def save_pack_config(cfg: dict[str, Any]) -> None:
    path = pack_state_dir() / "config.json"
    path.parent.mkdir(parents=True, exist_ok=True)
    tmp = path.with_suffix(".json.tmp")
    tmp.write_text(json.dumps(cfg, indent=2, sort_keys=True), encoding="utf-8")
    tmp.replace(path)


# --- HTTP helpers ---------------------------------------------------------

def _request(method: str, url: str, body: dict[str, Any] | None = None,
             *, csrf: bool = True, timeout: float = 30.0) -> dict[str, Any]:
    data = None
    headers = {"Accept": "application/json"}
    if body is not None:
        data = json.dumps(body).encode("utf-8")
        headers["Content-Type"] = "application/json"
    if csrf:
        headers[CSRF_HEADER] = "1"
    req = urllib.request.Request(url, data=data, headers=headers, method=method)
    try:
        with urllib.request.urlopen(req, timeout=timeout) as resp:
            raw = resp.read()
    except urllib.error.HTTPError as exc:
        # Reading the error body is another socket read and fails the same ways
        # the main one does. An exception raised inside an except clause is not
        # offered to this statement's remaining clauses, so it would leave the
        # function uncaught -- the defect the clauses below exist to close,
        # reintroduced one level in. The status line is already in hand, so a
        # body that cannot be read costs the body and nothing else.
        try:
            detail = exc.read().decode("utf-8", errors="replace")
        except (OSError, http.client.HTTPException) as body_exc:
            detail = f"<{exc.reason}; error body unreadable: {body_exc}>"
        error = GCAPIResponseLost if 500 <= exc.code < 600 else GCAPIError
        raise error(f"{method} {url} -> {exc.code}: {detail}") from exc
    except urllib.error.URLError as exc:
        if isinstance(exc.reason, TimeoutError):
            raise GCAPITimeout(f"{method} {url} timed out after {timeout}s") from exc
        # urllib wraps failures while writing the request. A reset or a
        # broken pipe can follow a partial send. A refused connection cannot.
        if (isinstance(exc.reason, (ConnectionError, http.client.HTTPException))
                and not isinstance(exc.reason, ConnectionRefusedError)):
            raise GCAPIResponseLost(f"{method} {url} failed: {exc}") from exc
        raise GCAPIError(f"{method} {url} failed: {exc}") from exc
    except TimeoutError as exc:
        # A *wedged* gc — headers sent, body stalled — surfaces here as a
        # bare TimeoutError out of resp.read(), not as a URLError, so
        # callers whose degrade guards catch GCAPIError (best-effort
        # lookups like find_latest_inbound_thread_for_session) would crash
        # on the one outage shape they exist to survive. socket.timeout is
        # an alias of TimeoutError on the Python versions this pack runs.
        raise GCAPITimeout(f"{method} {url} timed out after {timeout}s") from exc
    except http.client.HTTPException as exc:
        # A peer that answers but breaks the protocol: a body shorter than its
        # own Content-Length (IncompleteRead), a malformed status line
        # (BadStatusLine). http.client.HTTPException descends from Exception,
        # NOT from OSError, so the clause below does not reach it, and urllib
        # only converts failures raised while SENDING the request. Without this
        # clause both escape exactly as the bare TimeoutError above did.
        raise GCAPIResponseLost(
            f"{method} {url} failed: {type(exc).__name__}: {exc}") from exc
    except OSError as exc:
        # The stall's siblings: a gc that dies mid-response sends an RST and
        # resp.read() raises ConnectionResetError, which is neither a
        # URLError nor a TimeoutError and so escapes both arms above. Keep
        # every transport failure in the one currency best-effort callers
        # degrade on. This arm must stay last: URLError and TimeoutError are
        # both OSError subclasses and would otherwise be swallowed here,
        # losing their more specific messages.
        error = GCAPIError if isinstance(exc, ConnectionRefusedError) else GCAPIResponseLost
        raise error(f"{method} {url} failed: {exc}") from exc
    if not raw:
        return {}
    try:
        return json.loads(raw)
    except (json.JSONDecodeError, UnicodeDecodeError) as exc:
        raise GCAPIResponseLost(f"{method} {url}: response is not JSON: {raw!r}") from exc


def gc_post(path: str, body: dict[str, Any]) -> dict[str, Any]:
    url = f"{gc_api_base()}/v0/city/{gc_city_name()}{path}"
    return _request("POST", url, body)


def gc_get(path: str, *, timeout: float = 30.0) -> dict[str, Any]:
    url = f"{gc_api_base()}/v0/city/{gc_city_name()}{path}"
    return _request("GET", url, csrf=False, timeout=timeout)


# --- publish --------------------------------------------------------------
#
# Two paths exist:
#
#   * publish_via_gc_outbound — POSTs to gc's /v0/city/{city}/extmsg/outbound.
#     gc resolves the binding, calls the registered adapter (Slack), records
#     transcript + delivery context, and emits ExtMsgOutbound. Peer fanout
#     to other sessions in the same conversation group fires from gc, which
#     is what makes bind-room peer-visibility work end-to-end.
#
#   * publish_via_adapter — POSTs directly to the local adapter's /publish.
#     Bypasses gc entirely. Useful for adapter-only smoke tests, but peers
#     bound to the same room never see the message because gc never observes
#     the publish. Kept for diagnostics; production replies should use the
#     gc path.

def publish_via_gc_outbound(
    *,
    session_id: str,
    scope_id: str,
    provider: str,
    account_id: str,
    conversation_id: str,
    kind: str,
    text: str,
    reply_to_message_id: str = "",
    idempotency_key: str = "",
) -> dict[str, Any]:
    """Publish through gc so peer fanout + transcript recording fire.

    Returns the raw receipt JSON from the adapter. HTTP-200 with
    `delivered: false` without a message timestamp is a real failure
    (Slack auth/channel/rate-limit rejection); callers MUST pass the result through
    :func:`interpret_publish_receipt` and fail loudly on non-delivery,
    or stamp loop-close on a silently-lost post.
    """
    body: dict[str, Any] = {
        "session_id": session_id,
        "conversation": {
            "scope_id": scope_id,
            "provider": provider,
            "account_id": account_id,
            "conversation_id": conversation_id,
            "kind": kind,
        },
        "text": text,
    }
    if reply_to_message_id:
        body["reply_to_message_id"] = reply_to_message_id
    if idempotency_key:
        body["idempotency_key"] = idempotency_key
    return gc_post("/extmsg/outbound", body)


def lookup_outbound_receipt(session_id: str, idempotency_key: str) -> dict[str, Any]:
    """Check an uncertain POST once. A missing or unreadable receipt proves nothing."""
    query = urllib.parse.urlencode({"session_id": session_id, "idempotency_key": idempotency_key})
    try:
        # The GET returns the receipt directly, unlike the POST envelope.
        receipt = gc_get(f"/extmsg/outbound/receipt?{query}", timeout=3.0)
    except GCAPIError:
        receipt = None
    if (isinstance(receipt, dict)
            and receipt.get("IdempotencyKey", idempotency_key) == idempotency_key
            and isinstance(receipt.get("Delivered"), bool)):
        return receipt
    return {"Delivered": None, "FailureKind": "unknown", "IdempotencyKey": idempotency_key}


def publish_via_adapter(
    *,
    session_id: str,
    scope_id: str,
    provider: str,
    account_id: str,
    conversation_id: str,
    kind: str,
    text: str,
    reply_to_message_id: str = "",
    idempotency_key: str = "",
) -> dict[str, Any]:
    """Publish directly to the local adapter (skips gc; peers won't see it).

    Same delivered-field contract as :func:`publish_via_gc_outbound`:
    callers MUST inspect the receipt via :func:`interpret_publish_receipt`.
    HTTP-200 alone is insufficient evidence of slack delivery.
    """
    body: dict[str, Any] = {
        "session_id": session_id,
        "conversation": {
            "scope_id": scope_id,
            "provider": provider,
            "account_id": account_id,
            "conversation_id": conversation_id,
            "kind": kind,
        },
        "text": text,
    }
    if reply_to_message_id:
        body["reply_to_message_id"] = reply_to_message_id
    if idempotency_key:
        body["idempotency_key"] = idempotency_key
    try:
        return _request("POST", adapter_publish_url(), body)
    except GCAPITimeout as exc:
        raise AdapterTimeout(str(exc)) from exc
    except GCAPIError as exc:
        raise AdapterError(str(exc)) from exc


def _publish_receipt(result: Any) -> dict[str, Any]:
    """Unwrap adapter and both gc receipt shapes without reading transcript IDs."""
    if not isinstance(result, dict):
        return {}
    if "delivered" in result or "message_id" in result:
        return result
    for key in ("Receipt", "receipt"):
        if isinstance(result.get(key), dict):
            return result[key]
    return {}


def has_publish_receipt(result: Any) -> bool:
    """Distinguish an explicit pending receipt from a missing or corrupt one."""
    receipt = _publish_receipt(result)
    message_id = receipt.get("MessageID") or receipt.get("message_id")
    if isinstance(message_id, str) and message_id.strip():
        return True
    for key in ("Delivered", "delivered"):
        if key in receipt:
            return receipt[key] is None or isinstance(receipt[key], bool)
    return False


def interpret_publish_receipt(result: Any) -> tuple[bool | None, str]:
    """Return acceptance and publish failure for adapter or gc receipt JSON.

    A message timestamp proves Slack accepted the post, including legacy
    receipts that incorrectly reported a readback miss as delivered=false.
    An explicit null means gc cannot yet confirm delivery or refusal.
    Unrecognized shapes without acceptance evidence still fail closed.
    """
    if not isinstance(result, dict):
        return False, "non_dict_response"
    receipt = _publish_receipt(result)
    message_id = receipt.get("MessageID") or receipt.get("message_id")
    if isinstance(message_id, str) and message_id.strip():
        return True, ""
    for delivered_key, failure_key in (("Delivered", "FailureKind"), ("delivered", "failure_kind")):
        if delivered_key in receipt:
            if receipt[delivered_key] is None:
                return None, "unknown"
            delivered = bool(receipt[delivered_key])
            return delivered, str(receipt.get(failure_key, "")) if not delivered else ""
    return False, "schema_mismatch"


def publish_receipt_exit_code(result: Any) -> int:
    """Report readback uncertainty on stderr without inducing a duplicate post."""
    delivered, failure_kind = interpret_publish_receipt(result)
    if delivered is None:
        print("slack publish delivery unknown: read the thread, do not resend", file=sys.stderr)
        return 1
    if not delivered:
        print(f"slack publish failed: delivered=false failure_kind={failure_kind or 'unknown'}",
              file=sys.stderr)
        return 1
    receipt = _publish_receipt(result)
    metadata = receipt.get("Metadata") or receipt.get("metadata") or {}
    readback = metadata.get("readback", "") if isinstance(metadata, dict) else ""
    reported_delivered = receipt.get("Delivered", receipt.get("delivered", False))
    if (readback and readback != "confirmed") or not reported_delivered:
        message_id = receipt.get("MessageID") or receipt.get("message_id") or ""
        print(f"slack publish accepted: message_id={message_id}; readback unconfirmed "
              f"({readback or 'legacy receipt'}); do not repost", file=sys.stderr)
    return 0


def summarize_publish_receipt(
    result: Any,
    *,
    conversation_id: str = "",
    thread_ts: str = "",
    idempotency_key: str = "",
) -> dict[str, Any]:
    """Terse send receipt (gp-9e7 item 4): the caller-facing summary.

    Every send/reply/publish used to echo the FULL result envelope —
    including gc's transcript entry with the entire outbound message
    text — back into the sender's context, doubling the token cost of
    every outbound message. The default receipt is now just the fields
    a sender can act on: the delivered flag, the provider message id
    (or file id for uploads), the conversation id, and the thread ts
    when the send was threaded. Receipt metadata preserves readback and
    storage diagnostics. Failures additionally carry
    failure_kind and the receipt's error message so a delivered=false
    stays diagnosable without --verbose.

    Handles the same three receipt shapes as
    :func:`interpret_publish_receipt` (adapter-direct lowercase,
    gc-wrapped capitalized, gc-wrapped lowercase). Pending sends retain
    their null delivery flag and idempotency key. Unrecognized shapes
    surface as delivered=false / failure_kind=schema_mismatch, exactly
    like the interpreter.
    """
    delivered, failure_kind = interpret_publish_receipt(result)
    receipt = _publish_receipt(result)
    summary: dict[str, Any] = {
        "delivered": delivered,
        "conversation_id": conversation_id,
    }
    if thread_ts:
        # The anchor a threaded send used, so a reply that landed in an
        # unexpected thread is traceable from the receipt (upstream #293
        # reports it on the full envelope; the terse receipt keeps it).
        summary["reply_to_message_id"] = thread_ts
    message_id = receipt.get("MessageID") or receipt.get("message_id") or ""
    if message_id:
        summary["message_id"] = str(message_id)
    file_id = receipt.get("FileID") or receipt.get("file_id") or ""
    if file_id:
        summary["file_id"] = str(file_id)
    if thread_ts:
        summary["thread_ts"] = thread_ts
    metadata = receipt.get("Metadata") or receipt.get("metadata")
    if isinstance(metadata, dict) and metadata:
        summary["metadata"] = metadata
    if delivered is None:
        summary["idempotency_key"] = (
            receipt.get("IdempotencyKey") or receipt.get("idempotency_key") or idempotency_key
        )
    if not delivered:
        if failure_kind:
            summary["failure_kind"] = failure_kind
        error = (receipt.get("FailureMessage") or receipt.get("failure_message")
                 or receipt.get("Error") or receipt.get("error") or "")
        if error:
            summary["error"] = str(error)
    return summary


def format_own_app_fallback_notice(result: Any, *, conversation_id: str = "") -> str:
    """Plain one-sentence stderr notice when a seat's own-app post fell back."""
    delivered, _ = interpret_publish_receipt(result)
    if delivered is not True:
        return ""
    receipt = _publish_receipt(result)
    metadata = receipt.get("Metadata") or receipt.get("metadata")
    if not isinstance(metadata, dict):
        return ""
    own_app_err = str(metadata.get("own_app") or "").strip()
    if not own_app_err or str(metadata.get("posted_as") or "").strip() != "switchboard":
        return ""
    agent = (
        str(metadata.get("own_app_agent") or "").strip()
        or os.environ.get("GC_SESSION_NAME", "").strip()
        or "this seat"
    )
    conv = receipt.get("Conversation") or receipt.get("conversation") or {}
    chan = conversation_id or (
        str(conv.get("ConversationID") or conv.get("conversation_id") or "")
        if isinstance(conv, dict) else ""
    )
    if own_app_err == "session_lookup_failed":
        return ("posted on the mayor's app: gc did not say in time which session this is, "
                "so if it has an app of its own, that app was not used (session_lookup_failed)")
    if own_app_err in ("not_in_channel", "channel_not_found"):
        where = f" of {chan}" if chan else ""
        return f"posted on the mayor's app: {agent}'s own app is not a member{where}"
    if own_app_err == "missing_scope":
        return f"posted on the mayor's app: {agent}'s own app lacks the required Slack scope (missing_scope)"
    where = f" to {chan}" if chan else ""
    return f"posted on the mayor's app: {agent}'s own app could not post{where} ({own_app_err})"


def emit_own_app_fallback_notice(result: Any, *, conversation_id: str = "") -> None:
    """Print the own-app fallback notice to stderr when applicable."""
    notice = format_own_app_fallback_notice(result, conversation_id=conversation_id)
    if notice:
        print(notice, file=sys.stderr)


def summarize_company_post_report(report: Any) -> dict[str, Any]:
    """Terse send receipt for the company-turn reply path (gp-9e7 item 4
    fix round 4a).

    The company path used to print its raw ``{status, kind, posted_ts,
    ...}`` report unconditionally — identical with and without
    ``--verbose``, and carrying neither ``delivered`` nor
    ``conversation_id``. This normalizes it onto the same terse contract
    as :func:`summarize_publish_receipt`: the delivered flag, the
    provider message id, the conversation id, and the thread ts when
    threaded. A ``parked`` report (transient post failure held by a
    durable intent) surfaces as ``delivered: false`` with
    ``failure_kind: "parked"`` and the report's recovery note as
    ``error`` — parked is "not confirmed delivered", and hiding that
    behind a success shape would misreport the send. Unknown shapes
    fail closed exactly like the interpreter.
    """
    if not isinstance(report, dict):
        return {"delivered": False, "conversation_id": "",
                "failure_kind": "schema_mismatch"}
    status = str(report.get("status", ""))
    delivered = status == "posted"
    summary: dict[str, Any] = {
        "delivered": delivered,
        "conversation_id": str(report.get("channel_id", "")),
    }
    posted_ts = report.get("posted_ts") or ""
    if posted_ts:
        summary["message_id"] = str(posted_ts)
    thread_ts = report.get("thread_ts") or ""
    if thread_ts:
        summary["thread_ts"] = str(thread_ts)
    if not delivered:
        summary["failure_kind"] = status or "schema_mismatch"
        note = report.get("note") or ""
        if note:
            summary["error"] = str(note)
    return summary


# --- session resolution ---------------------------------------------------

def current_session_id() -> str:
    """Best-effort session-id lookup from the calling environment.

    Pack commands are typically invoked from inside a session's tmux
    pane, where gc sets GC_SESSION_ID. Fall back to GC_SESSION_NAME +
    a gc API resolve if needed.
    """
    sid = os.environ.get("GC_SESSION_ID", "").strip()
    if sid:
        return sid
    name = os.environ.get("GC_SESSION_NAME", "").strip()
    if not name:
        raise GCAPIError(
            "neither GC_SESSION_ID nor GC_SESSION_NAME set; pass --session explicitly")
    # Resolve via list (good enough for v0).
    res = gc_get("/sessions")
    for entry in res.get("items", []):
        if entry.get("alias") == name or entry.get("session_name") == name:
            sid = entry.get("id", "")
            if sid:
                return sid
    raise GCAPIError(f"could not resolve session id for name {name!r}")


def session_identity_candidates(session_id: str) -> set[str]:
    """Every identifier an extmsg.inbound event may carry for this session.

    Bindings are registered with whatever identifier the operator passed
    to ``gc slack bind`` — for named sessions that is usually the session
    NAME, and gc stamps the bound identifier into the inbound event's
    ``target_session`` verbatim. The calling environment, meanwhile,
    knows the session by its ID (GC_SESSION_ID). Matching on the id
    alone therefore misses every extmsg-routed inbound for a
    name-bound session (hw-94w5k finding #2: `gc slack react` bailing
    with "no recent inbound transcript entry" right after an inbound
    landed). The candidate set is the id plus GC_SESSION_NAME plus the
    alias/session_name gc reports for the id.

    Best-effort: the /sessions resolve failing (gc down, restricted
    token) degrades to the env-derived candidates rather than raising —
    the caller's lookup then behaves exactly as before this fix.

    GC_SESSION_NAME names the CURRENT process's session, so it only
    joins the set when session_id is that session (id or name match) —
    an explicit ``--session <other>`` must never inherit the ambient
    name, or a newer inbound for the current session would win the
    scan and misroute the reply/reaction to the wrong conversation.
    """
    candidates = {session_id}
    env_name = os.environ.get("GC_SESSION_NAME", "").strip()
    env_id = os.environ.get("GC_SESSION_ID", "").strip()
    if env_name and session_id in (env_id, env_name):
        candidates.add(env_name)
    try:
        res = gc_get("/sessions")
    except GCAPIError:
        return candidates
    for entry in res.get("items", []):
        if entry.get("id") != session_id:
            continue
        for key in ("alias", "session_name"):
            value = (entry.get(key) or "").strip()
            if value:
                candidates.add(value)
        break
    return candidates


# --- inbound-event lookup -------------------------------------------------

# Windows tried in order when scanning for a session's latest inbound.
# The events endpoint returns oldest-first with no descending order, and
# `limit` keeps the OLDEST slice of the window — so a wide window on a
# busy city truncates away exactly the newest events we want. Starting
# narrow makes each scan a newest-slice view: the common case (reply
# soon after an inbound) resolves in the first cheap query, and the
# wider fallbacks cover sessions whose latest inbound predates the
# narrow window (e.g. an agent idle overnight) without paying the
# truncation risk up front.
_INBOUND_SCAN_WINDOWS = ("10m", "2h", "48h")

# Reaction notifications (gp-by3; keep in sync with
# reactionActorPrefix in adapter/reaction_events.go): a forwarded human
# reaction is a signal, not a message — anchoring reply-current on one
# would thread replies at a ts that is no postable message at all.
_REACTION_ACTOR_PREFIX = "reaction: "

_SYNTHETIC_ACTOR_PREFIXES = (_REACTION_ACTOR_PREFIX,)


def _is_synthetic_context_event(event: dict[str, Any]) -> bool:
    actor = (event.get("payload") or {}).get("actor") or ""
    return isinstance(actor, str) and actor.startswith(_SYNTHETIC_ACTOR_PREFIXES)


def _is_synthetic_context_entry(entry: dict[str, Any]) -> bool:
    actor = entry.get("Actor") or entry.get("actor") or {}
    if not isinstance(actor, dict):
        return False
    name = actor.get("display_name") or actor.get("DisplayName") or ""
    return isinstance(name, str) and name.startswith(_SYNTHETIC_ACTOR_PREFIXES)


def find_latest_inbound_for_session(session_id: str) -> dict[str, Any] | None:
    """Find the most recent inbound delivered to session_id.

    Two sources, newest wins:

    1. gc's ``extmsg.inbound`` events — ``target_session`` is matched
       against every identifier the session is known by (id,
       GC_SESSION_NAME, gc-reported alias/session_name — see
       session_identity_candidates): name-bound sessions produce events
       carrying the NAME, not the id (hw-94w5k finding #2).
    2. the adapter's mention-only delivery log (jg-vobf70) — a session
       bound to a room with ``--mentions-only`` is not a gc member, so
       gc emits no event for it; the adapter records the injections it
       made and serves them on ``GET /mention-only/deliveries``. Those
       are surfaced here as event-shaped dicts with
       ``payload.mention_only == True`` (plus ``message_id`` /
       ``thread_ts``, which gc events do not carry).

    Returns the parsed (or synthesized) event dict, or None when neither
    source has anything.
    """
    gc_event = _scan_gc_inbound_events(session_id)
    mo_event = _latest_mention_only_event(session_id)
    if gc_event is None:
        return mo_event
    if mo_event is None or (mo_event.get("payload") or {}).get("provisional"):
        # A provisional record never outranks an inbound gc delivered.
        return gc_event
    gc_time = _event_time(gc_event)
    mo_time = _event_time(mo_event)
    if gc_time is not None and mo_time is not None and mo_time > gc_time:
        return mo_event
    return gc_event


def _scan_gc_inbound_events(session_id: str) -> dict[str, Any] | None:
    """gc-events half of find_latest_inbound_for_session."""
    events = _gc_inbound_events(session_id, _INBOUND_SCAN_WINDOWS)
    return events[-1] if events else None  # in chronological order


def _gc_inbound_events(session_id: str, windows: tuple[str, ...]) -> list[dict[str, Any]]:
    """The session's inbound events of the first window that has any, oldest first.

    Queries the gc events stream (HTTP, not SSE — single shot snapshot)
    over escalating `since` windows (see _INBOUND_SCAN_WINDOWS).

    Without the time bound, `gc slack reply-current --thread-current`
    bails with 'no inbound event...' on busy cities (oldest-first +
    limit returns only ancient history) and the agent falls back to a
    non-threaded publish-to-channel. limit=500 is a defensive cap; when
    the server reports more matching events than it returned
    (total > items), the scan was incomplete and a warning is emitted
    so truncation is never silent.
    """
    identities = session_identity_candidates(session_id)
    for window in windows:
        url = (
            f"{gc_api_base()}/v0/city/{gc_city_name()}/events"
            f"?type=extmsg.inbound&since={window}&limit=500"
        )
        res = _request("GET", url, csrf=False)
        raw = res.get("items", [])
        total = res.get("total", len(raw))
        if total > len(raw):
            print(
                f"warning: inbound event scan ({window} window) truncated to "
                f"{len(raw)}/{total} oldest events; the latest inbound may be missed",
                file=sys.stderr,
            )
        matches = [
            e
            for e in raw
            if (e.get("payload") or {}).get("target_session") in identities
            and not _is_synthetic_context_event(e)
        ]
        if matches:
            return matches
    return []


def _event_time(event: dict[str, Any]) -> datetime.datetime | None:
    """Parse an event's timestamp (gc ``ts`` / adapter ``received_at``)."""
    raw = event.get("ts") or event.get("emitted_at") or event.get("created_at") or ""
    if not isinstance(raw, str) or not raw:
        return None
    text = raw.strip()
    if text.endswith("Z"):
        text = text[:-1] + "+00:00"
    # Go's RFC3339Nano may carry more than 6 fractional digits, which
    # fromisoformat rejects; clip to microseconds.
    m = re.match(r"^(.*T\d\d:\d\d:\d\d)\.(\d+)(.*)$", text)
    if m and len(m.group(2)) > 6:
        text = f"{m.group(1)}.{m.group(2)[:6]}{m.group(3)}"
    try:
        parsed = datetime.datetime.fromisoformat(text)
    except ValueError:
        return None
    if parsed.tzinfo is None:
        parsed = parsed.replace(tzinfo=datetime.timezone.utc)
    return parsed


# --- mention-only room bindings (jg-vobf70) ------------------------------------
#
# `gc slack bind-room C session --mentions-only` registers the session with
# the adapter instead of gc: the adapter injects a reminder into the session
# only when a message @mentions the bot user, addresses the session's
# handle, or replies in a thread the session posted in. gc never sees the
# session as a member, so the helpers below give the reply tooling
# (reply-current --thread-current, react, upload --thread-current) a second
# source for "the latest inbound this session received".


def _adapter_endpoint(path: str) -> str:
    """Absolute URL of an adapter endpoint next to /publish."""
    base = adapter_publish_url()
    root = base.rsplit("/", 1)[0] if base.endswith("/publish") else base.rstrip("/")
    return root + path


def _adapter_json(method: str, path: str, body: dict[str, Any] | None = None) -> dict[str, Any]:
    """Call an adapter endpoint through the gc /svc proxy (CSRF header on).

    Routed through :func:`_request` like :func:`publish_via_adapter`, so
    transport failures surface as :class:`AdapterError`.
    """
    url = _adapter_endpoint(path)
    try:
        res = _request(method, url, body, csrf=True, timeout=10.0)
    except GCAPIError as exc:
        raise AdapterError(str(exc)) from exc
    return res if isinstance(res, dict) else {}


def register_mention_only_via_adapter(
    *,
    channel_id: str,
    session_id: str,
    session_name: str = "",
    handle: str = "",
    aliases: list[str] | None = None,
) -> dict[str, Any]:
    """Register (channel, session) as a mention-only binding: POST /mention-only.

    ``aliases`` are the session's further gc identifiers (its session_name
    when ``session_name`` carries a distinct alias); the adapter matches
    company membership and own-thread posts under any of them.
    """
    body: dict[str, Any] = {
        "channel_id": channel_id,
        "session_id": session_id,
        "session_name": session_name,
        "handle": handle,
    }
    if aliases:
        body["aliases"] = aliases
    return _adapter_json("POST", "/mention-only", body)


def remove_mention_only_via_adapter(*, channel_id: str, session_id: str) -> dict[str, Any]:
    """Remove a mention-only binding: DELETE /mention-only. Idempotent."""
    qs = urllib.parse.urlencode({"channel_id": channel_id, "session_id": session_id})
    return _adapter_json("DELETE", "/mention-only?" + qs)


def list_mention_only_via_adapter(channel_id: str = "") -> dict[str, list[dict[str, Any]]]:
    """Return the adapter's mention-only registry: {channel_id: [binding, ...]}."""
    path = "/mention-only"
    if channel_id:
        path += "?" + urllib.parse.urlencode({"channel_id": channel_id})
    res = _adapter_json("GET", path)
    channels = res.get("channels") if isinstance(res, dict) else None
    return channels if isinstance(channels, dict) else {}


def session_is_mention_only_in(session_id: str, channel_id: str) -> bool:
    """True when the adapter lists session_id (by id or name) as a
    mention-only participant of channel_id. Best-effort: an unreachable
    or pre-feature adapter reports False."""
    if not session_id or not channel_id:
        return False
    try:
        bindings = list_mention_only_via_adapter(channel_id).get(channel_id) or []
    except (AdapterError, GCAPIError, OSError, ValueError):
        return False
    identities = {session_id}
    try:
        identities |= session_identity_candidates(session_id)
    except GCAPIError:
        pass
    for b in bindings:
        if not isinstance(b, dict):
            continue
        if b.get("session_id") in identities or b.get("session_name") in identities:
            return True
        # The binding's further gc identifiers (codex r8 P2): a caller
        # naming the session by one of them must get the adapter route too.
        if any(a in identities for a in (b.get("aliases") or []) if isinstance(a, str)):
            return True
    return False


def mention_only_deliveries_via_adapter(session_id: str, *, strict: bool = False) -> list[dict[str, Any]]:
    """Recent mention-only injections for session_id, newest first.

    Queried under every identifier the session is known by (id,
    GC_SESSION_NAME, gc-reported alias/session_name — the same candidate
    set the gc-event scan uses): a binding made before the session was
    listed in ``/sessions`` is keyed by its NAME, while the running
    session asks by id (codex r3 P2). Results are merged, de-duplicated
    by (channel, ts), newest first.

    Best-effort: any transport/shape problem yields [] — the caller's
    gc-side lookup is unaffected. Records missing the fields the reply
    tooling anchors on (channel_id, ts) are dropped. ``strict`` raises instead,
    unless the adapter has no such route (404).
    """
    if not session_id:
        return []
    identities = {session_id}
    try:
        identities |= session_identity_candidates(session_id)
    except GCAPIError:
        pass
    merged: dict[tuple[str, str], dict[str, Any]] = {}
    for ident in sorted(identities):
        qs = urllib.parse.urlencode({"session_id": ident})
        try:
            res = _adapter_json("GET", "/mention-only/deliveries?" + qs)
        except (AdapterError, GCAPIError, OSError, ValueError) as exc:
            if strict and "-> 404" not in str(exc):
                raise GCAPIError(str(exc)) from exc
            continue
        items = res.get("items") if isinstance(res, dict) else None
        for item in items or []:
            if not isinstance(item, dict):
                continue
            if not isinstance(item.get("channel_id"), str) or not isinstance(item.get("ts"), str):
                continue
            if not item["channel_id"] or not item["ts"]:
                continue
            merged.setdefault((item["channel_id"], item["ts"]), item)
    out = list(merged.values())
    out.sort(key=_mention_only_delivery_order, reverse=True)
    return out


def _mention_only_heard_at(d: dict[str, Any]) -> str:
    """When the delivery was last tried or reached the session. gc can refuse the
    first tries, long after the line came from Slack (received_at, the only time
    a record of an older adapter has)."""
    return d.get("posted_at") or d.get("received_at") or ""


def _mention_only_delivery_order(d: dict[str, Any]) -> tuple[datetime.datetime, str]:
    # Whole seconds, the precision mention_only_delivery_supersedes compares
    # at: within one second the time is the order the adapter's lane
    # goroutines started in, so the Slack ts — the messages' own order —
    # breaks the tie (citadel read r4 NOTE 6).
    heard = _event_time({"ts": _mention_only_heard_at(d)})
    if heard is not None:
        heard = heard.replace(microsecond=0)
    return (heard or datetime.datetime.min.replace(tzinfo=datetime.timezone.utc), d.get("ts") or "")


def _mention_only_event(delivery: dict[str, Any], session_id: str) -> dict[str, Any]:
    """Render an adapter delivery record as an extmsg.inbound-shaped event."""
    return {
        "type": "extmsg.inbound",
        "ts": _mention_only_heard_at(delivery),
        "subject": session_id,
        "payload": {
            "provider": "slack",
            "conversation_id": delivery["channel_id"],
            "target_session": session_id,
            "actor": "",
            "mention_only": True,
            "message_id": delivery["ts"],
            "thread_ts": delivery.get("thread_ts") or "",
            "reason": delivery.get("reason") or "",
            "provisional": bool(delivery.get("provisional")),
        },
    }


def select_mention_only_delivery(deliveries: list[dict[str, Any]]) -> dict[str, Any] | None:
    """THE mention-only record the latest-inbound tooling resolves.

    One selection for every reader (reply-current, react, upload
    --thread-current) so the destination and the company-pointer guard can
    never look at different records (citadel gate r6 MAJOR: the upload
    guard read the newest record of the room, provisional included, while
    the destination was the newest CONFIRMED one).

    Newest first (sorted here, so no caller's order matters). A provisional record is an injection gc has
    not concluded yet (it waits for the session's next idle boundary): the
    session may still be answering something else, so it never outranks a
    confirmed record. It is returned only when the session has no confirmed
    record at all — the mark outlives gc's delivery by the event-stream
    latency, and a first-ever delivery answered inside that window would
    otherwise resolve to nothing (citadel read r3 MINOR 2). Callers still
    rank it below any gc inbound or company pointer
    (mention_only_delivery_supersedes). An explicit ts resolves any record
    (mention_only_delivery_by_ts).
    """
    ordered = sorted(deliveries, key=_mention_only_delivery_order, reverse=True)
    for d in ordered:
        if not d.get("provisional"):
            return d
    return ordered[0] if ordered else None


def mention_only_delivery_supersedes(delivery: dict[str, Any] | None, pointer_delivered_at: str) -> bool:
    """True when delivery — the record select_mention_only_delivery chose —
    is the turn being answered rather than the company pointer stamped
    pointer_delivered_at.

    Only a CONFIRMED delivery STRICTLY newer than the pointer wins. The
    adapter stamps company pointers at whole-second RFC3339 while a
    mention-only record keeps fractional seconds (codex r4 P1), so the
    two are compared at the shared precision: same-second is a tie, and ties
    — like unparseable timestamps and provisional records — keep the company
    surface (never auto-route a private reply into a public room). Between two
    rooms of the last 4 hours nothing is compared: refuse_to_guess.
    """
    if not delivery or delivery.get("provisional"):
        return False
    pointer_time = _event_time({"ts": pointer_delivered_at or ""})
    delivery_time = _event_time({"ts": _mention_only_heard_at(delivery)})
    if pointer_time is None or delivery_time is None:
        return False
    return delivery_time.replace(microsecond=0) > pointer_time.replace(microsecond=0)


def _latest_mention_only_event(session_id: str) -> dict[str, Any] | None:
    d = select_mention_only_delivery(mention_only_deliveries_via_adapter(session_id))
    return _mention_only_event(d, session_id) if d else None


def _mention_only_conversation(conversation_id: str) -> dict[str, str]:
    return {
        "scope_id": gc_city_name(),
        "provider": "slack",
        "account_id": os.environ.get("SLACK_WORKSPACE_ID", "").strip(),
        "conversation_id": conversation_id,
        "kind": "room",
        # Marker for callers: this conversation reached the session
        # through the adapter's mention-only lane, so the session holds
        # no gc binding for it and must publish via the adapter.
        "mention_only": "1",
    }


def mention_only_delivery_by_ts(
    session_id: str, conversation_id: str, ts: str
) -> tuple[str, dict[str, str]] | None:
    """Thread anchor of a specific mention-only delivery, by its Slack ts.

    The mention-only counterpart of :func:`find_inbound_thread_by_ts`:
    returns (thread_root, conversation_dict) — thread_root "" for a
    top-level message — or None when the adapter has no such delivery
    for the session.
    """
    ts = (ts or "").strip()
    if not ts or not conversation_id:
        return None
    for d in mention_only_deliveries_via_adapter(session_id):
        if d.get("channel_id") == conversation_id and d.get("ts") == ts:
            return (d.get("thread_ts") or "").strip(), _mention_only_conversation(conversation_id)
    return None


def mention_only_registry_path() -> pathlib.Path | None:
    """On-disk mention-only registry the adapter writes (read-only here).

    Mirrors the adapter's default: ``SLACK_MENTION_ONLY_BINDINGS_FILE`` or
    ``<GC_CITY_PATH>/.gc/slack/mention_only_bindings.json``. None when
    neither can be derived.
    """
    override = os.environ.get("SLACK_MENTION_ONLY_BINDINGS_FILE", "").strip()
    if override:
        return pathlib.Path(override)
    city_path = os.environ.get("GC_CITY_PATH", "").strip()
    if not city_path:
        return None
    return pathlib.Path(city_path) / ".gc" / "slack" / "mention_only_bindings.json"


def load_mention_only_registry_file() -> dict[str, list[dict[str, Any]]]:
    """Parse the adapter's mention-only registry file: {channel: [binding]}.

    Best-effort — a missing or unreadable file reads as empty.
    """
    path = mention_only_registry_path()
    if path is None or not path.exists():
        return {}
    try:
        data = json.loads(path.read_text(encoding="utf-8"))
    except (OSError, json.JSONDecodeError):
        return {}
    channels = data.get("channels") if isinstance(data, dict) else None
    if not isinstance(channels, dict):
        return {}
    out: dict[str, list[dict[str, Any]]] = {}
    for cid, entries in channels.items():
        if isinstance(entries, list):
            out[cid] = [e for e in entries if isinstance(e, dict)]
    return out


def find_latest_inbound_message_id_for_session(
    session_id: str,
) -> tuple[str, dict[str, str]] | None:
    """Find the latest inbound in the conversation this session last heard from.

    Returns (provider_message_id, conversation_dict) on hit, or None if no
    inbound has reached this session yet. Thin wrapper over
    find_latest_inbound_thread_for_session for callers that only need the
    message id (react anchoring, which attaches to a specific message and
    so wants the inbound's own ts rather than its thread root). Inherits
    that function's anchor caveat.
    """
    match = find_latest_inbound_thread_for_session(session_id)
    if match is None:
        return None
    mid, _thread_root, conv = match
    return mid, conv


def find_latest_inbound_thread_for_session(
    session_id: str,
) -> tuple[str, str, dict[str, str]] | None:
    """Find the latest inbound in the conversation this session last heard from.

    Returns (provider_message_id, thread_root, conversation_dict) on hit,
    or None if no inbound has reached this session yet. thread_root is the
    entry's ReplyToMessageID — the Slack thread_ts the adapter stamps on a
    thread-reply inbound — or "" when the inbound was a plain channel/DM
    message (gp-i62).

    The lookup chain:
      1. Find the latest extmsg.inbound event targeting this session.
      2. Read its conversation_id from the event payload.
      3. Query the transcript for that conversation newest-first
         (order=desc, gascity#3128), take the first entry whose
         Kind=="inbound", and return its ProviderMessageID +
         ReplyToMessageID.

    Anchor caveat, deliberate: step 3 resolves the newest inbound of the
    *conversation*, which is not necessarily the message that woke this
    session. Every message in a bound room routes to the bound session and
    is transcribed, so in a busy shared channel a threaded message that
    lands between the one being answered and the reply becomes the anchor,
    and the reply joins that newer thread. Binding the pick to a single
    message would need an identity the wire does not carry: the
    extmsg.inbound payload is {provider, conversation_id, actor,
    target_session, target_agent} with no message id — that field lives in
    the transcript, the canonical source (see engdocs/architecture/
    api-control-plane.md for the typed-wire rationale), which is why this
    is two queries — and nothing hands the command the inbound it is
    answering. Callers that must anchor exactly pass an explicit ts;
    reply-current exposes that as --reply-to and documents the limitation
    in commands/reply-current/help.md.

    The transcript query MUST be newest-first: the endpoint's oldest-first
    default with a bounded limit hides the most recent inbound on busy
    conversations, threading the reply under a stale message.
    """
    event = find_latest_inbound_for_session(session_id)
    if event is None:
        return None
    payload = event.get("payload") or {}
    conv_id = (payload.get("conversation_id") or "").strip()
    provider = (payload.get("provider") or "").strip()
    if not conv_id or not provider:
        return None
    if payload.get("mention_only"):
        # Mention-only deliveries have no gc transcript entry of their
        # own (the session is not a gc member of the room); the adapter
        # record carries the anchor directly (jg-vobf70).
        mid = (payload.get("message_id") or "").strip()
        if not mid:
            return None
        return mid, (payload.get("thread_ts") or "").strip(), _mention_only_conversation(conv_id)
    return _newest_inbound(conv_id, provider)


def _newest_inbound(conv_id: str, provider: str) -> tuple[str, str, dict[str, str]] | None:
    """The transcript half of find_latest_inbound_thread_for_session."""
    # items are newest-first (order=desc): the first inbound is the latest.
    # Peer posts are ordinary inbounds. Only synthetic notifications are
    # skipped: their event timestamps do not identify postable messages.
    for entry in _transcript_items_desc(conv_id, provider):
        if _is_synthetic_context_entry(entry):
            continue
        if (entry.get("Kind") or entry.get("kind")) == "inbound":
            mid = (entry.get("ProviderMessageID") or entry.get("provider_message_id") or "").strip()
            if mid:
                thread_root = (
                    entry.get("ReplyToMessageID") or entry.get("reply_to_message_id") or ""
                ).strip()
                return mid, thread_root, _normalize_entry_conversation(entry, provider, conv_id)
    return None


# --- a command that names no room (gp-0c48l) ----------------------------------

# Such a command acts only when every line of this time came from one room. The
# latest line is no answer: a line can be taken behind a running turn, or refused
# and tried again, and the session answers another one meanwhile. A session can
# work for a long time on one line, so the time is longer than an answer takes.
ONE_ROOM_WINDOW = datetime.timedelta(hours=4)
_REFUSAL_NAMES = 3


def rooms_heard(session_id: str) -> list[dict[str, Any]]:
    """The Slack rooms and direct messages whose lines reached the session, or
    were tried, in the last 4 hours.

    Newest first, each with its newest line: ``channel_id``, ``at``, ``ts``,
    ``thread_ts``, ``turn_ref`` and ``lane`` (mention-only). A gc event names no
    message, so ``ts`` is "" there. Raises :class:`SystemExit` when gc or the
    adapter cannot be asked.
    """
    now = datetime.datetime.now(datetime.timezone.utc)
    try:
        lines = [_heard(_event_time({"ts": _mention_only_heard_at(d)}) or now, d["channel_id"], d["ts"],
                        d.get("thread_ts") or "", lane=True, reached=not d.get("provisional"))
                 for d in mention_only_deliveries_via_adapter(session_id, strict=True)]
        lines += _company_lines(session_identity_candidates(session_id), now)
        for window in ("30m", "4h", "48h"):  # a cut-off scan lacks the newest lines, a short one has them
            if window == "48h" and any(line["reached"] and line["at"] >= now - ONE_ROOM_WINDOW for line in lines):
                break
            lines += [_heard(_event_time(event) or now, event["payload"]["conversation_id"])
                      for event in _gc_inbound_events(session_id, (window,))
                      if event["payload"].get("conversation_id")
                      and event["payload"].get("provider", "slack") == "slack"]
    except GCAPIError as exc:
        raise SystemExit(f"cannot tell which rooms this session heard ({exc}); nothing was sent, name the room") from exc
    return _one_per_room(lines, now)


def company_rooms_heard(session_name: str) -> list[dict[str, Any]]:
    """rooms_heard for a command that acts on company turns only."""
    now = datetime.datetime.now(datetime.timezone.utc)
    return _one_per_room(_company_lines({session_name}, now), now)


def _heard(at: datetime.datetime, channel: str, ts: str = "", root: str = "", turn_ref: str = "",
           *, lane: bool = False, reached: bool = True) -> dict[str, Any]:
    return {"at": at, "channel_id": channel, "ts": ts, "thread_ts": root, "turn_ref": turn_ref,
            "lane": lane, "reached": reached}


def _company_lines(names: set[str], now: datetime.datetime) -> list[dict[str, Any]]:
    import slack_company_outbound as outbound
    return [_heard(at, turn["channel_id"], turn["ts"], turn["thread_root_ts"], turn["turn_ref"])
            for at, turn in outbound.turns_since(names, now - datetime.timedelta(hours=48))]  # as far as gc's events


def _one_per_room(lines: list[dict[str, Any]], now: datetime.datetime) -> list[dict[str, Any]]:
    since = now - ONE_ROOM_WINDOW
    last = max((line["at"] for line in lines if line["reached"]), default=since)
    if last < since:
        # Nothing reached the session lately: it still answers what came then.
        since = last - ONE_ROOM_WINDOW
    rooms: dict[str, dict[str, Any]] = {}
    for line in sorted(lines, key=lambda line: line["at"], reverse=True):
        if line["at"] >= since:
            rooms.setdefault(line["channel_id"], line)
    return list(rooms.values())


def refuse_to_guess(
    command: str, rooms: list[dict[str, Any]], chosen: dict[str, Any] | None = None
) -> None:
    """Stop ``command``, which names no room, when more than one can be meant.

    ``rooms`` is what :func:`rooms_heard` gave. ``chosen`` is the line the
    command would go to by itself: another room than the one heard is a second one.
    """
    if chosen and rooms and all(line["channel_id"] != chosen["channel_id"] for line in rooms):
        rooms = [*rooms, chosen]
    if len(rooms) < 2:
        return
    named = []
    for line in rooms[:_REFUSAL_NAMES]:
        if not line.get("ts"):
            latest = _newest_inbound(line["channel_id"], "slack")
            line = {**line, **(dict(zip(("ts", "thread_ts"), latest)) if latest else {})}
        at = f" (heard {line['at']:%H:%MZ})" if line.get("at") else ""
        named.append(_name_line(command, line) + at)
    more = f", or one of {len(rooms) - len(named)} more" if len(rooms) > len(named) else ""
    without = {"upload": "without --thread-current and ", "reply-current": "without --kind and "}.get(command, "")
    raise SystemExit(
        f"gc slack {command}: nothing was sent. The command names no room, and {len(rooms)} rooms or direct "
        f"messages can be meant. Give the same command again {without}with the one you mean: "
        f"{', or '.join(named)}{more}")


def _name_line(command: str, line: dict[str, Any]) -> str:
    """The flags with which ``command`` acts on ``line``."""
    channel, ts, root = line["channel_id"], line.get("ts") or "", line.get("thread_ts") or ""
    if command in ("reply-current", "delegate") and line.get("turn_ref"):
        return f"--turn-ref {line['turn_ref']}"
    if command == "react":
        return f"--conversation-id {channel} --message-id {ts or '<ts>'}"
    if command != "upload":  # --turn-ts goes with --thread-current and with --no-thread
        return (f"--conversation-id {channel}" + (f" --turn-ts {ts}" if ts else "")
                + (" --via adapter" if line.get("lane") else ""))  # gc holds no binding for a lane's room
    direct = channel.startswith("D")
    if not root or root == ts:  # a direct message is answered beside it, not in a thread
        root = "" if direct else ts
    return f"--conversation-id {channel}" + (" --kind dm" if direct else "") + (f" --thread-ts {root}" if root else "")


def _transcript_items_desc(
    conv_id: str, provider: str, kinds: tuple[str, ...] = ("room", "dm")
) -> list[dict[str, Any]]:
    """Fetch the newest transcript slice for a conversation (order=desc).

    `kind` is mandatory on the transcript GET (extmsg ConversationRef
    validates it); each candidate kind is tried until rows come back. The
    default order tries room first since rig channels are the primary use
    case, falling through to dm.

    The query MUST be newest-first: the endpoint's oldest-first default
    with a bounded limit hides the most recent entries on busy
    conversations.
    """
    workspace = os.environ.get("SLACK_WORKSPACE_ID", "").strip()
    for kind in kinds:
        qs = (
            f"scope_id={gc_city_name()}&provider={provider}"
            f"&conversation_id={conv_id}&kind={kind}&order=desc&limit=500"
        )
        if workspace:
            qs += f"&account_id={workspace}"
        try:
            res = gc_get(f"/extmsg/transcript?{qs}")
        except GCAPIError:
            continue
        items = res.get("items") or []
        if items:
            return items
    return []


def _normalize_entry_conversation(
    entry: dict[str, Any], provider: str, conv_id: str
) -> dict[str, str]:
    """Flatten a transcript entry's Conversation into the publish dict shape."""
    workspace = os.environ.get("SLACK_WORKSPACE_ID", "").strip()
    conv = entry.get("Conversation") or entry.get("conversation") or {}
    return {
        "scope_id": conv.get("ScopeID") or conv.get("scope_id") or gc_city_name(),
        "provider": conv.get("Provider") or conv.get("provider") or provider,
        "account_id": conv.get("AccountID") or conv.get("account_id") or workspace,
        "conversation_id": conv.get("ConversationID") or conv.get("conversation_id") or conv_id,
        "kind": conv.get("Kind") or conv.get("kind") or "room",
    }


def find_inbound_thread_by_ts(
    conversation: dict[str, str], ts: str
) -> tuple[str, dict[str, str]] | None:
    """Resolve the thread anchor of a SPECIFIC inbound by its Slack ts.

    reply-current's default scans for the LATEST inbound at send time,
    but with coalesced delivery + interleaved channel/thread traffic the
    latest inbound is not necessarily the message the session is
    answering (gp-6j3: three cross-city misfires in one hour). When the
    caller names the triggering inbound explicitly (--turn-ts, carried
    in every delivery reminder), this looks up THAT transcript entry in
    the given conversation and returns (thread_root, conversation_dict):
    thread_root is the entry's ReplyToMessageID — "" when the inbound
    was a top-level message.

    Returns None when no matching inbound is in the newest
    transcript window. Callers must treat a miss as "anchor unknown" and
    fail loudly, NOT as "top-level": older members of a coalesced batch
    have no transcript entry of their own (the batch records one entry
    under the newest ts), and silently posting top-level is exactly the
    misfire this lookup exists to prevent.

    Human and bot inbounds use the same lookup; synthetic notifications
    are not postable messages and remain excluded.

    A mention-only delivery (jg-vobf70) has no transcript entry; callers
    that know the session fall through to
    :func:`mention_only_delivery_by_ts` on a miss.
    """
    ts = (ts or "").strip()
    conv_id = (conversation.get("conversation_id") or "").strip()
    provider = (conversation.get("provider") or "slack").strip()
    if not ts or not conv_id:
        return None
    # Try the resolved conversation's kind first, then the other.
    kind = (conversation.get("kind") or "").strip()
    kinds = ("room", "dm") if kind not in ("room", "dm") else (
        (kind, "dm") if kind == "room" else (kind, "room"))
    for entry in _transcript_items_desc(conv_id, provider, kinds):
        if _is_synthetic_context_entry(entry):
            continue
        if (entry.get("Kind") or entry.get("kind")) != "inbound":
            continue
        mid = (entry.get("ProviderMessageID") or entry.get("provider_message_id") or "").strip()
        if mid != ts:
            continue
        thread_root = (
            entry.get("ReplyToMessageID") or entry.get("reply_to_message_id") or ""
        ).strip()
        return thread_root, _normalize_entry_conversation(entry, provider, conv_id)
    return None


def react_via_adapter(
    *,
    conversation_id: str,
    message_id: str,
    emoji: str,
    remove: bool = False,
    session_id: str = "",
) -> dict[str, Any]:
    """POST a reaction directly to the local adapter /react endpoint.

    Reactions are not part of the gc extmsg API — they go straight to
    the adapter, which calls Slack reactions.add (or reactions.remove
    when ``remove`` is set). The adapter listens on the legacy
    internal TCP listener.
    """
    base = adapter_publish_url()
    # /publish -> /react: same host:port, different path.
    react_url = base.rsplit("/", 1)[0] + "/react" if base.endswith("/publish") else base.rstrip("/") + "/react"
    body = {
        "conversation": {"conversation_id": conversation_id},
        "message_id": message_id,
        "emoji": emoji,
    }
    if session_id:
        body["session_id"] = session_id
    if remove:
        body["remove"] = True
    headers = _adapter_csrf_headers()
    req = urllib.request.Request(
        react_url,
        data=json.dumps(body).encode("utf-8"),
        headers=headers,
        method="POST",
    )
    try:
        with urllib.request.urlopen(req, timeout=10) as resp:
            raw = resp.read()
    except urllib.error.HTTPError as exc:
        detail = exc.read().decode("utf-8", errors="replace")
        raise AdapterError(f"POST {react_url} -> {exc.code}: {detail}") from exc
    except urllib.error.URLError as exc:
        raise AdapterError(f"POST {react_url} failed: {exc}") from exc
    if not raw:
        return {}
    try:
        return json.loads(raw)
    except json.JSONDecodeError as exc:
        raise AdapterError(f"POST {react_url}: response is not JSON: {raw!r}") from exc


def register_identity_via_adapter(
    *,
    session_id: str,
    username: str = "",
    icon_url: str = "",
    icon_emoji: str = "",
) -> dict[str, Any]:
    """POST a per-session Slack identity override to the adapter /identity endpoint.

    The adapter persists the override to disk and applies it to every
    subsequent /publish call for the same session_id (chat:write.customize
    username/icon_url/icon_emoji on chat.postMessage). Empty fields mean
    "do not override" — pass at least one of username/icon_url/icon_emoji
    or the override is a no-op.
    """
    base = adapter_publish_url()
    identity_url = (
        base.rsplit("/", 1)[0] + "/identity"
        if base.endswith("/publish")
        else base.rstrip("/") + "/identity"
    )
    body: dict[str, Any] = {"session_id": session_id}
    if username:
        body["username"] = username
    if icon_url:
        body["icon_url"] = icon_url
    if icon_emoji:
        body["icon_emoji"] = icon_emoji
    headers = _adapter_csrf_headers()
    req = urllib.request.Request(
        identity_url,
        data=json.dumps(body).encode("utf-8"),
        headers=headers,
        method="POST",
    )
    try:
        with urllib.request.urlopen(req, timeout=10) as resp:
            raw = resp.read()
    except urllib.error.HTTPError as exc:
        detail = exc.read().decode("utf-8", errors="replace")
        raise AdapterError(f"POST {identity_url} -> {exc.code}: {detail}") from exc
    except urllib.error.URLError as exc:
        raise AdapterError(f"POST {identity_url} failed: {exc}") from exc
    if not raw:
        return {}
    try:
        return json.loads(raw)
    except json.JSONDecodeError as exc:
        raise AdapterError(f"POST {identity_url}: response is not JSON: {raw!r}") from exc


def remove_identity_via_adapter(*, session_id: str) -> dict[str, Any]:
    """Remove a per-session Slack identity override from the adapter.

    Calls DELETE /identity?session_id=... on the adapter. Idempotent —
    deleting a missing session id returns existed=false without error.
    """
    base = adapter_publish_url()
    identity_url = (
        base.rsplit("/", 1)[0] + "/identity"
        if base.endswith("/publish")
        else base.rstrip("/") + "/identity"
    )
    delete_url = identity_url + "?session_id=" + urllib.parse.quote(session_id, safe="")
    headers = _adapter_csrf_headers()
    req = urllib.request.Request(delete_url, headers=headers, method="DELETE")
    try:
        with urllib.request.urlopen(req, timeout=10) as resp:
            raw = resp.read()
    except urllib.error.HTTPError as exc:
        detail = exc.read().decode("utf-8", errors="replace")
        raise AdapterError(f"DELETE {delete_url} -> {exc.code}: {detail}") from exc
    except urllib.error.URLError as exc:
        raise AdapterError(f"DELETE {delete_url} failed: {exc}") from exc
    if not raw:
        return {}
    try:
        return json.loads(raw)
    except json.JSONDecodeError as exc:
        raise AdapterError(f"DELETE {delete_url}: response is not JSON: {raw!r}") from exc


def register_handle_alias_via_adapter(
    *,
    handle: str,
    session_id: str,
) -> dict[str, Any]:
    """Register a handle -> session mapping with the adapter /handle-alias endpoint.

    Used for cross-channel address-by-handle: when a Slack inbound parses
    `@<handle>:` and the handle matches an alias, the adapter delivers
    the message directly to the aliased session via gc's session-message
    API regardless of channel binding. Empty session_id removes the alias.
    """
    base = adapter_publish_url()
    alias_url = (
        base.rsplit("/", 1)[0] + "/handle-alias"
        if base.endswith("/publish")
        else base.rstrip("/") + "/handle-alias"
    )
    body = {"handle": handle, "session_id": session_id}
    headers = _adapter_csrf_headers()
    req = urllib.request.Request(
        alias_url,
        data=json.dumps(body).encode("utf-8"),
        headers=headers,
        method="POST",
    )
    try:
        with urllib.request.urlopen(req, timeout=10) as resp:
            raw = resp.read()
    except urllib.error.HTTPError as exc:
        detail = exc.read().decode("utf-8", errors="replace")
        raise AdapterError(f"POST {alias_url} -> {exc.code}: {detail}") from exc
    except urllib.error.URLError as exc:
        raise AdapterError(f"POST {alias_url} failed: {exc}") from exc
    if not raw:
        return {}
    try:
        return json.loads(raw)
    except json.JSONDecodeError as exc:
        raise AdapterError(f"POST {alias_url}: response is not JSON: {raw!r}") from exc


def remove_handle_alias_via_adapter(*, handle: str) -> dict[str, Any]:
    """Remove a handle -> session alias via the adapter DELETE endpoint.

    Idempotent — deleting a missing handle returns existed=false. Unlike
    ``register_handle_alias_via_adapter`` with empty session_id, the
    DELETE verb makes intent unambiguous in adapter logs.
    """
    base = adapter_publish_url()
    alias_url = (
        base.rsplit("/", 1)[0] + "/handle-alias"
        if base.endswith("/publish")
        else base.rstrip("/") + "/handle-alias"
    )
    delete_url = alias_url + "?handle=" + urllib.parse.quote(handle, safe="")
    headers = _adapter_csrf_headers()
    req = urllib.request.Request(delete_url, headers=headers, method="DELETE")
    try:
        with urllib.request.urlopen(req, timeout=10) as resp:
            raw = resp.read()
    except urllib.error.HTTPError as exc:
        detail = exc.read().decode("utf-8", errors="replace")
        raise AdapterError(f"DELETE {delete_url} -> {exc.code}: {detail}") from exc
    except urllib.error.URLError as exc:
        raise AdapterError(f"DELETE {delete_url} failed: {exc}") from exc
    if not raw:
        return {}
    try:
        return json.loads(raw)
    except json.JSONDecodeError as exc:
        raise AdapterError(f"DELETE {delete_url}: response is not JSON: {raw!r}") from exc


def publish_to_channel_via_adapter(
    *,
    session_id: str,
    conversation_id: str,
    text: str,
    kind: str = "room",
    thread_ts: str = "",
    idempotency_key: str = "",
) -> dict[str, Any]:
    """POST a publish directly to the adapter with explicit conversation override.

    Bypasses gc's binding lookup — used by mayor/cos to reply into channels
    they have no binding for, after receiving a `Slack address-by-handle`
    system reminder. session_id flows through so the adapter applies the
    matching identity registry override.

    Same delivered-field contract as :func:`publish_via_gc_outbound`:
    callers MUST inspect the receipt via :func:`interpret_publish_receipt`.
    """
    publish_url = adapter_publish_url()
    body: dict[str, Any] = {
        "session_id": session_id,
        "conversation": {
            "scope_id": gc_city_name(),
            "provider": "slack",
            "account_id": os.environ.get("SLACK_WORKSPACE_ID", ""),
            "conversation_id": conversation_id,
            "kind": kind,
        },
        "text": text,
    }
    if thread_ts:
        body["reply_to_message_id"] = thread_ts
    if idempotency_key:
        body["idempotency_key"] = idempotency_key
    headers = _adapter_csrf_headers()
    req = urllib.request.Request(
        publish_url,
        data=json.dumps(body).encode("utf-8"),
        headers=headers,
        method="POST",
    )
    try:
        with urllib.request.urlopen(req, timeout=15) as resp:
            raw = resp.read()
    except urllib.error.HTTPError as exc:
        detail = exc.read().decode("utf-8", errors="replace")
        raise AdapterError(f"POST {publish_url} -> {exc.code}: {detail}") from exc
    except urllib.error.URLError as exc:
        raise AdapterError(f"POST {publish_url} failed: {exc}") from exc
    if not raw:
        return {}
    try:
        return json.loads(raw)
    except json.JSONDecodeError as exc:
        raise AdapterError(f"POST {publish_url}: response is not JSON: {raw!r}") from exc


def upload_via_gc_outbound_file(
    *,
    session_id: str,
    scope_id: str,
    provider: str,
    account_id: str,
    conversation_id: str,
    kind: str,
    file_path: str,
    filename: str = "",
    initial_comment: str = "",
    thread_ts: str = "",
    title: str = "",
    idempotency_key: str = "",
) -> dict[str, Any]:
    """Upload a file through gc's /extmsg/outbound-file endpoint.

    Matches ``publish_via_gc_outbound`` but for file payloads. gc resolves
    the binding, hands off to the adapter via the FileTransportAdapter
    interface, records the outbound transcript entry, and fans out to
    other sessions bound to the same conversation. The file body is not
    streamed through gc — ``file_path`` is interpreted on the adapter
    side (gc and the adapter share a filesystem).
    """
    body: dict[str, Any] = {
        "session_id": session_id,
        "conversation": {
            "scope_id": scope_id,
            "provider": provider,
            "account_id": account_id,
            "conversation_id": conversation_id,
            "kind": kind,
        },
        "file_path": file_path,
    }
    if filename:
        body["filename"] = filename
    if initial_comment:
        body["initial_comment"] = initial_comment
    if thread_ts:
        body["reply_to_message_id"] = thread_ts
    if title:
        body["title"] = title
    if idempotency_key:
        body["idempotency_key"] = idempotency_key
    return gc_post("/extmsg/outbound-file", body)


def upload_via_adapter(
    *,
    session_id: str,
    conversation_id: str,
    file_path: str,
    kind: str = "room",
    filename: str = "",
    initial_comment: str = "",
    thread_ts: str = "",
    title: str = "",
    idempotency_key: str = "",
) -> dict[str, Any]:
    """POST a file upload directly to the adapter /publish-file endpoint.

    Mirrors ``publish_to_channel_via_adapter`` but for files. The adapter
    handles Slack's three-step upload protocol (getUploadURLExternal →
    PUT bytes → completeUploadExternal). session_id flows through for
    log parity with /publish; Slack's file-upload API does not honor
    chat:write.customize identity overrides on the file post itself.

    Bot scope ``files:write`` is required. When missing, the adapter
    returns ``{delivered: false, failure_kind: "auth", error: "missing_scope"}``.
    """
    base = adapter_publish_url()
    upload_url = (
        base.rsplit("/", 1)[0] + "/publish-file"
        if base.endswith("/publish")
        else base.rstrip("/") + "/publish-file"
    )
    body: dict[str, Any] = {
        "session_id": session_id,
        "conversation": {
            "scope_id": gc_city_name(),
            "provider": "slack",
            "account_id": os.environ.get("SLACK_WORKSPACE_ID", ""),
            "conversation_id": conversation_id,
            "kind": kind,
        },
        "file_path": file_path,
    }
    if filename:
        body["filename"] = filename
    if initial_comment:
        body["initial_comment"] = initial_comment
    if thread_ts:
        body["reply_to_message_id"] = thread_ts
    if title:
        body["title"] = title
    if idempotency_key:
        body["idempotency_key"] = idempotency_key
    try:
        return _request("POST", upload_url, body, timeout=60.0)
    except GCAPIError as exc:
        raise AdapterError(str(exc)) from exc


def look_up_binding(session_id: str) -> dict[str, Any] | None:
    """Resolve a session's most recent active extmsg binding."""
    res = gc_get(f"/extmsg/bindings?session_id={session_id}")
    items = res.get("items", [])
    for entry in reversed(items):
        if entry.get("Status") == "active":
            return entry.get("Conversation") or {}
    return None
