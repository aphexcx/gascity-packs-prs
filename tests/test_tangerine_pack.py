"""Exercise the pack against local Git objects, without downloading a runtime."""

import os
from pathlib import Path
import platform
import re
import shlex
import shutil
import stat
import subprocess
import tomllib

import pytest


PACK = Path(__file__).resolve().parents[1] / "tangerine"
REPOSITORY = "https://github.com/madebywelch/tangerine"
KEY = "tg_live_example"


def test_source_pin():
    url, sha = (PACK / "assets/source.pin").read_text().split()
    assert url == REPOSITORY
    assert re.fullmatch("[0-9a-f]{40}", sha)


def test_pack_manifest():
    manifest = tomllib.loads((PACK / "pack.toml").read_text())
    assert set(manifest) == {"pack"}
    pack = manifest["pack"]
    assert set(pack) == {"name", "schema", "version", "description"}
    assert (pack["name"], pack["schema"], pack["version"]) == ("tangerine", 2, "0.1.0")
    assert pack["description"].strip() and "\n" not in pack["description"]


def test_no_secrets():
    secret = re.compile(
        r"sk-[A-Za-z0-9_-]{16,}|gh[pousr]_[A-Za-z0-9]{20,}|github_pat_\w{20,}|"
        r"-----BEGIN [A-Z ]*PRIVATE KEY-----|"
        r"(?i:\b[A-Z0-9_]*(?:API_KEY|PASSWORD|SECRET|TOKEN)\s*[:=]\s*\S+)"
    )
    for path in PACK.rglob("*"):
        if path.is_file():
            assert not secret.search(path.read_text()), path.relative_to(PACK)


def executable(path, body):
    path.write_text("#!/bin/sh\nset -eu\n" + body)
    path.chmod(0o755)


@pytest.fixture
def install(tmp_path):
    pack = tmp_path / "pack"
    shutil.copytree(PACK, pack)
    state = tmp_path / "pack state"
    repo = tmp_path / "source"
    repo.mkdir()
    env = {"HOME": str(tmp_path), "PATH": os.environ["PATH"], "GIT_CONFIG_NOSYSTEM": "1"}

    def git(*args):
        return subprocess.check_output(["git", *args], cwd=repo, env=env, text=True).strip()

    git("init", "-q")
    commits = []
    for version in ("first", "second"):
        (repo / "source.txt").write_text(version)
        git("add", "source.txt")
        git("-c", "user.name=test", "-c", "user.email=test@example.invalid",
            "commit", "-qm", version)
        commits.append(git("rev-parse", "HEAD"))

    # Replace only the transport. Git still writes FETCH_HEAD and exports the real tree.
    bin_dir = tmp_path / "bin"
    bin_dir.mkdir()
    executable(bin_dir / "git", f"""
git_bin={shlex.quote(shutil.which("git"))}
fixture={shlex.quote(str(tmp_path))}
if [ "$1" = fetch ]; then
    [ "$GIT_TERMINAL_PROMPT" = 0 ] && [ "$GIT_CONFIG_NOSYSTEM" = 1 ] || exit 2
    [ "$GIT_CONFIG_GLOBAL" = /dev/null ] && [ -z "${{GIT_ASKPASS:-}}" ] || exit 2
    requested=$(cat "$fixture/requested")
    case "$*" in *" {REPOSITORY} $requested") ;; *) exit 2 ;; esac
    echo fetch >> "$fixture/fetches"
    export GIT_ALLOW_PROTOCOL=file
    exec "$git_bin" fetch -q "$fixture/source" "$(cat "$fixture/served")"
fi
exec "$git_bin" "$@"
""")
    arch = "arm64" if platform.machine() in ("aarch64", "arm64") else "x64"
    node_bin = state / f"node-v24.22.3-{platform.system().lower()}-{arch}" / "bin"
    node_bin.mkdir(parents=True)
    # Stand in for the store: one line in `organizations` for each organization it holds.
    (tmp_path / "organizations").touch()
    executable(node_bin / "node", f"""
fixture={shlex.quote(str(tmp_path))}
case "$*" in
    "-e "*) grep -c . "$fixture/organizations" || true ;;
    *"/dist/cli.js migrate") echo migrate >> "$fixture/calls" ;;
    *"/dist/cli.js bootstrap "*)
        echo bootstrap >> "$fixture/calls"
        [ ! -e "$fixture/bootstrap-fails" ] || exit 1
        echo made-by-install >> "$fixture/organizations"
        for output; do :; done
        echo {KEY} | tee "$output"
        ;;
esac
""")
    executable(node_bin / "corepack", """
if [ "$*" = "pnpm build" ]; then
    cat source.txt >> "$HOME/builds"
    mkdir dist
    touch dist/cli.js
fi
""")

    def run(requested, served):
        (pack / "assets/source.pin").write_text(f"{REPOSITORY} {requested}\n")
        (tmp_path / "requested").write_text(requested)
        (tmp_path / "served").write_text(served)
        return subprocess.run(
            [pack / "commands/install/run.sh"], cwd=tmp_path, capture_output=True, text=True,
            env={**env, "PATH": f"{bin_dir}:{env['PATH']}", "GC_PACK_DIR": str(pack),
                 "GC_PACK_STATE_DIR": str(state), "GIT_ASKPASS": "unused"},
        )

    return run, state, *commits


@pytest.mark.parametrize("failure", ["mismatch", "unavailable"])
def test_bad_fetch_preserves_install(install, failure):
    run, state, first, second = install
    result = run(first, first)
    assert result.returncode == 0, result.stderr
    result = run(second, first if failure == "mismatch" else "absent")
    assert result.returncode != 0
    assert not result.stdout and len(result.stderr.splitlines()) == 1
    assert ("mismatch" if failure == "mismatch" else "fetch") in result.stderr
    assert (state / "builds").read_text() == "first"
    assert (state / "app/source.txt").read_text() == "first"
    assert (state / "installed-commit").read_text().strip() == first


def test_install_rebuilds_only_on_pin_change(install, tmp_path):
    run, state, first, second = install
    result = run(first, first)
    assert result.returncode == 0, result.stderr
    settings = state / "tangerine.env"
    assert settings.read_bytes() == b""
    assert stat.S_IMODE(settings.stat().st_mode) == 0o600
    settings.write_text("# retained\n")
    for pin in (first, second):
        result = run(pin, pin)
        assert result.returncode == 0, result.stderr
    assert (tmp_path / "fetches").read_text().splitlines() == ["fetch", "fetch"]
    assert (state / "builds").read_text() == "firstsecond"
    assert (state / "installed-commit").read_text().strip() == second
    assert {p.name for p in (state / "app").iterdir()} == {"source.txt", "dist"}
    assert settings.read_text() == "# retained\n"


def test_install_makes_the_one_organization(install, tmp_path):
    run, _, first, second = install
    for pin in (first, first, second):
        result = run(pin, pin)
        assert result.returncode == 0, result.stderr
    assert (tmp_path / "calls").read_text().split() == ["migrate", "bootstrap", "migrate", "migrate"]
    assert (tmp_path / "organizations").read_text() == "made-by-install\n"


def test_install_keeps_no_organization_key(install):
    run, state, first, _ = install
    result = run(first, first)
    assert result.returncode == 0, result.stderr
    assert KEY not in result.stdout + result.stderr
    assert not [p for p in state.rglob("*") if p.is_file() and p.name != "node" and KEY in p.read_text()]


def test_install_recovers_when_the_organization_fails(install, tmp_path):
    run, _, first, _ = install
    (tmp_path / "bootstrap-fails").touch()
    result = run(first, first)
    assert result.returncode != 0
    assert "is installed" not in result.stdout
    assert len(result.stderr.splitlines()) == 1 and "organization" in result.stderr
    (tmp_path / "bootstrap-fails").unlink()
    result = run(first, first)
    assert result.returncode == 0, result.stderr
    assert (tmp_path / "organizations").read_text() == "made-by-install\n"


@pytest.mark.parametrize("existing", ["kept\n", "kept\nalso kept\n"])
def test_install_leaves_existing_organizations(install, tmp_path, existing):
    run, _, first, _ = install
    (tmp_path / "organizations").write_text(existing)
    result = run(first, first)
    assert result.returncode == 0, result.stderr
    assert (tmp_path / "calls").read_text().split() == ["migrate"]
    assert (tmp_path / "organizations").read_text() == existing
    warned = [line for line in result.stderr.splitlines() if "more than one organization" in line]
    assert len(warned) == existing.count("\n") - 1
