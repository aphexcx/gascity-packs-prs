#!/usr/bin/env python3
"""Open a group at the request of the author of a specific Slack message."""

from __future__ import annotations

import argparse
import json
import sys

import slack_intake_common as common


def main(argv: list[str]) -> int:
    parser = argparse.ArgumentParser(prog="gc slack open-group", description=__doc__)
    parser.add_argument("--asked-in", required=True, help="Conversation ID of the request")
    parser.add_argument("--asked-message", required=True, help="Exact Slack timestamp of the request")
    parser.add_argument("--thread-root", help="Parent timestamp when the request is a reply")
    parser.add_argument("--people", required=True, help="Comma-separated IDs of the other people")
    args = parser.parse_args(argv)
    try:
        body = {
            "session_id": common.current_session_id(),
            "asked_in": args.asked_in,
            "asked_message": args.asked_message,
            "people": [person.strip() for person in args.people.split(",")],
        }
        if args.thread_root:
            body["thread_root"] = args.thread_root
        result = common._request("POST", common._adapter_endpoint("/open-group"), body, timeout=60)
    except common.GCAPIError:
        print("I couldn't confirm the group with the Slack adapter.", file=sys.stderr)
        return 1
    if not result.get("ok"):
        print(result.get("message") or "I couldn't open that group.", file=sys.stderr)
        return 1
    print(json.dumps(result))
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
