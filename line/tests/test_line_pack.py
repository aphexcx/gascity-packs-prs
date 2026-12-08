"""The line pack: discovery, the doctor rows failing closed in a clean env,
the verbs against a fake adapter, the catalog copy and its lines, the mayor's
texts, and the adapter's own node suite (stand-ins only; no test reaches LINE)."""
import http.server
import json
import os
from pathlib import Path
import re
import shutil
import subprocess
import threading
import tomllib

import pytest

PACK = Path(__file__).resolve().parents[1]
REPO = PACK.parent
ROWS = {'env', 'dependencies', 'runtime'}
VERBS = {'publish', 'signal', 'invite', 'status'}
OWNER = 'U000000000000000000000000000000a1'


def clean_env(**env):
    # Never inherit a live city's credential or service paths.
    clean = {key: os.environ[key] for key in ('PATH', 'HOME') if key in os.environ}
    clean.update(env)
    return clean


def doctor(name, **env):
    return subprocess.run([str(PACK / 'doctor' / f'check-{name}.sh')],
                          env=clean_env(**env), text=True, capture_output=True, timeout=20)


def verb(script, *args, **env):
    return subprocess.run([str(PACK / 'commands' / script), *args],
                          env=clean_env(**env), text=True, capture_output=True, timeout=20)


# --- discovery -----------------------------------------------------------------

def test_pack_service_and_fragment():
    pack = tomllib.loads((PACK / 'pack.toml').read_text())
    assert pack['pack'] == {'name': 'line', 'version': '0.0.1', 'schema': 2}
    service, = pack['service']
    assert service['name'] == 'line'
    assert service['kind'] == 'proxy_process'
    assert service['publication'] == {'visibility': 'private'}
    for command in service['process']['command']:
        assert os.access(PACK / command, os.X_OK)
    assert service['process']['health_path'] == '/healthz'
    route, = tomllib.loads((PACK / 'city-fragment.toml').read_text())['extmsg']['default_route']
    assert route == {'provider': 'line', 'agent': 'mayor'}


def test_doctor_entries_resolve():
    entries = list((PACK / 'doctor').glob('*/doctor.toml'))
    assert {entry.parent.name for entry in entries} == ROWS
    for entry in entries:
        config = tomllib.loads(entry.read_text())
        assert config['description']
        assert os.access((entry.parent / config['run']).resolve(), os.X_OK)


def test_command_entries_resolve():
    entries = list((PACK / 'commands').glob('*/command.toml'))
    assert {entry.parent.name for entry in entries} == VERBS
    for entry in entries:
        config = tomllib.loads(entry.read_text())
        assert config['description']
        assert os.access((entry.parent / config['run']).resolve(), os.X_OK)
        assert (entry.parent / 'help.md').read_text().startswith(f'# gc line {entry.parent.name}')


def test_run_sh_deps_only_needs_no_env_file(tmp_path):
    result = subprocess.run([str(PACK / 'adapter' / 'run.sh'), '--deps-only'],
                            env=clean_env(HOME=str(tmp_path)), text=True, capture_output=True, timeout=20)
    assert result.returncode == 0, result.stderr
    assert 'dependencies ready' in result.stdout


def test_run_sh_refuses_without_the_env_file(tmp_path):
    result = subprocess.run([str(PACK / 'adapter' / 'run.sh')],
                            env=clean_env(HOME=str(tmp_path), GC_SERVICE_SECRETS_DIR=str(tmp_path / 'secrets')),
                            text=True, capture_output=True, timeout=20)
    assert result.returncode == 1
    assert 'env file not found' in result.stderr
    assert 'LINE_CHANNEL_SECRET' in result.stderr


def test_adapter_has_no_package_dependency():
    package = json.loads((PACK / 'adapter' / 'package.json').read_text())
    assert 'dependencies' not in package and 'devDependencies' not in package


# --- the doctor rows -------------------------------------------------------------

ENV_LINES = {
    'LINE_CHANNEL_ID': '1000000001',
    'LINE_CHANNEL_SECRET': 'invented-secret',
    'LINE_WEBHOOK_LISTEN': '127.0.0.1:8453',
    'LINE_WEBHOOK_PATH': '/line/webhook/0123456789abcdef',
    'GC_CITY_NAME': 'fixture-city',
    'GC_API_BASE_URL': 'http://127.0.0.1:8372',
}


def write_env(tmp_path, lines, mode=0o600):
    file = tmp_path / 'env'
    file.write_text(''.join(f'{key}={value}\n' for key, value in lines.items()))
    file.chmod(mode)
    return file


def test_doctor_env_green_without_printing_a_value(tmp_path):
    result = doctor('env', GC_LINE_ADAPTER_ENV=str(write_env(tmp_path, ENV_LINES)))
    assert result.returncode == 0, result.stdout
    for value in ENV_LINES.values():
        assert value not in result.stdout


def test_doctor_env_red_when_the_file_is_missing(tmp_path):
    result = doctor('env', GC_LINE_ADAPTER_ENV=str(tmp_path / 'absent'))
    assert result.returncode == 2
    assert 'missing or unreadable' in result.stdout


def test_doctor_env_red_names_what_is_missing(tmp_path):
    lines = {key: value for key, value in ENV_LINES.items() if key != 'LINE_CHANNEL_SECRET'}
    result = doctor('env', GC_LINE_ADAPTER_ENV=str(write_env(tmp_path, lines)))
    assert result.returncode == 2
    assert 'LINE_CHANNEL_SECRET' in result.stdout


def test_doctor_env_red_on_a_short_webhook_path(tmp_path):
    result = doctor('env', GC_LINE_ADAPTER_ENV=str(write_env(tmp_path, {**ENV_LINES, 'LINE_WEBHOOK_PATH': '/line/webhook/short'})))
    assert result.returncode == 2
    assert 'LINE_WEBHOOK_PATH' in result.stdout and 'short' not in result.stdout


def test_doctor_env_red_when_others_can_read_the_secret(tmp_path):
    result = doctor('env', GC_LINE_ADAPTER_ENV=str(write_env(tmp_path, ENV_LINES, mode=0o644)))
    assert result.returncode == 2
    assert 'chmod 600' in result.stdout


def test_doctor_env_never_executes_the_file(tmp_path):
    marker = tmp_path / 'ran'
    lines = {**ENV_LINES, 'LINE_CHANNEL_SECRET': f'$(touch {marker})'}
    result = doctor('env', GC_LINE_ADAPTER_ENV=str(write_env(tmp_path, lines)))
    assert result.returncode == 1
    assert 'without executing' in result.stdout
    assert not marker.exists()


def test_doctor_dependencies_green():
    result = doctor('dependencies')
    assert result.returncode == 0, result.stdout


def test_doctor_runtime_yellow_without_a_socket():
    result = doctor('runtime')
    assert result.returncode == 1
    assert 'GC_SERVICE_SOCKET is unset' in result.stdout


def test_doctor_runtime_red_on_a_path_that_is_no_socket(tmp_path):
    result = doctor('runtime', GC_SERVICE_SOCKET=str(tmp_path / 'absent.sock'))
    assert result.returncode == 2


# --- the verbs against a fake adapter --------------------------------------------

class FakeAdapter:
    def __init__(self, answers):
        self.answers = answers
        self.requests = []
        outer = self

        class Handler(http.server.BaseHTTPRequestHandler):
            def handle_one(self):
                length = int(self.headers.get('Content-Length') or 0)
                raw = self.rfile.read(length) if length else b''
                outer.requests.append((self.command, self.path, json.loads(raw.decode('utf-8')) if raw else None))
                status, payload = outer.answers.get(f'{self.command} {self.path}', (404, {'error': 'no route'}))
                data = json.dumps(payload).encode()
                self.send_response(status)
                self.send_header('Content-Type', 'application/json')
                self.end_headers()
                self.wfile.write(data)

            do_GET = handle_one
            do_POST = handle_one

            def log_message(self, *_):
                pass

        self.server = http.server.HTTPServer(('127.0.0.1', 0), Handler)
        threading.Thread(target=self.server.serve_forever, daemon=True).start()
        self.url = f'http://127.0.0.1:{self.server.server_address[1]}'

    def close(self):
        self.server.shutdown()


@pytest.fixture
def fake():
    servers = []

    def make(answers):
        server = FakeAdapter(answers)
        servers.append(server)
        return server
    yield make
    for server in servers:
        server.close()


def test_publish_sends_a_japanese_file_whole(fake, tmp_path):
    text = 'あいうえお' * 999 + 'かきく𠮷'  # 5,000 UTF-16 code units
    assert len(text.encode('utf-16-le')) // 2 == 5000
    file = tmp_path / 'reply.txt'
    file.write_text(text + '\n', encoding='utf-8')
    adapter = fake({'POST /publish': (200, {'delivered': True, 'metadata': {'route': 'reply'}})})
    result = verb('publish.sh', '--to', OWNER, '--reply-to', '900000000000000001', '--text-file', str(file),
                  '--idempotency-key', 'k-1', '--session', 's-mayor',
                  LINE_ADAPTER_URL=adapter.url, GC_CITY_NAME='fixture-city')
    assert result.returncode == 0, result.stderr
    method, route, body = adapter.requests[0]
    assert (method, route) == ('POST', '/publish')
    assert body == {'conversation': {'scope_id': 'fixture-city', 'provider': 'line', 'account_id': 'main',
                                    'conversation_id': OWNER, 'kind': 'dm'},
                    'text': text, 'idempotency_key': 'k-1', 'metadata': {'origin': 'cli'},
                    'session_id': 's-mayor', 'reply_to_message_id': '900000000000000001'}
    assert 'k-1' in result.stderr


def test_publish_says_when_a_send_was_counted(fake):
    adapter = fake({'POST /publish': (200, {'delivered': True, 'metadata': {'route': 'push'}})})
    result = verb('publish.sh', '--to', OWNER, '--text', 'ok', LINE_ADAPTER_URL=adapter.url, GC_CITY_NAME='fixture-city')
    assert result.returncode == 0
    assert 'sent by push' in result.stderr


def test_publish_reports_a_held_answer_and_exits_1(fake):
    adapter = fake({'POST /publish': (200, {'delivered': False, 'failure_kind': 'permanent',
                                            'metadata': {'reason': 'held_monthly_limit', 'hint': 'held; do not send it again'}})})
    result = verb('publish.sh', '--to', OWNER, '--text', 'ok', LINE_ADAPTER_URL=adapter.url, GC_CITY_NAME='fixture-city')
    assert result.returncode == 1
    assert 'held_monthly_limit' in result.stderr and 'do not send it again' in result.stderr


@pytest.mark.parametrize('args', [[], ['--to', OWNER], ['--text', 'x'], ['--to'], ['--to', OWNER, '--text', 'a', '--text-file', 'b'],
                                  ['--to', OWNER, '--text-file', '/nonexistent/reply.txt'], ['--to', OWNER, '--text', 'x', '--bogus']])
def test_publish_usage_errors_send_nothing(fake, args):
    adapter = fake({})
    result = verb('publish.sh', *args, LINE_ADAPTER_URL=adapter.url, GC_CITY_NAME='fixture-city')
    assert result.returncode == 2, result.stderr
    assert adapter.requests == []


def test_signal_posts_the_mark_as_characters(fake):
    adapter = fake({'POST /signal': (200, {'delivered': True, 'metadata': {'route': 'reply'}})})
    result = verb('signal.sh', '--to', OWNER, '--message', '900000000000000001', '--emoji', '✅',
                  '--idempotency-key', 'sig-1', '--session', 's-mayor', LINE_ADAPTER_URL=adapter.url, GC_CITY_NAME='fixture-city')
    assert result.returncode == 0, result.stderr
    assert adapter.requests[0] == ('POST', '/signal', {'to': OWNER, 'message_id': '900000000000000001', 'emoji': '✅',
                                                       'idempotency_key': 'sig-1', 'session_id': 's-mayor'})


@pytest.mark.parametrize('args', [[], ['--to', OWNER], ['--to', OWNER, '--message', 'id'], ['--message', 'id', '--emoji', '✅']])
def test_signal_usage_errors_send_nothing(fake, args):
    adapter = fake({})
    result = verb('signal.sh', *args, LINE_ADAPTER_URL=adapter.url, GC_CITY_NAME='fixture-city')
    assert result.returncode == 2
    assert adapter.requests == []


def test_invite_prints_the_code_and_both_languages(fake):
    adapter = fake({'POST /invite': (200, {'code': '012345', 'expires_at': '2026-12-09T03:00:00.000Z'})})
    result = verb('invite.sh', LINE_ADAPTER_URL=adapter.url, GC_CITY_NAME='fixture-city')
    assert result.returncode == 0, result.stderr
    assert result.stdout.count('012345') == 3
    assert '友だちに追加' in result.stdout and 'Add the account as a friend' in result.stdout


def test_status_prints_counts_and_no_id(fake):
    status = {'health': {'ok': True}, 'inbound': {'pending': 0, 'dead_letters': 1, 'last_webhook_at': None, 'webhooks': 4,
                                                  'signatures_refused': 2, 'events': 4, 'duplicates': 1},
              'outbound': {'push': False, 'held': 1, 'oldest_held_at': '2026-12-08T03:00:00.000Z'}, 'outbound_dead_letters': 0,
              'access': {'owners': 3, 'groups': 1, 'invites': 0}, 'never_silent': {'enabled': False}}
    adapter = fake({'GET /status': (200, status)})
    result = verb('status.sh', LINE_ADAPTER_URL=adapter.url, GC_CITY_NAME='fixture-city')
    assert result.returncode == 0, result.stderr
    assert 'signatures refused: 2' in result.stdout
    assert '3 owners, 1 groups' in result.stdout
    assert 'off (late answers wait' in result.stdout
    assert json.loads(verb('status.sh', '--json', LINE_ADAPTER_URL=adapter.url, GC_CITY_NAME='fixture-city').stdout) == status


def test_a_verb_says_when_the_service_is_not_running():
    result = verb('status.sh', LINE_ADAPTER_URL='http://127.0.0.1:9', GC_CITY_NAME='fixture-city')
    assert result.returncode == 1
    assert 'is the line service running' in result.stderr


# --- the catalog, its lines and the mayor's texts ---------------------------------

def catalog():
    return json.loads((PACK / 'reactions.json').read_text(encoding='utf-8'))['reactions']


def test_reactions_json_is_the_catalog_byte_for_byte():
    assert (PACK / 'reactions.json').read_bytes() == (REPO / 'gchat' / 'reactions.json').read_bytes()


def test_every_catalog_row_has_its_line_in_both_languages():
    lines = json.loads((PACK / 'signals.json').read_text(encoding='utf-8'))['lines']
    assert list(lines) == [row['emoji'] for row in catalog()]
    for row in catalog():
        assert lines[row['emoji']]['en'] == row['meaning']
        assert re.search(r'[぀-ヿ一-鿿]', lines[row['emoji']]['ja'])


def test_the_skill_page_shows_every_row_word_for_word_in_two_tables():
    text = (PACK / 'skills' / 'line' / 'SKILL.md').read_text(encoding='utf-8')
    lines = json.loads((PACK / 'signals.json').read_text(encoding='utf-8'))['lines']
    tables = [block for block in text.split('\n\n') if block.startswith('| Mark |')]
    assert len(tables) == 2
    for table, may_place in zip(tables, (True, False)):
        rows = [row for row in catalog() if row['adapter_may_place'] is may_place]
        expected = [f'| {row["emoji"]} | "{row["meaning"]}" | {lines[row["emoji"]]["ja"]} |' for row in rows]
        assert table.splitlines()[2:] == expected


def test_the_mayors_texts_name_the_verbs_that_exist():
    fragment = (PACK / 'template-fragments' / 'line-v0.template.md').read_text(encoding='utf-8')
    assert fragment.startswith('{{ define "line-v0" -}}') and fragment.rstrip().endswith('{{- end }}')
    skill = (PACK / 'skills' / 'line' / 'SKILL.md').read_text(encoding='utf-8')
    assert skill.startswith('---\nname: line\n')
    named = set(re.findall(r'gc line ([a-z-]+)', fragment + skill))
    assert named and named <= VERBS, named
    reply_line = 'gc line publish --to <conversation_id> --reply-to <message_id> --text-file <path>'
    assert reply_line in ' '.join(fragment.split()) and reply_line in skill


def test_the_japanese_setup_guide_counts_its_steps():
    guide = (PACK / 'docs' / 'owner-setup-ja.md').read_text(encoding='utf-8')
    steps = [int(n) for n in re.findall(r'^(\d+)\. \*\*', guide, flags=re.M)]
    assert steps == list(range(1, 10))
    assert '7つ' in guide and '合計11' in guide


# --- nothing real in the pack ------------------------------------------------------

TEXT_SUFFIXES = {'.js', '.mjs', '.json', '.md', '.sh', '.toml', '.py'}


def pack_files():
    return [path for path in PACK.rglob('*') if path.is_file() and path.suffix in TEXT_SUFFIXES and '__pycache__' not in path.parts]


def test_every_line_id_in_the_pack_is_an_invented_one():
    # A real LINE id is a letter and 32 hex digits. Every one here is zeros and a short tail.
    offenders = []
    for path in pack_files():
        for found in re.findall(r'\b[UCR][0-9a-f]{32}\b', path.read_text(encoding='utf-8')):
            if not re.fullmatch(r'[UCR]0{28,30}[0-9a-f]{2,4}', found):
                offenders.append((str(path.relative_to(PACK)), found))
    assert offenders == []


def test_no_file_reaches_line_except_the_one_client():
    # Only lineapi.js names LINE's API hosts in code; the tests name none.
    offenders = []
    for path in pack_files():
        if path.suffix not in {'.js', '.mjs', '.sh', '.py'} or path == Path(__file__).resolve():
            continue
        if re.search(r'api(-data)?\.line\.me', path.read_text(encoding='utf-8')):
            offenders.append(str(path.relative_to(PACK)))
    assert offenders == ['adapter/src/lineapi.js']


# --- the adapter's own suite -------------------------------------------------------

def test_the_adapter_node_suite_passes():
    node = shutil.which('node')
    if node is None:
        pytest.skip('node is not installed')
    tests = sorted(str(path) for path in (PACK / 'adapter' / 'test').glob('*.test.js'))
    assert len(tests) == 9
    # NODE_TEST_CONTEXT from an outer node --test would make this run report to it and exit 0.
    result = subprocess.run([node, '--test', *tests], cwd=PACK / 'adapter', env=clean_env(),
                            text=True, capture_output=True, timeout=300)
    assert result.returncode == 0, result.stdout[-4000:] + result.stderr[-2000:]
    assert re.search(r'^# fail 0$|^ℹ fail 0$', result.stdout, flags=re.M), result.stdout[-2000:]
