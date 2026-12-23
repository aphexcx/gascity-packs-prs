"""The doctor must inspect the same explicit env file as adapter/run.sh."""
import json
import os
from pathlib import Path
import shutil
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
    return dict(HOME=str(tmp_path), GC_CITY_PATH=str(tmp_path), PATH=f'{tmp_path}:{os.environ["PATH"]}',
                **{key: 'fixture-private-value' for key in KEYS if key != 'SLACK_SIGNING_SECRET'})


@pytest.mark.parametrize('settings, socket, missing', [
    ({'SLACK_APP_TOKEN': 'xapp-fixture-app'}, True, None),
    ({'SLACK_SOCKET_MODE': 'auto', 'SLACK_APP_TOKEN': 'xapp-fixture-app'}, True, None),
    ({'SLACK_SOCKET_MODE': ' ON ', 'SLACK_APP_TOKEN': 'xapp-fixture-app'}, True, None),
    ({'SLACK_SOCKET_MODE': 'on'}, True, 'SLACK_APP_TOKEN'),
    ({}, False, 'SLACK_SIGNING_SECRET'),
    ({'SLACK_APP_TOKEN': '  '}, False, 'SLACK_SIGNING_SECRET'),
    ({'SLACK_SOCKET_MODE': 'off', 'SLACK_APP_TOKEN': 'xapp-fixture-app'}, False, 'SLACK_SIGNING_SECRET'),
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


def test_plain_socket_file_overrides_ambient(tmp_path, doctor_env):
    file = tmp_path / 'adapter-env'
    file.write_text('  # socket when a token is present\n\nexport SLACK_APP_TOKEN="xapp-fixture-app"\n'
                    "SLACK_SOCKET_MODE=' Auto '\n")
    doctor_env.update(GC_SLACK_ADAPTER_ENV=str(file), SLACK_SOCKET_MODE='off')
    for check in (CHECK, FUNNEL):
        result = run_check(check, **doctor_env)
        assert result.returncode == 0, result.stdout + result.stderr
        assert 'fixture-' not in result.stdout + result.stderr
    assert not (tmp_path / 'called').exists()


def test_default_file_can_disable_socket_mode(tmp_path, doctor_env):
    file = tmp_path / '.config/gc-slack-adapter/env'
    file.parent.mkdir(parents=True)
    file.write_text('SLACK_SOCKET_MODE=on\nexport SLACK_SOCKET_MODE="off"\nLISTEN_PUBLIC=:9988\n')
    doctor_env.update(SLACK_APP_TOKEN='xapp-fixture-app', FUNNEL_STATUS='proxy http://localhost:9988')
    result = run_check(**doctor_env)
    assert result.returncode == 2
    assert 'SLACK_SIGNING_SECRET' in result.stdout
    funnel = run_check(FUNNEL, **doctor_env)
    assert funnel.returncode == 0
    assert 'port 9988 present' in funnel.stdout


@pytest.mark.parametrize('installed', [False, True])
def test_funnel_never_echoes_adjacent_secret(tmp_path, doctor_env, installed):
    file = tmp_path / 'adapter-env'
    file.write_text('export LISTEN_PUBLIC=:9988 SLACK_SIGNING_SECRET=fixture-private-value\n')
    doctor_env['GC_SLACK_ADAPTER_ENV'] = str(file)
    if not installed:
        tools = tmp_path / 'bin'
        tools.mkdir()
        for name in ('dirname', 'python3'):
            (tools / name).symlink_to(shutil.which(name))
        doctor_env['PATH'] = str(tools)
    assert_file_rejected(tmp_path, doctor_env)
    file.write_text('LISTEN_PUBLIC=:9988\nSLACK_SIGNING_SECRET=fixture-private-value\n')
    result = run_check(FUNNEL, **doctor_env)
    assert result.returncode == (2 if installed else 0)
    assert '9988' in result.stdout
    assert ('tailscale not found' in result.stdout) == (not installed)
    assert 'fixture-' not in result.stdout + result.stderr
    assert run_check(**doctor_env).returncode == 0


@pytest.mark.parametrize('listen', [
    ':fixture-private-value', 'host:123456', ':23;echo', ':', '8765', ':80:8766',
    ':8765;LISTEN_INTERNAL=127.0.0.1:8766', 'a&b:8766', 'a|b:8766', '$host:8766',
    'host name:8766', '(host):8766', 'host:8765#fixture-private-value',
])
def test_bad_port_fails_without_echo_or_lookup(tmp_path, doctor_env, listen):
    result = run_check(FUNNEL, LISTEN_PUBLIC=listen, **doctor_env)
    assert result.returncode == 2
    assert 'LISTEN_PUBLIC' in result.stdout + result.stderr
    assert listen not in result.stdout + result.stderr
    assert not (tmp_path / 'called').exists()


def test_ipv6_listener(doctor_env):
    result = run_check(FUNNEL, LISTEN_PUBLIC='[::1]:9988', **doctor_env)
    assert result.returncode == 2
    assert 'adapter port 9988' in result.stdout
    assert 'fixture-' not in result.stdout + result.stderr


def assert_file_rejected(tmp_path, doctor_env):
    for check in (CHECK, FUNNEL):
        result = run_check(check, **doctor_env)
        assert result.returncode == 2
        assert result.stdout + result.stderr == (
            'Cannot inspect GC_SLACK_ADAPTER_ENV safely. Use one plain NAME=VALUE assignment per line.\n'
        )
    assert not (tmp_path / 'called').exists()
    assert not (tmp_path / 'sourced').exists()


@pytest.mark.parametrize('statement', [
    pytest.param('if false; then\n  LISTEN_PUBLIC=:8766\nfi', id='inactive-branch'),
    pytest.param('export SLACK_APP_TOKEN=xapp-fixture; export SLACK_SOCKET_MODE=off', id='exports'),
    pytest.param('setup() {\nLISTEN_PUBLIC=:8766\n}', id='function'),
    pytest.param('cat <<EOF\nLISTEN_PUBLIC=:8766\nEOF', id='heredoc'),
    pytest.param('LISTEN_PUBLIC=:8765;LISTEN_INTERNAL=127.0.0.1:8766', id='adjacent-listeners'),
    pytest.param('LISTEN_PUBLIC=:8766 some-command', id='command-scope'),
    pytest.param('SLACK_COMPANY_AGENT_APPS_PATH="$GC_CITY_PATH/agent_apps.json"', id='expansion'),
    pytest.param('touch "$HOME/sourced"', id='command'),
    pytest.param('OTHER=fixture-private-value # comment', id='trailing-comment'),
    pytest.param('lowercase=fixture-private-value', id='name'),
    pytest.param('OTHER="one""two"', id='concatenation'),
    pytest.param('OTHER=fixture\\\nLISTEN_PUBLIC=:8766', id='continuation'),
    pytest.param('OTHER="one|two"', id='quoted-operator'),
])
def test_non_plain_file_rejected_in_full(tmp_path, doctor_env, statement):
    file = tmp_path / 'adapter-env'
    file.write_text(f'LISTEN_PUBLIC=:8775\n{statement}\nSLACK_SIGNING_SECRET=fixture-private-value\n')
    doctor_env.update(GC_SLACK_ADAPTER_ENV=str(file), FUNNEL_STATUS='proxy http://localhost:8765')
    assert_file_rejected(tmp_path, doctor_env)


def test_file_listener_overrides_inherited_port(tmp_path, doctor_env):
    file = tmp_path / 'adapter-env'
    file.write_text('# listener\'s fixture-private-value\nexport LISTEN_PUBLIC="localhost:9988"\n')
    doctor_env.update(GC_SLACK_ADAPTER_ENV=str(file), LISTEN_PUBLIC=':8765',
                      FUNNEL_STATUS='proxy http://localhost:9988')
    result = run_check(FUNNEL, **doctor_env)
    assert result.returncode == 0
    assert 'port 9988 present' in result.stdout
    assert 'fixture-' not in result.stdout + result.stderr


def test_export_line_can_force_http(tmp_path, doctor_env):
    file = tmp_path / 'adapter-env'
    file.write_text('export SLACK_APP_TOKEN=xapp-fixture-app\nexport SLACK_SOCKET_MODE=" OFF "\n')
    doctor_env['GC_SLACK_ADAPTER_ENV'] = str(file)
    assert 'SLACK_SIGNING_SECRET' in run_check(**doctor_env).stdout
    assert run_check(FUNNEL, **doctor_env).returncode == 2
    assert (tmp_path / 'called').exists()


def test_invalid_app_token_does_not_enable_socket_mode(doctor_env):
    doctor_env.update(SLACK_APP_TOKEN='fixture-invalid', SLACK_SIGNING_SECRET='fixture-secret')
    result = run_check(**doctor_env)
    assert result.returncode == 2
    assert 'SLACK_APP_TOKEN' in result.stdout
    assert 'fixture-' not in result.stdout + result.stderr
    assert run_check(FUNNEL, **doctor_env).returncode == 2


@pytest.mark.parametrize('override', [True, False])
def test_registered_http_agent_keeps_funnel_check(tmp_path, doctor_env, override):
    doctor_env['SLACK_APP_TOKEN'] = 'xapp-fixture-app'
    if override:
        registry = tmp_path / 'agents.json'
        doctor_env['SLACK_COMPANY_AGENT_APPS_PATH'] = str(registry)
    else:
        registry = tmp_path / '.gc/slack/agent_apps.json'
        registry.parent.mkdir(parents=True)
    registry.write_text('{"schema_version": 1, "agent_apps": []}')
    registry.chmod(0o600)
    assert 'not needed' in run_check(FUNNEL, **doctor_env).stdout
    agent = dict(team_id='T1', api_app_id='A1', signing_secret='fixture-private-value')
    registry.write_text(json.dumps(dict(schema_version=1, agent_apps=[agent])))
    result = run_check(FUNNEL, **doctor_env)
    assert result.returncode == 2
    assert 'no Tailscale Funnel rule' in result.stdout
    assert 'fixture-' not in result.stdout + result.stderr
    assert run_check(**doctor_env).returncode == 0


def test_invalid_socket_policy_fails_even_with_http_credentials(tmp_path, doctor_env):
    doctor_env.update(SLACK_SOCKET_MODE='fixture-invalid', SLACK_SIGNING_SECRET='fixture-secret')
    for check in (CHECK, FUNNEL):
        result = run_check(check, **doctor_env)
        assert result.returncode == 2
        assert 'SLACK_SOCKET_MODE' in result.stdout + result.stderr
        assert 'fixture-' not in result.stdout + result.stderr
    assert not (tmp_path / 'called').exists()


def test_second_legacy_app_keeps_funnel_check(tmp_path, doctor_env):
    registry = tmp_path / 'apps.json'
    doctor_env.update(SLACK_APP_TOKEN='xapp-fixture-app', SLACK_APP_ID='A1', SLACK_WORKSPACE_ID='T1',
                      SLACK_APPS_REGISTRY_PATH=str(registry))
    apps = {'T1:A1': dict(workspace_id='T1', app_id='A1')}
    registry.write_text(json.dumps(apps))
    registry.chmod(0o600)
    assert 'not needed' in run_check(FUNNEL, **doctor_env).stdout
    apps['T1:A2'] = dict(workspace_id='T1', app_id='A2')
    registry.write_text(json.dumps(apps))
    assert run_check(FUNNEL, **doctor_env).returncode == 2
    assert (tmp_path / 'called').exists()
    result = run_check(**doctor_env)
    assert result.returncode == 2
    assert 'SLACK_SIGNING_SECRET' in result.stdout
    assert run_check(SLACK_SIGNING_SECRET='fixture-fallback', **doctor_env).returncode == 0
    apps['T1:A2']['signing_secret'] = 'fixture-app-secret'
    registry.write_text(json.dumps(apps))
    result = run_check(**doctor_env)
    assert result.returncode == 0
    assert 'fixture-' not in result.stdout + result.stderr


def test_oauth_endpoints_keep_funnel_check(doctor_env):
    doctor_env.update(SLACK_APP_TOKEN='xapp-fixture-app', SLACK_CLIENT_ID='fixture-id',
                      SLACK_CLIENT_SECRET='fixture-secret', SLACK_REDIRECT_URI='https://example.org/cb')
    result = run_check(FUNNEL, **doctor_env)
    assert result.returncode == 2
    assert 'no Tailscale Funnel rule' in result.stdout
    assert 'fixture-' not in result.stdout + result.stderr
