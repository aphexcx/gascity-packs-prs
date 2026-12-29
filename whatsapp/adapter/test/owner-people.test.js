// The door of a clients' line (src/owner.js), second part: one person, and the
// figures. The worst: a chat the owner keeps, or somebody who said stop, is answered.

import assert from 'node:assert/strict';
import fs from 'node:fs';
import { test } from 'node:test';
import { ANA, BEN, BIA, NIL, OTHER, doorRig, stopKey } from './owner-rig.js';

const words = JSON.parse(fs.readFileSync(new URL('../../door-words.json', import.meta.url), 'utf8'));

// --- one person ------------------------------------------------------------------------

test('keep: the command needs no proof, and the owner\'s own line does it by itself', async (t) => {
  const r = await doorRig(t);
  await r.opened();
  for (const who of [ANA, BEN, NIL]) r.writes(who);
  const { code, out } = await r.run('keep', { who: 'p-1234' });
  assert.equal(code, 0, out);
  assert.match(out, /p-1234: your owner's chat now/);
  assert.deepEqual(r.posts('/v1/chats'), [{ to: ANA.id, whose: 'office', keep: true }]);
  r.owner('Hello\nkeep 5678');
  r.owner('keep p-aB9z', { at: r.now() - 3 });
  await r.turn();
  assert.deepEqual([r.s.chats.get(BEN.id), r.s.chats.get(NIL.id)], [{ whose: 'office', since: r.now(), kept: true }, { whose: 'office', since: r.now() - 3, kept: true }]);
});

test('a keep and a stop hold also when the gateway\'s clock is behind the box\'s', async (t) => {
  const r = await doorRig(t);
  await r.opened();
  for (const who of [ANA, BEN]) r.writes(who);
  r.s.behind = 2; // it refuses a time that is still to come
  r.owner('keep 1234');
  await r.turn();
  assert.equal(r.s.chats.get(ANA.id)?.whose, 'office');
  assert.equal((await r.run('keep', { who: 'p-5678' })).code, 0);
  assert.equal(r.s.chats.get(BEN.id).whose, 'office');
});

test('keep somebody who has not written yet: the whole number, in both spellings of a Brazilian mobile', async (t) => {
  const r = await doorRig(t);
  await r.opened();
  const short = await r.run('keep', { who: '1234' });
  assert.equal(short.code, 2);
  assert.match(short.out, /whole number, with \+ and its country code/);
  const { code, out } = await r.run('keep', { who: '+55 (11) 98765-0123' });
  assert.equal(code, 0, out);
  assert.match(out, /from the first line/);
  assert.ok(!out.includes('98765'), 'no whole number is printed');
  assert.deepEqual([...r.s.chats.keys()].sort(), ['551187650123', '5511987650123']);
  r.writes(BIA);
  await r.run('keep', { who: '11 98765-0123' });
  assert.equal(r.posts('/v1/chats').at(-1).to, BIA.id, 'known by now, in the spelling the owner uses');
});

test('somebody who has not written yet is known by + and the country code alone: without it nothing is marked, and that is said', async (t) => {
  const r = await doorRig(t);
  await r.opened();
  for (const who of ['202 555-0123', '11 98765-0123', '12025550123']) {
    for (const verb of ['keep', 'stop']) {
      const { code, out } = await r.run(verb, { who });
      assert.equal(code, 2, `${verb} ${who}`);
      assert.match(out, /with \+ and its country code/);
    }
  }
  r.owner('fico com 11 98765-0123');
  r.owner('keep 1234 5678');
  await r.turn();
  assert.deepEqual([r.s.chats.size, r.s.stops.size], [0, 0]);
  assert.equal(r.logs.filter((l) => /country code/.test(l)).length, 2);
  r.owner('keep +12025550123 5678');
  await r.turn();
  assert.deepEqual([...r.s.chats.keys()], ['12025550123']);
  assert.equal((await r.run('stop', { who: '+1 202 555-0123' })).code, 0);
});

test('the keep command counts from the gateway\'s own now, and believes only its answer', async (t) => {
  const r = await doorRig(t);
  await r.opened();
  r.writes(ANA);
  r.s.behind = -180; // the box's clock is three minutes slow
  r.s.chats.set(ANA.id, { whose: 'assistant', since: r.now() + 60 });
  assert.equal((await r.run('keep', { who: 'p-1234' })).code, 0);
  assert.equal(r.s.chats.get(ANA.id).whose, 'office');
  r.s.chats.set(ANA.id, { whose: 'assistant', since: r.now() + 9999 });
  const { code, out } = await r.run('keep', { who: 'p-1234' });
  assert.equal(code, 3, out);
});

test('back: only the owner\'s own line, alone, about that very person, and from its own second', async (t) => {
  const r = await doorRig(t);
  await r.opened();
  for (const who of [ANA, BEN]) r.writes(who);
  await r.run('keep', { who: 'p-1234' });
  r.later(60);
  for (const no of [() => {}, () => r.owner('give back 9999'), () => r.owner('give back 5678'), () => r.owner('give back 1234?'), () => r.record('outbound', 'give back 1234'), () => r.owner('give back 1234', { conversation: OTHER }), () => r.owner('give back 1234\nnot yet')]) {
    no();
    const { code, out } = await r.run('back', { who: 'p-1234' });
    assert.equal(code, 4, out);
    assert.match(out, /"give back 1234"/);
  }
  assert.equal(r.s.chats.get(ANA.id).whose, 'office');
  r.owner('Give back 1234, please.');
  const at = r.now();
  r.later(600);
  const { code, out } = await r.run('back', { who: 'p-1234' });
  assert.equal(code, 0, out);
  assert.deepEqual(r.posts('/v1/chats').at(-1), { to: ANA.id, whose: 'assistant', since: at });
  assert.equal(r.people.find('p-1234').unread, 1, 'what stands there is to be looked at');
});

test('a Brazilian mobile kept before they wrote is one person in the list, and given back whole', async (t) => {
  const r = await doorRig(t);
  await r.opened();
  await r.run('keep', { who: '+55 11 98765-0123' });
  assert.equal((await r.run('list')).out.match(/your owner keeps: 0123/g).length, 1);
  r.writes(BIA);
  r.later(60);
  r.owner('give back 0123');
  const { code, out } = await r.run('back', { who: 'p-0123' });
  assert.equal(code, 0, out);
  assert.doesNotMatch((await r.run('list')).out, /0123/);
});

test('back: the newest line about them wins, and a line the office wrote after it', async (t) => {
  const r = await doorRig(t);
  await r.opened();
  r.writes(ANA);
  await r.run('keep', { who: 'p-1234' });
  r.later(60);
  r.owner('give back 1234');
  r.later(60);
  r.owner('no, leave 1234 with me');
  assert.equal((await r.run('back', { who: 'p-1234' })).code, 4);
  r.later(60);
  r.owner('give back 1234');
  r.owner('allow 1234'); // says nothing against it
  r.s.chats.set(ANA.id, { whose: 'office', since: r.now() + 30 }); // by hand, before the command ran
  r.later(60);
  const { code, out } = await r.run('back', { who: 'p-1234' });
  assert.equal(code, 4);
  assert.match(out, /stays the office's/);
});

test('two with the same last digits: a word for one of them is asked for anew, and keep takes both', async (t) => {
  const r = await doorRig(t);
  await r.opened();
  const twin = { id: 'US.1000000000000666', number: '15559991234' };
  r.writes(ANA);
  r.writes(twin);
  assert.equal((await r.run('back', { who: '1234' })).code, 2);
  r.owner('keep 1234');
  await r.turn();
  assert.deepEqual([r.s.chats.get(ANA.id).whose, r.s.chats.get(twin.id).whose], ['office', 'office']);
  r.later(60);
  r.owner('give back 1234');
  assert.equal((await r.run('back', { who: 'p-01234' })).code, 4, 'it names two');
  r.owner('give back 01234');
  assert.equal((await r.run('back', { who: 'p-01234' })).code, 0);
  assert.equal(r.s.chats.get(twin.id).whose, 'office');
});

test('two people with one number: keep holds for both, and only signs of Meta\'s id give one of them back', async (t) => {
  const r = await doorRig(t);
  await r.opened();
  const now = { id: 'US.100000000000cD7k', number: ANA.number }; // somebody new has the number
  for (const who of [ANA, now]) r.writes(who);
  assert.deepEqual([r.people.nameOf(ANA.id), r.people.nameOf(now.id)], ['p-0777', 'p-cD7k']);
  r.owner('keep 1234');
  await r.turn();
  assert.deepEqual([r.s.chats.get(ANA.id)?.whose, r.s.chats.get(now.id)?.whose], ['office', 'office']);
  r.later(60);
  r.owner('give back 1234');
  const both = await r.run('back', { who: '1234' });
  assert.equal(both.code, 2);
  assert.match(both.out, /p-0777 or p-cD7k/);
  assert.equal((await r.run('back', { who: 'p-cD7k' })).code, 4, 'that line names two');
  r.owner('give back p-cD7k');
  assert.equal((await r.run('back', { who: 'p-cD7k' })).code, 0);
  assert.deepEqual([r.s.chats.get(ANA.id).whose, r.s.chats.get(now.id).whose], ['office', 'assistant']);
});

test('a Brazilian mobile that somebody new has: giving one of the two back names no number', async (t) => {
  const r = await doorRig(t);
  await r.opened();
  const now = { id: 'BR.100000000000cD7k', number: BIA.number };
  for (const who of [BIA, now]) r.writes(who);
  await r.run('keep', { who: 'p-cD7k' });
  r.later(60);
  r.owner('give back p-cD7k');
  assert.equal((await r.run('back', { who: 'p-cD7k' })).code, 0);
  assert.deepEqual(r.posts('/v1/chats').filter((b) => b.whose === 'assistant').map((b) => b.to), [now.id]);
});

test('the sentence that keep prints is one that gives the chat back', async (t) => {
  const r = await doorRig(t);
  await r.opened();
  for (const who of [ANA, NIL]) {
    r.writes(who);
    const name = r.people.nameOf(who.id);
    const { out } = await r.run('keep', { who: name });
    r.later(60);
    r.owner(out.match(/"(give back [^"]+)"/)[1]);
    assert.equal((await r.run('back', { who: name })).code, 0, out);
  }
});

test('stop: by the command, on both roads; allow only by the owner\'s own later line', async (t) => {
  const r = await doorRig(t);
  fs.mkdirSync(r.stopFolder, { recursive: true });
  await r.opened();
  r.writes(ANA);
  assert.equal((await r.run('stop', { who: '9999' })).code, 2);
  // The gateway files it under the hash of the number (G3).
  const id = r.s.stops;
  r.owner('allow 1234');
  r.later(60);
  const { code, out } = await r.run('stop', { who: 'p-1234' });
  assert.equal(code, 0, out);
  assert.match(out, /every number of this box/);
  assert.equal(id.get(ANA.id).stopped, true);
  assert.equal((await r.run('allow', { who: 'p-1234' })).code, 4, 'a line from before the stop takes nothing off');
  r.later(60);
  r.owner('allow 1234');
  const at = r.now();
  r.later(60);
  const freed = await r.run('allow', { who: 'p-1234' });
  assert.equal(freed.code, 0, freed.out);
  assert.deepEqual([id.get(ANA.id).stopped, id.get(ANA.id).off], [false, at]);
  assert.match((await r.run('allow', { who: 'p-1234' })).out, /is not on the list/);
});

test('allow somebody whom only the linked road knows, by the digits the list prints', async (t) => {
  const r = await doorRig(t);
  await r.opened();
  r.s.stops.set(stopKey(BEN.number), { key: stopKey(BEN.number), ends: '5678', since: r.now(), off: 0, stopped: true, by: 'box' });
  r.later(60);
  assert.equal((await r.run('allow', { who: '5678' })).code, 4);
  r.owner('allow 5678');
  const { code, out } = await r.run('allow', { who: '5678' });
  assert.equal(code, 0, out);
  assert.equal(r.s.stops.get(stopKey(BEN.number)).stopped, false);
});

test('the owner takes an "allow" or a "give back" of somebody unknown here back by the last four digits', async (t) => {
  const r = await doorRig(t);
  await r.opened();
  await r.run('keep', { who: `+${BEN.number}` });
  r.s.stops.set(stopKey(BEN.number), { key: stopKey(BEN.number), ends: '5678', since: r.now(), off: 0, stopped: true, by: 'box' });
  r.later(60);
  r.owner(`allow ${BEN.number}`);
  r.owner(`give back ${BEN.number}`);
  r.owner('no, 5678 stays as it is');
  for (const verb of ['allow', 'back']) {
    const { code, out } = await r.run(verb, { who: `+${BEN.number}` });
    assert.equal(code, 4, out);
    assert.ok(!out.includes(BEN.number), 'no whole number is printed');
  }
  assert.equal(r.s.stops.get(stopKey(BEN.number)).stopped, true);
});

test('two with the same last digits said stop, and one of them is known here: four digits free nobody', async (t) => {
  const r = await doorRig(t);
  await r.opened();
  r.writes(BEN);
  await r.run('stop', { who: 'p-5678' });
  r.s.stops.set('d'.repeat(32), { key: 'd'.repeat(32), ends: '5678', since: r.now(), off: 0, stopped: true, by: 'person' });
  r.later(60);
  r.owner('allow 5678');
  const two = await r.run('allow', { who: 'p-5678' });
  assert.equal(two.code, 4);
  assert.match(two.out, /more than one person with these last digits said stop.*THE WHOLE NUMBER/);
  assert.equal(r.s.stops.get(BEN.id).stopped, true);
  r.owner(`allow +${BEN.number}`);
  assert.equal((await r.run('allow', { who: 'p-5678' })).code, 0);
  assert.equal(r.s.stops.get(BEN.id).stopped, false);
  assert.equal(r.s.stops.get('d'.repeat(32)).stopped, true);
});

// --- the figures ------------------------------------------------------------------------

test('a figure is changed by the owner\'s newest line about it and by nothing else', async (t) => {
  const r = await doorRig(t);
  await r.opened();
  const figures = () => r.s.door.figures;
  for (const [name, value, line, want] of [['lines', '5', 'send 5 lines', { lines: 5 }], ['day', '800', '800 answers a day', { day: 800 }], ['day', 'none', 'no limit of answers', { day: null }],
    ['quiet-days', '3', 'give back after 3 quiet days', { quiet_days: 3 }], ['quiet-days', 'off', 'no quiet days', { quiet_days: null }]]) {
    const no = await r.run('set', { name, value });
    assert.equal(no.code, 4, no.out);
    r.record('outbound', line);
    r.owner(line, { conversation: OTHER });
    assert.equal((await r.run('set', { name, value })).code, 4, 'nobody else\'s word');
    r.owner(line);
    const { code, out } = await r.run('set', { name, value });
    assert.equal(code, 0, out);
    assert.deepEqual(figures(), { ...figures(), ...want });
    assert.match((await r.run('set', { name, value })).out, /already/);
    r.later(60);
  }
  r.owner('60 answers a day');
  r.owner('no, 60 answers a day is too few');
  const { code, out } = await r.run('set', { name: 'day', value: '60' });
  assert.equal(code, 4);
  assert.match(out, /60 answers a day/);
});

test('what set refuses, and the hour, which needs no line', async (t) => {
  const r = await doorRig(t);
  await r.opened();
  for (const [name, value] of [['lines', '0'], ['lines', '100'], ['lines', 'none'], ['day', '100000'], ['day', '-1'], ['day', '1.5'], ['quiet-days', '0'], ['quiet-days', '366'], ['hour', '24'], ['hour', 'x'], ['people', '60'], ['', '']]) {
    assert.equal((await r.run('set', { name, value })).code, 2, `${name} ${value}`);
  }
  assert.equal(r.door.hour, null);
  assert.equal((await r.run('set', { name: 'hour', value: '18' })).code, 0);
  assert.equal(r.door.hour, 18);
  r.restart();
  assert.equal(r.door.hour, 18);
});

test('the bill is named once, when the day\'s figure goes up', async (t) => {
  const r = await doorRig(t);
  await r.opened();
  const set = async (n) => { r.later(60); r.owner(`${n} answers a day`); return (await r.run('set', { name: 'day', value: String(n) })).out; };
  assert.ok(!(await set(100)).includes(words.en.caution));
  assert.ok((await set(900)).includes(words.en.caution));
  assert.ok(!(await set(950)).includes(words.en.caution));
});
