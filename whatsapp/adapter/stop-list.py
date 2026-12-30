"""The box's list of those who said stop, held equal with a clients' line's gateway.

    python3 -I stop-list.py FOLDER    (the gateway's rows on stdin, as JSON)

FOLDER is the linked road's (whatsapp-web-kit, wwk/bin/door.py): one file for
each number, named by a hash, {"ends", "utc", "by"} and "off" once the owner
allowed them again. The newer of the two times counts on both sides: what the
gateway knows and the folder does not is written here, and what the folder
holds is printed, for the gateway. A file that cannot be read is left as it is.

It is Python, as the linked road is, for the folder's lock (flock), which node
has no call for. Without the lock a stop that the linked road writes in the
same moment could be written over.
"""
import calendar
import fcntl
import json
import os
import pathlib
import re
import sys
import time

FORM = '%Y-%m-%dT%H:%M:%SZ'
WHO = {'person': 'their word', 'box': 'the assistant'}


def seconds(utc):
    return calendar.timegm(time.strptime(utc, FORM)) if utc else 0


def written(at):
    return time.strftime(FORM, time.gmtime(at))


def read(file):
    """{ends, utc, off, by} with both times in seconds, off 0 for none."""
    note = json.loads(file.read_text(encoding='utf-8'))
    if not re.fullmatch('[0-9]{4}', note['ends']):
        raise ValueError
    return {'ends': note['ends'], 'utc': seconds(note['utc']), 'off': seconds(note.get('off')), 'by': str(note.get('by', ''))}


def save(file, note):
    form = {'ends': note['ends'], 'utc': written(note['utc']), 'by': note['by']}
    if note['off']:
        form['off'] = written(note['off'])
    new = file.with_name('.%s.tmp-%d' % (file.name, os.getpid()))
    with open(os.open(new, os.O_WRONLY | os.O_CREAT | os.O_TRUNC | os.O_NOFOLLOW, 0o600), 'w') as f:
        f.write(json.dumps(form) + '\n')
    os.replace(new, file)


def main():
    folder = pathlib.Path(sys.argv[1])
    rows = json.load(sys.stdin)
    lock = os.open(folder, os.O_RDONLY)
    fcntl.flock(lock, fcntl.LOCK_EX)
    notes, odd = {}, []
    for file in sorted(folder.glob('*.json')):
        try:
            notes[file.stem] = read(file)
        except (OSError, ValueError, LookupError, TypeError):
            odd.append(file.stem)
    wrote = 0
    for row in rows:
        key, has = row['key'], notes.get(row['key'])
        if key in odd or not row['since'] or not re.fullmatch('[0-9a-f]{32}', key):
            continue
        note = {'ends': row['ends'], 'utc': row['since'], 'off': row['off'], 'by': WHO.get(row['by'], 'the assistant')}
        if has:
            note = {'ends': has['ends'], 'utc': max(has['utc'], note['utc']), 'off': max(has['off'], note['off']),
                    'by': has['by'] if has['utc'] >= note['utc'] else note['by']}
        if note['off'] <= note['utc']:
            note['off'] = 0  # a later stop took it back
        if note != has:
            save(folder / (key + '.json'), note)
            notes[key] = note
            wrote += 1
    print(json.dumps({'files': [dict(note, key=key) for key, note in notes.items()], 'wrote': wrote, 'odd': len(odd)}))


if __name__ == '__main__':
    main()
