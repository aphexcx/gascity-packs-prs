"""Exercise the pack in isolation. No city or door is needed."""
import os
from pathlib import Path
import re
import subprocess
import tomllib

PACK = Path(__file__).resolve().parents[1]


def test_pack():
    data = tomllib.loads((PACK / "pack.toml").read_text())
    assert data["pack"]["schema"] == 2
    assert data["service"] == [dict(
        name="imessage", kind="proxy_process", publication={"visibility": "private"},
        process={"command": ["./adapter/run.sh"], "health_path": "/healthz"},
    )]
    routes = tomllib.loads((PACK / "city-fragment.toml").read_text())
    assert routes["extmsg"]["default_route"] == [{"provider": "imessage", "agent": "mayor"}]
    assert os.access(PACK / "adapter/run.sh", os.X_OK)
    assert "founder" in (PACK / "skills/imessage/SKILL.md").read_text()[:500]


def test_commands_and_doctor(tmp_path):
    for kind, names in (
        ("command", "reply-current publish upload read list open close status resolve proof"),
        ("doctor", "platform store scripting account wire activity backlog caps"),
    ):
        folder = PACK / ("commands" if kind == "command" else "doctor")
        files = sorted(folder.glob(f"*/{kind}.toml"))
        assert {f.parent.name for f in files} == set(names.split())
        for file in files:
            config = tomllib.loads(file.read_text())
            run = file.parent / config["run"]
            assert os.access(run, os.X_OK)
            if kind == "doctor":
                result = subprocess.run([str(run)], text=True, capture_output=True,
                                        env=dict(PATH=os.environ["PATH"], GC_CITY_PATH=str(tmp_path)))
                assert result.returncode == 2
                assert "pin" in result.stdout.lower()


def test_real_access_confined_to_door_settings():
    forbidden = ["Library/" + "Messages", "chat" + ".db", "osa" + "script",
                 "System " + "Events", "application " + r"""["']Messages""",
                 r"\bimsg\s+(send|history|watch|rpc)\b", "com.apple." + "MobileSMS"]
    for file in PACK.rglob("*"):
        if not file.is_file() or file.suffix in {".pyc", ".md"}:
            continue
        if file.relative_to(PACK).as_posix() in {"adapter/door/settings.mjs", "imsg/line.patch"}:
            continue
        for pattern in forbidden:
            assert not re.search(pattern, file.read_text(), re.I), file.name


def test_portable_core():
    subprocess.run(["node", "--test"], cwd=PACK / "adapter/test", check=True)
