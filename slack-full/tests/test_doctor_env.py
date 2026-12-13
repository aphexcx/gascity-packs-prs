"""The doctor must inspect the same explicit env file as adapter/run.sh."""
import os
from pathlib import Path
import subprocess

import pytest

CHECK = Path(__file__).resolve().parents[1] / 'doctor/check-env.sh'
FUNNEL = CHECK.with_name('check-funnel.sh')
KEYS = ('SLACK_WORKSPACE_ID', 'SLACK_BOT_TOKEN', 'SLACK_SIGNING_SECRET', 'GC_CITY_NAME')


def run_check(check=CHECK, **env):
    clean = {'PATH': os.environ['PATH']}
    clean.update(env)
    return subprocess.run([str(check)], env=clean, text=True, capture_output=True)


def test_explicit_file_with_no_home(tmp_path):
    file = tmp_path / 'adapter-env'
    file.write_text(''.join(f'{name}=fixture-private-value\n' for name in KEYS))
    result = run_check(GC_SLACK_ADAPTER_ENV=str(file))
    assert result.returncode == 0, result.stdout + result.stderr
    assert 'fixture-private-value' not in result.stdout + result.stderr


def test_missing_explicit_file_rejects_ambient_credentials(tmp_path):
    result = run_check(GC_SLACK_ADAPTER_ENV=str(tmp_path / 'missing'),
                       **{name: 'fixture-private-value' for name in KEYS})
    assert result.returncode == 2
    assert 'GC_SLACK_ADAPTER_ENV' in result.stdout


def test_missing_home_reports_names_without_shell_error():
    result = run_check()
    assert result.returncode == 2
    assert all(name in result.stdout for name in KEYS)
    assert result.stderr == ''
    assert '/.config/' not in result.stdout


@pytest.fixture
def doctor_env(tmp_path):
    tailscale = tmp_path / 'tailscale'
    tailscale.write_text('#!/bin/sh\necho "$*" > "$HOME/called"\necho "$FUNNEL_STATUS"\n')
    tailscale.chmod(0o755)
    return dict(HOME=str(tmp_path), PATH=f'{tmp_path}:{os.environ["PATH"]}',
                **{key: 'fixture-private-value' for key in KEYS if key != 'SLACK_SIGNING_SECRET'})


@pytest.mark.parametrize('settings, socket, missing', [
    ({'SLACK_APP_TOKEN': 'fixture-app'}, True, None),
    ({'SLACK_SOCKET_MODE': 'auto', 'SLACK_APP_TOKEN': 'fixture-app'}, True, None),
    ({'SLACK_SOCKET_MODE': ' ON ', 'SLACK_APP_TOKEN': 'fixture-app'}, True, None),
    ({'SLACK_SOCKET_MODE': 'on'}, True, 'SLACK_APP_TOKEN'),
    ({}, False, 'SLACK_SIGNING_SECRET'),
    ({'SLACK_APP_TOKEN': '  '}, False, 'SLACK_SIGNING_SECRET'),
    ({'SLACK_SOCKET_MODE': 'off', 'SLACK_APP_TOKEN': 'fixture-app'}, False, 'SLACK_SIGNING_SECRET'),
])
def test_transport_checks(tmp_path, doctor_env, settings, socket, missing):
    doctor_env.update(settings)
    env = run_check(**doctor_env)
    assert env.returncode == (2 if missing else 0), env.stdout + env.stderr
    if missing:
        assert env.stdout.splitlines()[0] == f'missing adapter env vars: {missing}'
    funnel = run_check(FUNNEL, **doctor_env)
    assert funnel.returncode == (0 if socket else 2), funnel.stdout + funnel.stderr
    if socket:
        assert 'not needed (Socket Mode)' in funnel.stdout
        assert not (tmp_path / 'called').exists()
    else:
        assert 'no Tailscale Funnel rule forwarding to adapter port 8765' in funnel.stdout
        assert (tmp_path / 'called').read_text() == 'funnel status\n'
    for result in (env, funnel):
        assert 'fixture-' not in result.stdout + result.stderr


def test_socket_file_overrides_ambient_without_sourcing(tmp_path, doctor_env):
    file = tmp_path / 'adapter-env'
    file.write_text('touch "$HOME/sourced"\nexport SLACK_APP_TOKEN="fixture-app"\n'
                    "SLACK_SOCKET_MODE='auto' # socket when a token is present\n")
    doctor_env.update(GC_SLACK_ADAPTER_ENV=str(file), SLACK_SOCKET_MODE='off')
    for check in (CHECK, FUNNEL):
        result = run_check(check, **doctor_env)
        assert result.returncode == 0, result.stdout + result.stderr
        assert 'fixture-' not in result.stdout + result.stderr
    assert not (tmp_path / 'sourced').exists()
    assert not (tmp_path / 'called').exists()


def test_default_file_can_disable_socket_mode(tmp_path, doctor_env):
    file = tmp_path / '.config/gc-slack-adapter/env'
    file.parent.mkdir(parents=True)
    file.write_text('SLACK_SOCKET_MODE=on\nexport SLACK_SOCKET_MODE="off"\nLISTEN_PUBLIC=:9988\n')
    doctor_env.update(SLACK_APP_TOKEN='fixture-app', FUNNEL_STATUS='proxy http://localhost:9988')
    result = run_check(**doctor_env)
    assert result.returncode == 2
    assert 'SLACK_SIGNING_SECRET' in result.stdout
    funnel = run_check(FUNNEL, **doctor_env)
    assert funnel.returncode == 0
    assert 'port 9988 present' in funnel.stdout
