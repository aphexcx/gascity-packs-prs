// door-shown.test.js — a clients' line: an answer goes only to the person whom a
// read showed under that name, and only when it showed what they say now.

import assert from 'node:assert/strict';
import fs from 'node:fs';
import path from 'node:path';
import { test } from 'node:test';

import { createDoor } from '../src/door.js';
import { ANA, BEN, MINUTE } from './clients-rig.js';
import { doorLine } from './door-rig.js';

const EVA = { id: 'US.1000000000000999', number: '15550991234' }; // ends like Ana's
const MOVED = { ...ANA, number: '15550108888' }; // Ana with a new number: p-1234 is Eva's alone then
const PASSED = 'ERR p-1234 is somebody else now, not whom a read under that name showed you: run gc whatsapp people, and read first (nothing sent); dest=p-1234';

// One of each command that sends, to p-1234 or to who is named.
async function sender(t) {
  const r = await doorLine(t);
  const file = path.join(r.media(), 'plan.txt');
  fs.writeFileSync(file, 'Our plan');
  r.file1 = file;
  r.each = (chat = 'p-1234') => [['send', { chat, text: 'Ten euros.' }], ['send-file', { chat, file }], ['react', { chat, id: 'wamid.in.1', emoji: 'like' }]];
  r.nothingWent = () => assert.deepEqual([r.gw.sends.length, r.gw.reads.length, Object.keys(r.kept().sends).length], [0, 0, 0]);
  return r;
}

test('a name that is somebody else\'s now: no text, file or reaction written for the one goes to the other', async (t) => {
  const r = await sender(t);
  await r.ready();
  r.says(EVA, 'And for me?');
  await r.read('p-91234');
  r.says(MOVED, 'I have a new number');
  await r.line.take();
  for (const how of ['at once', 'after a restart']) {
    for (const [verb, body] of r.each()) {
      const got = await r.run(verb, body);
      assert.deepEqual([got.exit, got.out], [4, [PASSED]], `${verb} ${how}`);
    }
    r.restart();
  }
  r.nothingWent();
  assert.equal(r.gw.uploadCalls.length, 0);
  // A read under that name shows whose it is now, and from then on it means them.
  assert.deepEqual(r.rows(await r.read()).map((l) => l.text), ['And for me?']);
  assert.equal((await r.send('Twelve euros.')).exit, 0);
  await r.read('p-8888');
  assert.equal((await r.run('send', { chat: 'p-8888', text: 'Ten euros.' })).exit, 0);
  assert.deepEqual(r.gw.sends.map((s) => [s.to, s.text]), [[EVA.id, 'Twelve euros.'], [ANA.id, 'Ten euros.']]);
});

test('a name that passes to somebody else in the middle of the command: nothing goes out, also when the file is up already', async (t) => {
  for (const verb of ['send', 'send-file', 'react']) {
    const r = await sender(t);
    await r.ready();
    r.says(EVA, 'And for me?');
    await r.read('p-91234');
    r.says(MOVED, null, { type: 'reaction', reaction: { message_id: 'wamid.in.1', emoji: '👍' } });
    await r.line.take();
    await r.read('p-8888');
    r.says(ANA, null, { type: 'reaction', reaction: { message_id: 'wamid.in.1', emoji: '' } }); // the old number again
    await r.line.take();
    await r.read('p-01234');
    // Now p-01234 is Ana, read. Eva's number comes to end like that while the command runs.
    const passes = () => {
      r.says(MOVED, null, { type: 'reaction', reaction: { message_id: 'wamid.in.1', emoji: '👍' } });
      r.says({ ...EVA, number: '15550201234' }, null, { type: 'reaction', reaction: { message_id: 'wamid.in.2', emoji: '👍' } });
    };
    if (verb === 'send-file') {
      const real = r.line.gateway.upload;
      r.line.gateway.upload = async (...args) => { const got = await real(...args); passes(); return got; };
    } else passes(); // it lies at the gateway: the command's own look brings it in
    const [, body] = r.each('p-01234').find(([v]) => v === verb);
    const got = await r.run(verb, body);
    assert.deepEqual([got.exit, got.out], [4, [PASSED.replaceAll('p-1234', 'p-01234')]], verb);
    assert.equal(r.gw.uploadCalls.length, verb === 'send-file' ? 1 : 0);
    r.nothingWent();
  }
});

test('whom a command means is settled before it waits for its turn: a name that passes on meanwhile sends nothing to the other', async (t) => {
  for (const verb of ['send', 'send-file', 'react']) {
    for (const moves of ['before the command', 'while it waits']) {
      const r = await sender(t);
      await r.ready();
      r.says(EVA, 'And for me?');
      await r.read('p-91234');
      r.says(BEN, 'The plan, please');
      await r.read('p-5678');
      const move = async () => { r.says(MOVED, null, { type: 'reaction', reaction: { message_id: 'wamid.in.1', emoji: '👍' } }); await r.line.take(); };
      if (moves === 'while it waits') { r.says({ ...EVA, number: '15550995555' }, 'My other number'); await r.read('p-5555'); await r.read(); } else await move();
      // A file for somebody else is on its way up, and takes its time.
      const real = r.line.gateway.upload;
      let done;
      const begun = new Promise((begins) => {
        r.line.gateway.upload = async (...args) => { r.line.gateway.upload = real; begins(); await new Promise((d) => { done = d; }); return real(...args); };
      });
      const other = r.run('send-file', { chat: 'p-5678', file: r.file1 });
      await begun;
      const [, body] = r.each().find(([v]) => v === verb);
      const mine = r.run(verb, body);
      if (moves === 'while it waits') { await move(); r.says(EVA, 'The first number again'); await r.read(); } else await r.read('p-91234');
      done();
      assert.equal((await other).exit, 0);
      const got = await mine;
      assert.deepEqual([got.exit, got.out], [4, [PASSED]], `${verb}, ${moves}`);
      assert.deepEqual(r.gw.sends.map((s) => s.to), [BEN.id], `${verb}, ${moves}`);
    }
  }
});

test('the lines of a read count for the person whose they are, also when the name passed on before they were printed', async (t) => {
  const r = await doorLine(t);
  r.says(ANA, 'one');
  const printed = await r.unheard('read', { chat: 'p-1234' });
  r.says(MOVED, null, { type: 'reaction', reaction: { message_id: 'wamid.in.1', emoji: '👍' } });
  r.says(EVA, 'And for me?');
  await r.line.take();
  const { status, json } = await r.shown(printed);
  assert.deepEqual([status, json], [409, { error: 'p-1234 is somebody else now' }]);
  assert.deepEqual(await r.states(), { 'p-8888': 'waits', 'p-1234': 'waits' });
});

test('a name under which no read has shown the chat is read first, and the longer name of the same person too', async (t) => {
  const r = await sender(t);
  await r.ready();
  r.says(EVA, 'And for me?'); // two end like that now
  for (const [verb, body] of r.each('p-01234')) {
    const got = await r.run(verb, body);
    assert.deepEqual([got.exit, got.out], [4, ['ERR no read has shown you this chat as p-01234: run gc whatsapp read --chat p-01234 first (nothing sent); dest=p-01234']], verb);
  }
  r.nothingWent();
  await r.read('p-01234');
  assert.equal((await r.run('send', { chat: 'p-01234', text: 'Ten euros.' })).exit, 0);
  // A longer name than the one that is printed: both count as shown.
  const one = await doorLine(t);
  one.says(ANA, 'one');
  await one.read('p-01234');
  for (const chat of ['p-01234', 'p-1234']) assert.equal((await one.run('send', { chat, text: `To ${chat}` })).exit, 0, chat);
});

test('the hand-over\'s own line goes to the person it names when it is said, whatever they are called by then', async (t) => {
  const r = await doorLine(t);
  await r.ready();
  r.says(EVA, 'And for me?');
  await r.read('p-91234');
  const door = createDoor(r.line, { routes: r.line.routes, files: r.files });
  r.says(MOVED, null, { type: 'reaction', reaction: { message_id: 'wamid.in.1', emoji: '👍' } });
  assert.match(await door.say('p-01234', 'Somebody of the team answers you here.', { read: false }), /^sent \S+ dest=p-8888$/);
  assert.deepEqual(r.gw.sends.map((s) => s.to), [ANA.id]);
  // Whom a command means by a name, for a command that does not send by itself.
  assert.equal(door.whom('p-8888').id, ANA.id);
  assert.throws(() => door.whom('p-1234'), (err) => err.exit === 4 && err.out === PASSED);
});

test('a line that they changed or deleted after the read is read first, as a new one is, and it wakes nobody', async (t) => {
  for (const [type, more, holds] of [
    ['edit', { message: { type: 'text', text: { body: 'No, do not send it' } } }, 'a new wording of a line'], ['revoke', {}, 'they deleted a line']]) {
    const r = await sender(t);
    await r.ready('Send me the plan');
    await r.send('It comes in a minute.');
    const changes = () => r.says(ANA, null, { type, [type]: { original_message_id: 'wamid.in.1', ...more } });
    changes();
    for (const [verb, body] of r.each()) {
      const got = await r.run(verb, body);
      assert.deepEqual([got.exit, got.out], [4, ['ERR they changed or deleted a line after your read: run gc whatsapp read --chat p-1234 first (nothing sent); dest=p-1234']], `${verb} ${type}`);
    }
    assert.deepEqual([r.gw.sends.length, r.gw.reads.length, r.gw.uploadCalls.length], [1, 1, 0]);
    assert.equal(await r.state(), 'quiet', 'nobody waits for an answer to it');
    await r.runs(20 * MINUTE);
    assert.deepEqual(r.wakes(), []);
    // Also when more came behind it than the read was asked for.
    r.says(ANA, null, { type: 'reaction', reaction: { message_id: 'wamid.out.1', emoji: '👍' } });
    const rows = r.rows(await r.read('p-1234', 1));
    assert.ok(rows.some((l) => l.holds === holds && l.about === 'wamid.in.1'), JSON.stringify(rows));
    assert.equal((await r.send('As you like.')).exit, 0);
    // And while a file goes up.
    const real = r.line.gateway.upload;
    r.line.gateway.upload = async (...args) => { const got = await real(...args); changes(); return got; };
    assert.match((await r.run('send-file', { chat: 'p-1234', file: r.file1 })).text, /they changed or deleted a line after your read/);
    assert.equal(r.gw.sends.length, 2);
  }
});

test('a change of theirs opens no way that the gateway has closed: its own words come first', async (t) => {
  const r = await doorLine(t);
  await r.ready();
  r.says(ANA, null, { type: 'revoke', revoke: { original_message_id: 'wamid.in.1' } });
  r.refused.set(ANA.id, 'lines_spent');
  assert.match((await r.send('Ten euros.')).text, /^3 of your lines stand after their last one/);
});
