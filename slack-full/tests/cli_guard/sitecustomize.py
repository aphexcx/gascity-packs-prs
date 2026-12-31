"""Enforce the parent test's loopback allowlist in Python CLI subprocesses."""

import json
import os
import shutil
import socket
import sys


def check_connection(event, args):
    if event == "socket.connect":
        sock, address = args
        if sock.family not in (socket.AF_INET, socket.AF_INET6) or address[:2] in listeners:
            return
        error = ConnectionRefusedError(f"no test server at {address}")
    elif event in {"subprocess.Popen", "os.system", "os.exec", "os.spawn", "os.posix_spawn", "os.fork"}:
        # The tail CLI runs a test-owned gc stub. Other descendants may
        # discard PYTHONPATH or run a non-Python program, so fail closed.
        if (event == "subprocess.Popen" and args[0] == "gc" and args[3] is None
                and fake_gc and shutil.which("gc") == fake_gc):
            return
        error = PermissionError(f"unguarded child: {event}")
    else:
        return
    with open(refused_log, "a", encoding="utf-8") as log:
        print(error, file=log)
    raise error


if "TEST_REFUSED_LOG" in os.environ:
    refused_log = os.environ["TEST_REFUSED_LOG"]
    fake_gc = os.environ.get("TEST_FAKE_GC")
    listeners = {tuple(pair) for pair in json.loads(os.environ["TEST_LISTENERS"])}
    sys.addaudithook(check_connection)
