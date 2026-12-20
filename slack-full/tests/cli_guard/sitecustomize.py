"""Enforce the parent test's loopback allowlist in Python CLI subprocesses."""

import json
import os
import socket
import sys


def check_connection(event, args):
    if event != "socket.connect":
        return
    sock, address = args
    if sock.family in (socket.AF_INET, socket.AF_INET6) and address[:2] not in listeners:
        with open(os.environ["TEST_REFUSED_LOG"], "a", encoding="utf-8") as log:
            print(address, file=log)
        raise ConnectionRefusedError(f"no test server at {address}")


if "TEST_REFUSED_LOG" in os.environ:
    listeners = {tuple(pair) for pair in json.loads(os.environ["TEST_LISTENERS"])}
    sys.addaudithook(check_connection)
