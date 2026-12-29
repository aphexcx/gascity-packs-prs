"""The clients' line as the commands and the pack files see it: the pack
whatsapp-clients, `--line clients`, and an enrollment that writes this line's
settings file and no other."""
import os
import pathlib
import subprocess
import tomllib
from types import SimpleNamespace

import pytest

from test_pack import PACK, clean_env, fake, verb  # noqa: F401 (fake is a fixture)

LINE_PACK = PACK.parent / 'whatsapp-clients'
STATUS = {'line': 'clients', 'taking': False,
          'health': {'ok': True, 'line': 'clients', 'city': 'fixture-city', 'gateway_auth': 'not tried'}}


def pack_toml(pack):
    return tomllib.loads((pack / 'pack.toml').read_text())


def test_the_pack_is_one_private_service_run_by_the_whatsapp_adapter():
    toml = pack_toml(LINE_PACK)
    assert toml['pack']['name'] == 'whatsapp-clients'
    [service] = toml['service']
    assert service == {'name': 'whatsapp-clients', 'kind': 'proxy_process', 'publication': {'visibility': 'private'},
                       'process': {'command': ['../whatsapp/adapter/run.sh'], 'health_path': '/healthz'}}
    assert os.access(LINE_PACK / service['process']['command'][0], os.X_OK)
    assert not (LINE_PACK / 'commands').exists()


def test_the_whatsapp_pack_itself_still_has_one_service():
    assert [service['name'] for service in pack_toml(PACK)['service']] == ['whatsapp']


# --- which line a command is for ------------------------------------------------

@pytest.fixture
def city(tmp_path):
    """A city whose environment names the Dynasty number's adapter and file."""
    root = tmp_path / 'city'
    owners = root / '.gc/services/whatsapp/secrets/env'
    owners.parent.mkdir(parents=True)
    owners.write_text("WHATSAPP_GATEWAY_URL=https://gw.invalid\nWHATSAPP_GATEWAY_CREDENTIAL='owners-credential'\n")
    return {'HOME': str(tmp_path), 'GC_CITY_PATH': str(root), 'GC_CITY_NAME': 'fixture-city',
            'GC_API_BASE_URL': 'http://127.0.0.1:9', 'GC_WHATSAPP_ADAPTER_ENV': str(owners),
            'GC_SERVICE_SECRETS_DIR': str(owners.parent), 'WHATSAPP_GATEWAY_URL': 'https://gw.invalid'}


def line_file(city):
    return os.path.join(city['GC_CITY_PATH'], '.gc/services/whatsapp-clients/secrets/env')


def test_status_asks_the_line_it_names_and_the_dynasty_number_without_one(fake, city):
    gc = fake({'GET /v0/city/fixture-city/svc/whatsapp-clients/status': (200, STATUS),
               'GET /v0/city/fixture-city/svc/whatsapp/status': (500, {'error': 'the other line'})})
    env = dict(city, GC_API_BASE_URL=gc.url)
    plain = verb('status.sh', '--line', 'clients', **env)
    assert plain.returncode == 0, plain.stderr
    assert plain.stdout.splitlines() == [
        'Line:          clients', 'Enrolled:      yes (its gateway was not asked yet)',
        'Messages:      stay at the gateway (this version takes none)']
    encoded = verb('status.sh', '--line', 'clients', '--json', **env)
    assert encoded.returncode == 0 and '"taking": false' in encoded.stdout
    assert 'HTTP 500' in verb('status.sh', **env).stderr
    assert [path for _, path, _ in gc.requests] == [
        '/v0/city/fixture-city/svc/whatsapp-clients/status'] * 2 + ['/v0/city/fixture-city/svc/whatsapp/status']


def test_the_address_of_the_dynasty_numbers_adapter_is_not_taken_for_the_clients_line(fake, city):
    owners = fake({'GET /status': (200, STATUS)})
    result = verb('status.sh', '--line', 'clients', **dict(city, WHATSAPP_ADAPTER_URL=owners.url))
    assert result.returncode != 0
    assert 'is the whatsapp-clients service running?' in result.stderr
    assert owners.requests == []


@pytest.mark.parametrize('auth,words', [('not enrolled', 'no'), ('ok', 'yes'), ('revoked', 'revoked')])
def test_status_says_enrolled_or_not(fake, city, auth, words):
    gc = fake({'GET /v0/city/fixture-city/svc/whatsapp-clients/status': (200, dict(STATUS, taking=True, health={'gateway_auth': auth}))})
    result = verb('status.sh', '--line', 'clients', **dict(city, GC_API_BASE_URL=gc.url))
    assert result.stdout.splitlines()[1:] == [f'Enrolled:      {words}', 'Messages:      taken from the gateway'], result.stderr


@pytest.mark.parametrize('args', [('--line',), ('--line', ''), ('--line', 'client'), ('--line', 'dynasty')])
@pytest.mark.parametrize('script', ['status.sh', 'enroll.sh'])
def test_a_line_that_is_not_there_is_refused(fake, city, script, args):
    gc = fake({})
    result = verb(script, *args, **dict(city, GC_API_BASE_URL=gc.url))
    assert result.returncode == 2 and '--line takes clients' in result.stderr
    assert gc.requests == []


@pytest.mark.parametrize('script,args', [
    ('publish.sh', ('--to', '1', '--text', 'x', '--session', 's')), ('react.sh', ('--to', '1', '--message', 'm', '--emoji', '')),
    ('invite.sh', ()), ('consent.sh', ('1', '--on')), ('hours.sh', ('1', '--clear')), ('resolve.sh', ('m-1', '--dead')),
    ('clear-gap.sh', ('1',)), ('show.sh', ()), ('stopwatch.py', ())])
def test_the_owners_commands_refuse_the_clients_line(fake, city, script, args):
    gc = fake({})
    result = verb(script, '--line', 'clients', *args, **dict(city, GC_API_BASE_URL=gc.url, WHATSAPP_ADAPTER_URL=gc.url))
    assert result.returncode == 2, result.stdout + result.stderr
    assert gc.requests == []


# --- enrollment -----------------------------------------------------------------

def enroll(city, *args, line=('--line', 'clients')):
    return verb('enroll.sh', *line, '--code', 'fixture-code', '--name', 'Fixture City', *args, **city)


def test_enroll_writes_the_lines_own_settings_and_its_adapter_starts_from_them(fake, city, tmp_path):
    gateway = fake({'POST /v1/enroll': (200, {'city_id': 'c-1', 'credential': 'clients-credential'})})
    owners = open(city['GC_WHATSAPP_ADAPTER_ENV']).read()
    result = enroll(city, '--gateway', gateway.url + '/')
    assert result.returncode == 0, result.stderr
    assert 'clients-credential' not in result.stdout + result.stderr
    assert 'Restart the whatsapp-clients service' in result.stdout
    assert open(line_file(city)).read().splitlines() == [
        f'WHATSAPP_GATEWAY_URL={gateway.url}', 'GC_CITY_NAME=fixture-city', 'GC_API_BASE_URL=http://127.0.0.1:9',
        "WHATSAPP_GATEWAY_CREDENTIAL='clients-credential'"]
    assert os.stat(line_file(city)).st_mode & 0o777 == 0o600
    assert open(city['GC_WHATSAPP_ADAPTER_ENV']).read() == owners

    # The real startup shell with a stand-in for Node: what it would run, and with which values.
    node = tmp_path / 'bin/node'
    node.parent.mkdir()
    node.write_text('#!/bin/sh\n[ "$1" = -e ] && exit 0\necho "$1"; /usr/bin/env\n')
    node.chmod(0o755)
    owners_values = {name: 'the-dynasty-numbers' for name in (
        'WHATSAPP_STATE_DIR', 'WHATSAPP_MEDIA_DIR', 'NEVER_SILENT', 'NEVER_SILENT_OPERATOR_AGENT', 'ACK_REACTION',
        'JEV_API_KEY', 'ELEVENLABS_API_KEY', 'GC_WHATSAPP_ADAPTER_ENV')}
    supervisor = dict(city, GC_SERVICE_NAME='whatsapp-clients', **owners_values,
                      GC_SERVICE_SECRETS_DIR=os.path.dirname(line_file(city)), PATH=f'{node.parent}:{os.environ["PATH"]}')
    started = subprocess.run([str(PACK / 'adapter/run.sh')], env=clean_env(**supervisor), text=True, capture_output=True, timeout=20)
    entry, *values = started.stdout.splitlines()
    assert entry == 'src/clients.js', started.stderr
    assert {f'WHATSAPP_GATEWAY_URL={gateway.url}', 'WHATSAPP_GATEWAY_CREDENTIAL=clients-credential',
            'GC_CITY_NAME=fixture-city', 'GC_API_BASE_URL=http://127.0.0.1:9'} <= set(values)
    assert 'the-dynasty-numbers' not in started.stdout

    again = enroll(city, '--gateway', gateway.url)
    assert again.returncode == 1 and 'already holds' in again.stderr
    assert len(gateway.requests) == 1


def test_enroll_takes_the_gateway_that_the_lines_file_names(fake, city):
    gateway = fake({'POST /v1/enroll': (200, {'city_id': 'c-1', 'credential': 'clients-credential'})})
    os.makedirs(os.path.dirname(line_file(city)))
    with open(line_file(city), 'w') as out:
        out.write(f'WHATSAPP_GATEWAY_URL={gateway.url}\n')
    result = enroll(city)
    assert result.returncode == 0, result.stderr
    assert open(line_file(city)).read().count('WHATSAPP_GATEWAY_URL=') == 1


def test_enroll_replaces_what_gc_knows_and_keeps_the_lines_other_settings(fake, city):
    gateway = fake({'POST /v1/enroll': (200, {'city_id': 'c-1', 'credential': 'clients-credential'})})
    os.makedirs(os.path.dirname(line_file(city)))
    with open(line_file(city), 'w') as out:
        out.write('export WHATSAPP_GATEWAY_URL=https://an-older-one.invalid\n  GC_CITY_NAME=an-older-name\n'
                  'GC_API_BASE_URL=\nWHATSAPP_POLL_MS=5000\n')
    result = enroll(city, f'--gateway={gateway.url}')
    assert result.returncode == 0, result.stderr
    assert open(line_file(city)).read().splitlines() == [
        'WHATSAPP_POLL_MS=5000', f'WHATSAPP_GATEWAY_URL={gateway.url}', 'GC_CITY_NAME=fixture-city',
        'GC_API_BASE_URL=http://127.0.0.1:9', "WHATSAPP_GATEWAY_CREDENTIAL='clients-credential'"]


def test_enroll_help_is_its_header_alone(city):
    for line in ((), ('--line', 'clients')):
        shown = verb('enroll.sh', *line, '--help', **city).stdout.splitlines()
        assert shown and all(text.startswith('#') for text in shown) and '--line clients --gateway' in shown[0]


@pytest.mark.parametrize('gateway,words', [
    (None, '--gateway'),
    ('https://whatsapp.dynasty.computer', "the Dynasty number's gateway"),
    ('https://WhatsApp.dynasty.computer.:443/', "the Dynasty number's gateway"),
    ('https:///whatsapp.dynasty.computer', "the Dynasty number's gateway"),
    ('https:whatsapp.dynasty.computer', "the Dynasty number's gateway"),
    ('https://', 'must be a plain https address'),
    ('http://line.invalid', 'must be a plain https address'),
    ('https://line.invalid/$(touch x)', 'must be a plain https address'),
    ("https://line.invalid/'", 'must be a plain https address')])
def test_enroll_refuses_a_line_without_a_gateway_of_its_own(city, gateway, words):
    result = enroll(city, *(('--gateway', gateway) if gateway else ()))
    assert result.returncode != 0 and words in result.stderr, result.stderr
    assert not os.path.exists(line_file(city))


def test_the_gateway_address_that_was_checked_is_the_one_asked_and_saved(fake, city):
    gateway = fake({'POST /v1/enroll': (200, {'city_id': 'c-1', 'credential': 'clients-credential'})})
    result = enroll(city, '--gateway', gateway.url.replace('http://', 'HTTP:///') + '/')
    assert result.returncode == 0, result.stderr
    assert f'WHATSAPP_GATEWAY_URL={gateway.url}\n' in open(line_file(city)).read()


@pytest.mark.parametrize('given', [('--gateway', ''), ('--gateway=',)])
def test_a_gateway_given_empty_is_not_the_one_in_the_file(fake, city, given):
    gateway = fake({'POST /v1/enroll': (200, {'city_id': 'c-1', 'credential': 'clients-credential'})})
    os.makedirs(os.path.dirname(line_file(city)))
    with open(line_file(city), 'w') as out:
        out.write(f'WHATSAPP_GATEWAY_URL={gateway.url}\n')
    result = enroll(city, *given)
    assert result.returncode == 2 and '--gateway is empty' in result.stderr
    assert gateway.requests == [] and open(line_file(city)).read() == f'WHATSAPP_GATEWAY_URL={gateway.url}\n'


# A code is good once: whatever can fail on the box fails before it is sent.
SETTINGS = 'WHATSAPP_POLL_MS=5000\n'


@pytest.fixture(params=[(), ('--line', 'clients')], ids=['dynasty', 'clients'])
def either(request, city, fake):
    """An enrollment of either line with settings and no credential yet."""
    answers = {'POST /v1/enroll': (200, {'city_id': 'c-1', 'credential': 'fixture-credential'})}
    gateway = fake(answers)
    file = pathlib.Path(line_file(city) if request.param else city['GC_WHATSAPP_ADAPTER_ENV'])
    file.parent.mkdir(parents=True, exist_ok=True)
    file.write_text(SETTINGS)
    env = dict(city, WHATSAPP_GATEWAY_URL=gateway.url)
    extra = ('--gateway', gateway.url) if request.param else ()
    yield SimpleNamespace(gateway=gateway, answers=answers, file=file, run=lambda: enroll(env, *extra, line=request.param))
    file.parent.chmod(0o700)


@pytest.mark.skipif(os.geteuid() == 0, reason='root reads and writes everything')
@pytest.mark.parametrize('fault', ['unreadable', 'folder read-only', 'a folder in its place'])
def test_enroll_sends_no_code_when_the_settings_cannot_be_kept(either, fault):
    if fault == 'unreadable':
        either.file.chmod(0)
    elif fault == 'folder read-only':
        either.file.parent.chmod(0o500)
    else:
        either.file.unlink()
        either.file.mkdir()
    result = either.run()
    assert result.returncode == 1 and 'the code was not sent' in result.stderr, result.stderr
    assert either.gateway.requests == []
    assert [entry.name for entry in either.file.parent.iterdir()] == ['env']
    if either.file.is_file():
        either.file.chmod(0o600)
        assert either.file.read_text() == SETTINGS


def test_a_refused_code_leaves_the_settings_as_they_were(either):
    either.answers['POST /v1/enroll'] = (403, {'error': 'forbidden'})
    result = either.run()
    assert result.returncode == 1 and 'HTTP 403: forbidden' in result.stderr
    assert either.file.read_text() == SETTINGS
    assert [entry.name for entry in either.file.parent.iterdir()] == ['env']


@pytest.mark.skipif(os.geteuid() == 0, reason='root reads and writes everything')
def test_a_credential_that_cannot_be_saved_after_all_is_said_with_what_to_do(either):
    class Closing(dict):  # the folder turns read-only while the gateway answers
        def get(self, *args):
            either.file.parent.chmod(0o500)
            return super().get(*args)
    either.gateway.answers = Closing(either.answers)
    result = either.run()
    assert result.returncode == 1 and 'Enrolled as' not in result.stdout
    assert 'could not be saved' in result.stderr and 'a new code' in result.stderr
    assert 'fixture-credential' not in result.stdout + result.stderr
    assert either.file.read_text() == SETTINGS


@pytest.mark.parametrize('named', [False, True])
def test_the_dynasty_numbers_enrollment_writes_its_gateway_once(fake, city, named):
    gateway = fake({'POST /v1/enroll': (200, {'city_id': 'c-1', 'credential': 'fixture-credential'})})
    file = pathlib.Path(city['GC_WHATSAPP_ADAPTER_ENV'])
    before = [f'WHATSAPP_GATEWAY_URL={gateway.url}', 'WHATSAPP_POLL_MS=5000'] if named else ['WHATSAPP_POLL_MS=5000']
    file.write_text('\n'.join(before + ['WHATSAPP_GATEWAY_CREDENTIAL=', '']))
    assert enroll(dict(city, WHATSAPP_GATEWAY_URL=gateway.url), line=()).returncode == 0
    added = [] if named else [f'WHATSAPP_GATEWAY_URL={gateway.url}']
    assert file.read_text().splitlines() == before + added + ["WHATSAPP_GATEWAY_CREDENTIAL='fixture-credential'"]


@pytest.mark.parametrize('name', ['GC_CITY_NAME', 'GC_API_BASE_URL'])
@pytest.mark.parametrize('value', ['', 'a;touch x', '$(touch x)'])
def test_enroll_spends_no_code_when_a_value_for_the_file_cannot_stand_there(fake, city, name, value):
    gateway = fake({'POST /v1/enroll': (200, {'city_id': 'c-1', 'credential': 'clients-credential'})})
    result = enroll(dict(city, **{name: value}), '--gateway', gateway.url)
    assert result.returncode != 0 and 'as gc sets them' in result.stderr
    assert gateway.requests == [] and not os.path.exists(line_file(city))


def test_enroll_of_the_clients_line_needs_a_city(city):
    del city['GC_CITY_PATH']
    result = enroll(city, '--gateway', 'https://line.invalid')
    assert result.returncode != 0 and 'GC_CITY_PATH' in result.stderr


def test_the_dynasty_numbers_enrollment_takes_no_gateway(city):
    result = enroll(city, '--gateway', 'https://line.invalid', line=())
    assert result.returncode == 2 and 'unknown argument --gateway' in result.stderr


# --- the route, and what is forgotten --------------------------------------------

def test_the_pack_gives_its_own_account_to_the_session_clients_and_no_other():
    [route] = tomllib.loads((LINE_PACK / 'city-fragment.toml').read_text())['extmsg']['default_route']
    assert route == {'provider': 'whatsapp', 'account_id': 'clients', 'agent': 'clients'}
    [wide] = tomllib.loads((PACK / 'city-fragment.toml').read_text())['extmsg']['default_route']
    assert wide == {'provider': 'whatsapp', 'agent': 'mayor'}


SVC = '/v0/city/fixture-city/svc/whatsapp-clients'


def test_forget_takes_one_person_and_says_how_many_went(fake, city):
    gc = fake({f'POST {SVC}/forget': (200, {'forgotten': 1, 'whole': True})})
    result = verb('forget.sh', 'p-1234', **dict(city, GC_API_BASE_URL=gc.url))
    assert result.returncode == 0, result.stderr
    assert result.stdout == 'forgotten: 1. Their talk is gone from this box; a stop that somebody said stands.\n'
    assert [(method, path, body) for method, path, body in gc.requests] == [('POST', f'{SVC}/forget', {'chat': 'p-1234'})]


def test_forget_everybody_asks_once_and_does_nothing_until_the_yes(fake, city):
    gc = fake({f'GET {SVC}/status': (200, {'people': 12}), f'POST {SVC}/forget': (200, {'forgotten': 12, 'whole': True})})
    env = dict(city, GC_API_BASE_URL=gc.url)
    first = verb('forget.sh', '--all', **env)
    assert first.returncode == 1 and '(12 people)' in first.stderr and 'gc whatsapp forget --all --yes' in first.stderr
    assert [method for method, *_ in gc.requests] == ['GET']
    second = verb('forget.sh', '--all', '--yes', **env)
    assert second.returncode == 0 and second.stdout.startswith('forgotten: 12.')
    assert gc.requests[-1][2] == {'all': True}


def test_forget_prints_the_lines_own_words_when_it_did_nothing(fake, city):
    words = 'more than one person has these last signs: say p-01234 or p-91234'
    gc = fake({f'POST {SVC}/forget': (409, {'error': words})})
    result = verb('forget.sh', 'p-1234', **dict(city, GC_API_BASE_URL=gc.url))
    assert result.returncode == 1 and words in result.stderr and 'nothing was forgotten' in result.stderr


def test_forget_says_what_is_left_to_do(fake, city):
    gc = fake({f'POST {SVC}/forget': (200, {'forgotten': 1, 'whole': False})})
    result = verb('forget.sh', 'p-1234', **dict(city, GC_API_BASE_URL=gc.url))
    assert result.returncode == 0 and 'could not be taken in' in result.stdout
    gc = fake({f'POST {SVC}/forget': (500, {'error': 'the talk is gone, the list is not written: say it again'})})
    result = verb('forget.sh', 'p-1234', **dict(city, GC_API_BASE_URL=gc.url))
    assert result.returncode == 1 and 'say it again' in result.stderr and 'nothing was forgotten' not in result.stderr
    gc = fake({f'POST {SVC}/forget': (404, {'detail': 'gc knows no such service'})})
    assert 'HTTP 404; nothing was forgotten' in verb('forget.sh', 'p-1234', **dict(city, GC_API_BASE_URL=gc.url)).stderr


@pytest.mark.parametrize('args', [(), ('--yes',), ('1234',), ('p-1234', '--all'), ('p-1234', 'p-5678'), ('--everybody',)])
def test_forget_asks_for_one_person_or_all_and_does_nothing_else(fake, city, args):
    gc = fake({})
    result = verb('forget.sh', *args, **dict(city, GC_API_BASE_URL=gc.url))
    assert result.returncode == 2, result.stdout + result.stderr
    assert gc.requests == []


# --- the owner's door ----------------------------------------------------------

DONE = (200, {'code': 0, 'say': ['one line', 'and one more']})


@pytest.mark.parametrize('args, path, body', [
    (('open',), 'open', {'session_id': 's-7'}),
    (('close',), 'close', {'session_id': 's-7'}),
    (('list',), 'list', {'session_id': 's-7'}),
    (('keep', 'p-1234'), 'keep', {'who': 'p-1234'}),
    (('keep', '+1', '202', '555-0123'), 'keep', {'who': '+1 202 555-0123'}),
    (('back', '1234'), 'back', {'who': '1234'}),
    (('stop', 'p-1234'), 'stop', {'who': 'p-1234'}),
    (('allow', 'p-1234'), 'allow', {'who': 'p-1234'}),
    (('set', 'day', 'none'), 'set', {'name': 'day', 'value': 'none'}),
    (('move', '/tmp/lists.json'), 'move', {'file': '/tmp/lists.json'}),
    (('owner', '--to', 'whatsapp/US.1', '--lang', 'pt'), 'owner', {'to': 'US.1', 'linked': '', 'line': '', 'lang': 'pt'}),
    (('owner', '--lang', 'es', '--linked', '/kit/wa.py'), 'owner', {'to': '', 'linked': '/kit/wa.py', 'line': '', 'lang': 'es'}),
    (('owner', '--linked', '/kit/wa.py', '--line', 'office-2', '--lang', 'es'), 'owner', {'to': '', 'linked': '/kit/wa.py', 'line': 'office-2', 'lang': 'es'}),
])
def test_door_asks_the_clients_line_and_prints_its_lines(fake, city, args, path, body):
    gc = fake({f'POST {SVC}/door/{path}': DONE})
    result = verb('door.sh', *args, **dict(city, GC_API_BASE_URL=gc.url, GC_SESSION_ID='s-7'))
    assert (result.returncode, result.stdout, result.stderr) == (0, 'one line\nand one more\n', '')
    assert [(method, asked, sent) for method, asked, sent in gc.requests] == [('POST', f'{SVC}/door/{path}', body)]


def test_door_names_a_file_by_its_whole_path(fake, city, tmp_path):
    gc = fake({f'POST {SVC}/door/move': DONE})
    subprocess.run([str(PACK / 'commands/door.sh'), 'move', 'lists.json'], cwd=tmp_path, check=True, capture_output=True,
                   timeout=20, env=clean_env(**dict(city, GC_API_BASE_URL=gc.url)))
    assert os.path.realpath(os.path.dirname(gc.requests[0][2]['file'])) == os.path.realpath(tmp_path)


@pytest.mark.parametrize('code', [2, 3, 4])
def test_door_ends_with_the_lines_own_code_and_says_why(fake, city, code):
    gc = fake({f'POST {SVC}/door/close': (200, {'code': code, 'say': ['ERR the door is not closed yet']})})
    result = verb('door.sh', 'close', **dict(city, GC_API_BASE_URL=gc.url))
    assert (result.returncode, result.stdout, result.stderr) == (code, '', 'ERR the door is not closed yet\n')


@pytest.mark.parametrize('answer', [(500, {'error': 'the disk is full'}), (404, {'error': 'not found'}), (200, {}), (200, {'code': 'x', 'say': []})])
def test_door_never_takes_an_odd_answer_for_done(fake, city, answer):
    gc = fake({f'POST {SVC}/door/close': answer})
    result = verb('door.sh', 'close', **dict(city, GC_API_BASE_URL=gc.url))
    assert result.returncode == 1 and result.stdout == '' and result.stderr


def test_door_says_that_nothing_was_done_when_the_lines_process_does_not_run(fake, city):
    gc = fake({f'POST {SVC}/door/close': (404, {'title': 'Not Found', 'status': 404})})  # gc's own answer
    result = verb('door.sh', 'close', **dict(city, GC_API_BASE_URL=gc.url))
    assert result.returncode == 1 and result.stdout == ''
    assert 'NOTHING WAS DONE' in result.stderr and 'gc service list' in result.stderr


@pytest.mark.parametrize('answer', [(500, {'error': 'no space left'}), (502, {'title': 'Bad Gateway'})])
def test_door_does_not_say_what_was_done_when_nobody_can_tell(fake, city, answer):
    gc = fake({f'POST {SVC}/door/open': answer})
    result = verb('door.sh', 'open', **dict(city, GC_API_BASE_URL=gc.url))
    assert result.returncode == 1 and result.stdout == ''
    assert 'NOTHING WAS DONE' not in result.stderr and 'gc whatsapp door list' in result.stderr


@pytest.mark.parametrize('args', [(), ('opened',), ('open', 'everybody'), ('close', 'now'), ('keep',), ('set', 'day'), ('set', 'day', '1', '2'),
                                  ('move',), ('owner', '--to'), ('owner', '--for', 'x'), ('since', '2026-11-01')])
def test_door_does_nothing_with_words_it_does_not_know(fake, city, args):
    gc = fake({})
    result = verb('door.sh', *args, **dict(city, GC_API_BASE_URL=gc.url))
    assert result.returncode == 2 and 'gc whatsapp door open | close | list' in result.stderr
    assert gc.requests == []
