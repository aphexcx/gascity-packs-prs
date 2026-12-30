"""Exercise the guard in a separate pytest run with its own fixtures."""

import os
from pathlib import Path
import shutil
import socket
import subprocess
import sys


def test_guard_fails_on_swallowed_connections(tmp_path):
    tests = Path(__file__).parent
    pack = tmp_path / "pack"
    pack.mkdir()
    shutil.copy(tests / "conftest.py", pack)
    shutil.copytree(tests / "cli_guard", pack / "cli_guard")
    shutil.copy(tests / "cli_guard" / "probes.py", pack / "test_probes.py")
    # CI collects multiple packs together. This harmless child must be
    # allowed outside our subtree even though it would fail inside it.
    (tmp_path / "test_neighbor.py").write_text(
        "import subprocess, sys\n"
        "def test_neighbor():\n"
        "    subprocess.run([sys.executable, '-I', '-c', 'pass'], check=True)\n"
    )
    # Even with a broken guard, probes can reach only our own reserved port.
    # -I keeps the outer pytest's sitecustomize out of the inner run.
    with socket.socket() as reserved:
        reserved.bind(("127.0.0.1", 0))
        result = subprocess.run(
            [sys.executable, "-I", "-m", "pytest", "-q", "--tb=short", "pack", "test_neighbor.py"],
            cwd=tmp_path, capture_output=True, text=True, timeout=30,
            env={**os.environ, "PYTEST_DISABLE_PLUGIN_AUTOLOAD": "1", "PYTEST_ADDOPTS": "",
                 "PROBE_PORT": str(reserved.getsockname()[1])},
        )
    assert result.returncode == 1, result.stdout + result.stderr
    for case in ("direct", "-I", "-S", "-E", "sh", "shell", "env", "system", "grandchild"):
        assert f"ERROR pack/test_probes.py::test_swallowed[{case}]" in result.stdout, result.stdout
    assert "ERROR pack/test_probes.py::test_wide_fixture" in result.stdout, result.stdout
    assert "ERROR pack/test_probes.py::test_fork" in result.stdout, result.stdout
    assert "12 passed" in result.stdout and "11 errors" in result.stdout, result.stdout
    assert result.stdout.count("E   Failed: blocked ") == 11, result.stdout
