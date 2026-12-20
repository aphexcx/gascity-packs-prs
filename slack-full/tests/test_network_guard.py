"""Exercise the guard in a separate pytest run with its own fixtures."""

import os
from pathlib import Path
import shutil
import socket
import subprocess
import sys


def test_guard_fails_on_swallowed_connections(tmp_path):
    tests = Path(__file__).parent
    shutil.copy(tests / "conftest.py", tmp_path)
    shutil.copytree(tests / "cli_guard", tmp_path / "cli_guard")
    shutil.copy(tests / "cli_guard" / "probes.py", tmp_path / "test_probes.py")
    # Even with a broken guard, probes can reach only our own reserved port.
    # -I keeps the outer pytest's sitecustomize out of the inner run.
    with socket.socket() as reserved:
        reserved.bind(("127.0.0.1", 0))
        result = subprocess.run(
            [sys.executable, "-I", "-m", "pytest", "-q", "--tb=short", "test_probes.py"],
            cwd=tmp_path, capture_output=True, text=True, timeout=30,
            env={**os.environ, "PYTEST_DISABLE_PLUGIN_AUTOLOAD": "1",
                 "PROBE_PORT": str(reserved.getsockname()[1])},
        )
    assert result.returncode == 1, result.stdout + result.stderr
    for case in ("direct", "-I", "-S", "-E", "sh", "shell", "env", "system", "grandchild"):
        assert f"ERROR test_probes.py::test_swallowed[{case}]" in result.stdout, result.stdout
    assert "ERROR test_probes.py::test_wide_fixture" in result.stdout, result.stdout
    assert "ERROR test_probes.py::test_fork" in result.stdout, result.stdout
    assert "FAILED test_probes.py" not in result.stdout, result.stdout
    assert result.stdout.count("E   Failed: blocked ") == 11, result.stdout
