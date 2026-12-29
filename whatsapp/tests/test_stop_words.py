"""The gateway's stop words (stop-words.json) are those of door.py, the program that keeps a box's
own stop list. That program lies in another repository, so this runs where it is named:

    STOP_LIST_DOOR=/path/to/door.py python3 -m pytest whatsapp/tests/test_stop_words.py

Without it only the file's own shape is checked. The gateway's side of the same file is
gateway/test/stops.test.ts."""
import importlib.util
import json
import os
from pathlib import Path
import types

import pytest

WORDS = json.loads((Path(__file__).resolve().parents[1] / 'stop-words.json').read_text(encoding='utf-8'))

# Lines that are none, and that door.py still takes for a stop: it asks for the short words with a
# second meaning before "por favor" comes off. When it is cured there, this list can go.
KNOWN_DIFFERENT = [x for x in WORDS['go_on'] if x.count('\n') == 1 and 'por favor' in x.lower()]


def load(name):
    path = Path(os.environ['STOP_LIST_DOOR']).with_name(f'{name}.py')
    spec = importlib.util.spec_from_file_location(f'stop_list_{name}', path)
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


def test_no_line_stands_on_both_sides():
    assert WORDS['stop'] and WORDS['go_on'] and not set(WORDS['stop']) & set(WORDS['go_on'])
    assert len(KNOWN_DIFFERENT) == 6


@pytest.mark.skipif('STOP_LIST_DOOR' not in os.environ, reason='STOP_LIST_DOOR names no door.py')
def test_the_list_is_door_pys_own():
    door, wa = load('door'), load('wa')
    assert '|'.join(WORDS['patterns']) == door.STOPS.pattern
    assert set(WORDS['alone']) == door.ALONE
    assert [x for x in WORDS['stop'] if not door.says_stop(x)] == []
    assert [x for x in WORDS['go_on'] if door.says_stop(x)] in ([], KNOWN_DIFFERENT)
    keeper = next(c for c in vars(door).values() if isinstance(c, type) and 'stop_file' in vars(c))
    box = types.SimpleNamespace(t=types.SimpleNamespace(HOME='/nowhere'))
    assert {n: keeper.stop_file(box, wa.account_key(n)).stem for n in WORDS['files']} == WORDS['files']
