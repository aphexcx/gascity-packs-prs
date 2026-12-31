#!/usr/bin/env python3
"""Record or summarize a normal worker's typed close trail (Beads 1.3.1+)."""
from __future__ import annotations

import argparse
import base64
from datetime import datetime, timezone
import hashlib
import json
import os
from pathlib import Path
import re
import stat
import subprocess
import sys

SCHEMA = "gc.worker-close.v1"
SOURCE = "gc-worker-close/v1/"
# The first five are the words the core close gate accepts. staged is not a
# closing word: it records finished work handed back open for a read, and the
# recorder, as for every word, closes nothing. waits is not one either: it
# records work handed over and a bead given back open, blocked by a gate until
# an event that is not the worker's to make.
OUTCOMES = ("shipped", "ran", "no-op", "blocked", "abandoned", "staged", "waits")
GC_BIN = os.environ.get("GC_BIN") or "gc"


def front_scope(parser) -> dict[str, str]:
    """Name the city, and the rig, that stood in front of the binding.

    A gc that keeps those flags lists them in GC_FRONT_SCOPE ("city", "rig" or
    "city,rig"). GC_CITY_PATH and GC_RIG hold the choice, but they are set
    without a flag too, and gc bd then goes by the bead's prefix, GC_RIG and the
    folder. An older gc sets no GC_FRONT_SCOPE and hands the flags on to us.
    """
    front = os.environ.get("GC_FRONT_SCOPE", "")
    if not front:
        return {}
    words = front.split(",")
    if set(words) - {"city", "rig"}:
        parser.error(f"GC_FRONT_SCOPE is {front!r}: expected city, rig or city,rig")
    named = [("--city", "GC_CITY_PATH")]  # for a rig too: its name counts in its own city
    if "rig" in words:
        named.append(("--rig", "GC_RIG"))
    scope = {}
    for option, variable in named:
        scope[option] = os.environ.get(variable, "")
        if not scope[option]:
            parser.error(f"GC_FRONT_SCOPE is {front!r} and {variable} is empty")
    return scope


def dispatch_arguments(argv: list[str], parser) -> tuple[list[str], list[str]]:
    """Consume the pack dispatch prefix; preserve explicit scope on every call.

    PackRuntimeEnv pins GC_CITY/GC_CITY_PATH, but post-leaf scope flags belong
    to us and GC_RIG may still name the caller's rig. An older gc hands a scope
    flag in front of the binding to us as well. Forward flags explicitly
    rather than relying on that ambient context. One flag with two values is
    refused: gc bd would take the last one without a word. Stop at the subcommand
    so its values (including scope-looking refs) remain untouched.
    """
    scope = front_scope(parser)
    index = 0
    while index < len(argv):
        token = argv[index]
        if token in ("gc", "gascity", "provenance"):
            index += 1
            continue
        option, separator, value = token.partition("=")
        if option not in ("--city", "--rig"):
            break
        if not separator:
            index += 1
            value = argv[index] if index < len(argv) else ""
        if not value or value.startswith("--"):
            parser.error(f"missing value for {option}")
        first = scope.setdefault(option, value)
        if first != value and (option == "--rig" or os.path.realpath(first) != os.path.realpath(value)):
            parser.error(f"two values for {option}: {first!r} and {value!r}")
        index += 1
    return argv[index:], [GC_BIN, *(word for named in scope.items() for word in named)]


def nonempty(value: str) -> str:
    if not isinstance(value, str) or not value.strip() or any(ord(c) < 32 for c in value):
        raise ValueError("expected nonempty text without control characters")
    return value


def sha(value: str) -> str:
    if not re.fullmatch(r"[0-9a-f]{40}", value):
        raise ValueError("commit must be a full 40-character lowercase SHA")
    return value


def valid_review_sha(value: object) -> bool:
    return (isinstance(value, str) and len(value) in (40, 64)
            and re.fullmatch(r"[0-9a-f]+", value) is not None)


def pr_number(value: str) -> int:
    match = re.fullmatch(r"https://github\.com/[^/\s]+/[^/\s]+/pull/([1-9][0-9]*)", value)
    if not match:
        raise ValueError("PR must be a canonical https://github.com/OWNER/REPO/pull/N URL")
    return int(match[1])


def fact(kind: str, ref_kind: str, ref: str, name: str, **fields) -> dict:
    nonempty(ref)
    if len(ref) > 255:
        raise ValueError("provenance refs must be at most 255 characters")
    return dict(kind=kind, ref_kind=ref_kind, ref=ref,
                payload=dict(schema=SCHEMA, fact=name, **fields))


def require_ignored_in_worktree(path: Path, submitted_path: str) -> None:
    # Probe the artifact's directory even when called from a Git hook in another repo.
    env = {key: value for key, value in os.environ.items() if key not in (
        "GIT_DIR", "GIT_WORK_TREE", "GIT_COMMON_DIR", "GIT_INDEX_FILE", "GIT_CEILING_DIRECTORIES")}
    env["LC_ALL"] = "C"
    git = ["git", "-C", str(path.parent)]
    probe = subprocess.run([*git, "rev-parse", "--show-toplevel"], capture_output=True, env=env)
    if probe.returncode:
        if probe.stderr.startswith(b"fatal: not a git repository (or any "):
            return
        raise ValueError(f"{submitted_path}: cannot determine Git work tree")
    ignored = subprocess.run([*git, "check-ignore", "-q", "--", "./" + path.name],
                             capture_output=True, env=env)
    if ignored.returncode == 1:
        raise ValueError(f"{submitted_path}: commit it and use --commit")
    if ignored.returncode:
        raise ValueError(f"{submitted_path}: cannot determine Git ignore status")


def file_sha256(path: str) -> str:
    checksum = hashlib.sha256()
    with open(path, "rb") as stream:
        for chunk in iter(lambda: stream.read(1024 * 1024), b""):
            checksum.update(chunk)
    return checksum.hexdigest()


def check_manifest_coverage(folder: Path, manifest: Path, seen: set[Path]) -> None:
    # Walk actual entries, including dangling links, without following directory
    # links or silently skipping unreadable directories.
    entries = sorted(folder.iterdir())
    for entry in entries:
        if entry == manifest:
            continue
        mode = entry.lstat().st_mode
        if stat.S_ISDIR(mode):
            check_manifest_coverage(entry, manifest, seen)
        elif stat.S_ISREG(mode) or stat.S_ISLNK(mode):
            # A case-insensitive disk can return a different spelling for the
            # manifest. Never exempt a second directory entry or a link to it.
            if (folder == manifest.parent and stat.S_ISREG(mode)
                    and entry.name.casefold() == manifest.name.casefold()
                    and manifest not in entries and entry.samefile(manifest)):
                continue
            relative = entry.relative_to(manifest.parent)
            if relative not in seen:
                raise ValueError(f"{manifest}: unlisted path {str(relative)!r}")


def verified_manifest_sha256(path: Path) -> str:
    """Hash the very lines we check, relative to the resolved manifest's folder."""
    folder = path.parent
    checksum = hashlib.sha256()
    seen = set()
    with path.open("rb") as stream:
        manifest_stat = os.fstat(stream.fileno())
        for number, line in enumerate(stream, 1):
            checksum.update(line)
            if line.startswith(b"#") or not line.strip():
                continue
            prefix = f"{path} line {number}"
            if line.endswith(b"\r\n"):
                line = line[:-2]
            match = re.fullmatch(rb"([0-9a-f]{64}) [ *](.+)\n?", line)
            if not match:
                raise ValueError(f"{prefix}: expected a SHA-256 sum and relative path")
            name = os.fsdecode(match[2])
            relative = Path(name)
            if relative.is_absolute() or ".." in relative.parts:
                raise ValueError(f"{prefix}: expected a relative path without '..': {name!r}")
            if relative in seen:
                raise ValueError(f"{prefix}: duplicate path {name!r}")
            seen.add(relative)
            # Preserve trailing slashes and other path syntax when opening the file.
            member = os.path.join(folder, name)
            try:
                if folder not in Path(member).resolve(strict=True).parents:
                    raise ValueError("path leaves the manifest folder")
                member_stat = os.stat(member)
                if os.path.samestat(manifest_stat, member_stat):
                    raise ValueError("the sums file must not list itself")
                if not stat.S_ISREG(member_stat.st_mode):
                    raise ValueError("not a regular file")
                if file_sha256(member) != match[1].decode("ascii"):
                    raise ValueError("checksum mismatch")
            except (OSError, RuntimeError, ValueError) as exc:
                raise ValueError(f"{prefix}: {name!r}: {exc}") from None
    if not seen:
        raise ValueError(f"{path} line 1: empty manifest")
    check_manifest_coverage(folder, path, seen)
    return checksum.hexdigest()


def verified_artifact(value: str, digest: str) -> dict:
    nonempty(value)
    path = Path(value)
    if not path.is_absolute():
        raise ValueError(f"{value!r}: artifact path is not absolute")
    if not re.fullmatch(r"[0-9a-f]{64}", digest):
        raise ValueError(f"{value}: expected 64 lowercase hexadecimal characters for --sha256")
    try:
        mode = os.stat(value).st_mode
    except (FileNotFoundError, NotADirectoryError):
        raise ValueError(f"{value}: artifact does not exist") from None
    if not stat.S_ISREG(mode):
        raise ValueError(f"{value}: not a regular file")
    # A link and its target can belong to different work trees.
    entry = path.parent.resolve() / path.name
    target = path.resolve(strict=True)
    for candidate in dict.fromkeys((entry, target)):
        require_ignored_in_worktree(candidate, value)
    actual = verified_manifest_sha256(target) if target.name.casefold() == "sha256sums" else file_sha256(value)
    if actual != digest:
        raise ValueError(f"{value}: checksum mismatch")
    # Store the full path in the payload. Beads limits the indexed ref to 255 characters.
    return fact("used", "transcript", digest, "artifact", path=value, sha256=digest)


def close_facts(args) -> list[dict]:
    """Validate the entire input before the first append."""
    records = []
    deliverable = dict(sha=args.commit) if args.commit else {}
    if args.artifact is not None or args.sha256 is not None:
        if args.artifact is None or args.sha256 is None:
            raise ValueError("--artifact and --sha256 must be supplied together")
        if args.outcome not in ("shipped", "staged", "ran") or args.commit:
            raise ValueError("--artifact requires --outcome shipped, staged or ran without --commit")
        records.append(verified_artifact(args.artifact, args.sha256))
        deliverable = dict(path=args.artifact, sha256=args.sha256)
    elif args.outcome == "shipped" and not args.commit:
        raise ValueError("shipped code requires --commit")
    if args.commit:
        if args.outcome == "ran":
            raise ValueError("--outcome ran cannot take --commit")
        sha(args.commit)
        records.append(fact("commit", "git-sha", args.commit, "commit", sha=args.commit))
    if args.pr:
        records.append(fact("handoff", "pr", args.pr, "pr", url=args.pr, number=pr_number(args.pr)))
    if args.reviews:
        reviews = json.loads(Path(args.reviews).read_text(encoding="utf-8"))
        if not isinstance(reviews, list):
            raise ValueError("reviews must be a JSON array")
        for review in reviews:
            if not isinstance(review, dict) or review.get("stage") not in ("codex", "gate", "read"):
                raise ValueError("review stage must be codex, gate, or read")
            stage = review["stage"]
            round_number = review.get("round", 1)
            if type(round_number) is not int or round_number < 1:
                raise ValueError("review round must be a positive integer")
            if not valid_review_sha(review.get("sha")):
                raise ValueError("review sha must be a Git SHA or SHA-256 digest (40 or 64 lowercase hex digits)")
            records.append(fact("used", "transcript", review["ref"], "review",
                                stage=stage, round=round_number,
                                verdict=nonempty(review["verdict"]), sha=review["sha"], pr=args.pr))
    if args.evidence_dir:
        if not Path(args.evidence_dir).is_absolute():
            raise ValueError("evidence directory must be absolute")
        records.append(fact("used", "transcript", args.evidence_dir, "evidence"))
    records.append(fact("handoff", "work-id", "worker-close:" + args.outcome, "outcome",
                        outcome=args.outcome, pr=args.pr, **deliverable))
    return records


def event_signature(event: dict) -> tuple:
    return tuple(event.get(key) for key in ("source", "kind", "ref_kind", "ref", "payload"))


def retention_failure(bead: str) -> ValueError:
    return ValueError(
        f"store did not retain provenance for {bead}: "
        "Beads 1.3.1 keeps provenance only for rows of the issues table; "
        "a wisp or no-history bead has none; "
        "close such work by its workflow-control contract or promote it first"
    )


def record(args) -> None:
    records = close_facts(args)
    # Reusable facts deduplicate forever; outcome transitions must also retain
    # A -> B -> A. Link each changed outcome to its predecessor. An immediate
    # retry after append/metadata failure sees the same outcome and skips it.
    events = read_events(args.bead, args.gc_command)
    prior_ids = {event["id"] for event in events}
    prior = latest_outcome(typed_facts(events))
    required = {}
    outcome = records[-1]["payload"]
    if prior and {k: v for k, v in prior[3].items() if k != "previous"} == outcome:
        records.pop()
        required[event_signature(prior[2])] = prior[2]["id"]
    else:
        outcome["previous"] = prior[2]["id"] if prior else ""
    at = datetime.now(timezone.utc).isoformat().replace("+00:00", "Z")
    for item in records:
        payload = json.dumps(item["payload"], sort_keys=True, separators=(",", ":"))
        source = SOURCE + base64.urlsafe_b64encode(hashlib.sha256(payload.encode()).digest()).decode().rstrip("=")
        signature = event_signature({**item, "source": source, "payload": payload})
        if signature in required:
            continue  # Repeated identical input is one fact, even on a first run.
        result = subprocess.run(
            [*args.gc_command, "bd", "provenance", "record", "--issue", args.bead,
             "--kind", item["kind"], "--ref-kind", item["ref_kind"],
             "--ref", item["ref"], "--source", source, "--at", at,
             "--payload", payload, "--json"], text=True, capture_output=True, check=True)
        acknowledgement = json.loads(result.stdout)
        if (not isinstance(acknowledgement, dict)
                or not isinstance(acknowledgement.get("id"), str)
                or not acknowledgement["id"].strip()
                or type(acknowledgement.get("inserted")) is not bool):
            raise ValueError("invalid provenance record acknowledgement: expected id and inserted")
        event_id = acknowledgement["id"]
        # INSERT IGNORE can report a successful no-op without retaining a row.
        # Only an ID already observed in the initial trail is a known duplicate.
        if not acknowledgement["inserted"] and event_id not in prior_ids:
            raise retention_failure(args.bead)
        required[signature] = event_id
    retained = {event["id"]: event_signature(event)
                for event in read_events(args.bead, args.gc_command)}
    if any(retained.get(event_id) != signature for signature, event_id in required.items()):
        raise retention_failure(args.bead)
    # Compatibility for gascity pack 0.1.x. Remove in 0.2.0 after readers AND
    # the core work-record close gate migrate; do not drop these independently.
    command = [*args.gc_command, "bd", "update", args.bead,
               "--set-metadata", "gc.work_outcome=" + args.outcome]
    for key, value in (("gc.work_commit", args.commit or args.artifact), ("gc.pr", args.pr)):
        if value:
            command.extend(["--set-metadata", key + "=" + value])
        else:
            command.extend(["--unset-metadata", key])
    subprocess.run(command, check=True)


def read_events(bead: str, gc_command: list[str]) -> list[dict]:
    # Beads accepts abbreviated IDs, including for immutable provenance appends.
    # Resolve read-only and reject aliases before reading the trail or writing.
    result = subprocess.run([*gc_command, "bd", "show", bead, "--json"],
                            text=True, capture_output=True, check=True)
    resolved = json.loads(result.stdout)
    if (not isinstance(resolved, list) or len(resolved) != 1
            or not isinstance(resolved[0], dict) or resolved[0].get("id") != bead):
        raise ValueError(f"expected exact bead id {bead!r}; show resolved a different or invalid result")
    result = subprocess.run([*gc_command, "bd", "provenance", "log", bead, "--json"],
                            text=True, capture_output=True, check=True)
    events = json.loads(result.stdout)
    if not isinstance(events, list):
        raise ValueError("provenance log must return a JSON array")
    return events


def typed_facts(events: list[dict]) -> list[tuple]:
    facts = []
    for event in events:
        if not isinstance(event, dict) or not event.get("source", "").startswith(SOURCE):
            continue
        try:
            payload = json.loads(event.get("payload", ""))
        except (TypeError, ValueError):
            continue
        if not isinstance(payload, dict) or payload.get("schema") != SCHEMA:
            continue
        expected = {"commit": ("commit", "git-sha"), "pr": ("handoff", "pr"), "artifact": ("used", "transcript"),
                    "review": ("used", "transcript"), "outcome": ("handoff", "work-id")}
        if expected.get(payload.get("fact")) != (event.get("kind"), event.get("ref_kind")):
            continue
        # Parse instants, not RFC3339 strings: offsets and fractional precision vary.
        try:
            when = datetime.fromisoformat((event.get("occurred_at") or event["created_at"]).replace("Z", "+00:00"))
            if when.tzinfo is None:
                continue
        except (KeyError, TypeError, ValueError):
            continue
        facts.append((when, event.get("id", ""), event, payload))
    facts.sort(key=lambda item: item[:2])
    return facts


def latest_outcome(facts: list[tuple]) -> tuple | None:
    # bd 1.3.1 stores DATETIME at second precision. Hash/id order cannot
    # break ties: the predecessor chain identifies the final transition.
    outcomes = {item[2]["id"]: item for item in facts if item[3]["fact"] == "outcome"}
    if not outcomes:
        return None
    previous = {item[3].get("previous") for item in outcomes.values()}
    tips = set(outcomes) - previous
    if len(tips) != 1:
        raise ValueError("ambiguous outcome provenance chain")
    tip = tips.pop()
    current, seen = tip, set()
    while current:
        if current in seen or current not in outcomes:
            raise ValueError("broken outcome provenance chain")
        seen.add(current)
        current = outcomes[current][3].get("previous")
        if not isinstance(current, str):
            raise ValueError("outcome provenance requires a predecessor id")
    if len(seen) != len(outcomes):
        raise ValueError("disconnected outcome provenance chain")
    return outcomes[tip]


def review_clause(head: str, reviews: list[dict]) -> str:
    """Select the latest round separately for each stage at one revision."""
    rounds = {}
    for p in reviews:
        rounds.setdefault(p["stage"], {}).setdefault(p["round"], set()).add(p.get("verdict", "unknown"))
    verdicts = {}
    for stage, values in rounds.items():
        final = values[max(values)]
        verdicts[stage] = next(iter(final)) if len(final) == 1 else "conflicting"
    return f"at {head}, gate {verdicts.get('gate', 'unknown')}, read {verdicts.get('read', 'unknown')}"


def summary(events: list[dict]) -> str:
    facts = typed_facts(events)
    latest = latest_outcome(facts)
    if not latest:
        return "PR unknown at unknown, gate unknown, read unknown"
    outcome = latest[3]
    commit, pr = outcome.get("sha", ""), outcome.get("pr", "")
    commits = [e for _, _, e, p in facts if p["fact"] == "commit" and e["ref"] == p.get("sha") == commit]
    prs = [p for _, _, e, p in facts if p["fact"] == "pr" and e["ref"] == p.get("url") == pr]
    artifact = next((p for _, _, e, p in facts if p["fact"] == "artifact"
                     and e["ref"] == p.get("sha256") == outcome.get("sha256")
                     and p.get("path") == outcome.get("path")), None)
    reviews = [p for _, _, _, p in facts if p["fact"] == "review"
               and p.get("stage") in ("codex", "gate", "read")
               and type(p.get("round")) is int and p["round"] > 0
               and valid_review_sha(p.get("sha"))]
    subject = f"PR {prs[-1]['number'] if prs else 'unknown'}"
    if commit:
        current = [p for p in reviews if commits and p["sha"] == commit]
        detail = review_clause(commit if commits else "unknown", current)
    else:
        scoped = [p for p in reviews if p.get("pr") == pr]
        # Legacy writers emitted sha="" for a commitless outcome and omitted the PR
        # from each review. A partial append makes association by proximity unsafe.
        if outcome.get("sha") == "" and not scoped and reviews:
            reviews = [p for p in reviews if "pr" not in p]
            if reviews:
                subject += "; historical reviews (PR association unknown)"
        else:
            reviews = scoped
        if outcome.get("sha256"):
            # A shipped artifact can also have reviews of the producing Git head.
            # Keep them independent of seals so adding a seal cannot hide a block.
            shipped = outcome.get("outcome") == "shipped"
            reviews = [p for p in reviews if (shipped and len(p["sha"]) == 40)
                       or (artifact and p["sha"] == artifact["sha256"])]
        by_sha = {}
        for p in reviews:
            by_sha.setdefault(p["sha"], []).append(p)
        if not by_sha:
            detail = review_clause("unknown", [])
        elif len(by_sha) == 1 or (artifact and outcome.get("outcome") == "shipped"):
            detail = "; ".join(review_clause(f"{revision} reviewed", by_sha[revision])
                               for revision in sorted(by_sha, key=lambda sha: (len(sha), sha)))
        else:
            stages = {p["stage"] for p in reviews}
            detail = "at conflicting" + "".join(
                f", {stage} {'conflicting' if stage in stages else 'unknown'}" for stage in ("gate", "read"))
        if not outcome.get("sha256") and any(len(revision) == 64 for revision in by_sha):
            detail += " (reported)"
    line = f"{subject} {detail}"
    if artifact:
        line = f"{outcome.get('outcome', 'unknown')} {artifact['path']} ({artifact['sha256'][:12]}); " + line
    elif outcome.get("outcome") != "shipped":
        line = str(outcome.get("outcome", "unknown")) + "; " + line
    return line


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    commands = parser.add_subparsers(dest="command", required=True)
    writer = commands.add_parser("record", help="append known facts and compatibility keys; never closes")
    writer.add_argument("bead")
    writer.add_argument("--outcome", required=True, choices=OUTCOMES)
    writer.add_argument("--commit", default="")
    writer.add_argument("--artifact", metavar="PATH", help="absolute file or SHA256SUMS path for shipped, staged or ran")
    writer.add_argument("--sha256", metavar="HEX", help="64 lowercase hex digits hashing the artifact file")
    writer.add_argument("--pr", default="")
    writer.add_argument("--reviews", metavar="FILE",
                        help="path to a JSON array file: stage, round, verdict, sha (Git SHA or SHA-256), ref; "
                             "a file containing [] for no reviews")
    writer.add_argument("--evidence-dir", default="")
    reader = commands.add_parser("summary", help="render typed provenance; no metadata fallback")
    reader.add_argument("bead")
    argv, gc_command = dispatch_arguments(sys.argv[1:], parser)
    args = parser.parse_args(argv)
    args.gc_command = gc_command
    try:
        nonempty(args.bead)
        if args.bead.startswith("-") or any(c.isspace() for c in args.bead):
            raise ValueError("expected one explicit bead id")
        if args.command == "record":
            record(args)
        else:
            print(summary(read_events(args.bead, args.gc_command)))
        return 0
    except (OSError, ValueError, KeyError, TypeError, subprocess.CalledProcessError) as exc:
        print(f"worker provenance: {exc}", file=sys.stderr)
        if isinstance(exc, subprocess.CalledProcessError):
            for diagnostic in (exc.stdout, exc.stderr):
                if diagnostic:
                    print(diagnostic.rstrip(), file=sys.stderr)
        return 1


if __name__ == "__main__":
    sys.exit(main())
