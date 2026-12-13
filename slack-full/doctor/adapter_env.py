"""Read literal adapter settings for the two doctor checks. Never run the env file."""
import json
import os
from pathlib import Path
import re
import shlex
import stat
import sys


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

    # run.sh loads the file over inherited settings. Split quoted words and
    # multiple assignments, but do not expand variables or execute commands.
    with path.open(encoding='utf-8') as file:
        for line in file:
            words = shlex.shlex(line, posix=True)
            words.whitespace_split = True
            # Stop at a comment word, not a literal '#' inside a value.
            words.commenters = ''
            for index, word in enumerate(words):
                if index == 0 and word == 'export':
                    continue
                if word.startswith('#'):
                    break
                key, sep, value = word.partition('=')
                if 'LISTEN_PUBLIC=' in word and key != 'LISTEN_PUBLIC':
                    raise ValueError
                if not sep or not key.isidentifier():
                    break
                env[key] = value
    return env


def check_env(env, socket, token):
    if token and not token.startswith('xapp-'):
        print('SLACK_APP_TOKEN must be an app-level token')
        return 2
    required = ['SLACK_WORKSPACE_ID', 'SLACK_BOT_TOKEN',
                'SLACK_APP_TOKEN' if socket else 'SLACK_SIGNING_SECRET', 'GC_CITY_NAME']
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


def has_http_consumers(env):
    # Socket Mode covers only the switchboard. Keep checking public ingress
    # for OAuth, agent DMs, other imported apps, or uncertain registry state.
    if all(env.get(k) for k in ('SLACK_CLIENT_ID', 'SLACK_CLIENT_SECRET', 'SLACK_REDIRECT_URI')):
        return True
    city = env.get('GC_CITY_PATH')
    root = Path(city) / '.gc/slack' if city else Path('/tmp/gc-slack-adapter')
    try:
        agents = read_registry(env.get('SLACK_COMPANY_AGENT_APPS_PATH') or root / 'agent_apps.json')
        if agents is not None:
            if agents.get('schema_version') != 1 or agents.get('agent_apps') not in (None, []):
                return True
        apps = read_registry(env.get('SLACK_APPS_REGISTRY_PATH') or root / 'apps.json')
        switchboard = f"{env.get('SLACK_WORKSPACE_ID', '')}:{env.get('SLACK_APP_ID', '')}"
        return any(key != switchboard for key in apps or {})
    except (OSError, ValueError, RecursionError):
        return True


def main():
    try:
        env = settings()
    except (OSError, ValueError):
        print('Cannot read adapter assignments. Check GC_SLACK_ADAPTER_ENV and the env file.',
              file=sys.stdout if sys.argv[1] == 'env' else sys.stderr)
        return 2
    mode = (env.get('SLACK_SOCKET_MODE') or 'auto').strip().lower()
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
