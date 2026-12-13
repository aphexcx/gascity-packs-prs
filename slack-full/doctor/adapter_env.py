"""Read literal adapter settings for the two doctor checks. Never run the env file."""
import json
import os
from pathlib import Path
import re
import stat
import sys

ASSIGNMENT = re.compile(r"""(?:export[ \t]+)?([A-Z_][A-Z0-9_]*)=([^\s'"]+|'[^']*'|"[^"]*")""")
SHELL_SYNTAX = frozenset(';&|\x60$(){}<>\\\0\r')


def settings():
    env = os.environ.copy()
    config = env.get('XDG_CONFIG_HOME')
    if not config and env.get('HOME'):
        config = Path(env['HOME']) / '.config'
    explicit = env.get('GC_SLACK_ADAPTER_ENV')
    if explicit:
        path = Path(explicit)
        if not path.is_file():
            raise FileNotFoundError
    elif config:
        path = Path(config) / 'gc-slack-adapter/env'
        if not path.is_file():
            return env
    else:
        return env

    # An assignment inside a shell command or inactive branch is not a
    # reliable Funnel target. Validate the entire file before using any of it.
    overrides = {}
    with path.open(encoding='utf-8', newline='\n') as file:
        for raw in file:
            line = raw.rstrip('\n').strip(' \t')
            if not line or line.startswith('#'):
                continue
            match = ASSIGNMENT.fullmatch(line)
            if not match or not SHELL_SYNTAX.isdisjoint(line):
                raise ValueError
            key, value = match.groups()
            overrides[key] = value[1:-1] if value[0] in ('"', "'") else value
    env.update(overrides)
    return env


def check_env(env, socket, token):
    if token and not token.startswith('xapp-'):
        print('SLACK_APP_TOKEN must be an app-level token')
        return 2
    required = ['SLACK_WORKSPACE_ID', 'SLACK_BOT_TOKEN',
                'SLACK_APP_TOKEN' if socket else 'SLACK_SIGNING_SECRET', 'GC_CITY_NAME']
    if socket and not env.get('SLACK_SIGNING_SECRET', '').strip():
        try:
            apps = legacy_http_apps(env)
        except (OSError, ValueError, RecursionError):
            print('Cannot verify signing secrets in the Slack apps registry')
            return 2
        if any(not isinstance(app, dict) or not app.get('signing_secret') for app in apps):
            required.append('SLACK_SIGNING_SECRET')
    missing = [key for key in required if not env.get(key, '').strip()]
    if missing:
        print('missing adapter env vars:', *missing)
        print('Export them or set GC_SLACK_ADAPTER_ENV to an env file (mode 0600).')
        return 2
    print('adapter env vars present')
    return 0


def read_registry(path):
    # Never resolve shell expressions or mistake an unexpanded path for a
    # missing registry. Only absent registries are known to have no entries.
    if '$' in str(path) or '`' in str(path) or str(path).startswith('~'):
        raise ValueError
    try:
        fd = os.open(path, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK)
    except FileNotFoundError:
        return None
    with os.fdopen(fd, 'rb') as registry:
        info = os.fstat(fd)
        if not stat.S_ISREG(info.st_mode) or info.st_mode & 0o077:
            raise ValueError
        limit = 10 << 20
        data = registry.read(limit + 1)
        if len(data) > limit:
            raise ValueError
        records = json.loads(data)
        if not isinstance(records, dict):
            raise ValueError
        return records


def registry_root(env):
    city = env.get('GC_CITY_PATH')
    return Path(city) / '.gc/slack' if city else Path('/tmp/gc-slack-adapter')


def legacy_http_apps(env):
    apps = read_registry(env.get('SLACK_APPS_REGISTRY_PATH') or registry_root(env) / 'apps.json')
    switchboard = f"{env.get('SLACK_WORKSPACE_ID', '')}:{env.get('SLACK_APP_ID', '')}"
    return [app for key, app in (apps or {}).items() if key != switchboard]


def has_http_consumers(env):
    # Socket Mode covers only the switchboard. Keep checking public ingress
    # for OAuth, agent DMs, other imported apps, or uncertain registry state.
    if all(env.get(k) for k in ('SLACK_CLIENT_ID', 'SLACK_CLIENT_SECRET', 'SLACK_REDIRECT_URI')):
        return True
    try:
        path = env.get('SLACK_COMPANY_AGENT_APPS_PATH') or registry_root(env) / 'agent_apps.json'
        agents = read_registry(path)
        if agents is not None:
            if agents.get('schema_version') != 1 or agents.get('agent_apps') not in (None, []):
                return True
        return bool(legacy_http_apps(env))
    except (OSError, ValueError, RecursionError):
        return True


def main():
    diagnostic = sys.stdout if sys.argv[1] == 'env' else sys.stderr
    try:
        env = settings()
    except (OSError, ValueError):
        print('Cannot inspect GC_SLACK_ADAPTER_ENV safely. Use one plain NAME=VALUE assignment per line.',
              file=diagnostic)
        return 2
    mode = (env.get('SLACK_SOCKET_MODE') or 'auto').strip().lower()
    if mode not in ('auto', 'on', 'off'):
        print('SLACK_SOCKET_MODE must be auto, on or off', file=diagnostic)
        return 2
    token = env.get('SLACK_APP_TOKEN', '').strip()
    socket = mode == 'on' or (mode == 'auto' and token.startswith('xapp-'))
    if sys.argv[1] == 'env':
        return check_env(env, socket, token)

    if socket and not has_http_consumers(env):
        print('socket')
        return 0
    # Validate the whole effective listener. A suffix after a shell operator
    # might be the internal listener and must never become a Funnel target.
    listen = env.get('LISTEN_PUBLIC') or ':8765'
    match = re.fullmatch(r'(?:[a-zA-Z0-9._-]*|\[[0-9a-fA-F:.]+\]):([0-9]{1,5})', listen)
    if not match or not 1 <= int(match[1]) <= 65535:
        print('LISTEN_PUBLIC not understood, cannot check the Funnel rule', file=sys.stderr)
        return 2
    print(match[1])
    return 0


if __name__ == '__main__':
    sys.exit(main())
