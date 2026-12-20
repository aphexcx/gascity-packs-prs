"""Intentionally failing cases, run only by test_network_guard.py."""

import os
import shlex
import socket
import subprocess
import sys

import pytest


ADDRESS = ("127.0.0.1", int(os.environ["PROBE_PORT"]))
DIAL = f"""
import socket
try:
    socket.create_connection({ADDRESS!r}, timeout=1)
except OSError:
    pass
"""


def swallowed_dial():
    try:
        socket.create_connection(ADDRESS, timeout=1)
    except OSError:
        pass


@pytest.fixture(scope="module")
def wider_than_function():
    swallowed_dial()


def test_wide_fixture(wider_than_function):
    pass


def test_fork():
    pid = os.fork()
    if pid == 0:
        swallowed_dial()
        os._exit(0)
    assert os.waitpid(pid, 0)[1] == 0


@pytest.mark.parametrize("case", [
    "direct", "-I", "-S", "-E", "sh", "shell", "env", "system", "grandchild",
])
def test_swallowed(case):
    python = [sys.executable, "-c", DIAL]
    command = shlex.join(python)
    try:
        if case == "system":
            os.system(command)
        elif case == "shell":
            subprocess.run(command, shell=True)
        elif case == "sh":
            subprocess.run(["/bin/sh", "-c", command])
        elif case == "env":
            subprocess.run(["/usr/bin/env", *python])
        elif case == "grandchild":
            subprocess.run([sys.executable, "-c",
                            f"import subprocess; subprocess.run({python!r}, env={{}})"])
        else:
            if case != "direct":
                python.insert(1, case)
            subprocess.run(python)
    except OSError:
        pass
