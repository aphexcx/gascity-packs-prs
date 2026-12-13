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
            words = shlex.split(line, comments=True)
            if words[:1] == ['export']:
                words = words[1:]
            for word in words:
                key, sep, value = word.partition('=')
                if not sep:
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


def has_http_agents(env):
    # Agent identity apps receive DM events by HTTP even with a Socket Mode
    # switchboard. Prefer checking Funnel if the registry cannot be inspected.
    city = env.get('GC_CITY_PATH')
    root = Path(city) / '.gc/slack' if city else Path('/tmp/gc-slack-adapter')
    path = env.get('SLACK_COMPANY_AGENT_APPS_PATH') or root / 'agent_apps.json'
    try:
        fd = os.open(path, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK)
        with os.fdopen(fd, 'rb') as registry:
            info = os.fstat(fd)
            # Match the adapter's private, bounded secret registry read.
            if not stat.S_ISREG(info.st_mode) or info.st_mode & 0o077:
                return True
            limit = 10 << 20
            data = registry.read(limit + 1)
            if len(data) > limit:
                return True
            records = json.loads(data)
            if not isinstance(records, dict) or records.get('schema_version') != 1:
                return True
            return records.get('agent_apps') not in (None, [])
    except FileNotFoundError:
        return False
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

    if socket and not has_http_agents(env):
        print('socket')
        return 0
    # Only a validated port may reach shell diagnostics or grep arguments.
    listen = os.environ.get('LISTEN_PUBLIC') or env.get('LISTEN_PUBLIC') or ':8765'
    port = re.split(r'[\s#]', listen, maxsplit=1)[0].strip('"\'').rsplit(':', 1)[-1]
    if not re.fullmatch(r'[0-9]{1,5}', port):
        print('Invalid LISTEN_PUBLIC port, cannot check the Funnel rule', file=sys.stderr)
        return 2
    print(port)
    return 0


if __name__ == '__main__':
    sys.exit(main())
