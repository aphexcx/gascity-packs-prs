"""The commands with which a chat goes to the office and the owner's line of the day
is looked at: what each asks the adapter, what it prints, its exit code; and the
fixed words in three languages. What the adapter does with it is tested in
adapter/test/handover.test.js and day.test.js."""
import json
import re

import pytest

from test_clients_line import SVC, city  # noqa: F401 (city is a fixture)
from test_clients_talk import answer, ask
from test_pack import PACK, fake, verb  # noqa: F401 (fake is a fixture)

WORDS = json.loads((PACK / 'handover-words.json').read_text())


@pytest.fixture
def matter(tmp_path):
    file = tmp_path / 'matter.txt'
    file.write_text('quer "remarcar" $HOME `id`\n')
    return str(file)


def test_a_hand_over_gives_the_person_the_language_and_the_matter(fake, city, matter):
    gc = fake({f'POST {SVC}/verb/handover': answer("handed over: p-1234 is the office's chat now", 'Write nothing more to p-1234')})
    result = ask(gc, city, 'handover.sh', 'p-1234', '--lang', 'pt', '--matter', matter)
    assert (result.returncode, result.stdout, result.stderr) == (0, "handed over: p-1234 is the office's chat now\nWrite nothing more to p-1234\n", '')
    ask(gc, city, 'handover.sh', 'p-1234', '--no-answer', '--matter', matter, '--lang', 'en')
    ask(gc, city, 'handover.sh', 'p-1234', '--lang', 'pt', '--urgent', '--matter', matter)
    text = 'quer "remarcar" $HOME `id`'
    assert [body for *_, body in gc.requests] == [
        {'chat': 'p-1234', 'lang': 'pt', 'matter': text, 'question': False},
        {'chat': 'p-1234', 'lang': 'en', 'matter': text, 'question': True},
        {'chat': 'p-1234', 'lang': 'pt', 'matter': text, 'question': False, 'urgent': True}]


def test_a_refusal_keeps_its_words_and_its_exit_code(fake, city, matter):
    words = 'They said stop, and that holds until your owner allows them again. Nothing was sent. Nothing was handed over.'
    gc = fake({f'POST {SVC}/verb/handover': answer(words, exit=4)})
    result = ask(gc, city, 'handover.sh', 'p-1234', '--lang', 'pt', '--matter', matter)
    assert (result.returncode, result.stdout) == (4, words + '\n')


def test_a_hand_over_whose_answer_never_came_is_told_as_not_known(fake, city, matter):
    args = ('handover.sh', 'p-1234', '--lang', 'pt', '--matter', matter)
    result = ask(fake({f'POST {SVC}/verb/handover': (502, {'title': 'Bad Gateway'})}), city, *args)
    assert result.returncode == 5 and 'Run the same command again in a minute' in result.stdout
    result = ask(fake({}), city, *args)
    assert (result.returncode, result.stdout) == (3, ''), 'no such command there: nothing began'


def test_the_settings_go_to_the_line_by_name(fake, city):
    gc = fake({f'POST {SVC}/verb/handover-set': answer('noted')})
    for script, *args in [
            ('handover.sh', 'team', '--linked', '/opt/wa kit/wa.py', '--group', 'team'), ('handover.sh', 'team', 'off'),
            ('handover.sh', 'team', '--linked', '/w', '--line', 'shop', '--group', 'team'), ('handover.sh', 'hours', 'Mon-Fri 08:00-18:00'), ('handover.sh', 'hours', 'all-day'),
            ('day.sh', 'tz', 'America/Sao_Paulo'), ('day.sh', 'empty', 'off')]:
        result = ask(gc, city, script, *args)
        assert (result.returncode, result.stdout) == (0, 'noted\n'), result.stderr
    assert [body for *_, body in gc.requests] == [
        {'name': 'team', 'tool': '/opt/wa kit/wa.py', 'group': 'team'}, {'name': 'team'},
        {'name': 'team', 'tool': '/w', 'group': 'team', 'line': 'shop'},
        {'name': 'hours', 'value': 'Mon-Fri 08:00-18:00'}, {'name': 'hours', 'value': 'all-day'},
        {'name': 'tz', 'value': 'America/Sao_Paulo'}, {'name': 'empty', 'value': 'off'}]


def test_day_prints_and_asks_for_nothing_else(fake, city):
    gc = fake({f'GET {SVC}/verb/day': answer('WhatsApp da empresa', 'done; nothing was sent')})
    result = ask(gc, city, 'day.sh')
    assert (result.returncode, result.stdout) == (0, 'WhatsApp da empresa\ndone; nothing was sent\n')
    assert [(method, path) for method, path, _ in gc.requests] == [('GET', f'{SVC}/verb/day')]


def test_a_wrong_word_on_the_line_asks_nothing(fake, city, matter, tmp_path):
    gc = fake({})
    long = tmp_path / 'long.txt'
    long.write_text('x' * 4097)
    for script, *args in [
            ('handover.sh',), ('handover.sh', '1234', '--lang', 'pt', '--matter', matter), ('handover.sh', 'p-1234'), ('handover.sh', 'p-1234', '--lang', 'pt'),
            ('handover.sh', 'p-1234', '--matter', matter), ('handover.sh', 'p-1234', '--lang', 'pt', '--matter'), ('handover.sh', 'p-1234', 'p-5678', '--lang', 'pt', '--matter', matter),
            ('handover.sh', 'p-1234', '--lang', 'pt', '--matter', str(tmp_path / 'none.txt')), ('handover.sh', 'p-1234', '--lang', 'pt', '--matter', str(long)),
            ('handover.sh', 'team'), ('handover.sh', 'team', '--linked', '/x/wa.py'), ('handover.sh', 'team', '--group', 'team'), ('handover.sh', 'team', 'on'), ('handover.sh', 'team', 'off', 'now'),
            ('handover.sh', 'hours'), ('handover.sh', 'hours', 'Mon-Fri', '08:00-18:00'),
            ('day.sh', 'send'), ('day.sh', ''), ('day.sh', 'tz'), ('day.sh', 'empty', 'on', 'off')]:
        result = ask(gc, city, script, *args)
        assert result.returncode == 2 and result.stderr and not result.stdout, (script, args, result)
    assert gc.requests == []


@pytest.mark.parametrize('script', ['handover.sh', 'day.sh'])
def test_each_command_explains_itself(city, script):
    result = verb(script, '--help', **city)
    assert result.returncode == 0 and result.stdout.startswith('# gc whatsapp ') and 'set -eu' not in result.stdout


# --- the words --------------------------------------------------------------------------

def leaves(tree, at=()):
    for key, value in tree.items():
        if isinstance(value, dict):
            yield from leaves(value, (*at, key))
        else:
            yield (*at, key), value


def test_the_three_languages_say_the_same_things():
    assert set(WORDS) == {'en', 'pt', 'es'} == set(json.loads((PACK / 'door-words.json').read_text()))
    shapes = [{path: sorted(re.findall(r'\{\w+\}', text)) for path, text in leaves(tree)} for tree in WORDS.values()]
    assert shapes[0] == shapes[1] == shapes[2]


def test_the_lines_that_were_ruled_stand_as_they_were_ruled():
    assert WORDS['pt']['client'] == {
        'handover': 'Vou passar a sua mensagem para a nossa equipe. Alguém da equipe responde por aqui.',
        'again': 'Sua primeira mensagem não chegou completa aqui. Pode escrever de novo, por favor?'}
    assert WORDS['en']['team']['waited_many'] == '{n} people have waited more than 15 minutes for an answer.'


def test_the_linked_roads_tool_takes_every_line_and_no_client_is_promised_a_time():
    # wa.py send refuses these signs, and a line that WhatsApp would turn into a list or a quote.
    for path, text in leaves(WORDS):
        assert not re.search(r'[@*~`_]', text) and not re.match(r'\s*(?:[-*>]|\d+\. )', text) and '\n' not in text, path
        if path[1] == 'client':
            assert not re.search(r'\d|minut|hour|hora|soon|logo|breve|pronto|today|hoje|hoy', text), path
