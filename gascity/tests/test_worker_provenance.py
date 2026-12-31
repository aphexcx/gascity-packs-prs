from __future__ import annotations

import hashlib
import importlib.util
import json
import os
from pathlib import Path
import re
import subprocess
import sys

import pytest

ROOT = Path(__file__).resolve().parents[2]
PACK = ROOT / "gascity"
SCRIPT = PACK / "assets/scripts/worker_provenance.py"
RUN = PACK / "commands/provenance/run.sh"
SPEC = importlib.util.spec_from_file_location("worker_provenance", SCRIPT)
module = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(module)
SHA = "a" * 40
OLD_SHA = "b" * 40
PR = "https://github.com/owner/repo/pull/123"


@pytest.fixture
def fixture(tmp_path):
    """Exercise argv and durable append/dedup against a fake bd; no live store."""
    binary = tmp_path / "bin"
    binary.mkdir()
    state = tmp_path / "state.json"
    state.write_text(json.dumps(dict(events=[], metadata={}, calls=[], closed=False)))
    gc = binary / "gc"
    gc.write_text(f"#!{sys.executable}\n" + r'''
import hashlib, json, os, subprocess, sys, uuid
from pathlib import Path
args = sys.argv[1:]
if args == ['import', 'list']:
    print(os.environ.get('IMPORT_LIST', 'custom\t/packs/gascity\t\tlocal'))
    sys.exit(0)
bindings = os.environ.get('HELP_BINDINGS', 'custom').split(',')
if args[0] in bindings and args[1:2] == ['provenance']:
    sys.exit(subprocess.call([os.environ['PROVENANCE_RUN'], *args[2:]]))
if args[1:] == ['provenance', '--help']:
    print('Gas City CLI - generic root help')
    sys.exit(int(os.environ.get('HELP_EXIT', '0')))
p = Path(os.environ['FIXTURE_STATE'])
s = json.loads(p.read_text())
s['calls'].append(args)
p.write_text(json.dumps(s))
while args[:1] in (['--city'], ['--rig']):
    args = args[2:]
read_command = 'show' if args[:2] == ['b' + 'd', 'show'] else (
    'log' if args[:3] == ['b' + 'd', 'provenance', 'log'] else '')
if read_command and os.environ.get('FAIL_READ') == read_command:
    stream = sys.stdout if os.environ.get('DIAGNOSTIC_STREAM') == 'stdout' else sys.stderr
    print('fixture storage unavailable', file=stream)
    sys.exit(6)
if args[:2] == ['b' + 'd', 'show']:
    assert args[3:] == ['--json']
    print(os.environ.get('RESOLVED_JSON', '[{"id":"fixture-1"}]'))
elif args[:3] == ['b' + 'd', 'provenance', 'record']:
    options = dict(zip(args[3::2], args[4::2]))
    if os.environ.get('FAIL_FACT') == json.loads(options['--payload'])['fact']:
        sys.exit(7)
    assert options['--issue'] == 'fixture-1'
    event = {k: options['--' + k.replace('_', '-')] for k in ['kind','ref','ref_kind','source','payload']}
    assert event['kind'] in ['cut','claim','suspend','resume','handoff','commit','land','used']
    assert event['ref_kind'] in ['git-sha','pr','work-id','transcript','branch']
    event['issue_id'] = options['--issue']
    event['occurred_at'] = os.environ.get('FIXTURE_AT', options['--at'].split('.')[0] + 'Z')
    event['created_at'] = event['occurred_at']
    assert len(event['source']) <= 64
    assert len(event['ref']) <= 255
    event['id'] = str(uuid.UUID(bytes=hashlib.sha256(':'.join([event['source'],event['issue_id'],event['kind'],event['ref']]).encode()).digest()[:16]))
    inserted = not any(x['id'] == event['id'] for x in s['events'])
    drop = os.environ.get('DROP_FACT') == json.loads(event['payload'])['fact']
    if inserted and not drop:
        s['events'].append(event)
    if '--json' in args:
        print(json.dumps(dict(id=event['id'], inserted=inserted and (
            not drop or os.environ.get('REPORT_DROPPED_AS_INSERTED') == '1'))))
elif args[:3] == ['b' + 'd', 'provenance', 'log']:
    assert args[3:] == ['fixture-1', '--json']
    events = s['events']
    if any(c[:3] == ['b' + 'd', 'provenance', 'record'] for c in s['calls']):
        events = [e for e in events if json.loads(e['payload'])['fact'] != os.environ.get('HIDE_FACT')]
    print(json.dumps(events))
elif args[:2] == ['b' + 'd', 'update']:
    if os.environ.get('FAIL_FACT') == 'metadata':
        sys.exit(9)
    assert args[2] == 'fixture-1'
    for i in range(3, len(args), 2):
        if args[i] == '--unset-metadata':
            s['metadata'].pop(args[i+1], None)
        else:
            assert args[i] == '--set-metadata'
            key, value = args[i+1].split('=', 1)
            s['metadata'][key] = value
elif args[:2] == ['b' + 'd', 'close']:
    assert args[2] == 'fixture-1'
    assert args[3] == '--reason'
    s['closed'] = True
else:
    sys.exit('unexpected gc argv: ' + repr(args))
p.write_text(json.dumps(s))
''')
    gc.chmod(0o755)
    git = binary / "git"
    git.write_text(f"#!{sys.executable}\n" + r'''
import os, sys
from pathlib import Path
state = Path(os.environ['FIXTURE_STATE'] + '.detached')
args = sys.argv[1:]
if 'rev-parse' in args:
    print('a' * 40)
elif 'branch' in args:
    print('' if state.exists() else 'fixture-1')
elif 'switch' in args:
    state.touch()
else:
    sys.exit(8)
''')
    git.chmod(0o755)
    reviews = tmp_path / "reviews.json"
    reviews.write_text(json.dumps([
        dict(stage="codex", round=1, verdict="BLOCK", sha=OLD_SHA, ref="/evidence/codex-1"),
        dict(stage="codex", round=2, verdict="CLEAN", sha=SHA, ref="/evidence/codex-2"),
        dict(stage="gate", verdict="CLEAN", sha=SHA, ref="/evidence/gate-1"),
        dict(stage="read", verdict="CLEAN", sha=SHA, ref="/evidence/read-1"),
    ]))
    env = {**os.environ, "PATH": str(binary) + os.pathsep + os.environ['PATH'], "GC_BIN": str(gc),
           "FIXTURE_STATE": str(state), "FIXTURE_AT": "2026-10-16T08:00:00Z", "PROVENANCE_RUN": str(RUN), "GC_PACK_DIR": str(PACK),
           "CLAIMED_BEAD_ID": "fixture-1",
           "GC_DIR": str(tmp_path), "PR_URL": PR, "EVIDENCE_DIR": "/evidence",
           "REVIEW_RECORDS": str(reviews)}
    return state, reviews, env


def run(fixture, *args):
    return subprocess.run([str(RUN), *args], env=fixture[2], text=True, capture_output=True)


def record(fixture, *extra):
    return run(fixture, "record", "fixture-1", "--outcome", "shipped", "--commit", SHA,
               "--pr", PR, "--reviews", str(fixture[1]), "--evidence-dir", "/evidence", *extra)


def data(fixture):
    return json.loads(fixture[0].read_text())


@pytest.mark.parametrize('prefix, expected', [
    ([], []),
    (['gc', 'provenance'], []),
    (['gascity', 'provenance'], []),
    (['--city', '/selected city'], ['--city', '/selected city']),
    (['--city=/selected city'], ['--city', '/selected city']),
    (['--rig', 'selected-rig'], ['--rig', 'selected-rig']),
    (['--rig=selected-rig'], ['--rig', 'selected-rig']),
    (['gascity', '--city=/selected city', 'provenance', '--rig', 'selected-rig'],
     ['--city', '/selected city', '--rig', 'selected-rig']),
])
def test_dispatch_prefix_preserves_scope_for_every_record_and_summary_call(fixture, prefix, expected):
    result = run(fixture, *prefix, 'record', 'fixture-1', '--outcome', 'shipped',
                 '--commit', SHA, '--pr', PR)
    assert result.returncode == 0, result.stderr
    result = run(fixture, *prefix, 'summary', 'fixture-1')
    assert result.returncode == 0, result.stderr
    assert result.stdout.strip() == f'PR 123 at {SHA}, gate unknown, read unknown'
    calls = data(fixture)['calls']
    # Initial show/log, three appends, verification show/log, metadata, summary show/log.
    assert len(calls) == 10
    assert all(call[:len(expected)] == expected for call in calls)
    assert all(call[len(expected)] == 'b' + 'd' for call in calls)


@pytest.mark.parametrize('prefix, option', [
    (['--city'], '--city'), (['--rig'], '--rig'),
    (['--city='], '--city'), (['--rig='], '--rig'),
    (['--city', '--rig=fixture'], '--city'),
    (['gascity', 'provenance', '--rig'], '--rig'),
])
def test_dispatch_scope_requires_value_before_any_nested_call(fixture, prefix, option):
    result = run(fixture, *prefix)
    assert result.returncode == 2
    assert f'missing value for {option}' in result.stderr
    assert not data(fixture)['calls']


def test_dispatch_stops_at_subcommand_and_preserves_scope_looking_values(fixture):
    result = run(fixture, 'record', 'fixture-1', '--outcome', 'no-op', '--reviews=--city')
    assert result.returncode == 1
    assert "'--city'" in result.stderr  # treated as the reviews filename
    assert not data(fixture)['calls']


@pytest.mark.parametrize('front, prefix, expected', [
    ('city', [], ['--city', '/front city']),
    ('rig', [], ['--city', '/front city', '--rig', 'front-rig']),
    ('city,rig', [], ['--city', '/front city', '--rig', 'front-rig']),
    ('city', ['--rig', 'selected-rig'], ['--city', '/front city', '--rig', 'selected-rig']),
    ('', [], []),
    ('', ['--rig', 'selected-rig'], ['--rig', 'selected-rig']),
])
def test_scope_kept_by_gc_is_named_on_every_nested_call(fixture, front, prefix, expected):
    fixture[2].update(GC_FRONT_SCOPE=front, GC_CITY_PATH='/front city', GC_RIG='front-rig')
    for args in (['record', 'fixture-1', '--outcome', 'no-op'], ['summary', 'fixture-1']):
        result = run(fixture, *prefix, *args)
        assert result.returncode == 0, result.stderr
    calls = data(fixture)['calls']
    # Record: show, log, one append, show, log, update. Summary: show, log.
    assert len(calls) == 8
    assert all(call[:len(expected) + 1] == [*expected, 'b' + 'd'] for call in calls)


@pytest.mark.parametrize('scope, named', [
    (dict(GC_FRONT_SCOPE='city', GC_CITY_PATH=''), 'GC_CITY_PATH'),
    (dict(GC_FRONT_SCOPE='rig', GC_CITY_PATH='/front city', GC_RIG=''), 'GC_RIG'),
    (dict(GC_FRONT_SCOPE='rig', GC_CITY_PATH='', GC_RIG='front-rig'), 'GC_CITY_PATH'),
    *((dict(GC_FRONT_SCOPE=words, GC_CITY_PATH='/front city', GC_RIG='front-rig'), repr(words))
      for words in ('planet', 'city,planet', 'city,', ' city', 'city, rig')),
])
def test_scope_kept_by_gc_that_cannot_be_named_stops_before_any_nested_call(fixture, scope, named):
    fixture[2].update(scope)
    result = run(fixture, 'record', 'fixture-1', '--outcome', 'no-op')
    assert result.returncode == 2
    assert named in result.stderr
    assert not data(fixture)['calls']


@pytest.mark.parametrize('command', [['record', 'fixture-1', '--outcome', 'no-op'], ['summary', 'fixture-1']],
                         ids=lambda command: command[0])
@pytest.mark.parametrize('front, prefix, named', [
    ('', ['--city', '/a', '--city', '/b'], "--city: '/a' and '/b'"),
    ('', ['--rig', 'a', 'provenance', '--rig=b'], "--rig: 'a' and 'b'"),
    ('city', ['--city', '/b'], "--city: '/front city' and '/b'"),
    ('rig', ['--rig', 'b'], "--rig: 'front-rig' and 'b'"),
    ('rig', ['--city', '/b'], "--city: '/front city' and '/b'"),  # the rig in front is one of its city
])
def test_one_flag_with_two_values_stops_before_any_nested_call(fixture, front, prefix, named, command):
    fixture[2].update(GC_FRONT_SCOPE=front, GC_CITY_PATH='/front city', GC_RIG='front-rig')
    result = run(fixture, *prefix, *command)
    assert result.returncode == 2
    assert f'two values for {named}' in result.stderr
    assert not data(fixture)['calls']


@pytest.mark.parametrize('front, prefix, expected', [
    ('', ['--rig', 'a', '--rig', 'a'], ['--rig', 'a']),
    ('city', ['--city', '/front city/'], ['--city', '/front city']),
    ('city,rig', ['--rig=front-rig', '--city=/front city'], ['--city', '/front city', '--rig', 'front-rig']),
])
def test_one_flag_given_twice_with_one_value_is_passed_on_once(fixture, front, prefix, expected):
    fixture[2].update(GC_FRONT_SCOPE=front, GC_CITY_PATH='/front city', GC_RIG='front-rig')
    result = run(fixture, *prefix, 'summary', 'fixture-1')
    assert result.returncode == 0, result.stderr
    calls = data(fixture)['calls']
    assert calls and all(call[:len(expected) + 1] == [*expected, 'b' + 'd'] for call in calls)


@pytest.fixture(params=['hands-on', 'keeps'])
def two_stores(fixture, tmp_path, request):
    """gc in front of two stores; fixture-1 lies in the rig's store and not in the city's.

    gc runs the pack command with the flags in front handed on as arguments, or
    kept and told in the environment. Its bd takes a named rig, then a named
    city, and without either the store that holds the bead.
    """
    gc = tmp_path / 'bin/gc'
    gc.rename(tmp_path / 'bin/rig-store')
    gc.write_text(f'#!{sys.executable}\nKEEPS = {request.param == "keeps"}\n' + r'''
import os, subprocess, sys
args, scope = sys.argv[1:], []
while args[0] in ('--city', '--rig'):
    scope += args[:2]
    args = args[2:]
if args[:2] == ['custom', 'provenance']:
    env = {**os.environ, 'GC_CITY_PATH': '/city', 'GC_RIG': 'repo'}
    if KEEPS:
        env['GC_FRONT_SCOPE'] = ','.join(flag[2:] for flag in scope[::2])
        scope = []
    sys.exit(subprocess.call([os.environ['PROVENANCE_RUN'], *scope, *args[2:]], env=env))
if '--city' in scope and '--rig' not in scope:
    sys.exit('no issue found: ' + repr(args))
os.execv(os.path.join(os.path.dirname(__file__), 'rig-store'), ['gc', *scope, *args])
''')
    gc.chmod(0o755)

    def call(*args):
        return subprocess.run([str(gc), *args], env=fixture[2], text=True, capture_output=True)
    return call, fixture


@pytest.mark.parametrize('front', [[], ['--rig', 'repo'], ['--city', '/city', '--rig', 'repo']])
def test_a_bead_of_the_rig_is_recorded_and_summarized(two_stores, front):
    gc, fixture = two_stores
    result = gc(*front, 'custom', 'provenance', 'record', 'fixture-1', '--outcome', 'shipped',
                '--commit', SHA, '--pr', PR)
    assert result.returncode == 0, result.stderr
    result = gc(*front, 'custom', 'provenance', 'summary', 'fixture-1')
    assert result.stdout.strip() == f'PR 123 at {SHA}, gate unknown, read unknown'
    calls = data(fixture)['calls']
    # Every call names the rig exactly when a flag in front did.
    assert calls and all((call[call.index('b' + 'd') - 2:][:2] == ['--rig', 'repo']) == bool(front) for call in calls)


@pytest.mark.parametrize('command', [
    ['summary', 'fixture-1'],
    ['record', 'fixture-1', '--outcome', 'shipped', '--commit', SHA, '--pr', PR],
], ids=lambda command: command[0])
def test_a_city_in_front_pins_its_own_store(two_stores, command):
    gc, fixture = two_stores
    result = gc('--city', '/city', 'custom', 'provenance', *command)
    assert result.returncode == 1
    assert 'no issue found' in result.stderr
    assert data(fixture) == dict(events=[], metadata={}, calls=[], closed=False)


def close_script(*, include_discovery=True):
    text = (PACK / "template-fragments/gc-role-worker.template.md").read_text()
    discovery = 'PROVENANCE_PACK_ALIAS=' + text.split('```bash\nPROVENANCE_PACK_ALIAS=', 1)[1].split('```', 1)[0]
    guard = '[ -n "${PROVENANCE_PACK_ALIAS:-}" ]'
    close = guard + text.split('```bash\n' + guard, 1)[1].split('```', 1)[0]
    return discovery + '\n' + close if include_discovery else close


def test_fixture_close_records_facts_keys_then_releases_and_closes(fixture):
    result = subprocess.run(['sh', '-c', close_script()], env=fixture[2], text=True, capture_output=True)
    assert result.returncode == 0, result.stderr
    assert 'Provenance binding: custom\n' in result.stdout
    s = data(fixture)
    assert s['closed']
    assert len(s['events']) == 8
    assert s['metadata'] == {'gc.outcome': 'pass', 'gc.work_outcome': 'shipped',
                             'gc.work_commit': SHA, 'gc.work_branch': 'fixture-1', 'gc.pr': PR}
    assert run(fixture, 'summary', 'fixture-1').stdout.strip() == f'PR 123 at {SHA}, gate CLEAN, read CLEAN'
    assert all(c[3:5] == ['--issue', 'fixture-1'] for c in s['calls']
               if c[:3] == ['b' + 'd', 'provenance', 'record'])


@pytest.mark.parametrize('binding', [None, ''])
@pytest.mark.parametrize('shell_flags', ['-c', '-euc'])
def test_close_without_discovery_names_missing_binding_before_writes(fixture, binding, shell_flags):
    env = {**fixture[2]}
    env.pop('PROVENANCE_PACK_ALIAS', None)
    if binding is not None:
        env['PROVENANCE_PACK_ALIAS'] = binding
    result = subprocess.run(['sh', shell_flags, close_script(include_discovery=False)],
                            env=env, text=True, capture_output=True)
    assert result.returncode != 0
    assert result.stderr.strip() == 'Run the provenance discovery first (or substitute its printed binding).'
    assert data(fixture) == dict(events=[], metadata={}, calls=[], closed=False)
    assert not Path(fixture[2]['FIXTURE_STATE'] + '.detached').exists()


def test_close_in_new_shell_uses_printed_discovery_binding(fixture):
    discovery = close_script().split('[ -n "${PROVENANCE_PACK_ALIAS:-}" ]', 1)[0]
    result = subprocess.run(['sh', '-c', discovery], env=fixture[2], text=True, capture_output=True)
    assert result.returncode == 0, result.stderr
    assert result.stdout.strip() == 'Provenance binding: custom'
    env = {**fixture[2], 'PROVENANCE_PACK_ALIAS': result.stdout.strip().split(': ', 1)[1]}
    result = subprocess.run(['sh', '-euc', close_script(include_discovery=False)],
                            env=env, text=True, capture_output=True)
    assert result.returncode == 0, result.stderr
    assert data(fixture)['closed']
    assert len(data(fixture)['events']) == 8


@pytest.mark.parametrize('source', [
    'https://github.com/owner/packs//gascity#main',
    'https://github.com/owner/packs//gascity/#sha:abc',
])
def test_direct_binding_with_source_ref_closes(fixture, source):
    env = {**fixture[2], 'IMPORT_LIST': f'custom\t{source}\t\tsha:abc'}
    result = subprocess.run(['sh', '-c', close_script()], env=env, text=True, capture_output=True)
    assert result.returncode == 0, result.stderr
    assert 'Provenance binding: custom\n' in result.stdout
    assert data(fixture)['closed']
    assert len(data(fixture)['events']) == 8


@pytest.mark.parametrize('help_exit', ['0', '3'])
def test_no_provenance_binding_stops_close_before_writes(fixture, help_exit):
    env = {**fixture[2], 'HELP_BINDINGS': '', 'HELP_EXIT': help_exit}
    result = subprocess.run(['sh', '-c', close_script()], env=env, text=True, capture_output=True)
    assert result.returncode != 0
    assert 'No gc binding serves provenance: check gc import list and the Gas City pack pin.' in result.stderr
    assert data(fixture) == dict(events=[], metadata={}, calls=[], closed=False)
    assert not Path(fixture[2]['FIXTURE_STATE'] + '.detached').exists()


@pytest.mark.parametrize('imports', [
    'stale\t/packs/gascity\t\told',
    '(transitive)\thttps://github.com/owner/packs//gascity\t\tsha:abc',
    'roles\t/packs/gascity/roles\t\tlocal',
    '',
])
def test_nested_gc_binding_closes_when_direct_binding_is_unavailable(fixture, imports):
    env = {**fixture[2], 'IMPORT_LIST': imports, 'HELP_BINDINGS': 'gc'}
    result = subprocess.run(['sh', '-c', close_script()], env=env, text=True, capture_output=True)
    assert result.returncode == 0, result.stderr
    assert data(fixture)['closed']
    assert len(data(fixture)['events']) == 8


@pytest.mark.parametrize('command', ['record', 'summary'])
def test_abbreviated_id_is_rejected_before_trail_access_or_mutation(fixture, command):
    args = ['--outcome', 'no-op'] if command == 'record' else []
    result = run(fixture, command, 'fixture', *args)
    assert result.returncode != 0
    assert 'expected exact bead id' in result.stderr
    assert data(fixture) == dict(events=[], metadata={}, closed=False,
                                calls=[['b' + 'd', 'show', 'fixture', '--json']])


@pytest.mark.parametrize('resolved', ['null', '{}', '[]', '[null]',
                                     '[{"id":"fixture-1"},{"id":"fixture-2"}]'])
def test_invalid_id_resolution_is_rejected_before_writes(fixture, resolved):
    fixture[2]['RESOLVED_JSON'] = resolved
    result = record(fixture)
    assert result.returncode != 0
    assert 'expected exact bead id' in result.stderr
    assert data(fixture) == dict(events=[], metadata={}, closed=False,
                                calls=[['b' + 'd', 'show', 'fixture-1', '--json']])


@pytest.mark.parametrize('command', ['show', 'log'])
@pytest.mark.parametrize('stream', ['stdout', 'stderr'])
def test_read_failure_preserves_diagnostic_without_writes(fixture, command, stream):
    fixture[2].update(FAIL_READ=command, DIAGNOSTIC_STREAM=stream)
    result = record(fixture)
    assert result.returncode != 0
    assert 'fixture storage unavailable' in result.stderr
    assert not data(fixture)['events']
    assert not data(fixture)['metadata']
    assert not data(fixture)['closed']


def test_explicit_gc_binary_handles_every_subcommand(fixture):
    default = Path(fixture[2]['GC_BIN'])
    selected = default.with_name('selected-gc')
    default.rename(selected)
    default.write_text('#!/bin/sh\nexit 99\n')
    default.chmod(0o755)
    fixture[2]['GC_BIN'] = str(selected)
    assert record(fixture).returncode == 0
    assert run(fixture, 'summary', 'fixture-1').stdout.strip() == f'PR 123 at {SHA}, gate CLEAN, read CLEAN'
    assert {c[1] for c in data(fixture)['calls']} == {'show', 'provenance', 'update'}


def test_gc_binary_defaults_to_path(fixture):
    fixture[2].pop('GC_BIN')
    assert record(fixture).returncode == 0
    assert run(fixture, 'summary', 'fixture-1').stdout.strip() == f'PR 123 at {SHA}, gate CLEAN, read CLEAN'


def test_empty_review_array_file_records_no_review_facts(fixture):
    fixture[1].write_text('[]')
    assert record(fixture).returncode == 0
    assert len(data(fixture)['events']) == 4
    assert run(fixture, 'summary', 'fixture-1').stdout.strip() == f'PR 123 at {SHA}, gate unknown, read unknown'


def test_literal_review_array_is_not_a_file_and_cannot_write(fixture):
    assert record(fixture, '--reviews', '[]').returncode != 0
    assert data(fixture)['calls'] == []


def test_new_commit_without_pr_clears_old_compatibility_pr(fixture):
    assert record(fixture).returncode == 0
    assert run(fixture, 'record', 'fixture-1', '--outcome', 'shipped', '--commit', OLD_SHA).returncode == 0
    assert data(fixture)['metadata'] == {'gc.work_outcome': 'shipped', 'gc.work_commit': OLD_SHA}
    assert run(fixture, 'summary', 'fixture-1').stdout.strip() == f'PR unknown at {OLD_SHA}, gate unknown, read unknown'


def test_blocked_without_commit_clears_old_compatibility_facts(fixture):
    assert record(fixture).returncode == 0
    assert run(fixture, 'record', 'fixture-1', '--outcome', 'blocked').returncode == 0
    assert data(fixture)['metadata'] == {'gc.work_outcome': 'blocked'}
    assert run(fixture, 'summary', 'fixture-1').stdout.strip() == 'blocked; PR unknown at unknown, gate unknown, read unknown'
    # Unsetting already absent keys must also succeed on an immediate retry.
    assert run(fixture, 'record', 'fixture-1', '--outcome', 'blocked').returncode == 0


def test_retry_is_idempotent_and_changed_verdict_is_preserved(fixture):
    assert record(fixture).returncode == 0
    assert record(fixture).returncode == 0
    assert len(data(fixture)['events']) == 8
    reviews = json.loads(fixture[1].read_text())
    reviews[-1].update(verdict='CHANGES_REQUIRED', round=2, ref='/evidence/read-2')
    fixture[1].write_text(json.dumps(reviews))
    assert record(fixture).returncode == 0
    assert len(data(fixture)['events']) == 9
    assert run(fixture, 'summary', 'fixture-1').stdout.strip().endswith('read CHANGES_REQUIRED')


@pytest.mark.parametrize('fact', ['commit', 'review', 'outcome'])
@pytest.mark.parametrize('reported_inserted', ['0', '1'])
def test_unretained_provenance_blocks_metadata_and_close(fixture, fact, reported_inserted):
    env = {**fixture[2], 'DROP_FACT': fact,
           'REPORT_DROPPED_AS_INSERTED': reported_inserted}
    result = subprocess.run(['sh', '-c', close_script()], env=env, text=True, capture_output=True)
    assert result.returncode != 0
    assert 'store did not retain provenance for fixture-1' in result.stderr
    assert 'Beads 1.3.1 keeps provenance only for rows of the issues table' in result.stderr
    assert 'close such work by its workflow-control contract or promote it first' in result.stderr
    assert not data(fixture)['metadata']
    assert not data(fixture)['closed']
    assert not Path(fixture[2]['FIXTURE_STATE'] + '.detached').exists()


def test_readback_verifies_earlier_facts_not_only_the_outcome(fixture):
    fixture[2]['HIDE_FACT'] = 'commit'
    result = record(fixture)
    assert result.returncode != 0
    assert 'store did not retain provenance for fixture-1' in result.stderr
    assert len(data(fixture)['events']) == 8  # all writes claimed success
    assert not data(fixture)['metadata']


def test_duplicate_acknowledgements_require_retained_prior_ids(fixture):
    fixture[2]['FAIL_FACT'] = 'metadata'
    assert record(fixture).returncode != 0
    before = data(fixture)['events']
    assert len(before) == 8
    assert not data(fixture)['metadata']
    del fixture[2]['FAIL_FACT']
    result = record(fixture)  # every append now reports inserted=false
    assert result.returncode == 0, result.stderr
    assert data(fixture)['events'] == before
    assert data(fixture)['metadata']['gc.work_outcome'] == 'shipped'
    assert all('--json' in c for c in data(fixture)['calls']
               if c[:3] == ['b' + 'd', 'provenance', 'record'])


def test_identical_review_inputs_are_idempotent_within_one_run(fixture):
    reviews = json.loads(fixture[1].read_text())
    fixture[1].write_text(json.dumps(reviews + [reviews[-1]]))
    result = record(fixture)
    assert result.returncode == 0, result.stderr
    assert len(data(fixture)['events']) == 8


def test_previous_head_reviews_are_not_clean_for_new_head(fixture):
    assert record(fixture).returncode == 0
    assert run(fixture, 'record', 'fixture-1', '--outcome', 'shipped', '--commit', OLD_SHA, '--pr', PR).returncode == 0
    assert run(fixture, 'summary', 'fixture-1').stdout.strip() == f'PR 123 at {OLD_SHA}, gate unknown, read unknown'


@pytest.mark.parametrize('fail', ['review', 'outcome'])
def test_record_failure_prevents_close_and_can_be_retried(fixture, fail):
    env = {**fixture[2], 'FAIL_FACT': fail}
    result = subprocess.run(['sh', '-c', close_script()], env=env, text=True, capture_output=True)
    assert result.returncode != 0
    assert not data(fixture)['closed']
    assert not data(fixture)['metadata']
    assert not Path(fixture[2]['FIXTURE_STATE'] + '.detached').exists()
    assert record(fixture).returncode == 0
    assert len(data(fixture)['events']) == 8


@pytest.mark.parametrize('extra', [('--commit', 'abc'), ('--pr', '123'), ('--evidence-dir', 'relative')])
def test_invalid_input_causes_no_partial_writes(fixture, extra):
    assert record(fixture, *extra).returncode != 0
    assert data(fixture)['calls'] == []


def test_invalid_late_review_causes_no_writes(fixture):
    fixture[1].write_text('[{"stage":"gate","sha":"short"}]')
    assert record(fixture).returncode != 0
    assert data(fixture)['calls'] == []


@pytest.mark.parametrize('bead', ['', '-x', 'fixture-1 fixture-2'])
def test_requires_one_explicit_id(fixture, bead):
    assert run(fixture, 'record', bead, '--outcome', 'no-op').returncode != 0
    assert data(fixture)['calls'] == []


def test_legacy_and_noop_do_not_invent_facts(fixture):
    assert run(fixture, 'summary', 'fixture-1').stdout.strip() == 'PR unknown at unknown, gate unknown, read unknown'
    assert run(fixture, 'record', 'fixture-1', '--outcome', 'no-op').returncode == 0
    assert data(fixture)['metadata'] == {'gc.work_outcome': 'no-op'}
    assert len(data(fixture)['events']) == 1
    assert run(fixture, 'summary', 'fixture-1').stdout.startswith('no-op; PR unknown')


@pytest.fixture
def artifact(fixture, tmp_path):
    # Use real Git discovery for the artifact and the existing fake bd for the bead.
    fixture[2]['PATH'] = os.environ['PATH']
    path = tmp_path / 'out.txt'
    content = b'report\x00\xff\n'
    path.write_bytes(content)
    return path, hashlib.sha256(content).hexdigest()


def test_artifact_records_verified_bytes_and_reviewed_sha(fixture, artifact):
    path, digest = artifact
    fixture[1].write_text(json.dumps([
        dict(stage='read', verdict='PASS', sha=SHA, ref='/evidence/read-1')
    ]))
    args = ('record', 'fixture-1', '--outcome', 'shipped', '--artifact', str(path),
            '--sha256', digest, '--pr', PR, '--reviews', str(fixture[1]))
    for _ in range(2):
        result = run(fixture, *args)
        assert result.returncode == 0, result.stderr
    state = data(fixture)
    assert state['metadata'] == {'gc.work_outcome': 'shipped', 'gc.work_commit': str(path), 'gc.pr': PR}
    facts = [json.loads(e['payload']) for e in state['events']]
    assert [p['fact'] for p in facts] == ['artifact', 'pr', 'review', 'outcome']
    assert facts[0]['path'] == facts[-1]['path'] == str(path)
    assert facts[0]['sha256'] == facts[-1]['sha256'] == digest
    line = run(fixture, 'summary', 'fixture-1').stdout.strip()
    assert str(path) in line and digest[:12] in line
    assert f'PR 123 at {SHA} reviewed, gate unknown, read PASS' in line


@pytest.mark.parametrize('case, diagnostic', [
    ('wrong-hash', 'checksum mismatch'), ('upper-hash', '64 lowercase'),
    ('missing', 'does not exist'), ('relative', 'not absolute'), ('directory', 'not a regular file'),
])
def test_artifact_refusals_write_nothing(fixture, artifact, case, diagnostic):
    path, digest = artifact
    if case == 'missing':
        path = path.with_suffix('.missing')
    elif case == 'directory':
        path = path.parent
    elif case == 'relative':
        path = Path('relative.txt')
    elif case == 'wrong-hash':
        digest = '0' * 64
    else:
        digest = digest.upper()
    result = run(fixture, 'record', 'fixture-1', '--outcome', 'shipped',
                 '--artifact', str(path), '--sha256', digest)
    assert result.returncode != 0
    assert len(result.stderr.splitlines()) == 1
    assert str(path) in result.stderr and diagnostic in result.stderr
    assert data(fixture)['calls'] == []


def test_artifact_repository_requires_ignored_file(fixture, artifact, tmp_path):
    path, digest = artifact
    subprocess.run(['git', 'init', '-q', str(tmp_path)], check=True)
    args = ('record', 'fixture-1', '--outcome', 'shipped', '--artifact', str(path), '--sha256', digest)
    result = run(fixture, *args)
    assert result.returncode and 'commit it and use --commit' in result.stderr
    assert data(fixture)['calls'] == []
    (tmp_path / '.gitignore').write_text('/out.txt\n')
    result = run(fixture, *args)
    assert result.returncode == 0, result.stderr
    before = data(fixture)
    subprocess.run(['git', '-C', str(tmp_path), 'add', '-f', '--', path.name], check=True)
    result = run(fixture, *args)
    assert result.returncode and 'commit it and use --commit' in result.stderr
    assert data(fixture) == before


@pytest.mark.parametrize('suffix', ['/', '/.'])
def test_artifact_stored_path_must_open_as_supplied(fixture, artifact, suffix):
    path, digest = artifact
    raw_path = str(path) + suffix
    result = run(fixture, 'record', 'fixture-1', '--outcome', 'shipped',
                 '--artifact', raw_path, '--sha256', digest)
    assert result.returncode and raw_path in result.stderr and 'does not exist' in result.stderr
    assert data(fixture)['calls'] == []


def test_artifact_symlink_to_repository_file_requires_commit(fixture, artifact, tmp_path):
    path, digest = artifact
    repo = tmp_path / 'repo'
    subprocess.run(['git', 'init', '-q', str(repo)], check=True)
    target = path.rename(repo / 'out.txt')
    path.symlink_to(target)
    result = run(fixture, 'record', 'fixture-1', '--outcome', 'shipped', '--artifact', str(path),
                 '--sha256', digest)
    assert result.returncode and 'commit it and use --commit' in result.stderr
    assert str(path) in result.stderr
    assert data(fixture)['calls'] == []


@pytest.mark.parametrize('outcome, extra', [
    ('shipped', ['--artifact', '/out']), ('shipped', ['--sha256', '0' * 64]),
    ('shipped', ['--artifact', '/out', '--sha256', '0' * 64, '--commit', SHA]),
    ('ran', ['--commit', SHA]), ('ran', ['--artifact', '/out']),
    ('staged', ['--sha256', '0' * 64]), ('shipped', ['--commit', 'a' * 64]),
    ('no-op', ['--artifact', '/out', '--sha256', '0' * 64]),
])
def test_invalid_deliverable_combinations(fixture, outcome, extra):
    assert run(fixture, 'record', 'fixture-1', '--outcome', outcome, *extra).returncode != 0
    assert data(fixture)['calls'] == []


def test_shipped_code_still_requires_commit(fixture):
    result = run(fixture, 'record', 'fixture-1', '--outcome', 'shipped')
    assert result.returncode and 'shipped code requires --commit' in result.stderr
    assert data(fixture)['calls'] == []


def test_noop_reviews_report_latest_round_at_reviewed_sha(fixture):
    reviews = [
        dict(stage='gate', round=2, verdict='PASS', sha=SHA, ref='/evidence/gate-2'),
        dict(stage='gate', round=1, verdict='BLOCK', sha=SHA, ref='/evidence/gate-1'),
        dict(stage='read', verdict='PASS', sha=SHA, ref='/evidence/read-1'),
    ]
    fixture[1].write_text(json.dumps(reviews))
    args = ('record', 'fixture-1', '--outcome', 'no-op', '--pr', PR, '--reviews', str(fixture[1]))
    assert run(fixture, *args).returncode == 0
    assert run(fixture, 'summary', 'fixture-1').stdout.strip() == (
        f'no-op; PR 123 at {SHA} reviewed, gate PASS, read PASS')
    reviews[-1].update(sha=OLD_SHA, ref='/evidence/read-other')
    fixture[1].write_text(json.dumps(reviews))
    assert run(fixture, *args).returncode == 0
    assert 'at conflicting' in run(fixture, 'summary', 'fixture-1').stdout


def test_ran_and_fork_outcome_vocabulary(fixture):
    # Pinned vocabulary from the fork's internal/workrecord.ValidOutcome.
    # And staged and waits, the words more: recorded and left open, never closing words.
    assert set(module.OUTCOMES) == {'shipped', 'ran', 'no-op', 'blocked', 'abandoned', 'staged', 'waits'}
    result = run(fixture, 'record', 'fixture-1', '--outcome', 'ran', '--evidence-dir', '/evidence')
    assert result.returncode == 0, result.stderr
    assert data(fixture)['metadata'] == {'gc.work_outcome': 'ran'}
    result = run(fixture, 'record', 'fixture-1', '--outcome', 'investigated')
    assert result.returncode == 2 and 'invalid choice' in result.stderr


def outcome_events(fixture):
    return [e for e in data(fixture)['events'] if json.loads(e['payload'])['fact'] == 'outcome']


def changes_bead_state(call):
    # The fake accepts only metadata on an update; a close or a status,
    # assignee or claim flag would change the bead itself.
    return call[1:2] == ['close'] or any(flag in call for flag in (
        '--status', '-s', '--assignee', '-a', '--claim'))


def test_staged_records_a_held_open_outcome_and_closes_nothing(fixture):
    # staged is finished work handed back open: one typed outcome, the
    # compatibility key, exit 0, and no write that closes or moves the bead.
    result = run(fixture, 'record', 'fixture-1', '--outcome', 'staged')
    assert result.returncode == 0, result.stderr
    outcomes = outcome_events(fixture)
    assert len(outcomes) == 1 and len(data(fixture)['events']) == 1
    assert outcomes[0]['ref'] == 'worker-close:staged'
    assert json.loads(outcomes[0]['payload'])['outcome'] == 'staged'
    assert data(fixture)['metadata'] == {'gc.work_outcome': 'staged'}
    assert not data(fixture)['closed']
    assert not any(changes_bead_state(call) for call in data(fixture)['calls'])
    assert run(fixture, 'summary', 'fixture-1').stdout.strip() == (
        'staged; PR unknown at unknown, gate unknown, read unknown')


def test_staged_takes_commit_pr_reviews_and_evidence_like_blocked(fixture):
    result = run(fixture, 'record', 'fixture-1', '--outcome', 'staged', '--commit', SHA,
                 '--pr', PR, '--reviews', str(fixture[1]), '--evidence-dir', '/evidence')
    assert result.returncode == 0, result.stderr
    facts = [json.loads(e['payload'])['fact'] for e in data(fixture)['events']]
    assert facts == ['commit', 'pr', 'review', 'review', 'review', 'review', 'evidence', 'outcome']
    assert data(fixture)['metadata'] == {'gc.work_outcome': 'staged', 'gc.work_commit': SHA, 'gc.pr': PR}
    assert not data(fixture)['closed']
    assert not any(changes_bead_state(call) for call in data(fixture)['calls'])
    assert run(fixture, 'summary', 'fixture-1').stdout.strip() == (
        f'staged; PR 123 at {SHA}, gate CLEAN, read CLEAN')


@pytest.mark.parametrize('outcome', ['staged', 'ran'])
def test_verified_work_artifact(fixture, artifact, outcome):
    path, digest = artifact
    if outcome == 'staged':
        # Keep the fixture's fake store and executables outside the sealed folder.
        folder = path.parent / 'stage'
        folder.mkdir()
        path = path.rename(folder / path.name)
        manifest = path.with_name('SHA256SUMS')
        manifest.write_text(f'{digest}  {path.name}\n')
        path, digest = manifest, hashlib.sha256(manifest.read_bytes()).hexdigest()
    args = ('record', 'fixture-1', '--outcome', outcome, '--artifact', str(path), '--sha256', digest)
    for _ in range(2):
        result = run(fixture, *args)
        assert result.returncode == 0, result.stderr
    state = data(fixture)
    assert state['metadata'] == {'gc.work_outcome': outcome, 'gc.work_commit': str(path)}
    assert not any(changes_bead_state(call) for call in state['calls'])
    assert [event['ref'] for event in state['events']] == [digest, 'worker-close:' + outcome]
    facts = [json.loads(event['payload']) for event in state['events']]
    assert [p['fact'] for p in facts] == ['artifact', 'outcome']
    assert all(p['path'] == str(path) and p['sha256'] == digest and 'sha' not in p for p in facts)
    assert run(fixture, 'summary', 'fixture-1').stdout.strip() == (
        f'{outcome} {path} ({digest[:12]}); PR unknown at unknown, gate unknown, read unknown')


@pytest.mark.parametrize('outcome', ['shipped', 'staged', 'ran'])
@pytest.mark.parametrize('case', [
    'changed', 'missing', 'empty', 'malformed', 'parent', 'absolute', 'escaping-link',
    'duplicate', 'directory', 'link-loop', 'uppercase', 'self', 'honest',
])
def test_sha256sums_checks_each_file_before_writes(fixture, artifact, outcome, case):
    outside, digest = artifact
    folder = outside.parent / 'folder'
    nested = folder / 'sub'
    nested.mkdir(parents=True)
    first = folder / 'first'
    first.write_bytes(b'first')
    first_line = f'{hashlib.sha256(first.read_bytes()).hexdigest()}  first\n'
    path = nested / 'second file'
    path.write_bytes(outside.read_bytes())
    name = 'sub/second file'
    if case == 'parent':
        name = 'sub/../sub/second file'
    elif case == 'absolute':
        name = str(path)
    elif case == 'escaping-link':
        (folder / 'link').symlink_to(outside)
        name = 'link'
    elif case == 'directory':
        name = 'sub'
    elif case == 'link-loop':
        (folder / 'link').symlink_to('link')
        name = 'link'
    second_line = {
        'duplicate': first_line,
        'malformed': 'not sums\n',
        'uppercase': f'{digest.upper()}  {name}\n',
        'self': f'{digest}  ./SHA256SUMS\n',
    }.get(case, f'{digest} *{name}\n')
    manifest = folder / 'SHA256SUMS'
    manifest.write_text('' if case == 'empty' else first_line + second_line)
    seal = hashlib.sha256(manifest.read_bytes()).hexdigest()
    if case == 'changed':
        path.write_bytes(b'changed')
    elif case == 'missing':
        path.unlink()
    fixture[1].write_text(json.dumps([
        dict(stage='read', verdict='CLEAN', sha=seal, ref='/evidence/read')]))
    args = ('record', 'fixture-1', '--outcome', outcome, '--artifact', str(manifest),
            '--reviews', str(fixture[1]), '--sha256')
    if case == 'honest':
        wrong = run(fixture, *args, '0' * 64)
        assert wrong.returncode and 'checksum mismatch' in wrong.stderr
        assert data(fixture)['calls'] == []
    result = run(fixture, *args, seal)
    if case != 'honest':
        assert result.returncode != 0
        assert f"SHA256SUMS line {1 if case == 'empty' else 2}" in result.stderr
        if case == 'self':
            assert 'the sums file must not list itself' in result.stderr
        assert data(fixture)['calls'] == []
        return
    assert result.returncode == 0, result.stderr
    path.write_bytes(b'changed after recording')
    assert run(fixture, 'summary', 'fixture-1').stdout.strip() == (
        f'{outcome} {manifest} ({seal[:12]}); PR unknown at {seal} reviewed, gate unknown, read CLEAN')


@pytest.mark.parametrize('outcome', ['shipped', 'staged', 'ran'])
@pytest.mark.parametrize('extra', ['file', 'link', 'dangling', 'directory-link'])
def test_unlisted_manifest_entry_prevents_store_access(fixture, artifact, outcome, extra):
    outside, digest = artifact
    folder = outside.parent / 'stage'
    nested = folder / 'sub'
    nested.mkdir(parents=True)
    (folder / 'listed').write_bytes(outside.read_bytes())
    manifest = folder / 'SHA256SUMS'
    manifest.write_text(f'{digest}  listed\n')
    added = nested / '.added'
    if extra == 'file':
        added.write_bytes(b'new')
    else:
        added.symlink_to({'link': '../listed', 'dangling': 'missing', 'directory-link': '..'}[extra])
    result = run(fixture, 'record', 'fixture-1', '--outcome', outcome, '--artifact', str(manifest),
                 '--sha256', hashlib.sha256(manifest.read_bytes()).hexdigest())
    assert result.returncode and "unlisted path 'sub/.added'" in result.stderr
    assert data(fixture)['calls'] == []


def test_manifest_refuses_a_named_pipe_before_opening_it(tmp_path, monkeypatch):
    manifest = tmp_path / 'SHA256SUMS'
    os.mkfifo(tmp_path / 'pipe')
    manifest.write_text('0' * 64 + '  pipe\n')
    # A missing regular-file check must fail the test instead of hanging it.
    monkeypatch.setattr(module, 'file_sha256', lambda member: pytest.fail(f'opened {member}'))
    with pytest.raises(ValueError, match='not a regular file'):
        module.verified_manifest_sha256(manifest)


@pytest.mark.parametrize('name', ['latest', 'sha256sums', 'SHA256SUMS.txt'])
def test_manifest_name_after_resolving_links(fixture, artifact, name):
    outside, digest = artifact
    folder = outside.parent / 'stage'
    folder.mkdir()
    member = folder / 'file'
    member.write_bytes(outside.read_bytes())
    manifest = folder / ('SHA256SUMS' if name == 'latest' else name)
    manifest.write_text(f'{digest}  file\n')
    submitted = manifest
    if name == 'latest':
        submitted = outside.parent / name
        submitted.symlink_to(manifest)
    args = ('record', 'fixture-1', '--outcome', 'staged', '--artifact', str(submitted),
            '--sha256', hashlib.sha256(manifest.read_bytes()).hexdigest())
    member.write_bytes(b'changed')
    if name != 'SHA256SUMS.txt':
        result = run(fixture, *args)
        assert result.returncode and "'file': checksum mismatch" in result.stderr
        assert data(fixture)['calls'] == []
        member.write_bytes(outside.read_bytes())
    result = run(fixture, *args)
    assert result.returncode == 0, result.stderr
    assert data(fixture)['metadata']['gc.work_commit'] == str(submitted)


SUMS_COMMAND = r'find . ! -path ./SHA256SUMS \( -type f -o -type l \) -exec shasum -a 256 {} + > SHA256SUMS'
# One unbroken run of words down to the command: only the Markdown marks may differ.
SEALED_FOLDER_RULE = (
    'SHA256SUMS must not list itself and must name files relative to its own folder. '
    'A sealed folder holds the sealed files and nothing else. A note written after the '
    'seal, such as STATE, READY or a list of reviews, lies beside the folder, not in it. '
    'When the recorder refuses an older folder for such a note, move the note beside the '
    'folder and run the recorder again with the unchanged SHA256SUMS and the same digest; '
    'do not write the sums again. An unlisted file that belongs to the work is not moved '
    'out: the work is unfinished until a new seal names it, and a new seal needs its own '
    'review. When the work was sealed before, make the new seal in a fresh folder, or first '
    'keep a copy of the old SHA256SUMS under a new name beside the folder: the command writes '
    f'over the old file. Only to make a new seal, run this command inside the folder. {SUMS_COMMAND}')


def visible_words(text):
    # Only a line that is nothing but a shell fence goes: help and prompt are read as plain text,
    # so a word in backticks, or behind any other fence, is a word that somebody reads.
    without_fences = re.sub(r'(?m)^ {0,3}```[ \t]*(?:sh|bash)?[ \t]*$', '', text)
    return ' '.join(without_fences.replace('`', '').split())


@pytest.mark.parametrize('word', ['not', '`not`', '```not```', '``` not ```', '\n```not\n', '\n```not```\n'])
def test_sealed_folder_rule_sees_every_visible_word(word):
    text = (PACK / 'README.md').read_text(encoding='utf-8')
    changed = text.replace('must name files relative', f'must {word} name files relative')
    assert changed != text and SEALED_FOLDER_RULE in visible_words(text)
    assert SEALED_FOLDER_RULE not in visible_words(changed)


@pytest.mark.parametrize('fence', ['```', '``` sh', '```sh ', '  ```sh', '```bash'])
def test_sealed_folder_rule_ignores_how_the_fence_is_written(fence):
    text = (PACK / 'README.md').read_text(encoding='utf-8')
    changed = text.replace(f'```sh\n{SUMS_COMMAND}\n```\n', f'{fence}\n{SUMS_COMMAND}\n```\n')
    assert changed != text
    assert SEALED_FOLDER_RULE in visible_words(changed)


def test_documented_sums_command_records_nested_files(fixture, artifact):
    for doc in (HELP, PACK / 'README.md', PACK / 'template-fragments/gc-role-worker.template.md'):
        text = doc.read_text(encoding='utf-8')
        assert SUMS_COMMAND in text
        assert ('rejects any unlisted regular file or link in the folder tree except the manifest itself.'
                in ' '.join(text.split()))
        assert SEALED_FOLDER_RULE in visible_words(text), doc
    folder = artifact[0].parent / 'stage'
    (folder / 'sub').mkdir(parents=True)
    (folder / 'first').write_bytes(b'first')
    (folder / 'sub/second file').write_bytes(b'second')
    manifest = folder / 'SHA256SUMS'
    subprocess.run(['sh', '-c', SUMS_COMMAND], cwd=folder, check=True)
    assert {line[66:] for line in manifest.read_text().splitlines()} == {'./first', './sub/second file'}
    result = run(fixture, 'record', 'fixture-1', '--outcome', 'staged', '--artifact', str(manifest),
                 '--sha256', hashlib.sha256(manifest.read_bytes()).hexdigest())
    assert result.returncode == 0, result.stderr


def test_manifest_comments_blank_lines_and_crlf_count_toward_the_seal(tmp_path):
    manifest = tmp_path / 'SHA256SUMS'
    manifest.write_bytes(b'# note\r\n\r\n')
    with pytest.raises(ValueError, match='empty manifest'):
        module.verified_manifest_sha256(manifest)
    (tmp_path / 'file').write_bytes(b'data')
    content = manifest.read_bytes() + f'{hashlib.sha256(b"data").hexdigest()}  file\r\n'.encode()
    manifest.write_bytes(content)
    assert module.verified_manifest_sha256(manifest) == hashlib.sha256(content).hexdigest()


@pytest.mark.parametrize('outcome', ['staged', 'ran'])
def test_work_artifact_rejects_wrong_digest_or_commit_before_writes(fixture, artifact, outcome):
    path, digest = artifact
    args = ('record', 'fixture-1', '--outcome', outcome, '--artifact', str(path), '--sha256')
    result = run(fixture, *args, '0' * 64)
    assert result.returncode and 'checksum mismatch' in result.stderr
    assert run(fixture, *args, digest, '--commit', SHA).returncode != 0
    assert data(fixture)['calls'] == []


def test_sha256_review_of_staged_folder_without_commit(fixture):
    digest = 'ab' * 32
    reviews = [dict(stage='read', round=1, verdict='BLOCK', sha=digest, ref='/evidence/read-1'),
               dict(stage='read', round=2, verdict='PASS', sha=digest, ref='/evidence/read-2')]
    fixture[1].write_text(json.dumps(reviews))
    result = run(fixture, 'record', 'fixture-1', '--outcome', 'ran', '--reviews', str(fixture[1]))
    assert result.returncode == 0, result.stderr
    assert data(fixture)['metadata'] == {'gc.work_outcome': 'ran'}
    assert run(fixture, 'summary', 'fixture-1').stdout.strip() == (
        f'ran; PR unknown at {digest} reviewed, gate unknown, read PASS (reported)')


@pytest.mark.parametrize('matching_seal', [False, True])
def test_sealed_review_cannot_hide_shipped_git_block(fixture, artifact, matching_seal):
    path, digest = artifact
    args = ('record', 'fixture-1', '--outcome', 'shipped', '--artifact', str(path),
            '--sha256', digest, '--reviews', str(fixture[1]))
    fixture[1].write_text(json.dumps([
        dict(stage='gate', verdict='BLOCK', sha=SHA, ref='/evidence/gate')]))
    assert run(fixture, *args).returncode == 0
    blocked = f'at {SHA} reviewed, gate BLOCK, read unknown'
    assert run(fixture, 'summary', 'fixture-1').stdout.strip().endswith(blocked)

    fixture[1].write_text(json.dumps([
        dict(stage='read', verdict='CLEAN', sha=digest if matching_seal else '0' * 64,
             ref='/evidence/read')]))
    assert run(fixture, *args).returncode == 0
    expected = blocked
    if matching_seal:
        expected += f'; at {digest} reviewed, gate unknown, read CLEAN'
    assert run(fixture, 'summary', 'fixture-1').stdout.strip().endswith(expected)


@pytest.mark.parametrize('sequence', ['both-clean', 'sealed-block', 'later-clean'])
def test_shipped_verdicts_by_revision(fixture, artifact, sequence):
    path, digest = artifact
    args = ('record', 'fixture-1', '--outcome', 'shipped', '--artifact', str(path),
            '--sha256', digest, '--pr', PR, '--reviews', str(fixture[1]))
    if sequence == 'sealed-block':
        rows = [('gate', digest, 1, 'BLOCK'), ('read', SHA, 1, 'CLEAN')]
        expected = (f'at {SHA} reviewed, gate unknown, read CLEAN; '
                    f'at {digest} reviewed, gate BLOCK, read unknown')
    else:
        rows = [('gate', SHA, 1, 'CLEAN')]
        if sequence == 'later-clean':
            rows = [('gate', SHA, 1, 'BLOCK'), ('gate', SHA, 2, 'CLEAN')]
        rows.append(('read', digest, 1, 'CLEAN'))
        expected = (f'at {SHA} reviewed, gate CLEAN, read unknown; '
                    f'at {digest} reviewed, gate unknown, read CLEAN')
    for stage, revision, number, verdict in rows:
        fixture[1].write_text(json.dumps([
            dict(stage=stage, sha=revision, round=number, verdict=verdict, ref=f'/evidence/{stage}-{number}')]))
        result = run(fixture, *args)
        assert result.returncode == 0, result.stderr
    assert run(fixture, 'summary', 'fixture-1').stdout.strip().endswith(f'PR 123 {expected}')


@pytest.mark.parametrize('outcome', ['staged', 'ran'])
def test_git_reviews_alone_do_not_review_staged_or_ran_artifacts(fixture, artifact, outcome):
    path, digest = artifact
    fixture[1].write_text(json.dumps([
        dict(stage='gate', verdict='CLEAN', sha=SHA, ref='/evidence/gate'),
        dict(stage='read', verdict='BLOCK', sha=SHA, ref='/evidence/read')]))
    result = run(fixture, 'record', 'fixture-1', '--outcome', outcome, '--artifact', str(path),
                 '--sha256', digest, '--reviews', str(fixture[1]))
    assert result.returncode == 0, result.stderr
    assert run(fixture, 'summary', 'fixture-1').stdout.strip().endswith(
        'at unknown, gate unknown, read unknown')


def test_sealed_review_follows_only_matching_artifact(fixture, artifact):
    path, digest = artifact
    args = ('record', 'fixture-1', '--outcome', 'staged', '--artifact', str(path), '--sha256')
    fixture[1].write_text(json.dumps([
        dict(stage='gate', verdict='CLEAN', sha=SHA, ref='/evidence/commit'),
        dict(stage='read', verdict='PASS', sha=digest, ref='/evidence/read-1')]))
    result = run(fixture, *args, digest, '--reviews', str(fixture[1]))
    assert result.returncode == 0, result.stderr
    assert run(fixture, 'summary', 'fixture-1').stdout.strip().endswith(
        f'at {digest} reviewed, gate unknown, read PASS')

    path.write_bytes(b'changed')
    new_digest = hashlib.sha256(path.read_bytes()).hexdigest()
    assert run(fixture, *args, new_digest).returncode == 0
    assert run(fixture, 'summary', 'fixture-1').stdout.strip().endswith(
        'at unknown, gate unknown, read unknown')


@pytest.mark.parametrize('sha', ['b' * 63, 'c' * 65, 'D' * 64, 'x' * 64])
def test_invalid_review_digest_cannot_write(fixture, sha):
    fixture[1].write_text(json.dumps([dict(stage='gate', verdict='PASS', sha=sha, ref='/gate')]))
    assert record(fixture).returncode != 0
    assert data(fixture)['calls'] == []


def test_same_staged_record_sent_twice_writes_once(fixture):
    args = ('record', 'fixture-1', '--outcome', 'staged', '--pr', PR, '--evidence-dir', '/evidence')
    assert run(fixture, *args).returncode == 0
    before = data(fixture)
    assert len(before['events']) == 3
    result = run(fixture, *args)
    assert result.returncode == 0, result.stderr
    after = data(fixture)
    assert after['events'] == before['events']
    assert after['metadata'] == before['metadata'] == {'gc.work_outcome': 'staged', 'gc.pr': PR}


def test_shipped_after_staged_links_back_to_it(fixture):
    # The road on: the recipient accepts the staged work, and a later shipped
    # record on the same bead names the staged outcome as its predecessor.
    staged = ('record', 'fixture-1', '--outcome', 'staged', '--commit', SHA, '--pr', PR)
    assert run(fixture, *staged).returncode == 0
    first, = outcome_events(fixture)
    assert json.loads(first['payload'])['previous'] == ''
    assert record(fixture).returncode == 0
    staged_outcome, shipped_outcome = outcome_events(fixture)
    assert staged_outcome == first
    shipped = json.loads(shipped_outcome['payload'])
    assert shipped['outcome'] == 'shipped'
    assert shipped['previous'] == first['id']
    assert data(fixture)['metadata'] == {'gc.work_outcome': 'shipped', 'gc.work_commit': SHA, 'gc.pr': PR}
    assert run(fixture, 'summary', 'fixture-1').stdout.strip() == f'PR 123 at {SHA}, gate CLEAN, read CLEAN'


@pytest.mark.parametrize('word', ['prepared', 'Staged', 'staged '])
def test_prepared_and_near_words_are_refused_before_any_write(fixture, word):
    result = run(fixture, 'record', 'fixture-1', '--outcome', word)
    assert result.returncode == 2 and 'invalid choice' in result.stderr
    assert data(fixture) == dict(events=[], metadata={}, calls=[], closed=False)
    # On a bead that already carries a staged record, the refusal still writes nothing.
    assert run(fixture, 'record', 'fixture-1', '--outcome', 'staged').returncode == 0
    before = data(fixture)
    result = run(fixture, 'record', 'fixture-1', '--outcome', word)
    assert result.returncode == 2 and 'invalid choice' in result.stderr
    assert data(fixture) == before


def test_noop_reviews_belong_to_the_named_pr(fixture):
    second_pr = PR.replace('/123', '/234')
    fixture[1].write_text(json.dumps([dict(stage='read', verdict='PASS', sha=SHA, ref='/evidence/read-1')]))
    args = ('record', 'fixture-1', '--outcome', 'no-op')
    assert run(fixture, *args, '--pr', PR, '--reviews', str(fixture[1])).returncode == 0
    assert run(fixture, *args, '--pr', second_pr).returncode == 0
    assert run(fixture, 'summary', 'fixture-1').stdout.strip() == (
        'no-op; PR 234 at unknown, gate unknown, read unknown')
    assert run(fixture, *args, '--pr', PR).returncode == 0
    assert run(fixture, 'summary', 'fixture-1').stdout.strip().endswith(f'{SHA} reviewed, gate unknown, read PASS')

    # New outcomes never borrow legacy reviews. Old outcomes still show historical
    # verdicts, with their unknown PR association made explicit.
    events = data(fixture)['events']
    for event in events:
        payload = json.loads(event['payload'])
        if payload['fact'] == 'review':
            del payload['pr']
            event['payload'] = json.dumps(payload)
    assert module.summary(events).endswith('at unknown, gate unknown, read unknown')
    first_record = events[:3]
    legacy_outcome = json.loads(first_record[-1]['payload'])
    first_record[-1]['payload'] = json.dumps(dict(legacy_outcome, sha=''))
    assert module.summary(first_record) == (
        f'no-op; PR 123; historical reviews (PR association unknown) at {SHA} reviewed, gate unknown, read PASS')


@pytest.mark.parametrize('first_pr', ['', PR])
def test_committed_review_pr_scope_survives_noop_transitions(fixture, first_pr):
    second_pr = PR.replace('/123', '/234')
    fixture[1].write_text(json.dumps([dict(stage='gate', verdict='PASS', sha=SHA, ref='/evidence/gate')]))
    args = ('record', 'fixture-1')
    assert run(fixture, *args, '--outcome', 'shipped', '--commit', SHA, '--pr', first_pr,
               '--reviews', str(fixture[1])).returncode == 0
    assert run(fixture, *args, '--outcome', 'no-op', '--pr', second_pr).returncode == 0
    unknown = 'no-op; PR 234 at unknown, gate unknown, read unknown'
    assert run(fixture, 'summary', 'fixture-1').stdout.strip() == unknown
    legacy = data(fixture)['events']
    for event in legacy:
        payload = json.loads(event['payload'])
        if payload['fact'] == 'review':
            del payload['pr']
            event['payload'] = json.dumps(payload)
    assert module.summary(legacy) == unknown
    assert run(fixture, *args, '--outcome', 'no-op', '--pr', first_pr).returncode == 0
    assert run(fixture, 'summary', 'fixture-1').stdout.strip().endswith(f'{SHA} reviewed, gate PASS, read unknown')


def test_partial_legacy_append_cannot_supply_a_new_pr_verdict(fixture):
    fixture[2]['FAIL_FACT'] = 'outcome'
    fixture[1].write_text(json.dumps([dict(stage='gate', verdict='PASS', sha=SHA, ref='/evidence/gate')]))
    result = run(fixture, 'record', 'fixture-1', '--outcome', 'shipped', '--commit', SHA,
                 '--reviews', str(fixture[1]))
    assert result.returncode != 0
    state = data(fixture)
    review = json.loads(state['events'][-1]['payload'])
    assert review.pop('pr') == ''
    state['events'][-1]['payload'] = json.dumps(review)
    fixture[0].write_text(json.dumps(state))
    del fixture[2]['FAIL_FACT']
    assert run(fixture, 'record', 'fixture-1', '--outcome', 'no-op', '--pr', PR).returncode == 0
    assert run(fixture, 'summary', 'fixture-1').stdout.strip() == (
        'no-op; PR 123 at unknown, gate unknown, read unknown')


def test_reader_ignores_other_producers_and_wrong_types(fixture):
    assert record(fixture).returncode == 0
    events = data(fixture)['events']
    for event in events:
        payload = json.loads(event['payload'])
        if payload['fact'] == 'review':
            event['kind'] = 'land'
    assert module.summary(events).endswith('gate unknown, read unknown')
    assert module.summary([{**e, 'source': 'ingest-backfill'} for e in events]) == 'PR unknown at unknown, gate unknown, read unknown'


def test_review_round_order_wins_when_recorded_together_or_replayed(fixture):
    fixture[1].write_text(json.dumps([
        dict(stage='gate', round=3, verdict='CLEAN', sha=SHA, ref='/evidence/gate-3'),
        dict(stage='gate', round=1, verdict='BLOCK', sha=SHA, ref='/evidence/gate-1'),
        dict(stage='gate', round=2, verdict='BLOCK', sha=SHA, ref='/evidence/gate-2'),
    ]))
    assert record(fixture).returncode == 0
    assert run(fixture, 'summary', 'fixture-1').stdout.strip().endswith('gate CLEAN, read unknown')
    fixture[1].write_text(json.dumps([
        dict(stage='gate', round=1, verdict='BLOCK', sha=SHA, ref='/evidence/late-old-round'),
    ]))
    assert record(fixture).returncode == 0
    assert run(fixture, 'summary', 'fixture-1').stdout.strip().endswith('gate CLEAN, read unknown')


@pytest.mark.parametrize('middle', ['blocked', 'new-head'])
def test_repeated_outcome_is_a_new_transition_but_immediate_retry_is_not(fixture, middle):
    assert record(fixture).returncode == 0
    args = ['--outcome', 'blocked'] if middle == 'blocked' else ['--outcome', 'shipped', '--commit', OLD_SHA, '--pr', PR]
    assert run(fixture, 'record', 'fixture-1', *args).returncode == 0
    assert record(fixture).returncode == 0
    assert run(fixture, 'summary', 'fixture-1').stdout.strip() == f'PR 123 at {SHA}, gate CLEAN, read CLEAN'
    outcomes = [e for e in data(fixture)['events'] if json.loads(e['payload'])['fact'] == 'outcome']
    assert len(outcomes) == 3
    assert json.loads(outcomes[-1]['payload'])['previous'] == outcomes[-2]['id']
    count = len(data(fixture)['events'])
    assert record(fixture).returncode == 0
    assert len(data(fixture)['events']) == count


def test_metadata_failure_after_outcome_append_is_retryable(fixture):
    result = subprocess.run(['sh', '-c', close_script()], env={**fixture[2], 'FAIL_FACT': 'metadata'},
                            text=True, capture_output=True)
    assert result.returncode != 0
    assert not data(fixture)['closed']
    assert len(data(fixture)['events']) == 8
    assert record(fixture).returncode == 0
    assert len(data(fixture)['events']) == 8
    assert data(fixture)['metadata']['gc.work_outcome'] == 'shipped'


def test_reader_rejects_forked_outcomes_and_conflicting_same_round_reviews(fixture):
    assert record(fixture).returncode == 0
    reviews = json.loads(fixture[1].read_text())
    reviews[-1].update(verdict='BLOCK', ref='/evidence/conflicting-read')
    fixture[1].write_text(json.dumps(reviews))
    assert record(fixture).returncode == 0
    assert run(fixture, 'summary', 'fixture-1').stdout.strip().endswith('read conflicting')
    events = data(fixture)['events']
    outcome = next(e for e in events if json.loads(e['payload'])['fact'] == 'outcome')
    with pytest.raises(ValueError, match='ambiguous'):
        module.summary(events + [{**outcome, 'id': 'a-different-root'}])


HELP = PACK / "commands/provenance/help.md"


def test_help_usage_lists_exactly_the_outcomes_the_recorder_accepts():
    usage = [line for line in HELP.read_text(encoding="utf-8").splitlines()
             if " provenance record " in line and "--outcome " in line]
    words = {word for line in usage for word in line.split("--outcome ", 1)[1].split()[0].split("|")}
    assert words == set(module.OUTCOMES)


def test_help_and_readme_say_staged_is_not_a_closing_word():
    help_text = " ".join(HELP.read_text(encoding="utf-8").split())
    assert ("In a gc build whose gc help bd lists ran, the close gate (gc bd close) lists "
            "shipped, ran, no-op, blocked and abandoned.") in help_text
    assert ("staged is not a closing word: it records finished work handed back open, and gc bd "
            "close warns on it in a gc build whose gc help bd does not list it (and refuses it "
            "where that build enforces the work record).") in help_text
    readme = " ".join((PACK / "README.md").read_text(encoding="utf-8").split())
    section = readme.split("## Worker close provenance", 1)[1].split(" ## ", 1)[0]
    assert ("`--outcome staged` records finished work handed back open for a read: it is not a "
            "closing word, so the role gives the bead back instead of closing it (unless the "
            "bead's own contract says close)") in section


@pytest.mark.parametrize('doc', [HELP, PACK / 'README.md'])
def test_documented_provenance_limits_and_review_scope(doc):
    text = ' '.join(doc.read_text(encoding='utf-8').replace('`', '').split())
    assert ('The lane supplies the outcome and commit SHA, and the recorder checks their '
            'form without verifying that a run happened or a commit exists.') in text
    assert ("Artifact reviews must match the latest outcome's PR, including an omitted PR. "
            "For staged and ran artifacts, only matching seals count. For shipped artifacts, "
            "Git SHA reviews in the same PR scope also count. The summary names each "
            "qualifying SHA with its latest gate and read verdicts, so a BLOCK at one SHA "
            "stays visible beside a CLEAN at another.") in text
    assert ("With neither a commit nor an artifact, the summary marks a sealed review "
            "as reported because no deliverable on the record carries that digest. "
            "The seal is the lane's statement.") in text


def test_help_names_the_summary_output_as_one_plain_text_line():
    text = " ".join(HELP.read_text(encoding="utf-8").split())
    assert "Summary prints one plain-text line, not JSON." in text
    assert module.summary([]) == "PR unknown at unknown, gate unknown, read unknown"


@pytest.mark.parametrize('doc', [HELP, PACK / 'README.md'])
def test_docs_say_what_a_flag_in_front_means_for_both_kinds_of_gc(doc):
    text = ' '.join(doc.read_text(encoding='utf-8').replace('`', '').split())
    assert ('A --city or --rig before the binding, used alone, names one store for summary and for record: '
            'a bead that lies in another store is not found, and nothing is recorded for it.') in text
    assert ('With --city before the binding and --rig before record or summary, the store is that '
            "rig's in that city. For another city than the caller's, gc 1.6.0 takes this pair only when "
            'that city is registered and no other registered city has a rig of that name.') in text
    assert ("Do not put --city behind the command: gc 1.6.0 refuses it for another city than the caller's. "
            'It takes --city and --rig together before the binding as it takes the pair above.') in text
    assert ('The command refuses the same flag with two values before it reads anything. A newer gc '
            'takes the last of two before the binding itself, and the command sees that one alone.') in text
    assert ('The command refuses a GC_FRONT_SCOPE with any other word than city and rig, an empty word '
            'or one with a space included, and one that is set while GC_CITY_PATH is empty, or lists '
            'rig while GC_RIG is empty.') in text
    assert ('An older gc hands the flag on to the command. A newer one keeps it and says so in '
            'GC_FRONT_SCOPE (city, rig or city,rig); the command then names GC_CITY_PATH, and '
            'GC_RIG for a rig, on every nested gc bd call.') in text
