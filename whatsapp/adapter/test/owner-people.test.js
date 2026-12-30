// The door of a clients' line (src/owner.js), second part: one person, and the
// figures. The worst: a chat the owner keeps, or somebody who said stop, is answered.

import assert from 'node:assert/strict';
import fs from 'node:fs';
import { test } from 'node:test';
import { ANA, BEN, BIA, NIL, OTHER, T0, doorRig, stopKey } from './owner-rig.js';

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
  r.later(60);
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

const TWIN = { id: 'US.1000000000000666', number: '15559991234' };

test('two with the same last digits: four digits touch nobody, by a command or by the owner\'s line, and the whole number is asked for', async (t) => {
  const r = await doorRig(t);
  await r.opened();
  r.writes(ANA);
  r.writes(TWIN);
  r.owner('keep 1234');
  await r.turn();
  for (const verb of ['keep', 'back', 'stop', 'allow']) {
    const { code, out } = await r.run(verb, { who: '1234' });
    assert.equal(code, 2, `${verb}: ${out}`);
    assert.match(out, /whole number, with \+ and its country code/);
  }
  assert.deepEqual([r.s.chats.size, r.s.stops.size], [0, 0]);
  assert.match(r.logs.join('\n'), /"keep" of the owner's was not taken.*country code/);
  r.owner(`keep +${ANA.number}`);
  r.owner(`keep +${TWIN.number}`);
  await r.turn();
  assert.deepEqual([r.s.chats.get(ANA.id).whose, r.s.chats.get(TWIN.id).whose], ['office', 'office']);
  r.later(60);
  r.owner('give back 1234');
  assert.equal((await r.run('back', { who: 'p-01234' })).code, 4, 'it names two');
  r.later(60);
  r.owner('give back 01234');
  assert.equal((await r.run('back', { who: 'p-01234' })).code, 0);
  assert.equal(r.s.chats.get(TWIN.id).whose, 'office');
});

test('two people with one number: only signs of Meta\'s id name one of them', async (t) => {
  const r = await doorRig(t);
  await r.opened();
  const now = { id: 'US.100000000000cD7k', number: ANA.number }; // somebody new has the number
  for (const who of [ANA, now]) r.writes(who);
  assert.deepEqual([r.people.nameOf(ANA.id), r.people.nameOf(now.id)], ['p-0777', 'p-cD7k']);
  for (const who of ['1234', `+${ANA.number}`]) assert.match((await r.run('keep', { who })).out, /p-0777 or p-cD7k/);
  assert.equal(r.s.chats.size, 0);
  r.owner('keep p-0777\nkeep p-cD7k');
  await r.turn();
  assert.deepEqual([r.s.chats.get(ANA.id)?.whose, r.s.chats.get(now.id)?.whose], ['office', 'office']);
  r.later(60);
  r.owner('give back 1234');
  const both = await r.run('back', { who: '1234' });
  assert.equal(both.code, 2);
  assert.match(both.out, /p-0777 or p-cD7k/);
  assert.equal((await r.run('back', { who: 'p-cD7k' })).code, 4, 'that line names two');
  r.later(60);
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
  r.owner('allow 1234');
  r.later(60);
  const { code, out } = await r.run('stop', { who: 'p-1234' });
  assert.equal(code, 0, out);
  assert.match(out, /every number of this box/);
  assert.equal(r.stopped(ANA), true);
  assert.equal((await r.run('allow', { who: 'p-1234' })).code, 4, 'a line from before the stop takes nothing off');
  r.later(60);
  r.owner('allow 1234');
  const at = r.now();
  r.later(60);
  const freed = await r.run('allow', { who: 'p-1234' });
  assert.equal(freed.code, 0, freed.out);
  assert.deepEqual([r.stopped(ANA), r.s.stops.get(stopKey(ANA.number)).off], [false, at]);
  assert.ok(JSON.parse(fs.readFileSync(r.stopFile(ANA.number), 'utf8')).off, 'on the linked road too');
  assert.match((await r.run('allow', { who: 'p-1234' })).out, /is not on the list/);
});

test('allow somebody whom only the linked road knows, by the digits the list prints or by the whole number', async (t) => {
  for (const who of ['5678', `+${BEN.number}`]) {
    const r = await doorRig(t);
    await r.opened();
    r.saidStop(BEN.number);
    r.later(60);
    assert.equal((await r.run('allow', { who })).code, 4);
    r.owner(`allow ${who}`);
    const { code, out } = await r.run('allow', { who });
    assert.equal(code, 0, out);
    assert.match(out, /is off the list/);
    assert.equal(r.stopped(BEN), false);
  }
});

test('the owner takes an "allow" or a "give back" of somebody unknown here back by the last four digits', async (t) => {
  const r = await doorRig(t);
  await r.opened();
  await r.run('keep', { who: `+${BEN.number}` });
  r.saidStop(BEN.number);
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
  assert.equal(two.code, 2);
  assert.match(two.out, /more than one person.*whole number/);
  const whole = await r.run('allow', { who: `+${BEN.number}` });
  assert.equal(whole.code, 4, 'the owner\'s line names two');
  assert.match(whole.out, /"allow THE WHOLE NUMBER/);
  assert.equal(r.stopped(BEN), true);
  r.later(60);
  r.owner(`allow +${BEN.number}`);
  assert.equal((await r.run('allow', { who: `+${BEN.number}` })).code, 0);
  assert.equal(r.stopped(BEN), false);
  assert.equal(r.s.stops.get('d'.repeat(32)).stopped, true);
});

// --- whom, once more: with 50 new people a day the same four digits come up every few days ---

test('a number with + is that number and no other, whoever has a longer one that ends so', async (t) => {
  const r = await doorRig(t);
  await r.opened();
  const longer = { id: 'US.1000000000000555', number: '912025550123' };
  r.writes(longer);
  assert.equal((await r.run('stop', { who: '+1 202 555-0123' })).code, 0);
  assert.equal((await r.run('keep', { who: '+12025550123' })).code, 0);
  assert.deepEqual([r.s.stops.has(stopKey(longer.number)), r.s.chats.has(longer.id)], [false, false]);
  assert.deepEqual([r.s.stops.has(stopKey('12025550123')), r.s.chats.has('12025550123')], [true, true]);
  await r.run('keep', { who: `+${longer.number}` });
  r.later(60);
  r.owner('give back +1 202 555 0123');
  assert.equal((await r.run('back', { who: `+${longer.number}` })).code, 4, 'the line names the other one');
  assert.equal(r.s.chats.get(longer.id).whose, 'office');
});

test('the signs of Meta\'s id count letter by letter', async (t) => {
  const r = await doorRig(t);
  await r.opened();
  r.writes(NIL);
  r.owner('keep p-ab9Z');
  await r.turn();
  assert.equal((await r.run('keep', { who: 'p-ab9z' })).code, 2);
  assert.equal(r.s.chats.size, 0);
  await r.run('keep', { who: 'p-aB9z' });
  r.later(60);
  r.owner('give back p-aB9z');
  r.later(60);
  r.owner('no, leave p-ab9z with me'); // what takes a word back is read widely
  assert.equal((await r.run('back', { who: 'p-aB9z' })).code, 4);
});

// Four digits are looked up among all whom the box and the gateway know.
for (const [who, there] of [
  ['somebody kept before they wrote', (r) => r.run('keep', { who: `+${TWIN.number}` })],
  ['somebody the office wrote to, whom Meta names by an id alone', (r) => r.s.chats.set(TWIN.id, { whose: 'office', since: r.now(), kept: false, ends: '1234' })],
  ['somebody who said stop on another number of this box', (r) => r.saidStop(TWIN.number)],
  ['somebody whose first line still lies at the gateway', (r) => r.lies(TWIN)],
]) {
  test(`four digits that also fit ${who} touch nobody`, async (t) => {
    const r = await doorRig(t);
    await r.opened();
    r.writes(ANA);
    r.s.chats.set(ANA.id, { whose: 'office', since: r.now(), kept: true });
    await there(r);
    r.later(60);
    const before = structuredClone([[...r.s.chats], [...r.s.stops]]);
    r.owner('keep 1234');
    await r.turn();
    r.later(60);
    r.owner('give back 1234');
    r.owner('allow 1234');
    for (const verb of ['keep', 'back', 'stop', 'allow']) {
      const { code, out } = await r.run(verb, { who: 'p-1234' });
      assert.equal(code, 2, `${verb}: ${out}`);
      assert.match(out, /more than one person.*whole number, with \+ and its country code/);
    }
    assert.deepEqual([[...r.s.chats], [...r.s.stops]], before);
    // Where the other's number is known, one digit more tells the two apart.
    const longer = r.s.chats.has(TWIN.number) || r.people.all().length === 2;
    assert.equal(/ or p-01234/.test((await r.run('keep', { who: 'p-1234' })).out), longer);
    assert.equal((await r.run('keep', { who: 'p-01234' })).code, longer ? 0 : 2);
    // The whole number names one, and the owner's line has to name that one too.
    const two = await r.run('back', { who: `+${ANA.number}` });
    assert.equal(two.code, 4, two.out);
    assert.match(two.out, longer ? /"give back 01234"/ : /"give back THE WHOLE NUMBER/);
    r.later(60);
    r.owner(`give back +${ANA.number}`);
    assert.equal((await r.run('back', { who: `+${ANA.number}` })).code, 0);
    assert.equal(r.s.chats.get(ANA.id).whose, 'assistant');
  });
}

test('stop takes the person whom the last read under that name showed, also when a stop alone has the same digits', async (t) => {
  const r = await doorRig(t);
  await r.opened();
  r.writes(ANA);
  r.saidStop(TWIN.number); // on another number of this box, never here
  const other = structuredClone(r.s.stops.get(stopKey(TWIN.number)));
  const refused = async (who, why) => {
    const { code, out } = await r.run('stop', { who });
    assert.equal(code, 2, `${why}: ${out}`);
    assert.equal(r.stopped(ANA), undefined, why);
  };
  await refused('p-1234', 'nobody was read under that name');
  await r.read('p-1234');
  await refused('1234', 'digits are no name');
  for (const verb of ['keep', 'back', 'allow']) assert.equal((await r.run(verb, { who: 'p-1234' })).code, 2, verb);
  const { code, out } = await r.run('stop', { who: 'p-1234' });
  assert.equal(code, 0, out);
  assert.match(out, /^p-1234 said stop/);
  assert.equal(r.stopped(ANA), true);
  assert.deepEqual(r.s.stops.get(stopKey(TWIN.number)), other, 'the other one is not touched');
});

test('stop asks when the name that was read can be somebody else\'s by now', async (t) => {
  for (const [why, then, name = 'p-1234'] of [
    ['somebody else with these digits wrote', (r) => r.writes(TWIN)],
    ['the owner keeps somebody with these digits', (r) => r.run('keep', { who: `+${TWIN.number}` })],
    ['who was read is forgotten, and somebody new has the name', (r) => { r.people.forget([ANA.id]); r.writes(TWIN); }],
    ['the read called them by a longer name', (r) => r.people.forget([TWIN.id]), 'p-01234'],
  ]) {
    const r = await doorRig(t);
    await r.opened();
    r.writes(ANA);
    if (name !== 'p-1234') r.writes(TWIN);
    await r.read(name);
    r.saidStop('15558881234');
    await then(r);
    const before = [...r.s.stops.keys()];
    const { code, out } = await r.run('stop', { who: 'p-1234' });
    assert.equal(code, 2, `${why}: ${out}`);
    assert.deepEqual([...r.s.stops.keys()], before, why);
  }
});

const MOVED = { ...ANA, number: '15550109999' }; // Ana with a new number

test('a name that changed hands after the read: stop and keep do nothing to whoever has it now, and say so', async (t) => {
  for (const [why, then] of [
    ['somebody who wrote has it', (r) => r.writes(TWIN)],
    ['their first line still lies at the gateway', (r) => r.lies(TWIN)],
    ['somebody who said stop on another number has it', (r) => r.saidStop(TWIN.number)],
    ['two have it, one of them kept before they wrote', async (r) => { await r.run('keep', { who: '+15558881234' }); r.writes(TWIN); }],
    ['two have it, one of them by a stop alone', (r) => { r.saidStop('15558881234'); r.writes(TWIN); }],
    ['nobody has it', () => {}],
  ]) {
    const r = await doorRig(t);
    await r.opened();
    r.writes(ANA);
    await r.read('p-1234');
    r.writes(MOVED);
    await then(r);
    const before = structuredClone([[...r.s.chats], [...r.s.stops]]);
    r.later(60);
    for (const [verb, who] of [['stop', 'p-1234'], ['stop', '1234'], ['keep', 'p-1234']]) {
      const { code, out } = await r.run(verb, { who });
      assert.equal(code, 2, `${why}, ${verb} ${who}: ${out}`);
      assert.match(out, /p-1234 is not any more whom a read under that name showed you.*read first/);
      assert.doesNotMatch(out, /p-91234/, 'no other name is offered');
    }
    assert.deepEqual([[...r.s.chats], [...r.s.stops]], before, why);
    assert.equal((await r.run('stop', { who: 'p-9999' })).code, 0, 'by the name they have now');
    assert.equal(r.stopped(MOVED), true);
  }
});

test('a name that changed hands means the new one after a read of theirs, and in the owner\'s own "keep 1234" at once', async (t) => {
  const r = await doorRig(t);
  await r.opened();
  r.writes(ANA);
  await r.read('p-1234');
  r.writes(MOVED);
  r.writes(TWIN);
  r.owner('keep 1234');
  await r.turn();
  assert.deepEqual([...r.s.chats.keys()], [TWIN.id]);
  r.s.chats.clear();
  await r.read('p-1234');
  assert.equal((await r.run('keep', { who: 'p-1234' })).code, 0);
  assert.deepEqual([...r.s.chats.keys()], [TWIN.id]);
  assert.equal((await r.run('stop', { who: 'p-1234' })).code, 0);
  assert.deepEqual([r.stopped(TWIN), r.stopped(MOVED)], [true, undefined]);
});

test('of somebody known by four digits alone no other digit is taken for theirs', async (t) => {
  const r = await doorRig(t);
  await r.opened();
  r.saidStop('15550201234'); // on another number of this box; only 1234 is known of it
  r.later(60);
  r.owner('allow 91234');
  for (const [who, want] of [['91234', 2], ['5550991234', 2], ['1234', 4]]) {
    const { code, out } = await r.run('allow', { who });
    assert.equal(code, want, `${who}: ${out}`);
    if (want === 2) assert.match(out, /whole number, with \+ and its country code/);
  }
  assert.equal(r.s.stops.get(stopKey('15550201234')).stopped, true);
});

test('beside somebody known by four digits alone a longer number without its + picks nobody', async (t) => {
  // Ana and the other one have the same last five digits, and of the other only four are known.
  for (const other of [(r) => r.saidStop('15550201234'), (r) => r.s.chats.set(TWIN.id, { whose: 'office', since: r.now(), kept: false, ends: '1234' })]) {
    const r = await doorRig(t);
    await r.opened();
    r.writes(ANA);
    r.saidStop(ANA.number);
    r.s.chats.set(ANA.id, { whose: 'office', since: r.now(), kept: true });
    other(r);
    r.later(60);
    const before = structuredClone([[...r.s.chats], [...r.s.stops]]);
    for (const text of ['allow 01234', 'give back 01234', 'keep 01234']) r.owner(text);
    await r.turn();
    for (const verb of ['allow', 'back', 'keep', 'stop']) {
      for (const who of ['p-01234', '5550101234']) {
        const { code, out } = await r.run(verb, { who });
        assert.equal(code, 2, `${verb} ${who}: ${out}`);
        assert.match(out, /whole number, with \+ and its country code/);
      }
    }
    for (const verb of ['allow', 'back']) assert.equal((await r.run(verb, { who: `+${ANA.number}` })).code, 4, 'the owner\'s line can mean either');
    assert.deepEqual([[...r.s.chats], [...r.s.stops]], before);
  }
});

test('whoever was allowed again and is known by nothing else stands in nobody\'s way', async (t) => {
  const freed = { key: stopKey(TWIN.number), ends: '1234', since: T0 - 90, off: T0 - 60, stopped: false, by: 'person' };
  for (const act of [
    async (r) => { r.owner('keep 1234'); await r.turn(); return { code: r.s.chats.get(ANA.id)?.whose === 'office' ? 0 : 9, out: r.logs.join('\n') }; },
    (r) => r.run('keep', { who: 'p-1234' }),
    async (r) => { r.s.chats.set(ANA.id, { whose: 'office', since: T0 - 30, kept: true }); r.owner('give back 1234'); return r.run('back', { who: 'p-1234' }); },
    (r) => r.run('stop', { who: 'p-1234' }),
    async (r) => { r.saidStop(ANA.number, T0 - 30); r.owner('allow 1234'); return r.run('allow', { who: 'p-1234' }); },
  ]) {
    const r = await doorRig(t);
    await r.opened();
    r.writes(ANA);
    r.s.stops.set(freed.key, { ...freed });
    const { code, out } = await act(r);
    assert.equal(code, 0, out);
    assert.deepEqual(r.s.stops.get(freed.key), freed);
  }
  const r = await doorRig(t);
  await r.opened();
  r.s.stops.set(freed.key, { ...freed });
  assert.match((await r.run('allow', { who: '1234' })).out, /is not on the list/, 'and alone they are still found');
});

test('one number written with a gap is never taken for two people', async (t) => {
  const r = await doorRig(t);
  await r.opened();
  const others = [ANA, BEN, { id: 'US.1000000000000444', number: '5511911110123' }, { id: 'US.1000000000000333', number: '15550198765' }];
  for (const who of others) r.writes(who);
  for (const text of ['fico com 98765 0123', 'keep 8765 0123', 'keep 1234 5678', 'keep 1234 5678 9012']) {
    const before = r.logs.length;
    r.owner(text);
    await r.turn();
    assert.equal(r.s.chats.size, 0, text);
    assert.match(r.logs.slice(before).join('\n'), /"keep" of the owner's was not taken.*with \+ and its country code/, text);
    const { code, out } = await r.run('keep', { who: text.replace(/^\D+/, '') });
    assert.equal(code, 2, text);
    assert.match(out, /whole number, with \+ and its country code/);
  }
  // Once somebody with that number has written, it is them; and a comma tells two people apart.
  r.writes(BIA);
  r.owner('fico com 98765 0123');
  r.owner('keep 1234, 5678');
  await r.turn();
  assert.deepEqual([...r.s.chats.keys()].sort(), [ANA.id, BEN.id, BIA.id].sort());
});

test('a whole number with gaps and four digits more is two numbers: nobody is marked for it', async (t) => {
  const r = await doorRig(t);
  await r.opened();
  r.writes(BEN);
  r.owner('keep +1 202 555 0123 5678');
  await r.turn();
  for (const verb of ['keep', 'stop']) {
    const { code, out } = await r.run(verb, { who: '+1 202 555 0123 5678' });
    assert.equal(code, 2);
    assert.match(out, /more than one number/);
  }
  assert.deepEqual([r.s.chats.size, r.s.stops.size], [0, 0]);
  await r.run('keep', { who: 'p-5678' });
  r.later(60);
  r.owner('give back 5678');
  r.later(60);
  r.owner('no, +1 202 555 0123 5678 stay with me');
  assert.equal((await r.run('back', { who: 'p-5678' })).code, 4, 'and it takes a word on either of them back');
});

test('somebody who said stop on another number is kept by the whole number alone, for only that says who it is', async (t) => {
  const r = await doorRig(t);
  await r.opened();
  r.saidStop(BIA.number);
  for (const verb of ['keep', 'back']) {
    const { code, out } = await r.run(verb, { who: '0123' });
    assert.equal(code, 2, out);
    assert.match(out, /only as somebody who said stop.*whole number, with \+ and its country code/);
  }
  assert.equal((await r.run('keep', { who: '+55 11 98765-0123' })).code, 0);
  assert.deepEqual([...r.s.chats.keys()].sort(), ['551187650123', '5511987650123']);
  // Four digits are enough to put them on the list once more, and the list is by that very name.
  assert.equal((await r.run('stop', { who: '0123' })).code, 0);
  assert.deepEqual([...r.s.stops.keys()], [stopKey(BIA.number)]);
});

test('allow somebody whose number Meta hides: the list has them by it, and the gateway alone knows that', async (t) => {
  const r = await doorRig(t);
  await r.opened();
  r.writes(NIL);
  r.s.hides[NIL.id] = '15550107777';
  await r.run('stop', { who: 'p-aB9z' });
  assert.equal(r.s.stops.get(stopKey('15550107777')).stopped, true);
  r.later(60);
  assert.equal((await r.run('allow', { who: 'p-aB9z' })).code, 4);
  r.owner('allow p-aB9z');
  const { code, out } = await r.run('allow', { who: 'p-aB9z' });
  assert.equal(code, 0, out);
  assert.match(out, /is off the list/);
  assert.equal(r.s.stops.get(stopKey('15550107777')).stopped, false);
  // Somebody else without a number, who never said stop.
  r.writes({ id: 'US.100000000000xY7q', number: null });
  r.owner('allow p-xY7q');
  assert.match((await r.run('allow', { who: 'p-xY7q' })).out, /is not on the list/);
});

test('allow: a stop on the linked road that the gateway has not heard of yet counts too', async (t) => {
  const r = await doorRig(t);
  await r.opened();
  r.saidStop(BEN.number);
  r.linkedStop('15559995678');
  r.later(60);
  r.owner('allow 5678');
  const { code, out } = await r.run('allow', { who: '5678' });
  assert.equal(code, 2, out);
  assert.equal(r.stopped(BEN), true);
});

test('allow: a newer stop of the same person is named, and nobody is called allowed who is not', async (t) => {
  for (const when of ['before', 'during']) {
    const r = await doorRig(t);
    await r.opened();
    r.writes(ANA);
    fs.mkdirSync(r.stopFolder, { recursive: true });
    await r.run('stop', { who: 'p-1234' });
    r.later(60);
    r.owner('allow 1234');
    r.later(60);
    if (when === 'before') r.linkedStop(ANA.number);
    else {
      const real = r.line.gateway.stops;
      r.line.gateway.stops = async (change) => { const answer = await real(change); if (change?.stop === false) r.linkedStop(ANA.number); return answer; };
    }
    const { code, out } = await r.run('allow', { who: 'p-1234' });
    assert.equal(code, 4, `${when}: ${out}`);
    const newer = new Date(r.now() * 1000).toISOString().replace('.000', '');
    assert.ok(/stays on the list/.test(out) && out.includes(newer), `${when}: ${out}`);
    assert.equal(r.stopped(ANA), true);
  }
});

test('allow: when the lists of the box cannot be brought together nobody is called allowed', async (t) => {
  const r = await doorRig(t);
  await r.opened();
  r.writes(ANA);
  fs.mkdirSync(r.stopFolder, { recursive: true });
  await r.run('stop', { who: 'p-1234' });
  r.later(60);
  r.owner('allow 1234');
  fs.chmodSync(r.stopFolder, 0o500);
  t.after(() => fs.existsSync(r.stopFolder) && fs.chmodSync(r.stopFolder, 0o700));
  const { code, out } = await r.run('allow', { who: 'p-1234' });
  fs.chmodSync(r.stopFolder, 0o700);
  assert.equal(code, 3, out);
  assert.doesNotMatch(out, /is off the list of those who said stop, by/);
});

test('back a second time makes nobody wait again whose chat is the assistant\'s already', async (t) => {
  const r = await doorRig(t);
  await r.opened();
  r.writes(ANA);
  await r.run('keep', { who: 'p-1234' });
  r.later(60);
  r.owner('give back 1234');
  assert.equal((await r.run('back', { who: 'p-1234' })).code, 0);
  assert.equal(r.people.find('p-1234').unread, 1);
  r.people.settled(ANA.id);
  const again = await r.run('back', { who: 'p-1234' });
  assert.equal(again.code, 0);
  assert.equal(r.people.find('p-1234').unread, 0);
  assert.match(again.out, /nothing changed/);
  r.later(60);
  r.owner('give back 1234');
  await r.run('back', { who: 'p-1234' });
  assert.equal(r.people.find('p-1234').unread, 0, 'nor by a new line');
});

test('a back or an allow whose answer got lost still makes their last line wait, once', async (t) => {
  for (const [first, word, call] of [['keep', 'back', 'chats'], ['stop', 'allow', 'stops']]) {
    const r = await doorRig(t);
    await r.opened();
    r.writes(ANA);
    await r.run(first, { who: 'p-1234' });
    r.people.settled(ANA.id);
    r.later(60);
    r.owner(word === 'back' ? 'give back 1234' : 'allow 1234');
    r.later(60);
    const real = r.line.gateway[call];
    r.line.gateway[call] = async (change) => { const answer = await real(change); if (change) throw Object.assign(new Error('cut off'), { noAnswer: true }); return answer; };
    assert.equal((await r.run(word, { who: 'p-1234' })).code, 3);
    r.line.gateway[call] = real;
    r.restart();
    assert.equal((await r.run(word, { who: 'p-1234' })).code, 0);
    assert.equal(r.people.find('p-1234').unread, 1, word);
    // From when on, for a read tells what stands before it from what is new.
    assert.deepEqual(r.people.find('p-1234').given, { [word]: 1 }, word);
    r.people.settled(ANA.id);
    await r.run(word, { who: 'p-1234' });
    assert.equal(r.people.find('p-1234').unread, 0, word);
  }
});

test('the owner\'s word stands behind the lines that were there when it was written, not when the command ran', async (t) => {
  const r = await doorRig(t);
  await r.opened();
  r.writes(ANA);
  const stands = {};
  let lines = 1;
  for (const [first, word, line] of [['stop', 'allow', 'allow 1234'], ['keep', 'back', 'give back 1234'], ['stop', 'allow', 'allow 1234']]) {
    await r.run(first, { who: 'p-1234' });
    r.later(60);
    r.writes(ANA); // also what came in while they were stopped, or kept
    lines += 1;
    r.owner(line);
    stands[word] = lines;
    r.later(60);
    r.writes(ANA);
    lines += 1;
    assert.equal((await r.run(word, { who: 'p-1234' })).code, 0);
    r.people.heard([{ conversation_id: ANA.id, refused: null }], new Map([[ANA.id, r.people.find('p-1234').said]]));
    assert.deepEqual(r.people.find('p-1234').given, stands, 'the newest of each, and the gateway\'s answer moves none');
  }
});

// Two people whose numbers Meta hides, both stopped; the gateway alone knows whose digits are whose.
async function hiddenStops(t) {
  const r = await doorRig(t);
  await r.opened();
  const OLE = { id: 'US.100000000000cD8y', number: null };
  for (const [who, name, number] of [[NIL, 'p-aB9z', '15550107777'], [OLE, 'p-cD8y', '15550108888']]) {
    r.writes(who);
    r.s.hides[who.id] = number;
    await r.run('stop', { who: name });
  }
  const looks = async () => {
    const asked = new Map(r.people.all().map(({ id, said }) => [id, said]));
    return r.people.heard((await r.line.gateway.window()).windows, asked);
  };
  await looks();
  r.later(60);
  return { r, OLE, looks };
}

test('allowed by the four digits of a hidden number: the second of the owner\'s line decides, and a wish that is newer stays one', async (t) => {
  for (const earlier of [false, true]) {
    const { r, OLE, looks } = await hiddenStops(t);
    r.writes(NIL); // before the owner's line: that settles it too
    r.owner('allow 7777');
    r.later(60);
    r.writes(NIL); // a wish after it
    await looks(); // and the gateway still says stopped
    // Somebody else was allowed by another road a moment ago, and nobody has looked since.
    if (earlier) await r.line.gateway.stops({ to: OLE.id, stop: false, since: r.now() });
    assert.match((await r.run('allow', { who: '7777' })).out, /is off the list/);
    assert.deepEqual([r.people.find('p-aB9z').given, r.people.find('p-aB9z').stopped], [{ allow: 2 }, undefined]);
    assert.deepEqual([r.people.find('p-cD8y').given, r.people.find('p-cD8y').stopped], earlier ? [{ allow: 1 }, undefined] : [undefined, 1]);
    await looks();
    assert.deepEqual(r.people.find('p-aB9z').given, { allow: 2 }, 'the gateway\'s next answer moves nothing');
  }
});

test('allowed by four digits, and nobody can tell who that is: the first sight of the stop decides', async (t) => {
  for (const what of ['another is allowed in the same moment', 'the gateway does not say who', 'the gateway falls silent after it', 'they wrote more than a day ago']) {
    const { r, OLE, looks } = await hiddenStops(t);
    r.writes(NIL);
    await r.run('stop', { who: 'p-aB9z' }); // stopped once more, for the new wish
    r.later(60);
    r.owner('allow 7777');
    r.later(60);
    const { stops, window } = r.line.gateway;
    let looked = 0;
    if (what.startsWith('another')) {
      r.line.gateway.stops = async (change) => {
        const answer = await stops(change);
        if (change?.stop === false) await stops({ to: OLE.id, stop: false, since: change.since });
        return answer;
      };
    } else if (what.startsWith('the gateway')) {
      r.line.gateway.window = async () => {
        looked += 1;
        if (what.endsWith('after it') && looked === 1) return window();
        throw Object.assign(new Error('no answer'), { noAnswer: true });
      };
    }
    if (what.startsWith('they')) r.line.gateway.window = async () => ({ windows: [] });
    assert.match((await r.run('allow', { who: '7777' })).out, /is off the list/, what);
    Object.assign(r.line.gateway, { stops, window });
    await looks();
    assert.deepEqual(r.people.find('p-aB9z').given, { allow: 1 }, what);
  }
});

test('allow leaves the talk as it was of somebody who never said stop, or whose stop was lifted before', async (t) => {
  const r = await doorRig(t);
  await r.opened();
  const settled = async (who) => {
    const { code, out } = await r.run('allow', { who });
    assert.deepEqual([code, /is not on the list/.test(out)], [0, true], out);
    for (const p of r.people.all()) assert.deepEqual([p.unread, p.owing], [0, undefined], who);
  };
  for (const who of [ANA, NIL]) { r.writes(who); r.people.settled(who.id); }
  r.owner('allow 1234');
  r.owner('allow p-aB9z');
  await settled('p-1234');
  await settled('p-aB9z'); // Meta hides the number: only the gateway can say that they are on no list
  r.s.hides[NIL.id] = '15550107777';
  await r.run('stop', { who: 'p-aB9z' });
  r.later(60);
  r.owner('allow p-aB9z');
  assert.match((await r.run('allow', { who: 'p-aB9z' })).out, /is off the list/);
  assert.equal(r.people.find('p-aB9z').unread, 1, 'a stop that was lifted makes them wait');
  r.people.settled(NIL.id);
  await settled('p-aB9z');
});

test('a give-back that was refused is not finished by a later allow, and one that broke off is not lost by it', async (t) => {
  for (const [who, name] of [[NIL, 'p-aB9z'], [ANA, 'p-1234']]) {
    for (const refused of [true, false]) {
      const r = await doorRig(t);
      await r.opened();
      r.writes(who);
      r.people.settled(who.id);
      if (who === ANA) r.s.stops.set(stopKey(ANA.number), { key: stopKey(ANA.number), ends: '1234', since: T0 - 90, off: T0 - 60, stopped: false, by: 'person' });
      await r.run('keep', { who: name });
      r.later(60);
      r.owner(`give back ${name}`);
      r.owner(`allow ${name}`);
      r.later(60);
      const real = r.line.gateway.chats;
      if (refused) r.s.chats.set(who.id, { whose: 'office', since: r.now() - 30 }); // the office wrote after that line
      else r.line.gateway.chats = async (change) => { const answer = await real(change); if (change) throw Object.assign(new Error('cut off'), { noAnswer: true }); return answer; };
      const unread = () => r.people.find(name).unread;
      assert.equal((await r.run('back', { who: name })).code, refused ? 4 : 3);
      r.line.gateway.chats = real;
      assert.match((await r.run('allow', { who: name })).out, /is not on the list/);
      assert.equal(unread(), 0);
      if (refused) r.s.chats.delete(who.id); // its quiet days are over, and it came back by itself
      r.owner(`give back ${name}`);
      const { code, out } = await r.run('back', { who: name });
      assert.deepEqual([code, /nothing changed/.test(out), unread()], refused ? [0, true, 0] : [0, false, 1], out);
    }
  }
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

test('the owner\'s lines count by their own time, not by the order in which they arrived', async (t) => {
  const r = await doorRig(t);
  await r.opened();
  r.writes(ANA);
  await r.run('keep', { who: 'p-1234' });
  r.saidStop(BEN.number);
  r.later(600);
  const old = { at: r.now() - 300 };
  for (const text of ['500 answers a day', 'no, 1234 and 5678 stay as they are']) r.owner(text);
  r.owner('thanks', { at: r.now() - 400 });
  for (const text of ['no limit of answers', 'give back 1234', 'allow 5678']) r.owner(text, old);
  assert.equal((await r.run('set', { name: 'day', value: 'none' })).code, 4);
  assert.equal((await r.run('back', { who: 'p-1234' })).code, 4);
  assert.equal((await r.run('allow', { who: '5678' })).code, 4);
  // Of the same second nobody knows which came first: it is asked for anew.
  for (const lines of [['800 answers a day', 'no limit of answers'], ['no limit of answers', '800 answers a day']]) {
    r.later(60);
    lines.forEach((text) => r.owner(text));
    assert.equal((await r.run('set', { name: 'day', value: 'none' })).code, 4);
  }
  assert.equal(r.s.door.figures.day, 500);
});

test('more answers a day: a newer line that names a figure, a limit or a no takes the older one back', async (t) => {
  for (const [yes, no] of [['no limit of answers', 'No, keep it at 500 a day'], ['sem limite de respostas', 'Não, deixa em 500 por dia'], ['sin límite de respuestas', 'No, déjalo en 500 al día'], ['900 answers a day', 'hmm, wait']]) {
    const r = await doorRig(t);
    await r.opened();
    r.owner(yes);
    r.later(60);
    r.owner(no);
    const value = yes.startsWith('900') ? '900' : 'none';
    const { code, out } = await r.run('set', { name: 'day', value });
    assert.equal(code, 4, no);
    assert.match(out, /alone in a message/);
    assert.equal(r.s.door.figures.day, 500);
    r.later(60);
    r.owner(yes);
    r.later(60);
    for (const text of ['thanks!', '5 lines', 'give back 1234']) r.owner(text); // these say nothing of it
    assert.equal((await r.run('set', { name: 'day', value })).code, 0, yes);
  }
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
