// people.test.js — a clients' line: who wrote, and the talk with each.

import assert from 'node:assert/strict';
import fs from 'node:fs';
import path from 'node:path';
import { test } from 'node:test';

import { waitFor } from './fakes.js';

import { ANA, BEN, DAY, MINUTE, NIL, WORDS, clientsLine } from './clients-rig.js';

// --- what comes in ---------------------------------------------------------------

test('a line stands in the file of the person who wrote it before the gateway hears that we have it', async (t) => {
  const r = await clientsLine(t);
  const id = r.says(ANA);
  r.gw.ackBehaviour = [500, 'ok'];
  await assert.rejects(r.line.pass());
  assert.ok(r.gw.held(id));
  const [file] = r.talks();
  assert.match(file, /^[0-9a-f]{32}\.jsonl$/);
  assert.match(r.file(`talk/${file}`), new RegExp(WORDS));
  await r.line.pass();
  assert.ok(!r.gw.held(id));
  assert.equal(r.file(`talk/${file}`).split('\n').length, 2, 'a second copy of one line');
  for (const name of ['people.json', `talk/${file}`]) assert.equal(fs.statSync(path.join(r.dir, name)).mode & 0o777, 0o600, name);
});

test('nothing that a client wrote, and no name, number or id of theirs, reaches gc or the log', async (t) => {
  const r = await clientsLine(t);
  r.says(ANA); r.says(NIL);
  await r.runs(20 * MINUTE);
  assert.ok(r.gc.posts.length >= 1);
  const out = JSON.stringify([r.gc.posts.map((p) => p.message), r.gc.binds, r.gc.requests, r.gc.outbound]) + r.logs.join('\n');
  for (const word of [WORDS, 'zebra', 'Zebra', ANA.number, '1234', ANA.id, NIL.id, 'aB9z', 'wamid']) assert.ok(!out.includes(word), word);
  // Nor is the name somebody gave themself kept.
  assert.ok(!(r.file('people.json') + r.talks().map((f) => r.file(`talk/${f}`)).join('')).includes('Zebra Name'));
});

test('a process that ends between the two files loses nothing and counts nobody twice', async (t) => {
  const r = await clientsLine(t);
  r.says(ANA, 'one');
  await r.line.pass();
  const before = r.file('people.json');
  const id = r.says(ANA, 'two');
  r.gw.ackBehaviour = [500, 'ok'];
  await assert.rejects(r.line.pass());
  fs.writeFileSync(path.join(r.dir, 'people.json'), before); // as if it had ended before this file was written
  r.restart();
  await r.line.pass();
  assert.ok(!r.gw.held(id));
  const talk = await r.talk('p-1234');
  assert.deepEqual([talk.unread, talk.lines.map((l) => [l.n, l.text])], [2, [[1, 'one'], [2, 'two']]]);
});

test('a line that a crash cut in half is written anew', async (t) => {
  const r = await clientsLine(t);
  r.says(ANA, 'one');
  await r.line.pass();
  fs.appendFileSync(path.join(r.dir, 'talk', r.talks()[0]), '{"n":2,"at":17,"by":"them","type":"te');
  r.restart();
  assert.deepEqual((await r.talk('p-1234')).lines.map((l) => l.text), ['one']);
  r.says(ANA, 'two');
  assert.deepEqual((await r.talk('p-1234')).lines.map((l) => [l.n, l.text]), [[1, 'one'], [2, 'two']]);
});

test('a message that cannot be written down stays at the gateway and holds up nobody else', async (t) => {
  const r = await clientsLine(t);
  r.says(ANA);
  await r.line.pass();
  const file = path.join(r.dir, 'talk', r.talks()[0]);
  fs.writeFileSync(file, `${WORDS}, and no line of ours\n`);
  const [stays, goes] = [r.says(ANA, 'more'), r.says(BEN)];
  await r.line.pass();
  assert.deepEqual([r.gw.held(stays), r.gw.held(goes)], [true, false]);
  assert.match(r.logs.join('\n'), /stay at the gateway/);
  assert.equal((await r.ask('GET /status')).json.stuck, 1);
  assert.ok(!r.logs.join('\n').includes('zebra'));
  assert.match(fs.readFileSync(file, 'utf8'), /^zebrawords .*, and no line of ours/);
});

// A disk that is full in the middle of a write: a part goes, then the error.
function fullDisk(t) {
  const real = fs.writeSync;
  return t.mock.method(fs, 'writeSync', (fd, data, from = 0) => {
    const rest = Buffer.from(data).subarray(from);
    if (rest.length < 8) throw Object.assign(new Error('no space'), { code: 'ENOSPC' });
    return real(fd, rest.subarray(0, Math.floor(rest.length / 2)));
  }).mock;
}

test('a full disk confirms nothing that is not whole on it, and leaves the list as it was', async (t) => {
  const r = await clientsLine(t);
  r.says(ANA, 'one');
  await r.line.pass();
  const list = r.file('people.json');
  const id = r.says(ANA, 'two');
  const disk = fullDisk(t);
  await r.line.pass().catch(() => {});
  assert.ok(r.gw.held(id));
  assert.equal((await r.ask('GET /status')).json.stuck, 1);
  assert.equal(r.file('people.json'), list);
  disk.restore();
  r.says(ANA, 'three');
  r.restart();
  await r.line.pass();
  assert.deepEqual((await r.talk('p-1234')).lines.map((l) => [l.n, l.text]), [[1, 'one'], [2, 'two'], [3, 'three']]);
});

test('a look that begins while an older one still confirms takes what has come since', async (t) => {
  const r = await clientsLine(t);
  r.says(ANA);
  r.gw.ackBehaviour = ['hang', 'ok'];
  const older = r.line.take();
  await waitFor(() => r.gw.hung.length, { what: 'the confirmation' });
  r.says(BEN);
  const newer = r.line.take();
  r.gw.hung.pop().writeHead(200, { 'Content-Type': 'application/json' }).end('{"ok": true}');
  await Promise.all([older, newer]);
  assert.equal(r.line.people.all().length, 2);
});

test('a list that cannot be written, with a talk that can, is counted too', async (t) => {
  const r = await clientsLine(t);
  r.says(ANA);
  fs.mkdirSync(path.join(r.dir, 'people.json.new')); // in the way of the list alone
  await assert.rejects(r.line.pass());
  assert.equal((await r.ask('GET /status')).json.stuck, 1);
  fs.rmdirSync(path.join(r.dir, 'people.json.new'));
  await r.line.pass();
  assert.deepEqual([(await r.ask('GET /status')).json.stuck, (await r.talk('p-1234')).unread], [0, 1]);
});

test('more than a page and more than one confirmation takes are taken in one pass', async (t) => {
  const r = await clientsLine(t);
  const ids = Array.from({ length: 620 }, (_, i) => r.says(i % 2 ? ANA : BEN, `line ${i}`));
  await r.line.pass();
  assert.ok(ids.every((id) => !r.gw.held(id)));
  assert.ok(r.gw.ackCalls.every((c) => c.ids.length <= 500));
  assert.equal((await r.talk('p-1234')).unread, 310);
});

test('a connection that was cut is no answer yet: a command asks once more', async (t) => {
  const r = await clientsLine(t);
  const real = globalThis.fetch;
  let cuts = 1;
  t.mock.method(globalThis, 'fetch', (...args) => {
    if (cuts > 0) { cuts -= 1; return Promise.reject(Object.assign(new TypeError('fetch failed'), { cause: { code: 'ECONNRESET' } })); }
    return real(...args);
  });
  r.restart();
  r.says(ANA);
  assert.equal((await r.people()).waiting, 1);
  cuts = 2;
  assert.equal((await r.ask('GET /people')).status, 502);
});

test('a list that cannot be read stops the start and is left as it is', async (t) => {
  const r = await clientsLine(t);
  const file = path.join(r.dir, 'people.json');
  fs.writeFileSync(file, `{"people": ${WORDS}`);
  assert.throws(() => r.open(), (err) => /people\.json cannot be read/.test(err.message) && !err.message.includes('zebra'));
  assert.equal(fs.readFileSync(file, 'utf8'), `{"people": ${WORDS}`);
});

test('what each kind of message leaves in the talk, and which of them want an answer', async (t) => {
  const r = await clientsLine(t);
  const at = Math.floor(r.clock.now() / 1000);
  r.says(ANA, 'Hello');
  for (const message of [
    { type: 'image', image: { id: 'media-1', caption: 'my car' }, context: { id: 'wamid.out.9' } },
    { type: 'audio', audio: { id: 'media-2', voice: true } },
    { type: 'document', document: { id: 'media-3', filename: 'plan.pdf' } },
    { type: 'location', location: { latitude: 1.5, longitude: -2, name: 'Here' } },
    { type: 'button', button: { text: 'Yes', payload: 'y' } },
    { type: 'interactive', interactive: { type: 'list_reply', list_reply: { id: 'x', title: 'Second' } } },
    { type: 'contacts', contacts: [{}] },
    { type: 'order', order: { text: 'two of these', product_items: [{}] } },
  ]) r.says(ANA, null, message);
  await r.line.pass();
  const keep = (lines) => lines.map(({ n, at: when, by, id, ...rest }) => rest);
  const { lines, unread, upto } = await r.talk('p-1234');
  assert.deepEqual(keep(lines), [
    { type: 'text', text: 'Hello' }, { type: 'image', text: 'my car', of: 'wamid.out.9' }, { type: 'audio' }, { type: 'document', name: 'plan.pdf' },
    { type: 'location', text: 'Here, 1.5, -2' }, { type: 'button', text: 'Yes' }, { type: 'interactive', text: 'Second' }, { type: 'contacts' }, { type: 'order', text: 'two of these' }]);
  assert.ok(lines.every((l) => l.by === 'them' && l.at === at));
  assert.equal(unread, 9);
  await r.ask('POST /seen', { chat: 'p-1234', upto });

  const report = (status, more) => r.gw.addDelivery({ kind: 'status', conversation_id: ANA.id, wa_id: ANA.number, message: { id: 'wamid.out.9', status, timestamp: String(at), ...more } });
  const reports = [report('sent'), report('delivered'), report('read'), report('failed', { errors: [{ code: 131026, title: 'no' }] })];
  r.says(ANA, null, { type: 'reaction', reaction: { message_id: 'wamid.out.9', emoji: '👍' } });
  r.says(ANA, null, { type: 'edit', edit: { original_message_id: 'wamid.in.1', message: { type: 'text', text: { body: 'Hello you' } } } });
  r.says(ANA, null, { type: 'revoke', revoke: { original_message_id: 'wamid.in.1' } });
  r.says(ANA, null, { type: 'unsupported', unsupported: { type: 'album' } });
  await r.runs(2 * MINUTE);
  assert.ok(reports.every((id) => !r.gw.held(id)));
  const after = await r.talk('p-1234');
  assert.deepEqual(keep(after.lines.slice(9)), [
    { type: 'failed', of: 'wamid.out.9', code: 131026 }, { type: 'reaction', text: '👍', of: 'wamid.out.9' },
    { type: 'edit', text: 'Hello you', of: 'wamid.in.1' }, { type: 'revoke', of: 'wamid.in.1' }, { type: 'unsupported' }]);
  assert.equal(after.unread, 0);
  assert.deepEqual(r.wakes(), []);
});

test('a first message that WhatsApp did not pass on is a line without words, and its writer waits; a later notice of that kind brings nothing', async (t) => {
  const r = await clientsLine(t);
  const notPassedOn = { type: 'unsupported', errors: [{ code: 131060, title: 'This message is unavailable' }] };
  r.says(ANA, null, notPassedOn);
  r.says(BEN, null, { type: 'unsupported', errors: [{ code: 131051, title: 'Message type unknown' }], unsupported: { type: 'album' } });
  await r.runs(MINUTE);
  const { state, unread, lines: [line] } = await r.talk('p-1234');
  assert.deepEqual([state, unread, line.type, line.code, line.first, line.text], ['waits', 1, 'unsupported', 131060, true, undefined]);
  assert.equal(r.line.people.all().length, 1, 'any other unsupported one makes nobody known');
  assert.equal(r.gc.posts.length, 1);
  // Meta sends the same notice when an old device of theirs receives our answer:
  // were that a line of theirs, each answer would bring the next.
  await r.read('p-1234');
  r.line.people.wrote(ANA.id, { id: 'wamid.out.1', type: 'text', text: 'Please write that again' });
  r.says(ANA, null, notPassedOn);
  await r.runs(15 * MINUTE, MINUTE);
  assert.deepEqual([(await r.talk('p-1234')).state, r.gc.posts.length], ['quiet', 1]);
  r.says(ANA, 'I am asking for a price');
  assert.equal((await r.talk('p-1234')).state, 'waits');
});

const NOTICE = { type: 'unsupported', errors: [{ code: 131060, title: 'This message is unavailable' }] };

test('the full message that follows such a notice is kept, also under the same id, at once or after the notice was read', async (t) => {
  for (const between of [async () => {}, async (r) => { await r.read('p-1234'); }]) {
    const r = await clientsLine(t);
    r.says(ANA, null, { ...NOTICE, id: 'wamid.same' });
    await between(r);
    r.says(ANA, 'What does it cost?', { id: 'wamid.same' });
    r.says(ANA, 'What does it cost?', { id: 'wamid.same' }); // Meta's own second copy
    const { state, lines } = await r.talk('p-1234');
    assert.equal(state, 'waits');
    assert.deepEqual(lines.map((l) => [l.n, l.type, l.id, l.text]), [[1, 'unsupported', 'wamid.same', undefined], [2, 'text', 'wamid.same', 'What does it cost?']]);
  }
});

test('whether a notice is somebody\'s first line goes by the gateway\'s clock; one about nobody known is said and not kept', async (t) => {
  const r = await clientsLine(t);
  r.says(ANA, null, { ...NOTICE, timestamp: String(r.clock.now() / 1000 + 1) }); // Meta's clock is a second ahead
  r.clock.advance(15000);
  assert.equal((await r.people()).waiting, 1);
  r.says(BEN, null, NOTICE);
  r.clock.advance(25 * 60 * MINUTE); // the box was off, and nobody is answered after a day
  await r.runs(MINUTE);
  assert.equal(r.line.people.all().length, 1);
  assert.match(r.logs.join('\n'), /1 notice of a message that WhatsApp did not pass on/);
});

test('while the gateway does not say who may be answered, a notice and what came with it wait there and are counted', async (t) => {
  const r = await clientsLine(t);
  const real = globalThis.fetch;
  let down = true;
  t.mock.method(globalThis, 'fetch', (url, init) => (down && String(url).endsWith('/v1/window')
    ? Promise.reject(Object.assign(new TypeError('fetch failed'), { cause: { code: 'ECONNRESET' } })) : real(url, init)));
  r.restart();
  const held = [r.says(ANA, null, NOTICE), r.says(BEN)];
  await assert.rejects(r.line.pass());
  assert.ok(held.every((id) => r.gw.held(id)));
  assert.equal((await r.ask('GET /status')).json.stuck, 2);
  down = false;
  assert.equal((await r.people()).waiting, 2);
  assert.equal((await r.ask('GET /status')).json.stuck, 0);
});

// --- who is who ------------------------------------------------------------------

test('a person is called by four signs, by more where two end alike, and never guessed', async (t) => {
  const r = await clientsLine(t);
  const twin = { id: 'US.1000000000000999', number: '15550991234' };
  r.says(ANA, 'of Ana'); r.says(NIL, 'of Nil');
  assert.deepEqual(Object.keys(await r.states()).sort(), ['p-1234', 'p-aB9z']);
  r.says(twin, 'of the twin');
  assert.deepEqual(Object.keys(await r.states()).sort(), ['p-01234', 'p-91234', 'p-aB9z']);
  assert.equal((await r.talk('p-91234')).lines[0].text, 'of the twin');
  assert.equal((await r.talk('p-aB9z')).lines[0].text, 'of Nil');
  const both = await r.ask('POST /talk', { chat: 'p-1234' });
  assert.equal(both.status, 409);
  assert.match(both.json.error, /p-01234 or p-91234/);
  assert.equal((await r.ask('POST /talk', { chat: 'p-0000' })).status, 404);
  for (const chat of ['1234', 'p-234', '15550101234', '', undefined, 'p-12 34', 'p-ab9z x']) assert.equal((await r.ask('POST /talk', { chat })).status, 400, String(chat));
  assert.equal((await r.ask('POST /talk', { chat: 'p-ab9z' })).status, 404, 'letters count as they are written');
});

test('a number that somebody new has now: both are called by Meta\'s id, and each can be read and forgotten', async (t) => {
  const r = await clientsLine(t);
  r.says(ANA, 'of the first');
  r.says({ id: 'US.1000000000000999', number: ANA.number }, 'of the new one');
  assert.deepEqual(Object.keys(await r.states()).sort(), ['p-0777', 'p-0999']);
  assert.equal((await r.talk('p-0999')).lines[0].text, 'of the new one');
  assert.equal((await r.ask('POST /forget', { chat: 'p-0777' })).json.forgotten, 1);
  assert.equal((await r.talk('p-1234')).lines[0].text, 'of the new one');
});

test('who waits, who was read, whose chat is the office\'s: as the gateway says it now', async (t) => {
  const r = await clientsLine(t);
  r.says(ANA);
  r.clock.advance(MINUTE);
  r.says(BEN); r.says(BEN); r.says(NIL);
  r.refused.set(NIL.id, 'office_chat');
  const { waiting, people } = await r.people();
  assert.equal(waiting, 2);
  assert.deepEqual(people.map((p) => [p.chat, p.state, p.unread]), [['p-1234', 'waits', 1], ['p-5678', 'waits', 2], ['p-aB9z', 'office', 1]]);
  assert.equal(people[1].since - people[0].since, 60);
  await r.read('p-1234');
  assert.deepEqual(await r.states(), { 'p-1234': 'read', 'p-5678': 'waits', 'p-aB9z': 'office' });
  r.line.people.wrote(ANA.id, { id: 'wamid.out.1', type: 'text', text: 'Good morning' });
  r.refused.set(BEN.id, 'stopped');
  assert.deepEqual(await r.states(), { 'p-1234': 'quiet', 'p-5678': 'refused', 'p-aB9z': 'office' });
  assert.equal((await r.people()).people.find((p) => p.chat === 'p-5678').refused, 'stopped');
  r.clock.advance(DAY);
  assert.deepEqual(await r.people(), { waiting: 0, people: [] }, 'nobody is answered after a day');
  assert.equal((await r.talk('p-1234')).refused, 'window_closed');
  assert.equal((await r.talk('p-1234')).lines.length, 2, 'what was said can still be read');
});

test('nothing is shown of a chat that is the office\'s, of somebody who said stop, or behind a closed door', async (t) => {
  const r = await clientsLine(t);
  r.says(ANA);
  for (const [code, shown] of [['office_chat', 0], ['stopped', 0], ['door_closed', 0], ['no_line', 0], ['lines_spent', 1], ['day_spent', 1]]) {
    r.refused.set(ANA.id, code);
    const talk = await r.talk('p-1234');
    assert.deepEqual([talk.refused, talk.lines.length, talk.unread], [code, shown, 1], code);
  }
});

test('whose chat it was stands after a day too, when the gateway says nothing more of them, until it gives another word', async (t) => {
  const learned = [(r) => r.talk('p-1234'), (r) => r.runs(2 * MINUTE)]; // by a command, or by the loop alone
  for (const [i, code] of ['office_chat', 'stopped', 'door_closed', 'no_line', 'not_bound'].entries()) {
    const r = await clientsLine(t);
    r.says(ANA);
    r.refused.set(ANA.id, code);
    await learned[i % 2](r);
    await r.line.pass();
    r.clock.advance(DAY);
    r.restart();
    const { state, refused, unread, lines } = await r.talk('p-1234');
    assert.deepEqual([state, refused, unread, lines.length], [code === 'office_chat' ? 'office' : 'refused', code, 1, 0], code);
    r.refused.delete(ANA.id);
    r.says(ANA, 'one more');
    const now = await r.talk('p-1234');
    assert.deepEqual([now.state, now.lines.length], ['waits', 2], code);
    r.refused.set(ANA.id, 'lines_spent'); // which says nothing of whose chat it is
    assert.equal((await r.talk('p-1234')).refused, 'lines_spent');
    r.clock.advance(DAY);
    const later = await r.talk('p-1234');
    assert.deepEqual([later.refused, later.lines.length], ['window_closed', 2], code);
  }
});

const EDIT = { type: 'edit', edit: { original_message_id: 'wamid.in.1', message: { type: 'text', text: { body: 'other words' } } } };
const SHUT = /^it is not known whose chat p-1234 is.*[Hh]and this person over, or wait for their next message/;

test('somebody who wrote while the box was off for more than a day: nobody has said whose chat it is, so nothing is shown, and the list says the same', async (t) => {
  const ours = [null, 'window_closed', 'lines_spent', 'day_spent'];
  for (const code of ['office_chat', 'stopped', 'door_closed', 'no_line', 'not_bound', ...ours]) { // what the gateway would answer, and cannot say here
    const r = await clientsLine(t);
    r.says(ANA);
    if (code) r.refused.set(ANA.id, code);
    r.clock.advance(DAY + 60 * MINUTE);
    await r.runs(2 * MINUTE);
    const talk = await r.ask('POST /talk', { chat: 'p-1234' });
    assert.equal(talk.status, 409, String(code));
    assert.match(talk.json.error, SHUT);
    assert.ok(!JSON.stringify(talk).includes(WORDS));
    const { waiting, people } = await r.people();
    assert.deepEqual([waiting, people.map((p) => [p.chat, p.state, p.refused, p.unread])], [0, [['p-1234', 'refused', 'not_known', 1]]]);
    assert.deepEqual(await r.line.standing(ANA.id), { state: 'refused', refused: 'not_known', closes: null });
    assert.deepEqual(r.gc.requests, [], 'nobody is woken for a chat that may be the office\'s');
    // Handed over they are off the list; their talk stays shut.
    r.line.people.settled(ANA.id);
    assert.deepEqual((await r.people()).people, []);
    assert.equal((await r.ask('POST /talk', { chat: 'p-1234' })).status, 409);
    // Their next message brings the gateway's word.
    r.says(ANA, 'one more');
    const now = await r.talk('p-1234');
    assert.deepEqual([now.refused, now.lines.length], [code, ours.includes(code) ? 2 : 0], String(code));
  }
});

test('a yes that is older than their newest message does not cover it: the office can have taken the chat over while the box was off', async (t) => {
  for (const [body, message] of [['a second one'], [null, EDIT]]) {
    for (const code of ['office_chat', null]) {
      const r = await clientsLine(t);
      r.says(ANA);
      assert.equal((await r.talk('p-1234')).state, 'waits');
      await r.line.pass();
      r.restart(); // and then it is off
      r.clock.advance(MINUTE);
      r.says(ANA, body, message);
      if (code) r.refused.set(ANA.id, code);
      r.clock.advance(DAY);
      assert.match((await r.talk('p-1234')).error, SHUT);
      assert.deepEqual((await r.people()).people.map((p) => p.refused), ['not_known']);
      await r.line.pass();
      r.restart();
      assert.match((await r.talk('p-1234')).error, SHUT, 'nor after a restart');
      r.says(ANA, 'one more');
      const now = await r.talk('p-1234');
      assert.deepEqual([now.refused, now.lines.length], [code, code ? 0 : 3]);
    }
  }
});

test('a no that is older than their newest message is no word either: their talk stays shut, and the list does not say that the door is closed', async (t) => {
  for (const code of ['office_chat', 'door_closed']) {
    const r = await clientsLine(t);
    r.says(ANA);
    r.refused.set(ANA.id, code);
    await r.runs(2 * MINUTE);
    r.clock.advance(DAY);
    assert.deepEqual((await r.people()).people, [], 'nothing new');
    r.says(ANA, 'one more');
    r.refused.delete(ANA.id);
    r.clock.advance(DAY);
    assert.deepEqual((await r.people()).people.map((p) => [p.state, p.refused, p.unread]), [['refused', 'not_known', 2]]);
    assert.match((await r.talk('p-1234')).error, SHUT);
  }
});

test('a chat that is the assistant\'s by a word on their newest message stays open: after a restart, after a day, after an answer and a reaction to it', async (t) => {
  // The word came with a wake, with a command, or by the loop alone: a new wording wakes nobody.
  for (const last of [[], ['two'], [null, EDIT]]) {
    const r = await clientsLine(t);
    r.says(ANA, 'one');
    await r.read('p-1234');
    r.line.people.wrote(ANA.id, { id: 'wamid.out.1', type: 'text', text: 'Good morning' });
    if (last.length) r.says(ANA, ...last);
    await r.runs(2 * MINUTE);
    r.restart(); // and nobody asks before the day is over
    const open = async () => { const talk = await r.talk('p-1234'); return [talk.refused, talk.lines?.length]; };
    const n = last.length ? 3 : 2;
    r.clock.advance(DAY);
    assert.deepEqual(await open(), ['window_closed', n]);
    r.says(ANA, null, { type: 'reaction', reaction: { message_id: 'wamid.out.1', emoji: '👍' } });
    await r.runs(2 * MINUTE); // the gateway does not list them for it
    r.restart();
    assert.deepEqual(await open(), ['window_closed', n + 1]);
    r.clock.advance(30 * DAY);
    assert.deepEqual(await open(), ['window_closed', n + 1]);
  }
});

test('a message that comes in while the gateway is being asked is not covered by its answer', async (t) => {
  const r = await clientsLine(t);
  const real = globalThis.fetch;
  let onAnswer;
  t.mock.method(globalThis, 'fetch', async (url, init) => {
    const answer = await real(url, init);
    if (String(url).endsWith('/v1/window')) await onAnswer?.();
    return answer;
  });
  r.restart();
  r.says(ANA, 'one');
  await r.line.take();
  // It is asked once more, and even then somebody can write.
  onAnswer = async () => { r.says(ANA, 'two'); await r.line.take(); };
  assert.equal((await r.line.standing(ANA.id)).refused, 'not_known');
  onAnswer = null;
  assert.equal(r.line.people.talk(ANA.id).length, 3);
  r.clock.advance(DAY);
  assert.match((await r.talk('p-1234')).error, SHUT);
  // Nor is it shown by the command that asked.
  r.says(ANA, 'three');
  onAnswer = async () => { onAnswer = null; r.refused.set(ANA.id, 'office_chat'); r.says(ANA, 'four'); await r.line.take(); };
  const talk = await r.talk('p-1234');
  assert.deepEqual([talk.refused, talk.unread, talk.lines.length], ['office_chat', 5, 0]);
});

test('that a stop was lifted does not say whose chat it is, and what was not known stays so', async (t) => {
  const r = await clientsLine(t);
  r.says(ANA);
  r.refused.set(ANA.id, 'stopped'); // which the gateway says first, also when the office has the chat
  await r.talk('p-1234');
  r.clock.advance(DAY);
  r.line.people.owed(ANA.id);
  assert.match((await r.talk('p-1234')).error, SHUT);
  r.refused.delete(ANA.id);
  r.says(ANA, 'one more');
  assert.equal((await r.talk('p-1234')).lines.length, 2);
  await r.line.pass();
  r.says(ANA, 'while the box was off');
  r.clock.advance(DAY);
  await r.line.take();
  r.line.people.owed(ANA.id);
  assert.match((await r.talk('p-1234')).error, SHUT);
});

test('an answer that leaves out whether a send would go changes nothing: a no stays a no, and no word stays none', async (t) => {
  const r = await clientsLine(t);
  const plain = r.gw.windowFor;
  const silent = (id) => { const { refused, ...rest } = plain(id); return rest; };
  r.gw.windowFor = silent;
  r.says(ANA);
  await r.runs(5 * MINUTE, MINUTE / 4);
  assert.ok(r.gw.windowCalls >= 5 && r.gw.windowCalls <= 6, `asked again once a minute, not ${r.gw.windowCalls} times`);
  assert.match((await r.talk('p-1234')).error, SHUT);
  assert.deepEqual((await r.people()).people.map((p) => [p.state, p.refused]), [['refused', 'not_known']]);
  r.gw.windowFor = plain;
  r.refused.set(ANA.id, 'office_chat');
  assert.equal((await r.talk('p-1234')).lines.length, 0);
  r.gw.windowFor = silent;
  const shut = async () => { const { state, refused, lines } = await r.talk('p-1234'); return [state, refused, lines.length]; };
  assert.deepEqual(await shut(), ['office', 'office_chat', 0]);
  await r.line.pass();
  r.restart();
  r.clock.advance(DAY);
  assert.deepEqual(await shut(), ['office', 'office_chat', 0]);
  // A yes on their newest message holds, and nobody is answered by it.
  r.gw.windowFor = plain;
  r.refused.delete(ANA.id);
  r.says(ANA, 'two');
  assert.equal((await r.talk('p-1234')).state, 'waits');
  r.gw.windowFor = silent;
  assert.deepEqual(await shut(), ['refused', 'not_told', 2]);
  // And a refusal that this version does not know is no yes.
  r.gw.windowFor = (id) => ({ ...plain(id), refused: 'a_new_one' });
  assert.deepEqual(await shut(), ['refused', 'a_new_one', 0]);
});

test('who asks writes nothing: the loop alone writes the gateway\'s word down, and after a full disk as soon as it can', async (t) => {
  const r = await clientsLine(t);
  r.says(ANA);
  await r.line.pass();
  r.refused.set(ANA.id, 'office_chat');
  const before = r.file('people.json');
  assert.deepEqual(await r.states(), { 'p-1234': 'office' });
  await r.talk('p-1234');
  await r.line.standing(ANA.id);
  await r.ask('GET /status');
  assert.equal(r.file('people.json'), before);
  const disk = fullDisk(t);
  await assert.rejects(r.line.pass(), /no space/);
  assert.deepEqual(await r.states(), { 'p-1234': 'office' }, 'a full disk keeps nobody from an answer');
  disk.restore();
  await r.line.pass();
  assert.notEqual(r.file('people.json'), before);
  r.restart();
  r.clock.advance(DAY);
  assert.equal((await r.talk('p-1234')).lines.length, 0);
});

test('a chat that was given back is no longer the office\'s by an old word, also when their last line is a day old', async (t) => {
  const r = await clientsLine(t);
  r.says(ANA);
  r.refused.set(ANA.id, 'office_chat');
  await r.talk('p-1234');
  r.clock.advance(DAY);
  assert.equal((await r.talk('p-1234')).lines.length, 0);
  r.line.people.owed(ANA.id);
  const { refused, unread, lines } = await r.talk('p-1234');
  assert.deepEqual([refused, unread, lines.length], ['window_closed', 1, 1]);
});

test('a gateway that does not say whether a send would go lets nobody wait', async (t) => {
  const r = await clientsLine(t);
  r.says(ANA);
  const now = r.gw.windowFor;
  r.gw.windowFor = (id) => { const { refused, ...rest } = now(id); return rest; };
  assert.deepEqual(await r.states(), { 'p-1234': 'refused' });
  await r.runs(3 * MINUTE);
  assert.deepEqual(r.gc.requests, []);
});

test('a read shows the newest lines and never passes over one that no read has shown', async (t) => {
  const r = await clientsLine(t);
  for (let i = 1; i <= 50; i += 1) r.says(ANA, `line ${i}`);
  const cut = (talk) => [talk.lines[0].text, talk.lines.at(-1).text, talk.earlier, talk.later, talk.upto];
  assert.deepEqual(cut(await r.talk('p-1234', 5)), ['line 1', 'line 50', 0, 0, 50]);
  assert.equal((await r.people()).waiting, 1, 'a talk that was only asked for is not read');
  await r.ask('POST /seen', { chat: 'p-1234', upto: 40 });
  assert.deepEqual(cut(await r.talk('p-1234', 5)), ['line 41', 'line 50', 40, 0, 50]);
  assert.deepEqual((await r.ask('POST /seen', { chat: 'p-1234', upto: 50 })).json, { chat: 'p-1234', unread: 0 });
  assert.deepEqual(cut(await r.talk('p-1234', 5)), ['line 46', 'line 50', 45, 0, 50]);
  assert.equal((await r.talk('p-1234')).lines.length, 30);
  for (let i = 51; i <= 300; i += 1) r.says(ANA, `line ${i}`);
  assert.deepEqual(cut(await r.talk('p-1234', 5)), ['line 51', 'line 250', 50, 50, 250]);
  for (const lines of [0, 201, 1.5, '5']) assert.equal((await r.ask('POST /talk', { chat: 'p-1234', lines })).status, 400);
  assert.equal((await r.ask('POST /seen', { chat: 'p-1234' })).status, 400);
});

test('an answer settles what a read had shown; a line that came in since then waits on', async (t) => {
  const r = await clientsLine(t);
  r.says(ANA, 'one');
  await r.read('p-1234');
  r.clock.advance(MINUTE);
  r.says(ANA, 'two');
  await r.line.take();
  const { people } = r.line;
  people.wrote(ANA.id, { id: 'wamid.out.1', type: 'text', text: 'an answer to one', key: 'k-1' });
  people.wrote(ANA.id, { id: 'wamid.out.1', type: 'text', text: 'an answer to one', key: 'k-1' });
  const talk = await r.talk('p-1234');
  assert.deepEqual([talk.state, talk.unread, talk.since], ['waits', 1, Math.floor(r.clock.now() / 1000)]);
  assert.deepEqual(talk.lines.map((l) => [l.by, l.text]), [['them', 'one'], ['them', 'two'], ['us', 'an answer to one']]);
  // Handed over, and given back.
  people.settled(ANA.id);
  assert.equal((await r.talk('p-1234')).state, 'quiet');
  people.owed(ANA.id);
  assert.deepEqual([(await r.talk('p-1234')).state, (await r.talk('p-1234')).unread], ['waits', 1]);
  assert.deepEqual(await r.line.standing(ANA.id), { state: 'waits', refused: null, closes: Math.floor(r.clock.now() / 1000) + 86400 - 120 });
});

// --- what is forgotten ----------------------------------------------------------------

test('90 days after a person\'s last line their file and their entry go, and nobody else\'s', async (t) => {
  const r = await clientsLine(t);
  r.says(ANA, 'an old one');
  await r.line.pass();
  r.clock.advance(60 * DAY);
  r.says(BEN);
  await r.line.pass();
  r.line.people.wrote(ANA.id, { id: 'wamid.out.1', type: 'text', text: 'ours does not count' });
  r.clock.advance(30 * DAY - MINUTE);
  await r.line.pass();
  assert.equal(r.talks().length, 2);
  r.clock.advance(2 * MINUTE);
  await r.line.pass();
  assert.equal(r.talks().length, 1);
  assert.ok(!r.file('people.json').includes(ANA.id));
  assert.ok(r.file('people.json').includes(BEN.id));
});

test('whoever wrote again within the 90 days keeps their talk, also when the box was off over the last of them', async (t) => {
  const r = await clientsLine(t);
  r.says(ANA, 'an old one');
  await r.line.pass();
  r.clock.advance(90 * DAY - MINUTE);
  r.says(ANA, 'a new one');
  r.clock.advance(2 * MINUTE);
  // Without the gateway's answer nobody can say that they did not.
  r.gw.inboxFailures = 1;
  await assert.rejects(r.line.pass());
  assert.equal(r.talks().length, 1);
  await r.line.pass();
  assert.deepEqual((await r.talk('p-1234')).lines.map((l) => l.text), ['an old one', 'a new one']);
  // Nor does it go while their newest line cannot be written down.
  r.clock.advance(90 * DAY - MINUTE);
  fs.appendFileSync(path.join(r.dir, 'talk', r.talks()[0]), 'no line of ours\n');
  r.says(ANA, 'the newest');
  r.clock.advance(2 * MINUTE);
  await r.line.pass();
  assert.match(r.file(`talk/${r.talks()[0]}`), /an old one/);
});

test('a talk\'s file is named by nothing but the hash of its person\'s id: no id leads out of the folder', async (t) => {
  const r = await clientsLine(t);
  const root = path.dirname(r.dir);
  const others = [path.join(root, 'other.jsonl'), path.join(r.dir, 'other.jsonl')];
  await r.line.pass();
  for (const file of others) fs.writeFileSync(file, 'not of this folder');
  const ids = ['../../other', '../other', '..', '.', 'a/b', '/a', 'a\0b', 'a'.repeat(5000)];
  ids.forEach((id) => r.says({ id, number: null }));
  await r.line.pass();
  const tree = () => fs.readdirSync(root, { recursive: true }).sort();
  const own = r.talks();
  assert.equal(own.length, ids.length);
  assert.ok(own.every((name) => /^[0-9a-f]{32}\.jsonl$/.test(name)), own.join());
  assert.deepEqual(tree(), ['other.jsonl', 'data', 'data/other.jsonl', 'data/people.json', 'data/talk', ...own.map((name) => `data/talk/${name}`)].sort());
  for (const [i, id] of ids.entries()) {
    assert.equal(r.line.people.forget([id]), 1);
    assert.equal(r.talks().length, ids.length - i - 1, 'one file for one person');
  }
  assert.deepEqual(tree(), ['other.jsonl', 'data', 'data/other.jsonl', 'data/people.json', 'data/talk'].sort());
  for (const file of others) assert.equal(fs.readFileSync(file, 'utf8'), 'not of this folder');
});

test('what still lay at the gateway is forgotten too; when it does not answer, that is said', async (t) => {
  const r = await clientsLine(t);
  r.says(ANA, 'one');
  await r.line.pass();
  r.says(ANA, 'not taken in yet');
  assert.deepEqual((await r.ask('POST /forget', { chat: 'p-1234' })).json, { forgotten: 1, whole: true });
  await r.line.pass();
  assert.equal(r.line.people.all().length, 0);
  r.says(BEN);
  await r.line.pass();
  r.gw.revoked = true;
  assert.deepEqual((await r.ask('POST /forget', { all: true })).json, { forgotten: 1, whole: false });
  assert.deepEqual(r.talks(), []);
});

test('a forget does not say that all is gone while a line of theirs could not be taken in', async (t) => {
  const r = await clientsLine(t);
  r.says(ANA);
  await r.line.pass();
  fs.writeFileSync(path.join(r.dir, 'talk', r.talks()[0]), 'no line of ours\n');
  r.says(ANA, 'one more');
  assert.deepEqual((await r.ask('POST /forget', { chat: 'p-1234' })).json, { forgotten: 1, whole: false });
});

test('a forget that could not write the list says so, and can be said again', async (t) => {
  const r = await clientsLine(t);
  r.says(ANA);
  await r.line.pass();
  const disk = fullDisk(t);
  const { status, json } = await r.ask('POST /forget', { chat: 'p-1234' });
  assert.equal(status, 500);
  assert.match(json.error, /the talk is gone.*say it again/);
  disk.restore();
  assert.equal((await r.ask('POST /forget', { chat: 'p-1234' })).json.forgotten, 1);
  assert.ok(!r.file('people.json').includes(ANA.id));
});

test('on the owner\'s word a person\'s talk is gone at once, or everybody\'s; who writes again is new', async (t) => {
  const r = await clientsLine(t);
  r.says(ANA, 'secret'); r.says(BEN);
  await r.line.pass();
  assert.deepEqual((await r.ask('POST /forget', { chat: 'p-1234' })).json, { forgotten: 1, whole: true });
  const disk = () => r.file('people.json') + r.talks().map((f) => r.file(`talk/${f}`)).join('');
  assert.ok(!disk().includes('secret') && !disk().includes(ANA.id) && !disk().includes(ANA.number));
  // What Meta still reports about it brings nobody back.
  r.clock.advance(1000);
  r.gw.addDelivery({ kind: 'status', conversation_id: ANA.id, wa_id: ANA.number, message: { id: 'wamid.out.1', status: 'failed' } });
  r.says(ANA, null, { type: 'reaction', reaction: { message_id: 'wamid.out.1', emoji: '👍' } });
  r.says(ANA, null, { type: 'unsupported', errors: [{ code: 131060, title: 'This message is unavailable' }] });
  await r.runs(2 * MINUTE);
  assert.equal(r.line.people.all().length, 1);
  assert.equal((await r.ask('POST /talk', { chat: 'p-1234' })).status, 404);
  r.says(ANA, 'a new one');
  assert.deepEqual((await r.talk('p-1234')).lines.map((l) => [l.n, l.text]), [[1, 'a new one']]);

  fs.writeFileSync(path.join(r.dir, 'talk', 'left-over.jsonl'), 'secret'); // of nobody whom the list knows
  assert.equal((await r.ask('POST /forget', {})).status, 400, 'nobody is forgotten by a slip');
  assert.equal((await r.ask('POST /forget', { all: true, chat: 'p-1234' })).status, 400, 'one person or everybody');
  assert.equal(r.line.people.all().length, 2);
  assert.deepEqual((await r.ask('POST /forget', { all: true })).json, { forgotten: 2, whole: true });
  assert.deepEqual([r.talks(), JSON.parse(r.file('people.json')).people], [[], {}]);
  r.restart();
  assert.equal(r.line.people.all().length, 0);
});

// --- when the gateway does not answer ----------------------------------------------------

test('without the gateway\'s answer nobody says who waits; the status answers from the files', async (t) => {
  const r = await clientsLine(t);
  r.says(ANA);
  await r.line.pass();
  r.gw.inboxFailures = 1;
  const { status, json } = await r.ask('GET /people');
  assert.equal(status, 502);
  assert.match(json.error, /did not answer/);
  const { json: now } = await r.ask('GET /status');
  assert.deepEqual([now.taking, now.people, now.unread, now.since, now.health.gateway_auth], [true, 1, 1, Math.floor(r.clock.now() / 1000), 'ok']);
  r.gw.revoked = true;
  assert.match((await r.ask('GET /people')).json.error, /gc whatsapp enroll --line clients/);
  assert.equal(r.line.refused(), true);
  r.gw.revoked = false;
  await r.line.pass();
  assert.equal(r.line.refused(), false);
  const fresh = r.open({ credential: '' });
  await assert.rejects(fresh.pass());
  assert.equal((await fresh.routes['GET /healthz']()).json.gateway_auth, 'not enrolled');
});
