from pathlib import Path
import os
import re
import shlex
import subprocess
from collections import defaultdict

import pytest
import yaml


REPO_ROOT = Path(__file__).resolve().parents[1]

# The steps of the `check` job: the set-up, which runs in every part, and what
# each part runs. A step that is added, taken out or moved changes this list too.
SET_UP_STEPS = [
    "Check out repository",
    "Set up Python",
    "Set up Go",
    "Install Python test dependencies",
    "Check that every step runs in its part",
    "Install Gastown shell test dependencies",
]
STEPS_OF_PART = {
    "python": [
        "Run Python pack tests",
    ],
    "gc": [
        "Name the gc release to install",
        "Restore the built gc",
        "Install gc",
        "Lint and exercise shared role prompt composition",
        "Stand each maintained pack up against gc",
        "Check gastown lint findings against the pinned set",
        "Run runtime-cloudflare RPP conformance",
    ],
    "slack-full-adapter": [
        "Run Slack full adapter tests",
    ],
    "rest": [
        "Validate registry",
        "Run follow-through Node tests on Linux",
        "Run Gastown shell tests",
        "Run root module embed tests",
        "Run Slack full CLI tests",
        "Run Slack channel adapter tests",
        "Run Slack mini adapter tests",
        "Run Teams adapter tests",
        "Run runtime-cloudflare module tests",
    ],
}


def test_python_suite_directories_match_and_modules_have_unique_names() -> None:
    workflow = yaml.safe_load((REPO_ROOT / ".github/workflows/ci.yml").read_text())
    step = next(s for s in workflow["jobs"]["check"]["steps"]
                if s.get("name") == "Run Python pack tests")
    ci_dirs = shlex.split(step["run"])[3:]
    ci_dirs = [d for d in ci_dirs if not d.startswith("-")]
    make_line = next(line for line in (REPO_ROOT / "Makefile").read_text().splitlines()
                     if line.startswith("PYTEST_DIRS ?="))
    make_dirs = shlex.split(make_line.split("?=", 1)[1])
    problems = []
    if set(ci_dirs) != set(make_dirs):
        problems.append(f"CI/Makefile directory mismatch: {set(ci_dirs) ^ set(make_dirs)}")
    names = defaultdict(list)
    for directory in sorted(set(ci_dirs + make_dirs)):
        assert (REPO_ROOT / directory).is_dir(), directory
        for module in (REPO_ROOT / directory).rglob("test_*.py"):
            names[module.stem].append(str(module.relative_to(REPO_ROOT)))
    problems.extend(f"duplicate module {name}: {paths}" for name, paths in names.items()
                    if len(paths) > 1)
    assert not problems, "\n".join(problems)


def test_every_step_of_check_runs_in_its_part() -> None:
    """A step that is gone, or whose `if` names no part, runs nowhere, and CI would stay green."""
    workflow = yaml.safe_load((REPO_ROOT / ".github/workflows/ci.yml").read_text(encoding="utf-8"))
    check = workflow["jobs"]["check"]
    assert check["strategy"]["matrix"] == {"part": list(STEPS_OF_PART)}
    steps = defaultdict(list)
    for step in check["steps"]:
        steps[step.get("if")].append(step.get("name"))
    expected = {f"matrix.part == '{part}'": names for part, names in STEPS_OF_PART.items()}
    assert dict(steps) == {None: SET_UP_STEPS, **expected}


def test_the_check_row_is_green_only_when_every_part_is() -> None:
    workflow = yaml.safe_load((REPO_ROOT / ".github/workflows/ci.yml").read_text(encoding="utf-8"))
    row = workflow["jobs"]["check-result"]
    assert row == {
        "name": "Check",
        "needs": "check",
        "if": "always()",
        "runs-on": row["runs-on"],
        "steps": [{"run": 'test "${{ needs.check.result }}" = success'}],
    }


def test_order_scope_regression_runs_with_installed_gc() -> None:
    workflow = yaml.safe_load(
        REPO_ROOT.joinpath(".github", "workflows", "ci.yml").read_text(encoding="utf-8")
    )
    jobs = workflow["jobs"]
    assert "check" in jobs, f"no job 'check' in CI; found: {sorted(jobs)}"
    steps = jobs["check"]["steps"]
    step_name = "Lint and exercise shared role prompt composition"
    matching = [step for step in steps if step.get("name") == step_name]
    assert matching, (
        f"no step named {step_name!r} in CI job 'check'; "
        f"found: {[step.get('name') for step in steps]}"
    )

    invocation = (
        'GC_TEST_BIN="$GC_BIN" python3 -m pytest '
        "oversight-rig/tests/test_order_scopes.py -q"
    )
    # Look at the step's *active* lines, not the raw block: a commented-out or
    # `|| true`-suffixed invocation still contains the substring while no
    # longer running, or no longer able to fail the job.
    active = [
        line.strip()
        for line in matching[0]["run"].splitlines()
        if line.strip() and not line.strip().startswith("#")
    ]
    running = [line for line in active if line.startswith(invocation)]
    assert running, (
        f"{step_name!r} does not run the order-scope regression "
        f"(absent or commented out); active lines: {active}"
    )
    assert not any("||" in line for line in running), (
        "the order-scope regression is short-circuited, so a failure cannot "
        f"fail the job: {running}"
    )


GC_MODULE = "github.com/gastownhall/gascity"


def test_the_gc_of_the_check_is_an_exact_release() -> None:
    """With @latest, a release upstream turned every open pull request red at once."""
    workflow = yaml.safe_load((REPO_ROOT / ".github/workflows/ci.yml").read_text(encoding="utf-8"))
    steps = workflow["jobs"]["check"]["steps"]
    release = next(s for s in steps if s.get("id") == "gc-release")
    assert re.fullmatch(r"v\d+\.\d+\.\d+", release["env"]["GC_VERSION"])

    install = next(s for s in steps if s.get("name") == "Install gc")
    assert install["env"]["GC_VERSION"] == "${{ steps.gc-release.outputs.version }}"
    # Every place in the workflow that names a version of the module names that one.
    runs = [s.get("run", "") for job in workflow["jobs"].values() for s in job["steps"]]
    asked = [v for run in runs for v in re.findall(rf"{GC_MODULE}[\w./-]*@([^\s\"']+)", run)]
    assert asked == ["$GC_VERSION"]


@pytest.mark.parametrize("gowork_set", [
    pytest.param(False, id="go.mod names another go"),
    pytest.param(True, id="GOWORK names a go.work with another go"),
])
def test_the_checkout_does_not_choose_the_go_in_the_key(tmp_path: Path, gowork_set: bool) -> None:
    """The step that names the gc release runs as it stands, in a checkout that would steer go."""
    workflow = yaml.safe_load((REPO_ROOT / ".github/workflows/ci.yml").read_text(encoding="utf-8"))
    step = next(s for s in workflow["jobs"]["check"]["steps"] if s.get("id") == "gc-release")

    checkout, outside, runner_temp = (tmp_path / name for name in ("checkout", "outside", "_temp"))
    for directory in (checkout, outside, runner_temp):
        directory.mkdir()
    (checkout / "go.mod").write_text("module example.com/packs\n\ngo 1.22\n\ntoolchain go1.999.0\n")
    env = {
        "PATH": os.environ["PATH"], "HOME": str(tmp_path / "home"), "GOENV": "off",
        "GOPROXY": "off", "GOSUMDB": "off", "GOTOOLCHAIN": "auto",
    }
    installed_go = subprocess.run(["go", "env", "GOVERSION"], cwd=outside, env=env, check=True,
                                  capture_output=True, text=True).stdout.strip()

    output = tmp_path / "output"
    step_env = env | step["env"] | {
        "RUNNER_OS": "Linux", "RUNNER_ARCH": "X64", "ImageOS": "ubuntu24",
        "RUNNER_TEMP": str(runner_temp), "GITHUB_OUTPUT": str(output),
    }
    if gowork_set:
        (checkout / "go.work").write_text("go 1.22\n\ntoolchain go1.999.0\n\nuse .\n")
        step_env["GOWORK"] = str(checkout / "go.work")
    ran = subprocess.run(["bash", "-e", "-c", step["run"]], cwd=checkout, env=step_env,
                         capture_output=True, text=True)
    assert ran.returncode == 0, ran.stderr
    version = step["env"]["GC_VERSION"]
    assert output.read_text().splitlines() == [
        f"version={version}",
        f"key=gc-Linux-X64-ubuntu24-{installed_go}-{version}",
    ]
