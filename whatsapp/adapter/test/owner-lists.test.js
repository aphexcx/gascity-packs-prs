// The door of a clients' line (src/owner.js), third part: the list, the stops that
// both roads share, the move, and the owner's chat on the assistant's own number.

import assert from 'node:assert/strict';
import fs from 'node:fs';
import path from 'node:path';
import { test } from 'node:test';
import { ANA, BEN, BIA, T0, doorRig, stopKey } from './owner-rig.js';

const words = JSON.parse(fs.readFileSync(new URL('../../door-words.json', import.meta.url), 'utf8'));

// --- the list -----------------------------------------------------------------------------

test('the list: the door, the figures, who said stop and whose chats, by four digits', async (t) => {
  const r = await doorRig(t);
  await r.opened();
  for (const who of [ANA, BEN]) r.writes(who);
  r.s.chats.set(ANA.id, { whose: 'office', since: r.now(), kept: false });
  r.s.chats.set(BEN.id, { whose: 'office', since: r.now(), kept: true });
  r.s.chats.set('12025550199', { whose: 'office', since: r.now(), kept: true });
  r.s.stops.set('a'.repeat(32), { key: 'a'.repeat(32), ends: '7777', since: r.now(), off: 0, stopped: true, by: 'person' });
  r.s.stops.set('b'.repeat(32), { key: 'b'.repeat(32), ends: '8888', since: 1, off: 2, stopped: false, by: 'person' });
  Object.assign(r.s.door.health, { mark: 'YELLOW', card_missing: true });
  const { code, out } = await r.run('list');
  assert.equal(code, 0, out);
  for (const want of [/is open since 2026-11-04T15:00:05Z/, /3 lines.*500 answers a day/, /YELLOW/, /no card/, /said stop: 7777, on 2026-11-04 \(by their own word\)/,
    /the office's chat: 1234, since 2026-11-04/, /your owner keeps: 5678, since 2026-11-04/, /your owner keeps: 0199, since 2026-11-04.*as soon as they write/, /1 said stop.*3 chat/]) assert.match(out, want);
  assert.doesNotMatch(out, /8888/);
  assert.doesNotMatch(out, /\d{8}/, 'no whole number');
  r.s.noChats = true; // an older gateway: never half a list that reads like a whole one
  const none = await r.run('list');
  assert.deepEqual([none.code, none.out.split('\n').length], [3, 1]);
});

// --- the shared stop list -------------------------------------------------------------------

test('a stop on one road holds on the other, both ways, and so does the owner\'s allow', async (t) => {
  const r = await doorRig(t);
  fs.mkdirSync(r.stopFolder, { recursive: true });
  const at = (s) => new Date(s * 1000).toISOString().replace('.000', '');
  // As the linked road writes: under another name, then renamed into place.
  const put = (number, note) => { fs.writeFileSync(path.join(r.dir, 'new'), JSON.stringify(note)); fs.renameSync(path.join(r.dir, 'new'), r.stopFile(number)); };
  const has = (number) => JSON.parse(fs.readFileSync(r.stopFile(number), 'utf8'));
  put(ANA.number, { ends: '1234', utc: at(T0 - 100), by: 'their word' });
  put(BIA.number, { ends: '0123', utc: at(T0 - 100), by: 'their word', off: at(T0 - 50) });
  fs.writeFileSync(path.join(r.stopFolder, `${'c'.repeat(32)}.json`), 'not JSON');
  const row = (number, more) => r.s.stops.set(stopKey(number), { key: stopKey(number), ends: number.slice(-4), off: 0, stopped: true, by: 'person', ...more });
  row(BEN.number, { since: T0 - 30 });
  row(BIA.number, { since: T0 - 100 });
  r.s.stops.set('c'.repeat(32), { key: 'c'.repeat(32), ends: '4444', since: T0, off: 0, stopped: true, by: 'person' });
  r.s.stops.set('US.x.y', { key: 'US.x.y', ends: 'x9zz', since: T0, off: 0, stopped: true, by: 'person' }); // no number, so no file
  await r.turn();
  assert.deepEqual([r.s.stops.get(stopKey(ANA.number)).stopped, r.s.stops.get(stopKey(ANA.number)).since], [true, T0 - 100]);
  assert.equal(r.s.stops.get(stopKey(BIA.number)).stopped, false);
  assert.deepEqual(has(BEN.number), { ends: '5678', utc: at(T0 - 30), by: 'their word' });
  assert.equal(fs.statSync(r.stopFile(BEN.number)).mode & 0o777, 0o600);
  assert.equal(fs.readFileSync(path.join(r.stopFolder, `${'c'.repeat(32)}.json`), 'utf8'), 'not JSON');
  assert.equal(fs.readdirSync(r.stopFolder).length, 4);

  // The gateway hears an allow, and then a new stop: the folder follows within a minute.
  Object.assign(r.s.stops.get(stopKey(ANA.number)), { off: T0 + 10, stopped: false });
  r.later(61);
  await r.turn();
  assert.equal(has(ANA.number).off, at(T0 + 10));
  Object.assign(r.s.stops.get(stopKey(ANA.number)), { since: T0 + 50, stopped: true, by: 'person' });
  r.later(61);
  await r.turn();
  assert.deepEqual(has(ANA.number), { ends: '1234', utc: at(T0 + 50), by: 'their word' });

  // What stands equal on both sides is written nowhere again.
  const calls = r.posts('/v1/stops').length;
  const stamp = fs.statSync(r.stopFolder).mtimeMs;
  r.later(61);
  await r.turn();
  assert.deepEqual([r.posts('/v1/stops').length, fs.statSync(r.stopFolder).mtimeMs], [calls, stamp]);

  // A stop that the linked road writes is taken along at the next turn, not at the next minute.
  put(BEN.number, { ends: '5678', utc: at(r.now()), by: 'the assistant' });
  await r.turn();
  assert.equal(r.s.stops.get(stopKey(BEN.number)).since, r.now());
});

test('a stop that is said while the lists are being held equal is on the linked road when the command ends', async (t) => {
  const r = await doorRig(t);
  fs.mkdirSync(r.stopFolder, { recursive: true });
  await r.opened();
  r.writes(ANA);
  const real = r.line.gateway.stops;
  let go;
  const slow = new Promise((resolve) => { go = resolve; });
  r.line.gateway.stops = async (change) => { const answer = await real(change); if (!change) await slow; return answer; };
  r.later(61);
  const turn = r.turn();
  await new Promise((resolve) => { setTimeout(resolve, 100); });
  const stop = r.run('stop', { who: 'p-1234' });
  await new Promise((resolve) => { setTimeout(resolve, 100); });
  go();
  await turn;
  assert.equal((await stop).code, 0);
  assert.ok(fs.existsSync(r.stopFile(ANA.number)));
});

test('a stop that the linked road wrote a moment ago is taken also by a gateway whose clock is behind', async (t) => {
  const r = await doorRig(t);
  fs.mkdirSync(r.stopFolder, { recursive: true });
  r.s.behind = 2;
  fs.writeFileSync(r.stopFile(ANA.number), JSON.stringify({ ends: '1234', utc: new Date(r.now() * 1000).toISOString().replace('.000', ''), by: 'their word' }));
  await r.turn();
  assert.equal(r.s.stops.get(stopKey(ANA.number))?.stopped, true);
});

test('a box without a linked road has no such folder, and none is made', async (t) => {
  const r = await doorRig(t);
  await r.opened();
  r.writes(ANA);
  assert.equal((await r.run('stop', { who: 'p-1234' })).code, 0);
  await r.turn();
  assert.equal(fs.existsSync(r.stopFolder), false);
});

// --- the move from the linked road ------------------------------------------------------------

const MOVE = {
  form: 1, written: '2026-11-04T14:59:00Z', number_ends: '4321', yes: { utc: '2026-11-01T10:00:00Z' }, figures: { lines: 5 },
  chats: [{ number: ANA.number, kept: true, since: '2026-11-02T10:00:00Z' }, { number: BIA.number, kept: false, since: '2026-11-03T10:00:00Z' }],
  kept: [{ digits: '12025550199', since: '2026-11-02T10:00:00Z' }, { digits: '7788', since: '2026-11-02T10:00:00Z' }],
  stops: [{ key: stopKey(BEN.number), ends: '5678', utc: '2026-11-02T10:00:00Z', off: null, by: 'their word' }],
};

test('the move takes the linked road\'s lists once, says what it took, and opens nothing', async (t) => {
  const r = await doorRig(t, { joined: null });
  const file = path.join(r.dir, 'move.json');
  fs.writeFileSync(file, JSON.stringify(MOVE));
  const { code, out } = await r.run('move', { file });
  assert.equal(code, 0, out);
  assert.equal(r.s.chats.get(ANA.number).kept, true);
  assert.equal(r.s.chats.get(BIA.number).kept, false);
  assert.equal(r.s.stops.get(stopKey(BEN.number)).stopped, true);
  assert.equal(r.s.door.figures.lines, 5);
  for (const want of [/1 who said stop/, /2 chat/, /5 lines/, /NOT KEPT HERE YET.*ending in 0199, 7788/, /"keep" and the whole number, with \+ and the country code/, /number ending in 4321/, /No yes came along/, /gc whatsapp door open/]) assert.match(out, want);
  assert.equal(r.s.door.state, 'closed');
  const calls = r.s.calls.length;
  assert.match((await r.run('move', { file })).out, /taken already at 2026-11-04T15:00:00Z/);
  assert.equal(r.s.calls.length, calls);
});

test('a kept number whose country code nobody confirmed is not marked at the gateway, and stands in nobody\'s way', async (t) => {
  const r = await doorRig(t);
  const file = path.join(r.dir, 'move.json');
  const since = '2026-11-02T10:00:00Z';
  fs.writeFileSync(file, JSON.stringify({ ...MOVE, chats: [], stops: [], kept: [{ digits: '11987650123', since }, { digits: '5550101234', since }] }));
  const { code, out } = await r.run('move', { file });
  assert.equal(code, 0, out);
  assert.match(out, /NOT KEPT HERE YET.*ending in 0123, 1234.*BEFORE THE DOOR IS OPENED tell your owner.*answered like everybody.*they write "keep" and the whole number.*gc whatsapp door keep NUMBER/);
  assert.ok(!/\d{8}/.test(out.replaceAll(since.slice(0, 4), '')), 'no whole number is printed');
  assert.equal(r.s.chats.size, 0);
  await r.opened();
  for (const who of [ANA, BIA]) r.writes(who);
  r.owner('keep 0123');
  await r.turn();
  assert.equal((await r.run('stop', { who: 'p-1234' })).code, 0);
  assert.deepEqual([[...r.s.chats.keys()], r.stopped(ANA)], [[BIA.id], true]);
});

test('a yes in the linked road\'s file opens nothing here: nobody can tell that it was given on this number', async (t) => {
  for (const joined of [null, T0 - 3600]) {
    const r = await doorRig(t, { joined });
    const file = path.join(r.dir, 'move.json');
    fs.writeFileSync(file, JSON.stringify(MOVE));
    await r.named();
    assert.equal((await r.run('move', { file })).code, 0);
    const { code, out } = await r.run('open');
    assert.equal(code, 0, out);
    // The sitting is the first yes; before it the owner is asked.
    assert.deepEqual([r.s.door.state, r.s.published.length], joined ? ['open', 0] : ['closed', 1]);
  }
});

test('a move that was cut off is made whole by the next one; a file that is none is refused', async (t) => {
  const r = await doorRig(t, { joined: null });
  const file = path.join(r.dir, 'move.json');
  fs.writeFileSync(file, JSON.stringify({ ...MOVE, yes: null }));
  r.s.down = true;
  assert.equal((await r.run('move', { file })).code, 3);
  r.s.down = false;
  assert.equal((await r.run('move', { file })).code, 0);
  await r.named();
  assert.match((await r.run('open')).out, /NOTHING IS OPEN YET/);
  const bad = await doorRig(t);
  for (const text of ['no JSON', '{}', '{"form":2}', JSON.stringify({ ...MOVE, chats: [{ number: 'zebra' }] }), JSON.stringify({ ...MOVE, stops: [{ key: '../x' }] })]) {
    fs.writeFileSync(file, text);
    const { code, out } = await bad.run('move', { file });
    assert.equal(code, 2, out);
    assert.ok(!out.includes('zebra'));
  }
  assert.equal((await bad.run('move', { file: '/nowhere' })).code, 2);
  assert.equal(bad.s.calls.length, 0);
});

// --- the owner's chat on the assistant's own number ----------------------------------------------

const TOOL = `import json, pathlib, sys
here = pathlib.Path(__file__).parent
if (here / 'lines').exists():  # a box with two linked lines: it does nothing without the name
    if sys.argv[1:3] != ['--line', (here / 'lines').read_text()]:
        print('ERR this box has two lines: say --line NAME'); sys.exit(2)
    del sys.argv[1:3]
if sys.argv[1] == 'ask':
    (here / 'asked.txt').write_text(pathlib.Path(sys.argv[2]).read_text())
    if (here / 'ends').exists():
        print('ERR as the test says'); sys.exit(int((here / 'ends').read_text()))
    print('a line of its own first'); print(json.dumps({'id': 'q', 'utc': '2026-11-04T15:00:00Z'}))
elif (here / 'broken').exists():
    print('ERR the page did not answer'); sys.exit(3)
else:
    assert sys.argv[2] == '--after' and sys.argv[3].endswith('Z')
    lines = json.loads((here / 'lines.json').read_text())['lines']
    print(json.dumps({'lines': [x for x in lines if x['utc'] >= sys.argv[3]]}))
`;

async function linked(t) {
  const r = await doorRig(t, { joined: null });
  const at = path.join(r.dir, 'linked');
  fs.mkdirSync(at);
  fs.writeFileSync(path.join(at, 'wa.py'), TOOL);
  const lines = (...texts) => fs.writeFileSync(path.join(at, 'lines.json'), JSON.stringify({ lines: texts.map((text, i) => ({ id: `l${i}`, utc: new Date((r.now() + i) * 1000).toISOString().slice(0, 19) + 'Z', text })) }));
  lines();
  const { code, out } = await r.run('owner', { linked: path.join(at, 'wa.py'), lang: 'es' });
  assert.equal(code, 0, out);
  assert.match(out, /gc whatsapp door close/, 'nothing listens there by itself');
  return { r, lines, at };
}

test('on the linked road its own tool asks, and hands over the owner\'s lines', async (t) => {
  const { r, lines, at } = await linked(t);
  assert.equal((await r.run('open')).code, 0);
  assert.equal(fs.readFileSync(path.join(at, 'asked.txt'), 'utf8'), words.es.question.replace('{code}', r.code()));
  assert.equal(r.s.published.length, 0);
  assert.deepEqual(fs.readdirSync(path.join(r.dir, 'data')).filter((f) => f.includes('question')), [], 'the question is not left behind');
  r.later(60);
  assert.equal((await r.run('open')).code, 4);
  fs.writeFileSync(path.join(at, 'broken'), '');
  const broken = await r.run('open');
  assert.equal(broken.code, 3);
  assert.match(broken.out, /the page did not answer/);
  fs.rmSync(path.join(at, 'broken'));
  lines('hello', r.code());
  const { code, out } = await r.run('open');
  assert.equal(code, 0, out);
  assert.equal(r.s.door.state, 'open');
});

test('a box with two linked lines: the tool is called with the name of the one where the owner writes', async (t) => {
  const { r, lines, at } = await linked(t);
  const tool = path.join(at, 'wa.py');
  fs.writeFileSync(path.join(at, 'lines'), 'office-2');
  const without = await r.run('open');
  assert.equal(without.code, 3);
  assert.match(without.out, /was not sent, so none stands.*say --line NAME/);
  for (const bad of [{ line: '--x' }, { line: 'a b' }, { line: 7 }]) assert.equal((await r.run('owner', { linked: tool, lang: 'es', ...bad })).code, 2);
  r.owner('hello');
  assert.equal((await r.run('owner', { to: 'US.1000000000000001', line: 'office-2', lang: 'es' })).code, 2, 'a name belongs to the linked road');
  const named = await r.run('owner', { linked: tool, line: 'office-2', lang: 'es' });
  assert.equal(named.code, 0, named.out);
  assert.deepEqual(r.door.owner, { road: 'linked', tool, line: 'office-2' });
  r.restart();
  assert.equal((await r.run('open')).code, 0);
  r.later(60);
  lines(r.code());
  assert.equal((await r.run('open')).code, 0);
  assert.equal(r.s.door.state, 'open');
});

test('how the linked road\'s ask ends says whether the question stands', async (t) => {
  const { r, at } = await linked(t);
  for (const [ends, stands] of [[2, false], [3, false], [4, false], [8, false], [9, false], [5, true], [1, true], [7, true]]) {
    fs.writeFileSync(path.join(at, 'ends'), String(ends));
    const { code, out } = await r.run('open');
    assert.equal(code, 3, out);
    assert.equal(Boolean(r.file().ask), stands, `it ended with ${ends}`);
    assert.match(out, stands ? /nobody can tell whether the question went out/ : /the question was not sent, so none stands/);
    await r.run('close');
  }
});

test('on the linked road a close after the sitting is heard before the sitting opens anything', async (t) => {
  const { r, lines } = await linked(t);
  r.s.door.joined_at = r.now() - 60;
  lines('close the door');
  r.later(60);
  assert.match((await r.run('open')).out, /NOTHING IS OPEN YET/);
  assert.equal(r.s.door.state, 'closed');
});

test('on the linked road the newest line wins too, and the figures and words come from the same lines', async (t) => {
  const { r, lines } = await linked(t);
  await r.run('open');
  r.later(60);
  lines(r.code(), 'close the door');
  assert.notEqual((await r.run('open')).code, 0);
  assert.equal(r.s.door.state, 'closed');
  r.writes(ANA);
  await r.run('keep', { who: '1234' });
  r.later(60);
  lines('give back 1234', '5 lines');
  assert.equal((await r.run('back', { who: '1234' })).code, 0);
  assert.equal((await r.run('set', { name: 'lines', value: '5' })).code, 0);
});

test('on the linked road a line after the code that takes it back keeps the door shut too', async (t) => {
  for (const no of ['no, don\'t open', 'espera', '\u{1F44E}']) {
    const { r, lines } = await linked(t);
    await r.run('open');
    const old = r.code();
    r.later(60);
    lines('no?', old, no, old);
    const { code, out } = await r.run('open');
    assert.equal(code, 4, out);
    assert.match(out, /took it back.*no question stands any more/);
    assert.deepEqual([r.s.door.state, r.file().ask], ['closed', null], no);
    assert.equal((await r.run('open')).code, 4, 'and nobody is asked again in that minute');
    r.later(60);
    assert.equal((await r.run('open')).code, 0);
    r.later(60);
    lines('no?', r.code(), 'keep 1234');
    assert.equal((await r.run('open')).code, 0);
    assert.equal(r.s.door.state, 'open', 'a no before the code is none after it');
  }
});

// --- its file ------------------------------------------------------------------------------------

test('door.json is for this user alone and holds no client\'s number or word', async (t) => {
  const r = await doorRig(t);
  await r.opened();
  r.writes(ANA);
  await r.run('keep', { who: 'p-1234' });
  await r.run('keep', { who: `+${BEN.number}` });
  await r.run('stop', { who: 'p-1234' });
  r.owner('close the door');
  await r.turn();
  const file = path.join(r.dir, 'data', 'door.json');
  assert.equal(fs.statSync(file).mode & 0o777, 0o600);
  const text = fs.readFileSync(file, 'utf8');
  for (const never of [ANA.number, BEN.number, ANA.id, 'zebrawords']) assert.ok(!text.includes(never));
  assert.ok(!r.logs.join('\n').includes('zebrawords') && !r.logs.join('\n').match(/\d{8}/));
});
