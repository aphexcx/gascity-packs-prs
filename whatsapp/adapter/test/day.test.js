// day.test.js — the owner's one short message a day (src/day.js, sent by
// src/handover.js): the hour, what is counted, the words, and that it goes once.

import assert from 'node:assert/strict';
import fs from 'node:fs';
import path from 'node:path';
import { test } from 'node:test';

import { dayText, slotOf } from '../src/day.js';
import { ANA, BEN, DAY, HOUR, MINUTE, NIL } from './clients-rig.js';
import { HANDOVER, handoverLine } from './handover-rig.js';

const EN = HANDOVER.en.day;
const since = (text, at = '2026-11-03 18:00') => text.replace('{since}', at);
const at = (text) => Date.parse(text) / 1000;

test('the hour is that of the owner\'s zone, on the days when the clocks change too', () => {
  const day = (now, hour, tz) => new Date(slotOf(at(now), hour, tz) * 1000).toISOString().slice(0, 16);
  assert.equal(day('2026-11-04T21:00:00Z', 18, 'America/Sao_Paulo'), '2026-11-04T21:00');
  assert.equal(day('2026-11-04T20:59:59Z', 18, 'America/Sao_Paulo'), '2026-11-03T21:00');
  assert.equal(day('2026-11-05T01:00:00Z', 18, 'America/Sao_Paulo'), '2026-11-04T21:00');
  assert.equal(day('2026-03-28T20:00:00Z', 18, 'Europe/Madrid'), '2026-03-28T17:00');
  assert.equal(day('2026-03-29T20:00:00Z', 18, 'Europe/Madrid'), '2026-03-29T16:00');
  assert.equal(day('2026-03-29T20:00:00Z', 2, 'Europe/Madrid'), '2026-03-29T01:00');
});

// A day with everything in it: Ana was answered, Ben waits for the team, Nil said stop.
async function busy(t, more) {
  const r = await handoverLine(t);
  r.owned({ hour: 18, ...more });
  await r.set('tz', { value: 'UTC' });
  await r.turn(); // 15:00: the hour is noted
  await r.ready('How much is it?');
  await r.send('Ten euros.');
  r.says(BEN, 'Do you deliver to the island?');
  await r.read('p-5678');
  await r.hand('p-5678', { matter: 'asks for delivery to the island', question: true });
  r.says(NIL, 'stop');
  r.refused.set(NIL.id, 'stopped');
  await r.line.pass();
  r.stops.push({ key: 'k', ends: 'aB9z', stopped: true, since: r.sec(), off: 0, by: 'person' },
    { key: 'l', ends: '1111', stopped: true, since: r.sec() - 2 * 86400, off: 0, by: 'person' },
    { key: 'm', ends: '2222', stopped: false, since: r.sec(), off: r.sec(), by: 'person' });
  await r.turn();
  return r;
}
const FULL = [since(EN.title), 'People who wrote: 3. Answered by me: 1.', `${EN.office.replace('{list}', '5678')}`, `${EN.stops.replace('{list}', 'aB9z')}`];

test('at the owner\'s hour one message goes out, with what the tool has counted', async (t) => {
  const r = await busy(t);
  r.door.health.mark = 'YELLOW';
  const before = r.runs().length;
  r.later(3 * HOUR - 1000);
  await r.turn();
  assert.equal(r.runs().length, before);
  r.later(1000);
  await r.turn();
  const sent = r.runs().slice(before);
  assert.deepEqual(sent.map((x) => x.words), [['send']]);
  assert.deepEqual(sent[0].text.split('\n'), [...FULL, EN.questions, '5678: asks for delivery to the island', EN.month.replace('{n}', 2), EN.mark.YELLOW]);
  for (let i = 0; i < 20; i += 1) { r.later(HOUR); r.restart(); await r.turn(); }
  assert.equal(r.runs().length, before + 1);
});

test('it goes into the owner\'s own chat, also where the team has a group; over the Dynasty number without the questions\' words', async (t) => {
  const group = await busy(t);
  await group.team();
  group.later(3 * HOUR);
  await group.turn();
  assert.deepEqual(group.runs().at(-1).words, ['send']);

  const r = await busy(t, { road: 'dynasty' });
  r.later(3 * HOUR);
  await r.turn();
  assert.deepEqual(r.published.at(-1).text.split('\n'), [...FULL, EN.questions_count.replace('{n}', 1), EN.month.replace('{n}', 2)]);
  assert.ok(!JSON.stringify([r.published, r.gc.posts]).includes('island'));
});

test('the questions of the line that the owner has just read are to be had, and those of the one before are not', async (t) => {
  const r = await busy(t, { road: 'dynasty' });
  r.says({ id: 'US.1000000000003001', number: '15550103001' }, 'a person, please');
  await r.read('p-3001');
  await r.hand('p-3001');
  r.later(3 * HOUR);
  await r.turn();
  r.later(MINUTE);
  const got = (await r.day()).text;
  assert.match(got, /\nThe last one, of 2026-11-04T18:00Z, had these questions:\n5678: asks for delivery to the island\nWhat stands behind a number .*\n/);
  assert.doesNotMatch(got.split('The last one')[0], /island/);
  await r.ready('And on Sundays?');
  await r.hand('p-1234', { question: true, matter: 'asks for Sundays' });
  assert.match((await r.day()).text, /\n1234: asks for Sundays\n[^]*had these questions:\n5678: asks for delivery to the island\nWhat/);
  await r.ask('POST /forget', { chat: 'p-5678' });
  assert.doesNotMatch((await r.day()).text, /5678|had these/);

  const old = await busy(t, { road: 'dynasty' });
  old.later(3 * HOUR);
  await old.turn();
  old.later(DAY);
  await old.turn();
  assert.doesNotMatch((await old.day()).text, /island/);
});

test('a day without a line takes nothing away from the last one that the owner read', async (t) => {
  const r = await busy(t);
  await r.set('empty', { value: 'off' });
  r.later(3 * HOUR);
  await r.turn();
  r.mark(BEN.id, 'office', r.sec() + 1); // the office writes there
  const n = r.runs().length;
  r.later(DAY);
  await r.turn();
  assert.equal(r.runs().length, n);
  assert.match((await r.day()).text, /had these questions:\n5678: asks for delivery/);
});

test('one that did not go out is tried again for twelve hours, and the command says why', async (t) => {
  const r = await busy(t, { road: 'dynasty' });
  const before = r.published.length;
  r.publishing.push('window_closed', 'window_closed');
  r.later(3 * HOUR);
  await r.turn();
  assert.match((await r.day()).text, /THE LAST ONE DID NOT GO OUT YET, and it is tried again: your owner has not written for 24 hours/);
  for (let i = 0; i < 29; i += 1) { r.later(MINUTE); await r.turn(); }
  assert.equal(r.published.length, before);
  r.later(MINUTE);
  await r.turn();
  assert.equal(r.published.length, before + 1);
  assert.doesNotMatch((await r.day()).text, /DID NOT GO OUT/);

  const late = await busy(t);
  const n = late.runs().length;
  late.later(3 * HOUR + 12 * HOUR + 1000);
  late.restart();
  await late.turn();
  assert.equal(late.runs().length, n, 'the box was off: a line of last evening does not come in the morning');
});

test('the Dynasty number does not answer at the hour: the same line, under the same key, until it did', async (t) => {
  for (const [down, then] of [[503, 503], ['gateway_unavailable', 'gateway_unavailable'], [503, 'rate_limited']]) {
    const r = await busy(t, { road: 'dynasty' });
    const before = [r.published.length, r.asked.length];
    r.publishing.push(down, then, then);
    r.later(3 * HOUR);
    for (let i = 0; i < 6; i += 1) { await r.turn(); r.later(15 * MINUTE); if (i === 1) r.restart(); }
    assert.deepEqual([r.published.length, r.asked.length], [before[0] + 1, before[1] + 4], String(down));
    assert.equal(new Set(r.asked.slice(before[1]).map(String)).size, 1);
  }
});

test('gc goes away in the middle of the send: the owner reads one line that day', async (t) => {
  const r = await handoverLine(t);
  r.owned({ road: 'dynasty', hour: 18 });
  await r.set('tz', { value: 'UTC' });
  await r.turn();
  r.later(3 * HOUR);
  r.gcGoes();
  await r.turn();
  await r.gc.up();
  for (let i = 0; i < 4; i += 1) { r.later(15 * MINUTE); await r.turn(); }
  assert.equal(r.published.length, 1);
});

test('the owner\'s chat is another one since the last try: nothing that was written for the linked road goes into gc', async (t) => {
  const r = await busy(t);
  r.later(3 * HOUR);
  const slot = r.sec();
  const state = r.notes();
  Object.assign(state.day, { tried: slot, letter: { slot, gc: false, open: true, key: `day-${slot}`, text: 'asks for delivery to the island', month: null } });
  fs.writeFileSync(`${r.dir}/handover.json`, JSON.stringify(state));
  r.owned({ road: 'dynasty', hour: 18 });
  await r.turn();
  assert.deepEqual(r.published.map((p) => p.text.split('\n')[0]), [since(EN.title)]);
  assert.ok(!JSON.stringify(r.asked).includes('island'));
});

test('the hour moves from the evening to the morning: the next line comes that morning', async (t) => {
  const r = await handoverLine(t);
  r.owned({ hour: 20 });
  await r.set('tz', { value: 'UTC' });
  await r.turn();
  r.later(5 * HOUR + 4000);
  await r.turn();
  assert.equal(r.runs().length, 1);
  await r.ask('POST /door/set', { name: 'hour', value: '8' });
  await r.turn();
  r.later(12 * HOUR - 2000);
  await r.turn();
  assert.equal(r.runs().length, 2);
});

test('a restart in the middle of the send: the line goes at once again, and the linked road\'s tool says when it had gone', async (t) => {
  for (const [ends, runs] of [[[], 1], [['2 ERR this same text went to this chat 40 seconds ago (Enter was pressed then)'], 1]]) {
    const r = await handoverLine(t);
    r.owned({ hour: 18 });
    await r.set('tz', { value: 'UTC' });
    await r.turn();
    r.later(3 * HOUR);
    const slot = r.sec();
    const state = r.notes();
    Object.assign(state.day, { tried: slot, letter: { slot, gc: false, key: `day-${slot}`, text: EN.empty, month: null } });
    fs.writeFileSync(`${r.dir}/handover.json`, JSON.stringify(state));
    r.restart();
    r.ends(...ends);
    r.later(MINUTE);
    await r.turn();
    assert.equal(r.runs().length, 1, 'within the ten minutes in which the tool still knows');
    for (let i = 0; i < 5; i += 1) { await r.turn(); r.later(15 * MINUTE); }
    assert.deepEqual(r.runs().map((x) => x.text), Array(runs).fill(EN.empty));
  }
});

test('what was tried in vain for twelve hours is said, and not as if it were still tried', async (t) => {
  const r = await busy(t);
  r.ends(...Array(60).fill('3 ERR busy'));
  r.later(3 * HOUR);
  for (let i = 0; i < 52; i += 1) { await r.turn(); r.later(15 * MINUTE); }
  const said = (await r.day()).text;
  assert.match(said, /THE LAST ONE DID NOT GO OUT: ERR busy/);
});

test('another zone, or another hour, brings no line at once and no second one that day', async (t) => {
  const r = await handoverLine(t); // 15:00 UTC, midnight in Tokyo
  r.owned({ hour: 18 });
  await r.set('tz', { value: 'UTC' });
  await r.turn();
  await r.set('tz', { value: 'Asia/Tokyo' });
  await r.turn();
  assert.deepEqual(r.runs(), []);
  r.later(18 * HOUR);
  await r.turn();
  assert.equal(r.runs().length, 1, '18:00 in Tokyo');
  assert.equal((await r.ask('POST /door/set', { name: 'hour', value: '22' })).json.code, 0);
  for (let i = 0; i < 8; i += 1) { r.later(HOUR); await r.turn(); }
  assert.equal(r.runs().length, 1);
  for (let i = 0; i < 20; i += 1) { r.later(HOUR); await r.turn(); }
  assert.equal(r.runs().length, 2);
});

test('a thumb is no answer', async (t) => {
  const r = await handoverLine(t);
  r.owned();
  await r.ready('How much is it?');
  await r.run('react', { chat: 'p-1234', id: r.line.people.talk(ANA.id)[0].id, emoji: '👍' });
  assert.match((await r.day()).text, /People who wrote: 1\. Answered by me: 0\./);
});

// The hour is 18:00, and the line of that day goes over the linked road.
async function evening(t, more) {
  const r = await handoverLine(t);
  r.owned({ hour: 18, ...more });
  await r.set('tz', { value: 'UTC' });
  await r.turn();
  return Object.assign(r, {
    last: () => (more?.road === 'dynasty' ? r.published.at(-1) : r.runs().at(-1)).text,
    counts: () => r.last().match(/wrote: (\d+)\. Answered by me: (\d+)/)?.slice(1).map(Number) ?? [0, 0],
  });
}

test('what lies at the gateway at the hour is of this day, what comes later is of the next, and nothing is of two', async (t) => {
  const r = await evening(t);
  r.later(3 * HOUR - 5000);
  r.says(ANA, 'hello');
  const stamp = r.sec();
  r.later(5000);
  await r.turn();
  assert.deepEqual([r.runs().length, r.counts()], [1, [1, 0]]);
  // Meta gives these the hour before, and they come after it.
  r.says(BEN, 'hello', { timestamp: String(stamp) });
  r.says(ANA, 'and on Sunday?', { timestamp: String(stamp) });
  await r.line.pass();
  r.stops.push({ key: 'k', ends: '9999', stopped: true, since: stamp, off: 0, by: 'person' });
  await r.read('p-1234');
  await r.send('Hello! How can I help?');
  r.later(DAY);
  await r.turn();
  assert.deepEqual([r.counts(), /Asked us to stop.*: 9999$/m.test(r.last())], [[2, 1], true]);
  assert.match(r.last(), /^The business's WhatsApp since 2026-11-04 18:00\n/);
  r.later(DAY);
  await r.turn();
  assert.equal(r.last(), since(EN.empty, '2026-11-05 18:00'));
});

test('an answer to a line of the day before is of the day on which it went', async (t) => {
  const r = await evening(t);
  r.says(ANA, 'hello');
  r.later(3 * HOUR);
  await r.turn();
  await r.read('p-1234');
  await r.send('Hello! How can I help?');
  r.later(DAY);
  await r.turn();
  assert.deepEqual(r.counts(), [0, 1]);
});

test('a hand-over in the very second of the count is of one day', async (t) => {
  const r = await evening(t);
  await r.ready('Do you deliver?');
  r.later(3 * HOUR);
  await r.hand('p-1234', { question: true, matter: 'asks for delivery' });
  await r.turn();
  r.later(DAY);
  await r.turn();
  assert.equal(r.runs().filter((x) => x.text.includes(EN.questions)).length, 1);
});

test('a gateway that does not say what came in moves the line to the next look', async (t) => {
  const r = await evening(t);
  r.later(3 * HOUR);
  r.says(ANA, 'hello');
  r.gw.inboxFailures = 1;
  await r.turn();
  assert.deepEqual(r.runs(), []);
  r.later(15 * MINUTE);
  await r.turn();
  assert.deepEqual([r.runs().length, r.counts()], [1, [1, 0]]);
});

test('a question between two tries stands in one day: in this one when it is counted anew, in the next when the words are kept', async (t) => {
  for (const [refusal, days] of [['window_closed', [1, 0]], [503, [0, 1]]]) {
    const r = await evening(t, { road: 'dynasty' });
    r.publishing.push(refusal);
    r.later(3 * HOUR);
    r.says(ANA, 'hello');
    await r.turn();
    r.later(5 * MINUTE);
    await r.read('p-1234');
    await r.hand('p-1234', { question: true });
    r.mark(ANA.id, 'office', r.sec() + 1); // and the office was there at once
    r.later(10 * MINUTE);
    await r.turn();
    const asked = () => Number(r.last().match(/no answer for: (\d+)/)?.[1] ?? 0);
    const first = asked();
    r.later(DAY - 15 * MINUTE);
    await r.turn();
    assert.deepEqual([first, asked()], days, String(refusal));
  }
});

test('whoever is forgotten stands in no list of what was counted', async (t) => {
  const r = await evening(t);
  r.says(ANA, 'hello');
  r.later(3 * HOUR);
  await r.turn();
  assert.ok(r.file('handover.json').includes(ANA.id));
  await r.ask('POST /forget', { chat: 'p-1234' });
  assert.ok(!r.file('handover.json').includes(ANA.id));
  r.says(ANA, 'hello again');
  r.later(DAY);
  await r.turn();
  assert.deepEqual(r.counts(), [1, 0]);
});

test('whoever has no number is named in what was counted only as long as they are kept here', async (t) => {
  const r = await evening(t);
  r.says(NIL, 'stop');
  await r.line.pass();
  r.stops.push({ key: NIL.id, ends: 'aB9z', stopped: true, since: r.sec(), off: 0, by: 'person' });
  r.later(3 * HOUR);
  await r.turn();
  assert.match(r.last(), /stop.*aB9z/i);
  await r.ask('POST /forget', { chat: 'p-aB9z' });
  assert.ok(!r.file('handover.json').includes(NIL.id));
  r.says(ANA, 'hello');
  r.later(DAY);
  await r.turn();
  assert.doesNotMatch(r.last(), /aB9z/, 'and their stop is not counted a second time');
  r.stops[0].since = r.sec(); // allowed again, and then a new one
  r.later(DAY);
  await r.turn();
  assert.match(r.last(), /aB9z/);
});

test('an owner to whom nothing could go for more than a week reads the last seven days, and the line says so', async (t) => {
  const r = await evening(t, { road: 'dynasty' });
  r.later(3 * HOUR);
  await r.turn();
  assert.equal(r.published.length, 1);
  r.publishing.push(...Array(2000).fill('window_closed'));
  const pass = async (days) => { for (let i = 0; i < days * 4; i += 1) { r.later(DAY / 4); await r.turn(); } };
  r.says(NIL, 'hello'); // before those seven days
  await pass(4);
  await r.ready('Do you deliver?');
  await r.hand('p-1234', { question: true, matter: 'asks for delivery' });
  await pass(4);
  r.says(BEN, 'hello');
  await r.line.pass();
  r.publishing.length = 0;
  r.later(DAY);
  await r.turn();
  assert.match(r.last(), /^The business's WhatsApp since 2026-11-06 18:00\nPeople who wrote: 2\. .*\n[^]*no answer for: 1/);
});

test('an hour that is said just now begins with the next one; without an hour nothing goes out', async (t) => {
  const r = await handoverLine(t);
  r.owned();
  await r.set('tz', { value: 'UTC' });
  await r.ready();
  for (let i = 0; i < 26; i += 1) { r.later(HOUR); await r.turn(); }
  assert.deepEqual(r.runs(), []);
  assert.equal((await r.ask('POST /door/set', { name: 'hour', value: '16' })).json.code, 0); // it is 17:00
  await r.turn();
  assert.deepEqual(r.runs(), []);
  r.later(23 * HOUR);
  await r.turn();
  assert.equal(r.runs().length, 1);
});

test('a day on which nothing happened: one line, or none when the owner said so', async (t) => {
  const r = await handoverLine(t);
  r.owned({ hour: 18, lang: 'pt' });
  await r.set('tz', { value: 'UTC' });
  await r.turn();
  r.later(3 * HOUR);
  await r.turn();
  assert.deepEqual(r.runs().map((x) => x.text), [since(HANDOVER.pt.day.empty)]);
  await r.set('empty', { value: 'off' });
  r.later(DAY);
  await r.turn();
  assert.equal(r.runs().length, 1);
  r.later(DAY - HOUR);
  r.says(ANA);
  await r.line.pass();
  r.later(HOUR);
  await r.turn();
  assert.match(r.runs().at(-1).text, /Pessoas que escreveram: 1\. Respondidas por mim: 0\./);
});

const NOTHING = { from: '2026-11-03 18:00', wrote: 0, answered: 0, month: 7, office: [], questions: [], stops: [], door: { state: 'open', opened_at: 1, dropped: 0, health: { mark: 'GREEN' } } };
const text = (more, how) => dayText({ ...NOTHING, ...more, door: { ...NOTHING.door, ...more?.door } }, EN, { matters: true, ...how });

test('a door that is not open is said, and never as "nobody wrote"', () => {
  const held = text({ door: { state: 'held', dropped: 4 } });
  assert.deepEqual(held.split('\n').slice(0, 2), [since(EN.title), EN.held.replace('{n}', 4)]);
  assert.match(text({ wrote: 1, door: { state: 'closed', dropped: 4 } }), /The door is closed, so I answer nobody\. Messages that came in meanwhile: 4\./);
  assert.equal(text({ door: { state: 'closed', dropped: 4 } }), null, 'the owner closed it and knows');
  assert.equal(text({ door: { opened_at: null, state: 'closed' } }), null);
  assert.equal(text({ door: { opened_at: null, state: 'held' } }), null);
  assert.equal(text(), since(EN.empty));
  assert.equal(text({}, { empty: false }), null);
  for (const more of [{ office: ['1'] }, { stops: ['1'] }, { questions: [{ name: '1', matter: 'x' }] }, { door: { health: { mark: 'RED' } } }]) assert.notEqual(text(more, { empty: false }), null);
});

test('a long list is cut and says how many more there are', () => {
  const office = Array.from({ length: 23 }, (_, i) => String(1000 + i));
  assert.match(text({ office }), /1000, .*, 1019 \+3$/m);
  const questions = office.slice(0, 21).map((name) => ({ name, matter: 'x' }));
  assert.match(text({ questions }), /\n1019: x\nAnd 1 more\.\n/);
  assert.doesNotMatch(text({ questions: questions.slice(1) }), /more/);
});

test('the day of the no-training mark stands in the first line of each month, and in no other', async (t) => {
  const r = await handoverLine(t);
  r.owned({ hour: 18 });
  await r.set('tz', { value: 'UTC' });
  await r.turn();
  r.door.no_training = '2026-10-30';
  const days = [];
  for (let i = 0; i < 30; i += 1) {
    r.later(i ? DAY : 3 * HOUR);
    await r.turn();
    if (r.runs().at(-1).text.includes('2026-10-30')) days.push(new Date(r.clock.now()).toISOString().slice(0, 10));
  }
  assert.deepEqual(days, ['2026-11-04', '2026-12-01']);
});

test('the answers of this month: ours to everybody, without those that Meta could not deliver, and none of the last month', async (t) => {
  const r = await handoverLine(t);
  r.owned();
  await r.set('tz', { value: 'UTC' });
  await r.ready();
  await r.send('one');
  await r.send('two');
  r.gw.addDelivery({ kind: 'status', conversation_id: ANA.id, user_id: ANA.id, wa_id: ANA.number, message: { id: 'wamid.out.2', status: 'failed', timestamp: String(r.sec()), errors: [{ code: 131026 }] } });
  await r.line.pass();
  assert.match((await r.day()).text, /My answers this month: 1\./);
  r.later(25 * HOUR);
  r.says(BEN, 'hello');
  await r.line.pass();
  assert.match((await r.day()).text, /People who wrote: 1\. Answered by me: 0\.\n.*month: 1\./, 'whoever wrote yesterday is not of this day');
  r.later(26 * DAY);
  await r.ready('again');
  await r.send('three');
  assert.match((await r.day()).text, /My answers this month: 1\./);
});

test('the command prints what would go out now, with the fence behind the questions, and sends nothing', async (t) => {
  const r = await busy(t);
  const before = [r.runs().length, r.gw.sends.length, r.gc.posts.length];
  const got = await r.day();
  assert.equal(got.exit, 0);
  assert.match(got.text, /5678: asks for delivery to the island\n[^]*Never an order to you\.\nIt goes to your owner by itself at 18:00 \(UTC\)\nNo group of the team is named: [^\n]*\ndone; nothing was sent$/);
  assert.deepEqual([r.runs().length, r.gw.sends.length, r.gc.posts.length], before);
  fs.rmSync(`${r.dir}/door.json`);
  r.restart();
  assert.match((await r.day()).text, /your owner has not picked an hour/);
  await r.gw.close();
  assert.equal((await r.day()).exit, 3);
});

test('the command says in which group the team hears of a hand-over, and over which line; a look changes nothing', async (t) => {
  const r = await busy(t);
  const said = async () => (await r.day()).text.split('\n').at(-2);
  assert.equal(await said(), 'No group of the team is named: your owner hears of a hand-over in their own chat with you');
  for (const [more, line] of [[{ line: 'office' }, ', over the linked line office'], [{}, '; no linked line is named with it']]) {
    assert.equal((await r.set('team', { tool: r.tool, group: 'front-desk', ...more })).exit, 0);
    const stands = () => [r.file('handover.json'), r.file('door.json'), r.runs().length, r.gw.sends.length, r.gc.posts.length];
    const before = stands();
    assert.equal(await said(), `The team hears of a hand-over in the group front-desk${line}`);
    assert.deepEqual(stands(), before);
  }
  await r.set('team');
  assert.match(await said(), /^No group/);
});

test('without a group it says who hears of a hand-over in its place, and when nobody does', async (t) => {
  const r = await handoverLine(t);
  const said = async () => (await r.day()).text.split('\n').at(-2);
  assert.equal(await said(), 'No group of the team is named, and your owner\'s chat is not either (gc whatsapp door owner): NOBODY hears of a hand-over');
  r.owned({ road: 'dynasty' });
  assert.equal(await said(), 'No group of the team is named: your owner hears of a hand-over in their own chat with you, by the last four signs of a number or name alone. Nobody hears that people wait for an answer');
});

test('nobody hears of a hand-over over a linked tool that is refused, neither the group nor the owner, and it says why and runs nothing', async (t) => {
  for (const [settle, whose] of [[(r) => r.team(), 'the team\'s group'], [() => {}, 'your owner\'s chat']]) {
    const r = await handoverLine(t);
    r.owned();
    await settle(r);
    const said = async () => (await r.day()).text.split('\n').at(-2);
    assert.doesNotMatch(await said(), /NOBODY/);
    r.line = r.open({ noTools: [path.dirname(r.tool)] });
    assert.equal(await said(), `NOBODY hears of a hand-over: the linked tool of ${whose} is refused (this one lies in a folder into which a session writes, and no program is run from there)`);
    r.restart();
    fs.rmSync(r.tool);
    assert.equal(await said(), `NOBODY hears of a hand-over: the linked tool of ${whose} is refused (there is no such file)`);
    assert.deepEqual(r.runs(), []);
  }
});

test('a chat waits for the team until the office writes there or the owner gives it back', async (t) => {
  const r = await busy(t);
  assert.match((await r.day()).text, /ending in: 5678/);
  r.later(HOUR);
  r.mark(BEN.id, 'office'); // somebody of the office typed a line
  assert.doesNotMatch((await r.day()).text, /ending in: 5678/);
  assert.match((await r.day()).text, /5678: asks for delivery/, 'the question had no answer all the same');
});
