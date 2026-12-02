"""The mail-relay pack: its one service declaration and its start script.

The start script is run as gc runs a proxy_process command: from a copy of
the pack's folder, with the GC_SERVICE_* variables set. A stand-in program
takes the place of gc-mail-relay and records how it was started.
"""

from __future__ import annotations

import os
import pathlib
import re
import shutil
import stat
import subprocess
import tomllib

import pytest

REPO_ROOT = pathlib.Path(__file__).resolve().parent.parent
PACK_DIR = REPO_ROOT / "mail-relay"
RUN_SH = PACK_DIR / "run.sh"
README = PACK_DIR / "README.md"

# The stand-in writes its process id, its arguments and the variables gc
# hands a service to RECORD, one per line, then exits with STAND_IN_EXIT.
STAND_IN = """#!/bin/sh
{
  echo "pid=$$"
  for arg in "$@"; do echo "arg=$arg"; done
  for name in GC_SERVICE_NAME GC_SERVICE_STATE_ROOT GC_SERVICE_SECRETS_DIR GC_SERVICE_SOCKET GC_CITY GC_CITY_PATH; do
    eval "value=\\${$name-unset}"
    echo "env $name=$value"
  done
} > "$RECORD"
exit "${STAND_IN_EXIT:-0}"
"""

# The acceptance grep A4, as written: any match anywhere in the file.
WORDS = re.compile(r"curl|wget|git clone|go build|go install|sudo")


def _stand_in(path: pathlib.Path) -> pathlib.Path:
    path.write_text(STAND_IN)
    path.chmod(0o755)
    return path


class Service:
    """A copy of the pack and the folders gc would give its service."""

    def __init__(self, tmp: pathlib.Path):
        self.pack = tmp / "pack"
        self.pack.mkdir()
        shutil.copy(RUN_SH, self.pack / "run.sh")
        (self.pack / "run.sh").chmod(0o755)
        self.city = tmp / "city"
        self.root = self.city / ".gc" / "services" / "mail-relay"
        for sub in ("data", "run", "logs"):
            (self.root / sub).mkdir(parents=True)
        (self.root / "secrets").mkdir(mode=0o700)
        self.socket = tmp / "sock" / "mail-relay.sock"
        self.socket.parent.mkdir()
        self.record = tmp / "record.txt"
        self.empty_path = tmp / "emptybin"
        self.empty_path.mkdir()
        self.path_bin = tmp / "pathbin"
        self.path_bin.mkdir()
        self.env = {
            "PATH": f"{self.path_bin}:{self.empty_path}:/usr/bin:/bin",
            "HOME": str(tmp / "home"),
            "RECORD": str(self.record),
            "GC_SERVICE_NAME": "mail-relay",
            "GC_SERVICE_STATE_ROOT": str(self.root),
            "GC_SERVICE_SECRETS_DIR": str(self.root / "secrets"),
            "GC_SERVICE_RUN_ROOT": str(self.root / "run"),
            "GC_SERVICE_SOCKET": str(self.socket),
            "GC_CITY": str(self.city),
            "GC_CITY_PATH": str(self.city),
        }

    def settings(self) -> pathlib.Path:
        path = self.root / "settings.toml"
        path.write_text('city = "alpha"\nrelay-url = "https://relay.example.com"\n')
        path.chmod(0o600)
        return path

    def program(self) -> pathlib.Path:
        return _stand_in(self.root / "gc-mail-relay")

    def start(self, extra=None, drop=()):
        before = self.snapshot()
        env = dict(self.env)
        env.update(extra or {})
        for name in drop:
            env.pop(name, None)
        proc = subprocess.Popen(
            ["./run.sh"],
            cwd=self.pack,
            env=env,
            stdout=subprocess.PIPE,
            stderr=subprocess.PIPE,
            text=True,
        )
        out, err = proc.communicate(timeout=30)
        self.wrote = self.snapshot() != before
        return proc.pid, proc.returncode, out, err

    def recorded(self) -> list[str]:
        return self.record.read_text().splitlines()

    def snapshot(self) -> dict[str, tuple[int, int]]:
        found = {}
        for top in (self.pack, self.city):
            for path in sorted(top.rglob("*")):
                st = path.lstat()
                found[str(path)] = (stat.S_IMODE(st.st_mode), st.st_size)
        return found


@pytest.fixture()
def service(tmp_path: pathlib.Path) -> Service:
    return Service(tmp_path)


def _refusal(service: Service, code: int, out: str, err: str) -> str:
    assert not service.wrote, "the start script wrote a file while refusing"
    assert code != 0, (out, err)
    assert out == "", out
    lines = err.splitlines()
    assert len(lines) == 1, err
    assert err.endswith("\n"), repr(err)
    return lines[0]


# A1: the service is declared as gc reads it.


def test_pack_declares_exactly_one_private_proxy_process_service():
    with open(PACK_DIR / "pack.toml", "rb") as fh:
        pack = tomllib.load(fh)
    assert pack["pack"]["name"] == "mail-relay"
    assert pack["pack"]["schema"] == 2
    services = pack.get("service", [])
    assert len(services) == 1, services
    svc = services[0]
    assert svc["name"] == "mail-relay"
    assert svc["kind"] == "proxy_process"
    assert svc["publication"] == {"visibility": "private"}
    assert svc["process"] == {"command": ["./run.sh"], "health_path": "/healthz"}


def test_service_command_is_the_tracked_executable_start_script():
    assert RUN_SH.is_file() and os.access(RUN_SH, os.X_OK)
    tracked = subprocess.run(
        ["git", "ls-files", "--error-unmatch", "run.sh"], cwd=PACK_DIR, capture_output=True, text=True
    )
    assert tracked.returncode == 0, tracked.stderr
    mode = subprocess.run(
        ["git", "ls-files", "--stage", "run.sh"], cwd=PACK_DIR, capture_output=True, text=True
    )
    assert mode.stdout.startswith("100755 "), mode.stdout


# A2: the start script refuses plainly.


def test_no_program_refuses_in_one_line_and_runs_nothing(service):
    service.settings()
    _, code, out, err = service.start()
    line = _refusal(service, code, out, err)
    assert f"{service.root}/gc-mail-relay" in line
    assert "gc-mail-relay on PATH" in line
    assert 'README.md "Build the program"' in line
    assert "settings.toml" not in line
    assert not service.record.exists()


def test_no_settings_file_refuses_in_one_line_and_runs_nothing(service):
    service.program()
    _, code, out, err = service.start()
    line = _refusal(service, code, out, err)
    assert f"{service.root}/settings.toml" in line
    assert 'README.md "Write the settings file"' in line
    assert "on PATH" not in line
    assert not service.record.exists()


def test_both_missing_are_named_in_the_same_one_line(service):
    _, code, out, err = service.start()
    line = _refusal(service, code, out, err)
    assert f"{service.root}/gc-mail-relay" in line
    assert f"{service.root}/settings.toml" in line
    assert not service.record.exists()


def test_program_variable_naming_a_missing_file_refuses_without_falling_back(service, tmp_path):
    service.program()
    service.settings()
    missing = tmp_path / "nowhere" / "gc-mail-relay"
    _, code, out, err = service.start({"GC_MAIL_RELAY_BIN": str(missing)})
    line = _refusal(service, code, out, err)
    assert f"{missing} (GC_MAIL_RELAY_BIN)" in line
    assert not service.record.exists()


def test_settings_variable_naming_a_missing_file_refuses_without_falling_back(service, tmp_path):
    service.program()
    service.settings()
    missing = tmp_path / "nowhere" / "settings.toml"
    _, code, out, err = service.start({"GC_MAIL_RELAY_SETTINGS": str(missing)})
    line = _refusal(service, code, out, err)
    assert f"{missing} (GC_MAIL_RELAY_SETTINGS)" in line
    assert not service.record.exists()


def test_a_plain_file_on_path_is_not_a_program(service):
    service.settings()
    (service.path_bin / "gc-mail-relay").write_text("#!/bin/sh\nexit 0\n")  # not executable
    _, code, out, err = service.start()
    line = _refusal(service, code, out, err)
    assert f"no program at {service.root}/gc-mail-relay or gc-mail-relay on PATH" in line
    assert not service.record.exists()


@pytest.mark.parametrize("kind", ["plain file", "folder"])
def test_a_program_in_the_service_folder_that_cannot_run_is_named_not_bypassed(service, kind):
    service.settings()
    broken = service.root / "gc-mail-relay"
    if kind == "folder":
        broken.mkdir()
    else:
        broken.write_text("#!/bin/sh\nexit 0\n")
        broken.chmod(0o644)
    _stand_in(service.path_bin / "gc-mail-relay")
    _, code, out, err = service.start()
    line = _refusal(service, code, out, err)
    assert f"the program at {broken} is not an executable file" in line
    assert not service.record.exists()


def test_a_variable_naming_a_program_that_cannot_run_refuses(service, tmp_path):
    service.settings()
    service.program()
    plain = tmp_path / "plain-file"
    plain.write_text("#!/bin/sh\nexit 0\n")
    plain.chmod(0o644)
    _, code, out, err = service.start({"GC_MAIL_RELAY_BIN": str(plain)})
    line = _refusal(service, code, out, err)
    assert f"{plain} (GC_MAIL_RELAY_BIN) is not executable" in line
    assert not service.record.exists()


@pytest.mark.parametrize("variable", ["GC_MAIL_RELAY_BIN", "GC_MAIL_RELAY_SETTINGS"])
def test_a_relative_path_in_a_variable_refuses(service, variable):
    service.settings()
    service.program()
    (service.pack / "gc-mail-relay").write_text("#!/bin/sh\necho pack-copy > \"$RECORD\"\n")
    (service.pack / "gc-mail-relay").chmod(0o755)
    (service.pack / "settings.toml").write_text('city = "alpha"\n')
    relative = "gc-mail-relay" if variable == "GC_MAIL_RELAY_BIN" else "settings.toml"
    _, code, out, err = service.start({variable: relative})
    line = _refusal(service, code, out, err)
    assert f"{variable} is not a full path: {relative}" in line
    assert not service.record.exists()


def test_a_settings_path_that_is_a_folder_is_missing(service):
    service.program()
    (service.root / "settings.toml").mkdir()
    _, code, out, err = service.start()
    line = _refusal(service, code, out, err)
    assert f"no settings file at {service.root}/settings.toml" in line
    assert not service.record.exists()


def test_without_a_state_root_and_no_variables_it_refuses(service):
    _stand_in(service.path_bin / "gc-mail-relay")
    _, code, out, err = service.start(drop=["GC_SERVICE_STATE_ROOT"])
    line = _refusal(service, code, out, err)
    assert "GC_SERVICE_STATE_ROOT" in line and "GC_MAIL_RELAY_SETTINGS" in line
    assert not service.record.exists()


def test_a_newline_in_a_path_still_gives_one_line(service, tmp_path):
    odd = tmp_path / "a\nb" / "settings.toml"
    service.program()
    _, code, out, err = service.start({"GC_MAIL_RELAY_SETTINGS": str(odd)})
    _refusal(service, code, out, err)


def test_refusals_name_sections_the_install_page_has():
    headings = {line.lstrip("#").strip() for line in README.read_text().splitlines() if line.startswith("#")}
    named = set(re.findall(r'README\.md \\?"([^"\\]+)\\?"', RUN_SH.read_text()))
    assert named == {"Build the program", "Write the settings file"}, named
    for section in named:
        assert any(h.endswith(section) for h in headings), (section, headings)


# A3: the start script starts the program.


def _start_and_check(service, extra=None, *, program, settings):
    pid, code, out, err = service.start(extra)
    assert code == 0, (out, err)
    assert out == "" and err == "", (out, err)
    rec = service.recorded()
    assert rec[0] == f"pid={pid}", (rec, pid)  # exec: the started process is the program
    assert [l for l in rec if l.startswith("arg=")] == ["arg=run", "arg=--config", f"arg={settings}"]
    env = dict(l[4:].split("=", 1) for l in rec if l.startswith("env "))
    assert env == {
        "GC_SERVICE_NAME": "mail-relay",
        "GC_SERVICE_STATE_ROOT": service.env["GC_SERVICE_STATE_ROOT"],
        "GC_SERVICE_SECRETS_DIR": service.env["GC_SERVICE_SECRETS_DIR"],
        "GC_SERVICE_SOCKET": service.env["GC_SERVICE_SOCKET"],
        "GC_CITY": service.env["GC_CITY"],
        "GC_CITY_PATH": service.env["GC_CITY_PATH"],
    }
    assert not service.wrote  # the script itself writes nothing
    return program


def test_program_and_settings_in_the_service_folder_are_execd(service):
    settings = service.settings()
    program = service.program()
    _start_and_check(service, program=program, settings=settings)


def test_program_on_path_is_used_when_the_service_folder_has_none(service):
    settings = service.settings()
    program = _stand_in(service.path_bin / "gc-mail-relay")
    _start_and_check(service, program=program, settings=settings)


def test_the_service_folder_comes_before_path(service):
    settings = service.settings()
    service.program()
    decoy = service.path_bin / "gc-mail-relay"
    decoy.write_text("#!/bin/sh\necho decoy > \"$RECORD\"\n")
    decoy.chmod(0o755)
    _start_and_check(service, program=service.root / "gc-mail-relay", settings=settings)


def test_variables_come_before_the_service_folder(service, tmp_path):
    service.settings()
    service.program()
    elsewhere = tmp_path / "elsewhere"
    elsewhere.mkdir()
    program = _stand_in(elsewhere / "relay-agent")
    settings = elsewhere / "relay.toml"
    settings.write_text('city = "alpha"\n')
    _start_and_check(
        service,
        {"GC_MAIL_RELAY_BIN": str(program), "GC_MAIL_RELAY_SETTINGS": str(settings)},
        program=program,
        settings=settings,
    )


def test_both_variables_start_the_program_without_a_state_root(service, tmp_path):
    elsewhere = tmp_path / "elsewhere"
    elsewhere.mkdir()
    program = _stand_in(elsewhere / "relay-agent")
    settings = elsewhere / "relay.toml"
    settings.write_text('city = "alpha"\n')
    pid, code, out, err = service.start(
        {"GC_MAIL_RELAY_BIN": str(program), "GC_MAIL_RELAY_SETTINGS": str(settings)},
        drop=["GC_SERVICE_STATE_ROOT"],
    )
    assert code == 0 and out == "" and err == "", (code, out, err)
    rec = service.recorded()
    assert rec[0] == f"pid={pid}"
    assert [l for l in rec if l.startswith("arg=")] == ["arg=run", "arg=--config", f"arg={settings}"]
    assert "env GC_SERVICE_STATE_ROOT=unset" in rec
    assert not service.wrote


def test_the_program_exit_status_is_the_service_exit_status(service):
    service.settings()
    service.program()
    _, code, _, _ = service.start({"STAND_IN_EXIT": "7"})
    assert code == 7


def test_a_shell_function_named_like_the_program_is_not_run(service):
    settings = service.settings()
    program = _stand_in(service.path_bin / "gc-mail-relay")
    shadow = {"BASH_FUNC_gc-mail-relay%%": "() {  echo shadowed > \"$RECORD\"; return 0\n}"}
    _start_and_check(service, shadow, program=program, settings=settings)


def test_settings_values_are_never_printed(service):
    secret = "relay-url-value-that-must-not-show"
    settings = service.root / "settings.toml"
    settings.write_text(f'relay-url = "https://{secret}.example.com"\n')
    _, code, out, err = service.start()
    line = _refusal(service, code, out, err)
    assert secret not in line


# A4 as a standing check: the script never fetches, builds or elevates.


def test_start_script_never_downloads_builds_or_uses_sudo():
    hits = [l for l in RUN_SH.read_text().splitlines() if WORDS.search(l)]
    assert hits == [], hits
