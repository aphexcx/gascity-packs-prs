"""The session `clients` of the pack whatsapp-clients and the two skills beside it:
what its agent may not choose for itself, and that the instructions name only
commands that are there. What the words themselves do is tried with a model, not here."""
import re
import tomllib

import pytest

from test_clients_doctor import WIDE, city, config  # noqa: F401 (city is a fixture)
from test_pack import PACK, fake  # noqa: F401 (fake is a fixture)

LINE_PACK = PACK.parent / 'whatsapp-clients'
AGENT = LINE_PACK / 'agents' / 'clients'
FRAGMENT = LINE_PACK / 'template-fragments' / 'whatsapp-clients-v0.template.md'
SESSION_SKILL = LINE_PACK / 'skills' / 'whatsapp-clients' / 'SKILL.md'
OWNER_SKILL = LINE_PACK / 'skills' / 'whatsapp-door' / 'SKILL.md'
TEXTS = [FRAGMENT, SESSION_SKILL, OWNER_SKILL]
# Named before it is built (gp-vy8jq). Once its folder is there it is held like the others.
TO_COME = {'handover'}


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
        if page is None:
            assert words[0] in TO_COME, f'gc whatsapp {words[0]} is not there'
            continue
        for flag in (w for w in words if w.startswith('--')):
            assert flag in page, f'{" ".join(words)}: {flag} is not in its help'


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
            assert words[0] in {'people', 'read', 'send', 'react', 'handover'} or words[:2] == ['door', 'stop'], words


def test_the_answers_have_one_place_in_all_three_texts():
    for text in TEXTS:
        assert set(re.findall(r'[\w./{} -]*(whatsapp-\w*answers\w*)', text.read_text())) == {'whatsapp-answers'}, text


def test_a_first_message_that_never_came_has_its_one_line_in_three_languages():
    text = SESSION_SKILL.read_text()
    for line in ('Sua primeira mensagem não chegou completa aqui. Pode escrever de novo, por favor?',
                 'Your first message did not come through here in full. Could you write it again, please?',
                 'Su primer mensaje no llegó completo aquí. ¿Puede escribirlo de nuevo, por favor?'):
        assert text.count(line) == 1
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
])
def test_the_doctor_says_when_the_session_runs_on_another_account(city, workspace, default, mayor, clients, code, words):
    agents = [{'Name': 'mayor', 'Dir': '', **mayor}, {'Name': 'clients', 'Dir': '', **clients}]
    got, said = city.runs(config(Agents=agents, Workspace={'Provider': workspace}, AgentDefaults={'Provider': default})).doctor('session')
    assert got == code and words in said and len(said.splitlines()) == 1, said


def test_the_owners_assistant_is_whom_the_wide_route_names(city):
    agents = [{'Name': 'mayor', 'Dir': ''}, {'Name': 'front', 'Dir': '', 'Provider': 'codex'}, {'Name': 'clients', 'Dir': ''}]
    routes = [dict(WIDE, Agent='front'), {'Provider': 'whatsapp', 'AccountID': 'clients', 'Agent': 'clients'}]
    got, said = city.runs(config(Agents=agents, Workspace={'Provider': 'claude'}, ExtMsg={'DefaultRoutes': routes})).doctor('session')
    assert got == 2 and '(front)' in said, said
