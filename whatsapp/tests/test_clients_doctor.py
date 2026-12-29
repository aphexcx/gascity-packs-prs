"""The doctor's rows of the clients' line and `gc whatsapp status --line clients`:
one judge for both. gc is a stand-in that answers `config show --json` from a
file and runs the real status.sh as gc would; the line's process is a stand-in
that answers /status. Every row is seen green once, then with a planted fault."""
import copy
import datetime
import json
import os
import subprocess
import time
import tomllib

import pytest

from test_pack import PACK, clean_env, fake, verb  # noqa: F401 (fake is a fixture)

LINE_PACK = PACK.parent / 'whatsapp-clients'
ROWS = ['route', 'session', 'gateway', 'door', 'meta', 'training', 'waiting']
LONG_AGO = 1793804700  # 2026-11-04 15:05Z
STATUS = 'GET /v0/city/fixture-city/svc/whatsapp-clients/status'
# What nobody may read in a row: a client's name, number and words.
CLIENT = ['15550100002', 'Quillfeather', 'my order never came', 'p-0002']


def ago(seconds):
    return int(time.time()) - seconds


def day(days):
    return (datetime.datetime.now(datetime.timezone.utc).date() - datetime.timedelta(days=days)).isoformat()


def config(**changes):
    return {'config': {
        'ExtMsg': {'DefaultRoutes': [{'Provider': 'whatsapp', 'AccountID': '', 'Agent': 'mayor'},
                                     {'Provider': 'whatsapp', 'AccountID': 'clients', 'Agent': 'clients'}]},
        'NamedSessions': [{'Name': '', 'Template': 'mayor', 'Dir': ''}, {'Name': '', 'Template': 'clients', 'Dir': ''}],
        'Agents': [{'Name': 'mayor', 'Dir': ''}, {'Name': 'clients', 'Dir': ''}], **changes}}


def status(waiting=None, health=None, auth='ok', door_error=None, **door):
    return {
        'line': 'clients', 'health': {'ok': True, 'gateway_auth': auth}, 'taking': True, 'people': 3, 'unread': 1,
        'planted': CLIENT, 'door_error': door_error, 'waiting': waiting or {'count': 0, 'since': None},
        'door': None if door_error else {
            'state': 'open', 'opened_at': LONG_AGO, 'changed_at': LONG_AGO, 'why': 'owner', 'words': None, 'dropped': 0,
            'no_training': day(3), 'planted': CLIENT,
            'health': {'checked_at': ago(330), 'fault': None, 'mark': 'GREEN', 'card_missing': False, **(health or {})}, **door}}


class City:
    """One city: its configuration, its line's answer, and gc."""
    def __init__(self, root, fake):
        self.root, self.fake = root, fake
        self.env = {'HOME': str(root), 'GC_CITY_PATH': str(root), 'PATH': f'{root / "bin"}:{os.environ["PATH"]}'}
        (root / 'bin').mkdir()
        self.runs(config(), (200, status()))

    def runs(self, configuration=None, answer=None):
        if configuration is not None:
            (self.root / 'config.json').write_text(configuration if isinstance(configuration, str) else json.dumps(configuration))
        if answer is not None:
            self.line = self.fake({STATUS: answer})
        gc = self.root / 'bin/gc'
        gc.write_text(f'''#!/bin/sh
[ "$PWD" = "$(cd "$GC_CITY_PATH" && pwd -P)" ] || exit 9
echo "$*" >> "{self.root}/asked"
case "$*" in
  "config show --json") exec cat "{self.root}/config.json" ;;
  "whatsapp status --line clients --json")
    GC_CITY_NAME=fixture-city GC_API_BASE_URL={self.line.url}
    export GC_CITY_NAME GC_API_BASE_URL; shift 2; exec "{PACK}/commands/status.sh" "$@" ;;
esac
exit 9
''')
        gc.chmod(0o755)
        return self

    def doctor(self, row):
        """A row as gc runs it: its script, in the pack's folder, with the city's path."""
        folder = LINE_PACK / 'doctor' / row
        script = folder / tomllib.loads((folder / 'doctor.toml').read_text())['run']
        done = subprocess.run([str(script)], cwd=LINE_PACK, env=clean_env(**self.env, GC_PACK_DIR=str(LINE_PACK)),
                              text=True, stdout=subprocess.PIPE, stderr=subprocess.STDOUT, timeout=30)
        assert not any(word in done.stdout for word in CLIENT)
        assert len(done.stdout.splitlines()) == 1, done.stdout  # one line of words, and never a stack trace
        return done.returncode, done.stdout

    def status(self):
        done = verb('status.sh', '--line', 'clients', **self.env, GC_CITY_NAME='fixture-city', GC_API_BASE_URL=self.line.url)
        assert not any(word in done.stdout + done.stderr for word in CLIENT)
        return done


@pytest.fixture
def city(tmp_path, fake):
    (tmp_path / 'city').mkdir()
    return City(tmp_path / 'city', fake)


def test_the_rows_belong_to_the_pack_of_the_line_and_each_can_run():
    found = {entry.parent.name: tomllib.loads(entry.read_text()) for entry in (LINE_PACK / 'doctor').glob('*/doctor.toml')}
    assert sorted(found) == sorted(ROWS)
    for row, entry in found.items():
        assert entry['description'] and os.access(LINE_PACK / 'doctor' / row / entry['run'], os.X_OK)


@pytest.mark.parametrize('row,words', [
    ('route', 'goes to the session clients'), ('session', 'is there'), ('gateway', "answers, and is this line's own"),
    ('door', 'open since'), ('meta', 'in order'), ('training', 'does not train, seen on 2'), ('waiting', 'nobody')])
def test_a_line_in_order_is_green(city, row, words):
    code, said = city.doctor(row)
    assert code == 0 and words in said and len(said.splitlines()) == 1, said


# --- planted faults: gc's configuration -----------------------------------------

WIDE = {'Provider': 'whatsapp', 'AccountID': '', 'Agent': 'mayor'}


@pytest.mark.parametrize('routes,code,words', [
    (None, 2, 'account_id = "clients"'),
    ([WIDE], 2, 'account_id = "clients"'),
    ([{'Provider': 'gchat', 'AccountID': 'clients', 'Agent': 'clients'}], 2, 'account_id = "clients"'),
    ([{'Provider': 'whatsapp', 'AccountID': 'clients', 'Agent': 'mayor'}], 2, 'to mayor'),
    # gc takes the first of two.
    ([{'Provider': 'whatsapp', 'AccountID': 'clients', 'Agent': 'mayor'},
      {'Provider': 'whatsapp', 'AccountID': 'clients', 'Agent': 'clients'}], 2, 'to mayor'),
    ([{'Provider': ' WhatsApp ', 'AccountID': ' clients ', 'Agent': ' clients '}], 0, 'clients'),
])
def test_route(city, routes, code, words):
    got, said = city.runs(config(ExtMsg={'DefaultRoutes': routes})).doctor('route')
    assert got == code and words in said, said


CLIENTS = {'Name': 'clients', 'Dir': ''}


@pytest.mark.parametrize('sessions,agents,code,words', [
    (None, [CLIENTS], 2, 'no session clients'),
    ([{'Name': '', 'Template': 'mayor', 'Dir': ''}], [CLIENTS], 2, 'no session clients'),
    ([{'Name': '', 'Template': 'clients', 'Dir': 'a-rig'}], [CLIENTS], 2, 'no session clients'),
    ([{'Name': '', 'Template': 'clients', 'Dir': ''}], None, 2, 'no agent'),
    ([{'Name': '', 'Template': 'clients', 'Dir': ''}], [{'Name': 'clients', 'Dir': 'a-rig'}], 2, 'no agent'),
    ([{'Name': '', 'Template': 'clients', 'Dir': ''}], [dict(CLIENTS, Suspended=True)], 2, 'suspended'),
    ([{'Name': 'clients', 'Template': 'whatsapp-clients.answerer', 'Dir': ''}], [{'Name': 'answerer', 'Dir': '', 'Suspended': False}], 0, 'is there'),
])
def test_session(city, sessions, agents, code, words):
    got, said = city.runs(config(NamedSessions=sessions, Agents=agents)).doctor('session')
    assert got == code and words in said, said


@pytest.mark.parametrize('answer', ['', 'not json', '{}', '{"config":{}}', 'null'])
@pytest.mark.parametrize('row', ['route', 'session'])
def test_a_configuration_that_cannot_be_read_is_not_called_a_fault(city, row, answer):
    code, said = city.runs(answer).doctor(row)
    assert code == 1 and 'not known' in said, said


# --- planted faults: what the line's process answers ------------------------------

@pytest.mark.parametrize('answer,words', [
    ((502, {'error': 'service unavailable'}), 'the service whatsapp-clients does not answer (gc service list, and its log)'),
    ((200, status(door_error='no_answer')), 'does not answer'),
    ((200, status(door_error='not_enrolled', auth='not enrolled')), 'gc whatsapp enroll --line clients'),
    ((200, status(door_error='not_ours')), "not a clients' gateway"),
    ((200, status(door_error='other_box')), 'another box'),
    ((200, status(door_error='http_503')), 'HTTP 503')])
def test_gateway_red_and_what_hangs_on_it_not_known(city, answer, words):
    code, said = city.runs(answer=answer).doctor('gateway')
    assert code == 2 and words in said, said
    for row in ('door', 'meta', 'training'):
        code, said = city.doctor(row)
        assert code == 1 and 'not known' in said, said


@pytest.mark.parametrize('answer,words', [
    # What gc itself prints when it refuses the command, or has none of that name.
    ({'ok': False, 'error': {'code': 'json_unsupported', 'message': 'no'}}, 'json_unsupported'),
    ({}, 'no answer that can be read'),
    ([], 'no answer that can be read'),
    # A process of an older pack, and a gateway that says nothing.
    ({'line': 'clients', 'health': {'gateway_auth': 'ok'}, 'taking': True}, 'does not say'),
    (dict(status(), door=None), 'does not say'),
    (dict(status(), door={}), 'does not say')])
def test_no_row_is_green_on_an_answer_that_does_not_tell(city, answer, words):
    city.runs(answer=(200, answer))
    for row in ('gateway', 'door', 'meta', 'training'):
        code, said = city.doctor(row)
        assert code == 1 and 'not known' in said and words in said, said


@pytest.mark.parametrize('change,code,words', [
    ({'state': 'held', 'why': 'key_refused', 'words': 'Meta no longer lets the assistant into this number.', 'dropped': 4}, 2,
     ['held since', ': Meta no longer lets the assistant into this number; 4 lines were not taken']),
    ({'state': 'held', 'why': 'us'}, 2, ['held since', 'us']),
    ({'state': 'held', 'why': 'us', 'words': 'one\nline\x1b[31m of  words'}, 2, ['one line [31m of words']),
    ({'state': 'closed', 'why': 'let_go', 'words': 'The stop is lifted. The door is closed until you open it again.'}, 1,
     ['closed since', 'The stop is lifted.']),
    ({'state': 'closed', 'why': 'never_opened', 'opened_at': None}, 1, ["waits for the owner's yes"]),
    ({'state': 'closed', 'why': 'owner', 'dropped': 1}, 0, ['closed by the owner since', '1 line was not taken']),
    ({'state': 'ajar'}, 1, ['not known'])])
def test_door(city, change, code, words):
    got, said = city.runs(answer=(200, status(**change))).doctor('door')
    assert got == code and all(word in said for word in words) and len(said.splitlines()) == 1, said


def test_door_says_when_in_utc(city):
    _, said = city.runs(answer=(200, status(opened_at=LONG_AGO))).doctor('door')
    assert said.strip() == 'open since 2026-11-04 15:05Z'


@pytest.mark.parametrize('health,code,words', [
    ({'mark': None}, 0, ['in order', 'no mark yet']),
    ({'checked_at': LONG_AGO - 10**7}, 2, ['not looked at since', 'does not run']),
    ({'checked_at': None}, 1, ['not looked at yet']),
    ({'mark': 'YELLOW'}, 1, ['YELLOW']), ({'mark': 'RED'}, 1, ['RED']),
    ({'fault': 'override_lost'}, 1, ['override_lost']),
    ({'card_missing': True, 'mark': 'YELLOW'}, 1, ['no card', 'YELLOW']),
    ({'last_notice_at': LONG_AGO}, 1, ['Meta has sent nothing since 2026-11-04 15:05Z']),
    ({'last_notice_at': None}, 0, ['in order'])])
def test_meta(city, health, code, words):
    got, said = city.runs(answer=(200, status(health=health))).doctor('meta')
    assert got == code and all(word in said for word in words), said


@pytest.mark.parametrize('hours,code', [(23, 0), (25, 1)])
def test_meta_is_yellow_after_a_day_without_a_notice(city, hours, code):
    assert city.runs(answer=(200, status(health={'last_notice_at': ago(hours * 3600)}))).doctor('meta')[0] == code


def test_meta_never_looked_at_since_the_sign_up(city):
    first = {'checked_at': None}
    assert city.runs(answer=(200, status(health=first, joined_at=ago(330)))).doctor('meta')[0] == 1
    code, said = city.runs(answer=(200, status(health=first, joined_at=ago(3700)))).doctor('meta')
    assert code == 2 and 'not looked at since' in said, said


@pytest.mark.parametrize('seen,code,words', [
    (31, 0, 'seen on 2'), (32, 1, 'ask the owner again'), (None, 2, 'no mark'), ('soon', 1, 'not known')])
def test_training(city, seen, code, words):
    seen = day(seen) if isinstance(seen, int) else seen
    got, said = city.runs(answer=(200, status(no_training=seen))).doctor('training')
    assert got == code and words in said, said


def test_a_gateway_that_does_not_have_a_field_yet_is_not_known(city):
    older = copy.deepcopy(status())
    del older['door']['health'], older['door']['no_training']
    city.runs(answer=(200, older))
    for row in ('meta', 'training'):
        code, said = city.doctor(row)
        assert code == 1 and 'not known' in said, said


@pytest.mark.parametrize('count,seconds,code,words', [
    (1, 150, 0, '1 person, for 2 minutes'),
    (4, 1530, 1, '4 people, the longest for 25 minutes')])
def test_waiting(city, count, seconds, code, words):
    got, said = city.runs(answer=(200, status(waiting={'count': count, 'since': ago(seconds)}))).doctor('waiting')
    assert got == code and words in said, said


def test_waiting_says_when_the_session_was_not_woken(city):
    waits = status(waiting={'count': 1, 'since': ago(150)})
    code, said = city.runs(answer=(200, dict(waits, wake={'last': ago(90), 'tried': ago(90)}))).doctor('waiting')
    assert code == 0 and 'woken' not in said, said
    # On its way: gc answers when the session has started.
    code, said = city.runs(answer=(200, dict(waits, wake={'last': ago(9000), 'tried': ago(20)}))).doctor('waiting')
    assert code == 0 and 'woken' not in said, said
    code, said = city.runs(answer=(200, dict(waits, wake={'last': ago(9000), 'tried': ago(130)}))).doctor('waiting')
    assert code == 1 and 'was not woken' in said, said
    code, said = city.runs(answer=(200, dict(status(), wake={'last': 0, 'tried': ago(130)}))).doctor('waiting')
    assert code == 1 and 'nobody now' in said and 'was not woken' in said, said
    # Two days ago, and nobody waits: over.
    code, said = city.runs(answer=(200, dict(status(), wake={'last': 0, 'tried': ago(48 * 3600)}))).doctor('waiting')
    assert code == 0 and said.strip() == 'nobody', said


@pytest.mark.parametrize('waiting,code,words', [
    ({'count': 2, 'since': 60, 'spent': 2}, 1, ["2 people", "the owner's figure of 500 answers a day is spent"]),
    ({'count': 0, 'since': None, 'missed': 1}, 1, ['nobody now', '1 person had no answer within the 24 hours']),
    ({'count': 1, 'since': 60, 'missed': 3}, 1, ['1 person, for 1 minute', '3 people had no answer within the 24 hours'])])
def test_waiting_is_not_green_while_somebody_goes_without_an_answer(city, waiting, code, words):
    if waiting['since']:
        waiting = dict(waiting, since=ago(waiting['since'] + 5))
    got, said = city.runs(answer=(200, status(waiting=waiting, figures={'lines': 3, 'day': 500}))).doctor('waiting')
    assert got == code and all(word in said for word in words), said


def test_a_clock_of_the_gateway_that_runs_ahead(city):
    _, said = city.runs(answer=(200, status(health={'checked_at': ago(-40)}))).doctor('meta')
    assert 'looked at 0 minutes ago' in said, said


def test_waiting_tells_who_is_owed_an_answer_though_a_read_has_shown_the_line(city):
    code, said = city.runs(answer=(200, dict(status(), owed={'count': 2, 'since': ago(1530)}))).doctor('waiting')
    assert code == 1 and '2 people have waited more than 15 minutes for an answer' in said, said
    assert city.runs(answer=(200, dict(status(), owed={'count': 0, 'since': None}))).doctor('waiting')[0] == 0


@pytest.mark.parametrize('waiting', [{'count': 0, 'since': None}, None])
def test_waiting_is_red_when_the_box_cannot_write_a_message_down(city, waiting):
    code, said = city.runs(answer=(200, dict(status(), waiting=waiting, stuck=3))).doctor('waiting')
    assert code == 2 and '3 messages cannot be written down on this box' in said, said


def test_waiting_is_not_known_when_the_gateway_could_not_say_who_waits(city):
    unknown = dict(status(), waiting=None)
    code, said = city.runs(answer=(200, unknown)).doctor('waiting')
    assert code == 1 and 'not known' in said, said


def test_a_row_asks_only_what_it_needs(city):
    city.doctor('route')
    city.doctor('door')
    assert (city.root / 'asked').read_text().splitlines() == ['config show --json', 'whatsapp status --line clients --json']


def test_a_pack_without_whatsapp_beside_it_says_so(tmp_path):
    import shutil
    shutil.copytree(LINE_PACK, tmp_path / 'whatsapp-clients')
    done = subprocess.run([str(tmp_path / 'whatsapp-clients/doctor/door/run.sh')], env=clean_env(), text=True, capture_output=True)
    assert done.returncode == 2 and 'same commit' in done.stdout


# --- the status command -----------------------------------------------------------

def test_status_says_the_same_as_the_doctor_in_eight_lines(city):
    for answer in ((200, status()), (200, status(state='held', why='us', words='We stopped it.\nToday.', waiting={'count': 2, 'since': ago(6030)}))):
        done = city.runs(answer=answer).status()
        assert done.returncode == 0, done.stderr
        lines = done.stdout.splitlines()
        assert len(lines) == 8 and lines[0].split() == ['Enrolled:', 'yes'], done.stdout
        for row, line in zip(ROWS, lines[1:]):
            assert line.split(': ', 1)[1].strip() == city.doctor(row)[1].strip()


def test_status_without_the_lines_process_still_judges_the_city(city):
    done = city.runs(answer=(502, {'error': 'service unavailable'})).status()
    assert done.returncode == 1 and len(done.stdout.splitlines()) <= 8
    assert 'goes to the session clients' in done.stdout and 'whatsapp-clients does not answer' in done.stdout
