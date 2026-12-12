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

# The stand-in writes its process id, the path it was started by, its
# arguments and the variables gc hands a service to RECORD, one per line,
# then exits with STAND_IN_EXIT.
STAND_IN = """#!/bin/sh
{
  echo "pid=$$"
  echo "prog=$0"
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


@pytest.mark.parametrize("kind", ["plain file", "folder", "broken link"])
def test_a_variable_naming_a_program_that_cannot_run_refuses(service, tmp_path, kind):
    service.settings()
    service.program()
    broken = tmp_path / "relay-agent"
    if kind == "folder":
        broken.mkdir()
    elif kind == "broken link":
        broken.symlink_to(tmp_path / "nowhere")
    else:
        broken.write_text("#!/bin/sh\nexit 0\n")
        broken.chmod(0o644)
    _, code, out, err = service.start({"GC_MAIL_RELAY_BIN": str(broken)})
    line = _refusal(service, code, out, err)
    # Something is there, so the line says what is wrong with it, never "no program".
    assert f"the program at {broken} (GC_MAIL_RELAY_BIN) is not an executable file" in line
    assert "no program" not in line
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
    assert rec[1] == f"prog={program}", (rec, program)  # and it is this program, not another copy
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
    assert rec[1] == f"prog={program}", rec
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


# The install page's blocks, run as a mayor would paste them, with stand-ins
# for the commands that reach the network, build or talk to gc.


def _page_blocks(heading: str) -> list[str]:
    """The sh blocks of the page's step whose heading ends with heading."""
    blocks, block, inside = [], None, False
    for line in README.read_text().splitlines():
        if line.startswith("#"):
            inside = line.startswith("### ") and line.endswith(heading)
            continue
        if not inside:
            continue
        if block is None and line == "```sh":
            block = []
        elif block is not None and line == "```":
            blocks.append("\n".join(block) + "\n")
            block = None
        elif block is not None:
            block.append(line)
    assert blocks, f"no sh block under a heading ending {heading!r}"
    return blocks


def _shells() -> list:
    found = []
    for name in ("sh", "bash", "zsh"):
        path = shutil.which(name)
        mark = () if path else (pytest.mark.skip(reason=f"no {name} on this machine"),)
        found.append(pytest.param(path or name, id=name, marks=mark))
    return found


# A pasted block runs in the mayor's own shell, where `set -e` is not in
# force and must not be set: the shell has to outlive a failed step, so the
# block itself must stop at it. BuildStep.run checks both: a line run after the
# block reports the block's status, and is missing if the block ended the shell.
GIT_STAND_IN = """#!/bin/sh
echo "git $*" >> "$CALLS"
if [ "$1" = clone ]; then
  [ "$FAIL" = clone ] && { echo "fatal: could not read from remote repository" >&2; exit 128; }
  mkdir -p "$3/cmd/gc-mail-relay"
elif [ "$1" = -C ] && [ "$3" = checkout ]; then
  [ "$FAIL" = checkout ] && { echo "fatal: reference is not a tree: $5" >&2; exit 128; }
fi
exit 0
"""

# go build writes a stand-in program; go version -m reports BUILT_REV, the
# commit the stand-in says the program was built from, and BUILT_MODIFIED.
GO_STAND_IN = """#!/bin/sh
echo "go $*" >> "$CALLS"
if [ "$1" = build ]; then
  [ "$FAIL" = build ] && { echo "build failed" >&2; exit 1; }
  out=
  while [ $# -gt 0 ]; do
    [ "$1" = -o ] && out=$2
    shift
  done
  printf '#!/bin/sh\\necho "program $*" >> "$CALLS"\\nprintf "Available Commands:\\\\n  keygen\\\\n  run\\\\n  send\\\\n"\\n' > "$out"
  chmod 755 "$out"
elif [ "$1" = version ]; then
  printf '%s: go1.27.3\\n\\tbuild\\tvcs=git\\n\\tbuild\\tvcs.revision=%s\\n\\tbuild\\tvcs.modified=%s\\n' "$3" "$BUILT_REV" "${BUILT_MODIFIED:-false}"
fi
exit 0
"""


class BuildStep:
    """A city folder with the service's folder, and stand-in git and go."""

    def __init__(self, tmp: pathlib.Path):
        self.block = _page_blocks("Build the program")[0]
        pins = re.findall(r"^GC_FORK_REV=([0-9a-f]{40})$", self.block, re.M)
        assert len(pins) == 1, self.block
        self.pin = pins[0]
        self.city = tmp / "city"
        self.svc = self.city / ".gc" / "services" / "mail-relay"
        self.svc.mkdir(parents=True)
        self.program = self.svc / "gc-mail-relay"
        tools = tmp / "tools"
        tools.mkdir()
        for name, text in (("git", GIT_STAND_IN), ("go", GO_STAND_IN)):
            (tools / name).write_text(text)
            (tools / name).chmod(0o755)
        (tmp / "tmp").mkdir()
        self.calls = tmp / "calls.txt"
        self.env = {
            "PATH": f"{tools}:/usr/bin:/bin",
            "HOME": str(tmp / "home"),
            "TMPDIR": str(tmp / "tmp"),
            "CALLS": str(self.calls),
            "FAIL": "",
            "BUILT_REV": self.pin,
        }

    def earlier_install(self):
        """A program left by an earlier install, as on a city that rebuilds."""
        self.program.write_text("#!/bin/sh\necho \"old-program $*\" >> \"$CALLS\"\n")
        self.program.chmod(0o755)
        return self.program.read_bytes()

    def run(self, shell, **extra):
        """Run the block, then one more line in the same shell; return the
        block's status, its output before that line, its stderr and the calls."""
        env = dict(self.env, **extra)
        proc = subprocess.run(
            [shell], input=self.block + 'echo "after-block status=$?"\n',
            cwd=self.city, env=env, capture_output=True, text=True, timeout=60,
        )
        calls = self.calls.read_text().splitlines() if self.calls.exists() else []
        out, marker, rest = proc.stdout.rpartition("after-block status=")
        assert marker and proc.returncode == 0, ("the block ended the shell", proc.returncode, proc.stdout, proc.stderr)
        return int(rest), out, proc.stderr, calls


@pytest.fixture()
def build_step(tmp_path: pathlib.Path) -> BuildStep:
    return BuildStep(tmp_path)


def _ran(calls, prefix):
    return [c for c in calls if c.startswith(prefix)]


@pytest.mark.parametrize("shell", _shells())
def test_build_step_a_failed_checkout_stops_before_the_build(build_step, shell):
    old = build_step.earlier_install()
    code, out, err, calls = build_step.run(shell, FAIL="checkout")
    assert code != 0, (out, err, calls)
    assert _ran(calls, "git -C") == [f"git -C {calls[0].split()[-1]} checkout --detach {build_step.pin}"], calls
    assert _ran(calls, "go ") == [], calls  # nothing built from what the clone left
    assert _ran(calls, "program") == [] and _ran(calls, "old-program") == [], calls
    assert build_step.program.read_bytes() == old  # the earlier program is not replaced
    assert "vcs.revision=" not in out


@pytest.mark.parametrize("shell", _shells())
def test_build_step_a_failed_clone_stops_before_the_checkout(build_step, shell):
    code, out, err, calls = build_step.run(shell, FAIL="clone")
    assert code != 0, (out, err, calls)
    assert [c.split()[1] for c in calls] == ["clone"], calls
    assert not build_step.program.exists()


@pytest.mark.parametrize("shell", _shells())
def test_build_step_a_failed_build_shows_no_program(build_step, shell):
    build_step.earlier_install()
    code, out, err, calls = build_step.run(shell, FAIL="build")
    assert code != 0, (out, err, calls)
    assert _ran(calls, "go version") == [] and _ran(calls, "old-program") == [], calls
    assert "vcs.revision=" not in out


@pytest.mark.parametrize("shell", _shells())
def test_build_step_proves_the_program_was_built_from_the_pin(build_step, shell):
    code, out, err, calls = build_step.run(shell)
    assert code == 0, (out, err, calls)
    assert [c.split()[1] for c in calls if c.startswith(("git ", "go "))] == ["clone", "-C", "build", "version", "version"]
    assert f"vcs.revision={build_step.pin}" in out
    assert "vcs.modified=false" in out
    for command in ("keygen", "run", "send"):
        assert f"  {command}" in out
    assert _ran(calls, "program") == ["program --help"], calls


@pytest.mark.parametrize("shell", _shells())
def test_build_step_refuses_a_program_built_from_another_commit(build_step, shell):
    other = "0123456789abcdef0123456789abcdef01234567"
    code, out, err, calls = build_step.run(shell, BUILT_REV=other)
    assert code != 0, (out, err, calls)
    assert _ran(calls, "program") == [], calls  # no "it worked" line after a wrong commit
    assert "Available Commands" not in out


@pytest.mark.parametrize("shell", _shells())
def test_build_step_refuses_a_program_built_from_changed_files(build_step, shell):
    code, out, err, calls = build_step.run(shell, BUILT_MODIFIED="true")
    assert code != 0, (out, err, calls)
    assert _ran(calls, "program") == [], calls
    assert "Available Commands" not in out


@pytest.mark.parametrize("shell", _shells())
def test_build_step_leaves_errexit_off_in_the_mayors_shell(build_step, shell):
    """After a good run a failing command does not end the mayor's shell."""
    build_step.block += "false\n"
    code, out, err, calls = build_step.run(shell)
    assert code == 1, (out, err, calls)


def test_build_step_names_the_pin_as_its_proof():
    """The 'it worked' words name the commit lines, not only the help."""
    text = README.read_text()
    step = text[text.index("### 2. Build the program") : text.index("### 3. ")]
    after = step[step.rindex("```") :]
    assert "vcs.revision=" in after and "GC_FORK_REV" in after, after
    assert "vcs.modified=false" in after, after
    assert "-buildvcs=true" in _page_blocks("Build the program")[0]


# Step 5's check line reads the agent's newest start only.

GC_STAND_IN = """#!/bin/sh
exit 0
"""

OLD_START = [
    "2026-12-01T10:00:00Z start city=alpha place=0 keys=1 peers=1 key-id=k1",
    "2026-12-01T10:00:01Z published key-id=k1 issued=1",
    "2026-12-01T10:05:00Z stop place=3",
]

# How an earlier run that published can end: the agent stops and says so, or
# it is killed or crashes and writes no stop line.
OLD_RUNS = pytest.mark.parametrize("old", [OLD_START, OLD_START[:2]], ids=["stopped", "killed"])


def _step5(tmp: pathlib.Path, shell: str, log: list[str]):
    svc = tmp / "city" / ".gc" / "services" / "mail-relay"
    (svc / "logs").mkdir(parents=True)
    (svc / "logs" / "service.log").write_text("\n".join(log) + "\n")
    tools = tmp / "tools"
    tools.mkdir()
    (tools / "gc").write_text(GC_STAND_IN)
    (tools / "gc").chmod(0o755)
    block = _page_blocks("Start the service and see it ready")[0]
    proc = subprocess.run(
        [shell], input=block, cwd=tmp / "city", capture_output=True, text=True, timeout=30,
        env={"PATH": f"{tools}:/usr/bin:/bin", "HOME": str(tmp / "home")},
    )
    assert proc.stderr == "", proc.stderr
    return proc.stdout.splitlines()


@pytest.mark.parametrize("shell", _shells())
def test_step5_shows_the_published_line_of_the_newest_start(tmp_path, shell):
    log = OLD_START + [
        "2026-12-01T11:00:00Z start city=alpha place=3 keys=1 peers=1 key-id=k1",
        "2026-12-01T11:00:01Z published key-id=k1 issued=1",
    ]
    assert _step5(tmp_path, shell, log) == [log[-1]]


@OLD_RUNS
@pytest.mark.parametrize("shell", _shells())
def test_step5_shows_no_old_published_line_after_a_start_that_did_not_publish(tmp_path, shell, old):
    log = old + [
        "2026-12-01T11:00:00Z start city=alpha place=3 keys=1 peers=1 key-id=k1",
        "2026-12-01T11:00:01Z publish-failed reason=unreachable",
    ]
    assert _step5(tmp_path, shell, log) == []


@OLD_RUNS
@pytest.mark.parametrize("shell", _shells())
def test_step5_shows_no_old_published_line_after_the_start_script_refused(tmp_path, shell, old):
    log = old + [
        "mail-relay: not starting: no settings file at /x/settings.toml; see README.md \"Write the settings file\"",
    ]
    assert _step5(tmp_path, shell, log) == []


@OLD_RUNS
@pytest.mark.parametrize("shell", _shells())
def test_step5_shows_no_old_published_line_after_the_program_refused(tmp_path, shell, old):
    log = old + ["settings: relay-url: required"]
    assert _step5(tmp_path, shell, log) == []


@pytest.mark.parametrize("shell", _shells())
def test_step5_keeps_a_republish_after_the_newest_start(tmp_path, shell):
    log = OLD_START + [
        "2026-12-01T11:00:00Z start city=alpha place=3 keys=1 peers=1 key-id=k1",
        "2026-12-01T11:00:01Z publish-failed reason=unreachable",
        "2026-12-01T11:00:09Z published key-id=k1 issued=1",
        "2026-12-01T11:02:00Z filed id=m1 from=hub",
    ]
    assert _step5(tmp_path, shell, log) == [log[-2]]


@pytest.mark.parametrize("shell", _shells())
def test_step5_shows_no_published_line_after_the_agent_stopped(tmp_path, shell):
    """A restart whose new process gc could not launch leaves the stop line last."""
    assert _step5(tmp_path, shell, OLD_START) == []


@pytest.mark.parametrize("shell", _shells())
def test_step5_reads_the_event_word_not_text_inside_a_line(tmp_path, shell):
    log = OLD_START + [
        "2026-12-01T11:00:00Z start city=alpha place=3 keys=1 peers=1 key-id=k1",
        "2026-12-01T11:00:01Z publish-failed reason=unreachable",
        '2026-12-01T11:02:00Z filed id="m1 published key-id=k9" from=hub',
    ]
    assert _step5(tmp_path, shell, log) == []
