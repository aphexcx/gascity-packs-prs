"""The session `clients` of the pack whatsapp-clients and the two skills beside it:
what its agent may not choose for itself, and that the instructions name only
commands that are there. What the words themselves do is tried with a model, not here."""
import json
import re
import shlex
import subprocess
import tomllib

import pytest

from test_clients_doctor import WIDE, city, config, status  # noqa: F401 (city is a fixture)
from test_pack import PACK, clean_env, fake, verb  # noqa: F401 (fake is a fixture)

LINE_PACK = PACK.parent / 'whatsapp-clients'
AGENT = LINE_PACK / 'agents' / 'clients'
FRAGMENT = LINE_PACK / 'template-fragments' / 'whatsapp-clients-v0.template.md'
SESSION_SKILL = LINE_PACK / 'skills' / 'whatsapp-clients' / 'SKILL.md'
OWNER_SKILL = LINE_PACK / 'skills' / 'whatsapp-door' / 'SKILL.md'
TEXTS = [FRAGMENT, SESSION_SKILL, OWNER_SKILL]


def agent():
    return tomllib.loads((AGENT / 'agent.toml').read_text())


def named(text):
    """Every `gc whatsapp ...` of a text, as its words up to the end of the code."""
    return [m.split() for m in re.findall(r'gc whatsapp ([^`\n]+)', text)]


def help_of(command):
    page = PACK / 'commands' / command / 'help.md'
    return page.read_text() if page.exists() else None


def test_the_session_is_one_and_gc_finds_it_by_the_name_that_the_line_wakes():
    pack = tomllib.loads((LINE_PACK / 'pack.toml').read_text())
    assert pack['named_session'] == [{'template': 'clients', 'scope': 'city', 'mode': 'on_demand'}]
    assert (agent()['scope'], agent()['max_active_sessions']) == ('city', 1)
    assert "const AGENT = 'clients';" in (PACK / 'adapter' / 'src' / 'wake.js').read_text()
    route, = tomllib.loads((LINE_PACK / 'city-fragment.toml').read_text())['extmsg']['default_route']
    assert route['agent'] == AGENT.name


def test_the_agent_chooses_no_account_and_no_model_of_its_own():
    # The mark that an AI account does not train on what it reads is the account's.
    own = {'provider', 'model', 'upstream', 'option_defaults', 'start_command', 'args', 'resume_command', 'session'}
    assert not own & set(agent())


def test_the_session_starts_afresh_in_a_folder_of_its_own_without_the_owners_notes():
    a = agent()
    assert a['wake_mode'] == 'fresh'
    # With sleep_after_idle gc holds the session asleep, whoever writes later.
    assert a['idle_timeout'] == '2m' and 'sleep_after_idle' not in a
    # Under the one folder that a box's Codex trusts, and never the city's own.
    assert a['work_dir'].startswith('.gc/worktrees/') and a['work_dir'] != '.gc/worktrees/'
    assert a['env'] == {'CLAUDE_CODE_DISABLE_AUTO_MEMORY': '1', 'CLAUDE_CODE_DISABLE_CLAUDE_MDS': '1'}
    assert a['inject_assigned_skills'] is False


def test_the_prompt_is_the_fragment():
    assert '{{ template "whatsapp-clients-v0" . }}' in (AGENT / 'prompt.template.md').read_text()
    assert FRAGMENT.read_text().startswith('{{ define "whatsapp-clients-v0" -}}')


@pytest.mark.parametrize('text', TEXTS, ids=lambda t: t.parent.name)
def test_the_texts_name_only_commands_that_are_there(text):
    commands = named(text.read_text())
    assert commands
    for words in commands:
        page = help_of(words[0])
        assert page, f'gc whatsapp {words[0]} is not there'
        for flag in (w for w in words if w.startswith('--')):
            assert flag in page, f'{" ".join(words)}: {flag} is not in its help'


class Everything(dict):
    """Answers of the line's process: done, whatever is asked."""
    def get(self, key, default=None):
        return 200, {'exit': 0, 'out': ['done'], 'code': 0, 'say': ['done'], 'chat': 'p-1234', 'upto': 1, 'unread': 0}


@pytest.mark.parametrize('text', TEXTS, ids=lambda t: t.parent.name)
def test_each_command_is_named_in_a_form_that_its_script_takes(text, fake, tmp_path, monkeypatch):
    monkeypatch.chdir(tmp_path) # no file is there to be named
    gc = fake(Everything())
    for words in {' '.join(w).removesuffix(" <<'END_OF_WORDS'") for w in named(text.read_text())}:
        command, *args = shlex.split(words)
        done = verb(f'{command}.sh', *args, stdin='words', GC_API_BASE_URL=gc.url, GC_CITY_NAME='fixture-city', HOME=str(tmp_path))
        assert (done.returncode, done.stderr) == (0, ''), words
    assert gc.requests


# What a flag that stands alone in the text puts into the request, and what the adapter
# takes there (handover.js: a language of handover-words.json, and true).
FLAGS = {'--lang': 'lang', '--no-answer': 'question', '--urgent': 'urgent'}


@pytest.mark.parametrize('text', TEXTS, ids=lambda t: t.parent.name)
def test_a_flag_that_stands_alone_in_a_text_is_one_that_the_hand_over_takes(text, fake, tmp_path):
    words = text.read_text()
    flags = set(re.findall(r'`(--[^` ]+)`', words))
    assert flags == (set(FLAGS) if text == SESSION_SKILL else set())
    if not flags:
        return
    languages = re.findall(r'`(\w+)`', re.search(r'`--lang` is ([^:]+):', words)[1])
    assert set(languages) == set(json.loads((PACK / 'handover-words.json').read_text()))
    named_ones = {w[w.index('--lang') + 1] for w in named(words) if '--lang' in w}
    assert named_ones and named_ones <= set(languages)
    gc = fake(Everything())
    for flag in flags - {'--lang'}:
        done = verb('handover.sh', 'p-1234', '--lang', languages[0], '--matter', '-', flag, stdin='words',
                    GC_API_BASE_URL=gc.url, GC_CITY_NAME='fixture-city', HOME=str(tmp_path))
        assert (done.returncode, done.stderr) == (0, ''), flag
        body = next(body for _, path, body in reversed(gc.requests) if path.endswith('/verb/handover'))
        assert body[FLAGS[flag]] is True, flag


def test_the_session_knows_the_programs_own_words_by_which_it_is_to_act():
    skill = ' '.join(SESSION_SKILL.read_text().split())
    source = (PACK / 'adapter' / 'src' / 'door.js').read_text()
    # The gateway's three sentences on a limit, as the adapter's tests hold them.
    says = dict(re.findall(r"^  (\w+): '(.*)',$", (PACK / 'adapter' / 'test' / 'door-rig.js').read_text(), re.M))
    for code, words in {'day_spent': 'answers of the last 24 hours', 'lines_spent': 'of your lines stand after their last one',
                        'window_closed': 'more than 24 hours old'}.items():
        assert words in says[code] and f'"{words}"' in skill, code
    # The row of a read that says what the owner has settled.
    for words in ("your owner\\'s word", 'they may be written to again', 'this chat is yours again', 'line(s) by the office'):
        assert words in source and f'"{words}"'.replace('\\', '') in skill, words


def test_the_examples_with_words_run_as_they_stand_and_name_no_file(fake, tmp_path):
    text = SESSION_SKILL.read_text()
    examples = re.findall(r"^```\n(gc whatsapp .*?)^```$", text, re.M | re.S)
    assert {e.split()[2] for e in examples} == {'send', 'handover'}
    gc = fake(Everything())
    env = clean_env(GC_API_BASE_URL=gc.url, GC_CITY_NAME='fixture-city', HOME=str(tmp_path))
    for example in examples:
        first, *words, last = example.splitlines()
        assert first.endswith(" <<'END_OF_WORDS'") and last == 'END_OF_WORDS', example # the quotes keep the shell out of the words
        shell = f'gc() {{ local verb=$2; shift 2; "{PACK}/commands/$verb.sh" "$@"; }}\n' + example.replace(words[0], words[0] + ' $HOME `id`\nEND')
        done = subprocess.run(['bash', '-c', shell], env=env, cwd=tmp_path, capture_output=True, text=True, timeout=20)
        assert (done.returncode, done.stderr) == (0, ''), example
        body = next(body for _, path, body in reversed(gc.requests) if path.endswith(first.split()[2]))
        assert body.get('text', body.get('matter')) == '\n'.join([words[0] + ' $HOME `id`', 'END', *words[1:]]) # a line END is a client's too
    assert list(tmp_path.iterdir()) == []
    for text in (FRAGMENT, SESSION_SKILL):
        assert not re.findall(r'\b(?:answer|matter)\.txt', text.read_text())


# Each form of the owner's and of the set-up, for the clients' line.
SETUP = [('handover.sh', 'team', '--linked', '/x/wa.py', '--group', 'team'), ('handover.sh', 'team', 'off'), ('handover.sh', 'hours', 'all-day'),
         ('day.sh', 'tz', 'America/Sao_Paulo'), ('day.sh', 'empty', 'off'), ('door.sh', 'owner', '--linked', '/x/wa.py', '--lang', 'pt'),
         ('door.sh', 'open'), ('door.sh', 'close'), ('door.sh', 'list'), ('door.sh', 'keep', 'p-1234'), ('door.sh', 'back', 'p-1234'), ('door.sh', 'allow', 'p-1234'),
         ('door.sh', 'set', 'lines', '5'), ('door.sh', 'move', '/x/move.json'), ('forget.sh', 'p-1234'), ('forget.sh', '--all', '--yes')]
ENROLL = ('enroll.sh', '--line', 'clients', '--gateway', 'https://wa.example', '--code', 'c', '--name', 'n')


@pytest.mark.parametrize('command', [*SETUP, ENROLL], ids=lambda c: '-'.join(c[:2]))
def test_what_is_the_owners_or_the_set_up_refuses_the_session_and_nobody_else(fake, tmp_path, command):
    gc = fake(Everything())
    env = {'GC_API_BASE_URL': gc.url, 'GC_CITY_NAME': 'fixture-city', 'HOME': str(tmp_path), 'GC_CITY_PATH': str(tmp_path)}
    for template in ('clients', 'whatsapp-clients.clients', 'shop/whatsapp-clients.clients'):
        done = verb(*command, GC_TEMPLATE=template, **env)
        assert (done.returncode, done.stdout) == (2, '') and 'gc whatsapp handover p-' in done.stderr and len(done.stderr.splitlines()) == 1, done
    assert gc.requests == []
    if command == ENROLL:
        return # it would go to a gateway
    for template in ({}, {'GC_TEMPLATE': 'mayor'}, {'GC_TEMPLATE': 'gastown.front'}, {'GC_TEMPLATE': 'the-clients'}):
        done = verb(*command, **template, **env)
        assert (done.returncode, done.stderr) == (0, ''), (template, done)
    assert len(gc.requests) == 4


def test_the_session_can_do_its_own_work_under_its_own_name(fake, tmp_path):
    gc = fake(Everything())
    for command in (('people.sh',), ('read.sh', '--chat', 'p-1234'), ('send.sh', '-', '--chat', 'p-1234'), ('react-chat.sh', 'wamid.1', 'like', '--chat', 'p-1234'),
                    ('handover.sh', 'p-1234', '--lang', 'pt', '--matter', '-'), ('door.sh', 'stop', 'p-1234')):
        done = verb(*command, stdin='words', GC_TEMPLATE='whatsapp-clients.clients', GC_API_BASE_URL=gc.url, GC_CITY_NAME='fixture-city', HOME=str(tmp_path))
        assert (done.returncode, done.stderr) == (0, ''), command


def test_what_wants_a_hand_over_says_so_in_the_same_breath():
    skill = SESSION_SKILL.read_text()
    limit, = re.findall(r'^- A limit is reached.*?(?=^- )', skill, re.M | re.S)
    assert 'hand this person over' in ' '.join(limit.split())
    danger, = re.findall(r'^\| danger to .*$', skill, re.M)
    assert re.search(r'`gc whatsapp handover p-1234 [^`]*--urgent`', danger)
    assert "team's already" not in danger # nothing of such a chat is read


def test_the_door_skill_names_only_verbs_of_the_door_and_which_of_them_need_the_owners_line():
    page = help_of('door')
    usage = page.split('```')[1]
    verbs = {part.split()[0] for line in usage.strip().splitlines()
             for part in line.removeprefix('gc whatsapp door ').split(' | ')} - {'none', 'off'}
    text = OWNER_SKILL.read_text()
    mine = [w[1:] for w in named(text) if w[0] == 'door']
    assert {w[0] for w in mine} <= verbs and {'open', 'close', 'list', 'keep', 'back', 'allow', 'set'} <= {w[0] for w in mine}
    for words in mine:
        if words[0] == 'set':
            assert f'door set {words[1]}' in usage
    # In the help's table a verb with nothing but "none" behind it needs no line of the owner's.
    needs = {verb for verb in re.findall(r'^\| `(\w+)[^|]*\| (?!none)', page, re.M)}
    assert needs == {'back', 'allow', 'set'}
    rules = re.split(r'\n(?=\d\. )', text)
    with_line, = [r for r in rules if "Only after the owner's own line" in r]
    without, = [r for r in rules if 'Without a line of theirs' in r]
    assert {w[1] for w in named(with_line)} == needs
    # The hour is the one figure that needs none (the help says so in a line of its own).
    assert [w[1:3] for w in named(without) if w[1] in needs] == [['set', 'hour']] and '`set hour`' in page


def test_the_session_itself_runs_no_command_of_the_owners():
    for text in (FRAGMENT, SESSION_SKILL):
        for words in named(text.read_text()):
            person = words[0] == 'handover' and words[1].startswith('p-') # the other forms are set-up
            assert words[0] in {'people', 'read', 'send', 'react'} or person or words[:2] == ['door', 'stop'], words


def test_the_owners_skill_asks_who_hears_that_people_wait_before_it_first_opens():
    opening, = [r for r in re.split(r'\n(?=\d\. )', OWNER_SKILL.read_text()) if 'Open only on the owner' in r]
    opening = ' '.join(opening.split())
    team = opening.index('`gc whatsapp handover team --linked')
    assert team < opening.index('`gc whatsapp door open` opens at once')
    assert 'Dynasty number' in opening[:team + 400] # there nobody on the box hears of it


def test_the_words_end_with_a_line_that_no_answer_has_wherever_the_form_is_written():
    places = [*TEXTS, *(PACK / 'commands').rglob('*'), PACK / 'adapter' / 'src' / 'wake.js', PACK / 'README.md', LINE_PACK / 'README.md']
    texts = {p: p.read_text().replace("\\'", "'") for p in places if p.is_file()}
    forms = {p: text for p, text in texts.items() if re.search(r'gc whatsapp (?:send|handover) [^\n]*<<', text)}
    assert len(forms) == 6, list(forms) # the skill, two commands and their pages, the wake
    for p, text in forms.items():
        begun = re.findall(r'<<(\S+?)[,.]?(?=\s)', text)
        # The line that ends them: as it stands below the words, or as a refusal names it.
        ended = re.findall(r"<<'\w+'\n(?:.*\n)+?([A-Z_]+)\n", text) + re.findall(r"<<'\w+', then .* then a line with (\w+)", text)
        assert set(begun) == {"'END_OF_WORDS'"} and ended == ['END_OF_WORDS'] * (0 if p.name == 'wake.js' else len(begun)), (p, begun, ended)


def test_the_owners_skill_first_looks_whether_a_group_is_named_and_never_drops_its_line():
    opening, = [r for r in re.split(r'\n(?=\d\. )', OWNER_SKILL.read_text()) if 'Open only on the owner' in r]
    opening = ' '.join(opening.split())
    look, names = opening.index('`gc whatsapp day`'), opening.index('`gc whatsapp handover team --linked')
    assert look < names < opening.index('`gc whatsapp door open` opens at once')
    assert '--group KEY`' in opening[names:] and '`--line NAME`' in opening[names:names + 400]
    # What it is to look for are the words that the command prints, and each has its own answer.
    source = (PACK / 'adapter' / 'src' / 'handover.js').read_text()
    answers = {'over the linked line': 'leave it as it stands', # the same command without --line takes the line away
               'no linked line is named with it': 'Where it has two, nobody hears: before the door opens, name it again', # wa.py sends nothing then
               'No group of the team is named': 'ask the owner which WhatsApp group', 'NOBODY hears of a hand-over': 'do not open the door'}
    states = re.split(r' - (?=")', opening[:opening.index('The first time after the sign-up')])[1:]
    assert len(states) == len(answers)
    for state, (words, answer) in zip(states, answers.items()):
        seen, does = state.split('": ', 1)
        assert words in source and words in seen and answer in does, state


def test_the_answers_folder_has_one_name_in_all_three_texts():
    for text in TEXTS:
        assert set(re.findall(r'[\w./{} -]*(whatsapp-\w*answers\w*)', text.read_text())) == {'whatsapp-answers'}, text


def test_a_first_message_that_never_came_has_the_tools_own_line_in_each_language():
    text = SESSION_SKILL.read_text()
    words = json.loads((PACK / 'handover-words.json').read_text())
    for lang in words:
        assert text.count(f"- {words[lang]['client']['again']}\n") == 1, lang
    assert all(f'`{lang}`' in text for lang in words)
    # The words by which the skill knows such a message are those that a read prints.
    assert 'a first message that WhatsApp did not pass on' in text
    assert "'a first message that WhatsApp did not pass on" in (PACK / 'adapter' / 'src' / 'door.js').read_text()


@pytest.mark.parametrize('workspace,default,mayor,clients,code,words', [
    ('claude', '', {}, {}, 0, 'is there'),
    ('claude', '', {'Provider': 'claude'}, {}, 0, 'is there'),
    ('claude', 'codex', {'Provider': 'codex'}, {}, 0, 'is there'),
    # A box whose assistant was moved by a patch on it alone.
    ('claude', '', {'Provider': 'codex'}, {}, 2, 'runs on claude and the owner\'s assistant (mayor) on codex'),
    ('claude', '', {'Provider': 'codex'}, {'Provider': 'codex'}, 0, 'is there'),
    ('claude', '', {'Upstream': 'the-owners'}, {}, 2, 'on claude (the-owners)'),
    # The same account and another model: it runs, and not as the owner knows it.
    ('claude', '', {'OptionDefaults': {'model': 'big'}}, {}, 1, 'on the model small and the owner\'s assistant (mayor) on big'),
    ('claude', '', {'OptionDefaults': {'model': 'small'}}, {'OptionDefaults': {'effort': 'low'}}, 0, 'is there'),
])
def test_the_doctor_says_when_the_session_runs_on_another_account(city, workspace, default, mayor, clients, code, words):
    agents = [{'Name': 'mayor', 'Dir': '', **mayor}, {'Name': 'clients', 'Dir': '', **clients}]
    got, said = city.runs(config(Agents=agents, Workspace={'Provider': workspace}, AgentDefaults={'Provider': default},
                                     Providers={'claude': {'OptionDefaults': {'model': 'small'}}, 'codex': {'OptionDefaults': None}})).doctor('session')
    assert got == code and words in said and len(said.splitlines()) == 1, said


def test_an_assistant_that_is_not_there_is_not_called_the_same_account(city):
    got, said = city.runs(config(Agents=[{'Name': 'clients', 'Dir': ''}])).doctor('session')
    assert got == 1 and 'nobody can say' in said and 'no agent mayor' in said, said


@pytest.mark.parametrize('own,policy,code', [
    ('', None, 0), ('', {'InteractiveFresh': ''}, 0), ('off', {'InteractiveFresh': '5m'}, 0), ('', {'InteractiveFresh': 'off'}, 0),
    ('2m', None, 2), ('', {'InteractiveFresh': '5m'}, 2)])
def test_the_doctor_says_when_gc_would_not_start_the_session_again(city, own, policy, code):
    agents = [{'Name': 'mayor', 'Dir': ''}, {'Name': 'clients', 'Dir': '', 'SleepAfterIdle': own}]
    got, said = city.runs(config(Agents=agents, SessionSleep=policy)).doctor('session')
    assert got == code and ('sleep_after_idle' in said) == (code == 2), said


def front(routes=(), sessions=()):
    """A city whose assistant `front` runs on codex, beside a `mayor` and the session `clients` on claude."""
    agents = [{'Name': 'mayor', 'Dir': ''}, {'Name': 'front', 'Dir': '', 'Provider': 'codex'}, {'Name': 'clients', 'Dir': ''}]
    return config(Agents=agents, Workspace={'Provider': 'claude'},
                  ExtMsg={'DefaultRoutes': [*routes, {'Provider': 'whatsapp', 'AccountID': 'clients', 'Agent': 'clients'}]},
                  NamedSessions=[{'Name': '', 'Template': 'clients', 'Dir': ''}, *sessions])


UNBOUND = {'road': 'dynasty', 'agent': None}
OWN = {'Provider': 'WhatsApp', 'AccountID': 'dynasty', 'Agent': 'front'}


@pytest.mark.parametrize('route,sessions', [
    ('front', []),
    ('gastown.front', []),
    ('reception', [{'Name': 'reception', 'Template': 'gastown.front', 'Dir': ''}]),
    ('gastown.reception', [{'Name': 'reception', 'Template': 'front', 'Dir': ''}])])
def test_the_owners_assistant_is_whom_the_wide_route_names(city, route, sessions):
    got, said = city.runs(front([dict(WIDE, Agent=route)], sessions), (200, status(owner=UNBOUND))).doctor('session')
    assert got == 2 and '(front)' in said, said


@pytest.mark.parametrize('routes,owner,code,words', [
    # The route of the owner's own number goes before the wide one, wherever it stands.
    ([WIDE, OWN], UNBOUND, 2, '(front) on codex'),
    ([OWN, WIDE], UNBOUND, 2, '(front) on codex'),
    # Of two for every account gc takes the last.
    ([WIDE, dict(WIDE, Agent='front')], UNBOUND, 2, '(front) on codex'),
    # The binding of the chat itself goes before both.
    ([WIDE], {'road': 'dynasty', 'agent': 'gastown.front'}, 2, '(front) on codex'),
    ([OWN, WIDE], {'road': 'dynasty', 'agent': 'mayor'}, 0, 'is there'),
    # On the assistant's own number gc has no chat of the owner's; there it is the mayor, as for the line's news.
    ([OWN, WIDE], {'road': 'linked'}, 0, 'is there'),
    # Nobody can tell: yellow, with what to do.
    ([], UNBOUND, 1, 'gc gives the owner\'s own chat to nobody'),
    ([WIDE], None, 1, 'gc whatsapp door owner'),
    ([WIDE], {'road': 'dynasty'}, 1, 'gc does not say whom the owner\'s own chat goes to'),
])
def test_the_owners_assistant_is_whom_gc_gives_the_owners_own_chat_to(city, routes, owner, code, words):
    got, said = city.runs(front(routes), (200, status(owner=owner))).doctor('session')
    assert got == code and words in said and len(said.splitlines()) == 1, said


def test_a_process_that_says_nothing_of_the_owners_chat_is_not_taken_for_an_answer(city):
    said_nothing = status()
    del said_nothing['owner']
    got, said = city.runs(answer=(200, said_nothing)).doctor('session')
    assert got == 1 and 'does not say whom' in said, said


def test_without_the_lines_process_nobody_can_say_whose_account_it_is(city):
    got, said = city.runs(answer=(503, {'error': 'service unavailable'})).doctor('session')
    assert got == 1 and 'the service whatsapp-clients does not answer' in said, said
