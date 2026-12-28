"""The pin, the patch and the build script. Nothing is fetched and nothing is compiled."""
import os
from pathlib import Path
import re
import subprocess

import pytest

IMSG = Path(__file__).resolve().parents[1] / "imsg"
PATCH = (IMSG / "line.patch").read_text()
COMMIT = "44083727c6179bd30695b5180ea09c42aec21117"


def added(name):
    part = next(p for p in re.split(r"^diff --git ", PATCH, flags=re.M) if p.startswith(f"a/{name} "))
    return "\n".join(line[1:] for line in part[part.index("\n@@"):].splitlines() if line.startswith("+"))


def test_the_pin_the_licence_and_no_built_program():
    assert f"\nCOMMIT={COMMIT}\n" in (IMSG / "source.sh").read_text()
    assert "MIT License" in (IMSG / "LICENSE").read_text()
    assert COMMIT in (IMSG.parent / "README.md").read_text()
    files = [f for f in IMSG.parent.rglob("*") if f.is_file() and "__pycache__" not in f.parts]
    assert not [f.name for f in files if b"\0" in f.read_bytes()]


def test_only_the_reader_and_the_line_are_compiled():
    names = set(re.findall(r'"([^"]+\.swift)"', added("Package.swift")))
    ours = {"LineProgram.swift", "LineRows.swift", "LineSender.swift", "StoreFloor.swift"}
    assert ours < names
    unwanted = ("Chats|Stats|Search|SentMessages|Scheduled|Availability|Background|Contact|AddressBook|"
                "Watcher|Tailer|Bridge|Launch|Typing|Receipt|Sticker|Audio|AttachmentResolver|MessageSender")
    assert not [n for n in names if re.search(unwanted, n)]
    # The one dependency is pinned by its commit, and nothing runs during the build.
    manifest = added("Package.swift")
    assert re.findall(r'url: "([^"]+)"', manifest) == ["https://github.com/stephencelis/SQLite.swift.git"]
    assert re.search(r'revision: "[0-9a-f]{40}"', manifest)
    assert not re.search(r"plugin|macro|unsafeFlags|binaryTarget", manifest)


def test_tables_are_named_directly_only_where_the_floors_are_made():
    touched = re.findall(r"^diff --git a/(\S+) ", PATCH, flags=re.M)
    direct = [n for n in touched if re.search(r"\bmain\.(message|chat|attachment)", added(n))]
    assert direct == ["Sources/IMsgCore/StoreFloor.swift"]
    # No opening without a floor and no path of its own.
    store = added("Sources/IMsgCore/MessageStore.swift")
    assert "init(path: String, floor: StoreFloor)" in store
    assert store.count("init(") == 1
    assert "-  public static var defaultPath: String {" in PATCH
    assert "-  init(\n-    connection: Connection," in PATCH


def test_a_private_text_is_no_argument_of_the_script_runner():
    runner = added("Sources/IMsgCore/AppleScriptSendTransport.swift")
    assert re.findall(r"process\.arguments = (.+)", runner) == ['["-l", "JavaScript", "-e", source]']


@pytest.mark.parametrize("head", [COMMIT, "0" * 40])
def test_the_build_checks_the_commit_before_it_applies_the_patch(tmp_path, head):
    log = tmp_path / "log"
    tools = tmp_path / "tools"
    tools.mkdir()
    fakes = {
        "git": f'case "$*" in *clone*) for last; do :; done; mkdir "$last";; *rev-parse*) echo {head};; esac',
        "swift": 'while [ "$1" != --scratch-path ]; do shift; done; mkdir -p "$2/release"; : > "$2/release/imsg-line"',
        "shasum": 'echo "digest  $3"',
    }
    for name, body in fakes.items():
        tool = tools / name
        tool.write_text(f'#!/bin/bash\necho "{name} $*" >> "{log}"\n{body}\n')
        tool.chmod(0o755)
    scratch = tmp_path / "scratch"
    result = subprocess.run([str(IMSG / "build.sh"), str(scratch)], text=True, capture_output=True,
                            env={"PATH": f"{tools}:{os.environ['PATH']}", "HOME": str(tmp_path / "none")})
    calls = log.read_text()
    assert "--branch v0.22.3" in calls
    if head == COMMIT:
        assert result.returncode == 0, result.stderr
        order = [calls.index(w) for w in ("clone", "rev-parse", "apply --check", "apply /", "swift build")]
        assert order == sorted(order)
        assert "--only-use-versions-from-resolved-file" in calls
        assert result.stdout.endswith("digest\n")
    else:
        assert result.returncode != 0
        assert "Refused" in result.stderr
        assert "apply" not in calls and "swift" not in calls
    assert not (tmp_path / "none").exists()
    # A folder that is already there is never reused.
    assert subprocess.run([str(IMSG / "build.sh"), str(scratch)], capture_output=True,
                          env={"PATH": f"{tools}:{os.environ['PATH']}"}).returncode != 0
