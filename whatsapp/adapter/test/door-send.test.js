// door-send.test.js — a clients' line: what goes out to a person outside, what
// holds it back, and what is said of a send that was cut off. `restart` is a
// process that ended and came back with its files.

import assert from 'node:assert/strict';
import fs from 'node:fs';
import path from 'node:path';
import { test } from 'node:test';

import { ANA, BEN, DAY, MINUTE } from './clients-rig.js';
import { SAYS, doorLine } from './door-rig.js';
// --- send ------------------------------------------------------------------------

test('send: one message to the person\'s own id under a key of its own, the chat marked read just before, and nothing of it in gc', async (t) => {
  const r = await doorLine(t);
  await r.ready();
  assert.deepEqual(r.gw.reads, [], 'a read marks nothing: a chat that is handed over stays unread');
  const got = await r.send('Ten euros.\n');
  assert.deepEqual([got.exit, got.out], [0, ['sent 15:00:00Z dest=p-1234']]);
  assert.deepEqual(r.gw.reads, ['wamid.in.1']);
  assert.equal(r.gw.sends.length, 1);
  assert.deepEqual([r.gw.sends[0].to, r.gw.sends[0].type, r.gw.sends[0].text], [ANA.id, 'text', 'Ten euros.']);
  assert.ok(r.gw.sends[0].idempotency_key.length >= 32);
  const order = r.gw.requests.map((q) => q.route).filter((x) => x === 'POST /v1/read' || x === 'POST /v1/send');
  assert.deepEqual(order, ['POST /v1/read', 'POST /v1/send']);
  assert.equal(await r.state(), 'quiet');
  assert.deepEqual([r.gc.posts.length, r.gc.outbound.length], [0, 0]);
  assert.ok(!/euros|1234|US\.1|wamid/.test(r.logs.join('\n')), r.logs.join('\n'));
});

test('send: a line that no read has shown is read first, and nothing goes out, not even the read mark', async (t) => {
  const r = await doorLine(t);
  await r.ready();
  r.says(ANA, 'and in blue?');
  const got = await r.send('Ten euros.');
  assert.deepEqual([got.exit, got.out], [4, ['ERR they wrote something that no read has shown you: run gc whatsapp read --chat p-1234 first (nothing sent); dest=p-1234']]);
  assert.equal(r.gw.sends.length + r.gw.reads.length, 0);
  await r.read();
  assert.equal((await r.send('Ten euros.')).exit, 0);
});

test('send: each refusal is the gateway\'s own sentence, asked once, and nothing is left of the try', async (t) => {
  const r = await doorLine(t);
  await r.ready();
  for (const [code, words] of Object.entries(SAYS)) {
    r.refused.set(ANA.id, code);
    const before = r.gw.requests.length;
    const got = await r.send(`An answer, ${code.replace('_', ' ')}`);
    assert.deepEqual([got.exit, got.out], [4, [words]], code);
    const asked = r.gw.requests.slice(before).filter((q) => q.route === 'POST /v1/send' || q.route === 'POST /v1/read');
    assert.equal(asked.length, 1, code);
    assert.deepEqual(Object.keys(r.kept().sends), [], code);
  }
  assert.equal(r.gw.sends.length + r.gw.reads.length, 0);
  // With a line that no read has shown the refusal comes first where a read would show nothing, and the read where it would.
  r.says(ANA, 'more');
  for (const [code, says] of [['office_chat', SAYS.office_chat], ['stopped', SAYS.stopped], ['day_spent', 'no read has shown you']]) {
    r.refused.set(ANA.id, code);
    assert.ok((await r.send('x')).text.includes(says), code);
  }
  assert.equal(r.gw.sends.length + r.gw.reads.length, 0);
});

test('send: the office\'s line that came a moment ago ends the matter', async (t) => {
  const r = await doorLine(t);
  await r.ready();
  const real = r.gw.verdict;
  let asked = 0;
  r.gw.verdict = (id, how) => { // the office's line reaches the gateway between the read mark and the send
    if (!how.read) { asked += 1; r.refused.set(ANA.id, 'office_chat'); }
    return real(id, how);
  };
  const got = await r.send('Ten euros.');
  assert.ok(asked > 0);
  assert.deepEqual([got.exit, got.out], [4, [SAYS.office_chat]]);
  assert.equal(r.gw.sends.length, 0);
  assert.equal((await r.line.routes['POST /talk']({ chat: 'p-1234' })).json.state, 'office');
});

test('"who is this" gets one line, of whatever kind, and then nothing until they write again', async (t) => {
  const r = await doorLine(t);
  await r.ready('hello', 'Hi! Who is this?');
  assert.equal((await r.send('The assistant of the shop. "Stop" ends it.')).exit, 0);
  const id = 'wamid.in.1';
  for (const [verb, body] of [['send', { text: 'Another one.' }], ['react', { id, emoji: 'like' }]]) {
    const got = await r.run(verb, { chat: 'p-1234', ...body });
    assert.deepEqual([got.exit, got.out], [4, ['ERR they asked who this is, and one line of yours stands after that: nothing more until they write again (nothing sent); dest=p-1234']]);
  }
  assert.equal(r.gw.sends.length, 1);
  // One that nobody knows the end of may stand on their phone: it counts too.
  await r.ready('and is this a bot?');
  r.gw.sendBehaviour = ['unknown', 'ok'];
  assert.equal((await r.send('Yes, an assistant.')).exit, 5);
  assert.match((await r.send('Another one.')).text, /they asked who this is, and one line of yours may stand after that/);
  await r.ready('ok thanks, how much is it?');
  for (const text of ['Ten euros.', 'And two for delivery.']) assert.equal((await r.send(text)).exit, 0);
});

test('an answer belongs to the line it was written for, however late it is known', async (t) => {
  // They asked who this is, the answer was cut off, and they wrote again before anybody knew that it went.
  const a = await doorLine(t);
  await a.ready('Who is this?');
  a.gw.sendBehaviour = ['taken', 'ok'];
  assert.equal((await a.send('The assistant of the shop.')).exit, 5);
  a.says(ANA, 'ok, how much is it?');
  await a.line.take();
  await a.read();
  assert.equal(await a.state(), 'read');
  assert.equal((await a.send('Ten euros.')).exit, 0);

  // They ask it while an answer to something else is on its way.
  const b = await doorLine(t);
  await b.ready();
  const real = b.line.gateway.send;
  b.line.gateway.send = async (body) => {
    const answer = await real(body);
    b.says(ANA, 'Is this a bot?');
    await b.line.take();
    return answer;
  };
  assert.equal((await b.send('Ten euros.')).exit, 0);
  b.line.gateway.send = real;
  assert.equal(await b.state(), 'waits');
  await b.read();
  assert.equal(await b.state(), 'read');
  assert.equal((await b.send('Yes, the assistant of the shop.')).exit, 0);
  assert.match((await b.send('Another one.')).text, /they asked who this is/);
});

test('a send whose end is known only after their next line was read answers nothing of that line', async (t) => {
  const r = await doorLine(t);
  await r.ready();
  const real = r.line.gateway.send;
  r.line.gateway.send = async () => { throw Object.assign(new Error('no answer'), { noAnswer: true }); };
  await r.send('Ten euros.');
  r.says(ANA, 'And in blue?');
  await r.read();
  r.line.gateway.send = real;
  await real({ to: ANA.id, idempotency_key: Object.keys(r.kept().sends)[0], type: 'text', text: 'Ten euros.' });
  await r.read();
  assert.equal(await r.state(), 'read');
});

test('send: what the text may be', async (t) => {
  const r = await doorLine(t);
  await r.ready();
  const turned = ['*Ten* euros', 'only (_today_)!', 'was ~12~, now 10', 'the code `x1`', '**Hours**', '*See www.example.com*', '_open: example.com/a_.', 'see:\n```\na\nb\n```'];
  for (const [text, says] of [['', /empty text/], [' \n', /empty text/], [undefined, /empty text/], ['x'.repeat(4097), /4097 characters.*4096/], ...turned.map((x) => [x, /bold, italic/])]) {
    const got = await r.send(text);
    assert.equal(got.exit, 2, String(text).slice(0, 20));
    assert.match(got.text, says);
  }
  assert.equal(r.calls('POST /v1/send').length, 0);
  // What a phone shows as it was written goes out.
  for (const text of ['Write to our_shop@example.com, or see https://example.com/_a_/b\n- open from nine', 'https://example.com/a_', 'in ~ 20 minutes, ~30 at most', 'price_list_2026.pdf', '2 * 3 * 4 = 24, 2*3*4 too', '5* hotel, 4* food', 'one *\ntwo*']) {
    r.says(ANA, 'and?');
    await r.read();
    assert.equal((await r.send(text)).exit, 0, text);
  }
});

test('send: the same text within ten minutes is refused, and --again sends it once more', async (t) => {
  const r = await doorLine(t);
  await r.ready();
  await r.send('Ten euros.');
  r.clock.advance(40 * 1000);
  const got = await r.send('Ten euros.');
  assert.deepEqual([got.exit, got.out], [2, ['ERR this same text went to this chat 40 seconds ago. Read the chat first; if it really must go once more, add --again as the last word (nothing sent); dest=p-1234']]);
  assert.equal((await r.send('Ten euros.', { again: true })).exit, 0);
  r.clock.advance(11 * MINUTE);
  assert.equal((await r.send('Ten euros.')).exit, 0);
  assert.equal(new Set(r.gw.sends.map((s) => s.idempotency_key)).size, 3);
  r.says(BEN, 'and for me?');
  await r.read('p-5678');
  assert.equal((await r.run('send', { chat: 'p-5678', text: 'Ten euros.' })).exit, 0, 'to somebody else it is another line');
});

test('the same words with a quote and without are the same text', async (t) => {
  const r = await doorLine(t);
  await r.ready();
  await r.send('Ten euros.');
  assert.equal((await r.send('Ten euros.', { reply_to: 'wamid.in.1' })).exit, 2);
  assert.equal(r.gw.sends.length, 1);
});

test('two commands at the same moment send one message', async (t) => {
  const r = await doorLine(t);
  await r.ready();
  const got = await Promise.all([r.send('Ten euros.'), r.send('Ten euros.')]);
  assert.deepEqual(got.map((g) => [g.exit, /it had gone out before: nothing went twice/.test(g.text)]), [[0, false], [0, true]]);
  assert.equal(r.gw.sends.length, 1);
});

test('send: a quote names a line of this chat, and what the gateway says about the quote is told', async (t) => {
  const r = await doorLine(t);
  await r.ready();
  const got = await r.send('Ten euros.', { reply_to: 'wamid.in.1' });
  assert.equal(got.text, 'sent 15:00:00Z dest=p-1234 quoting wamid.in.1');
  assert.deepEqual(r.gw.sends[0].context, { message_id: 'wamid.in.1' });
  r.gw.quoteHeaders = { 'x-gc-quoted': 'false', 'x-gc-quote-reason': 'meta_refused' };
  assert.match((await r.send('Two more.', { reply_to: 'wamid.in.1' })).text, /^sent \S+ dest=p-1234, without the quote$/);
  const none = await r.send('Three.', { reply_to: 'wamid.in.77' });
  assert.equal(none.exit, 2);
  assert.match(none.text, /no message with exactly that id/);
  assert.equal(r.gw.sends.length, 2);
});

// --- a send that was cut off -----------------------------------------------------

test('a send that never reached the gateway is no send: after a restart the same command sends it once', async (t) => {
  const r = await doorLine(t);
  await r.ready();
  r.gw.sendBehaviour = ['lost', 'ok'];
  const cut = await r.send('Ten euros.');
  assert.equal(cut.exit, 5);
  assert.match(cut.text, /^UNSURE: the gateway gave no answer.*Run the same command again.*dest=p-1234$/);
  const [key] = Object.keys(r.kept().sends);
  r.restart();
  assert.equal((await r.send('Ten euros.')).exit, 0);
  assert.equal(r.gw.sends.length, 1);
  assert.equal(r.gw.sends[0].idempotency_key, key, 'under the key it was written down with');
});

test('the same command goes through at once where they asked who this is: what never went out is no line', async (t) => {
  const r = await doorLine(t);
  await r.ready('Who is this?');
  r.gw.sendBehaviour = ['lost', 'ok'];
  await r.send('The assistant of the shop.');
  r.clock.advance(20 * 1000);
  assert.equal((await r.send('The assistant of the shop.')).exit, 0);
});

test('other words after one that was cut off wait until its end is known, so that nobody gets both', async (t) => {
  const r = await doorLine(t);
  await r.ready();
  r.gw.sendBehaviour = ['lost', 'ok'];
  await r.send('Ten euros.');
  const got = await r.send('It is ten euros.');
  assert.deepEqual([got.exit, got.out], [4, ['ERR what you sent them at 15:00Z was cut off, and nobody can say yet whether it went out: run this again in a minute (nothing sent); dest=p-1234']]);
  r.clock.advance(MINUTE);
  assert.equal((await r.send('It is ten euros.')).exit, 0);
  assert.deepEqual(r.gw.sends.map((s) => s.text), ['It is ten euros.']);
});

test('a send that went out and was cut off is known after a restart, and does not go twice', async (t) => {
  for (const next of ['read', 'the same', 'another']) {
    const r = await doorLine(t);
    await r.ready();
    r.gw.sendBehaviour = ['taken', 'ok'];
    assert.equal((await r.send('Ten euros.')).exit, 5);
    r.restart();
    assert.equal(await r.state(), 'read');
    if (next === 'read') {
      const got = await r.read();
      assert.deepEqual(r.rows(got).map((l) => [l.who, l.text, l.id]), [['person', 'How much is it?', 'wamid.in.1'], ['assistant', 'Ten euros.', 'wamid.out.1']]);
      assert.equal((await r.send('Ten euros.')).exit, 2);
    } else if (next === 'the same') {
      const got = await r.send('Ten euros.');
      assert.deepEqual([got.exit, got.text], [0, 'sent 15:00:00Z dest=p-1234 (it had gone out before: nothing went twice)']);
    } else {
      for (let i = 0; i < 2; i += 1) {
        const got = await r.send('It is ten euros.');
        assert.deepEqual([got.exit, got.out], [4, ['ERR what you sent them at 15:00Z did go out: run gc whatsapp read --chat p-1234 first (nothing sent); dest=p-1234']]);
        r.restart();
      }
      assert.deepEqual(r.rows(await r.read()).map((l) => l.text), ['How much is it?', 'Ten euros.']);
      assert.equal((await r.send('And two for delivery.')).exit, 0);
    }
    assert.equal(r.gw.sends.filter((s) => s.text === 'Ten euros.').length, 1, next);
    assert.equal(await r.state(), 'quiet');
  }
});

test('what went out is said until a command has heard it, whoever asked the gateway first and however late', async (t) => {
  for (const how of ['another command asked', 'its answer never came', 'a read was cut off']) {
    const r = await doorLine(t);
    await r.ready();
    if (how === 'its answer never came') await r.unheard('send', { chat: 'p-1234', text: 'Ten euros.' });
    else {
      r.gw.sendBehaviour = ['taken', 'ok'];
      await r.send('Ten euros.');
      if (how === 'another command asked') await r.run('people');
      else await r.unheard('read', { chat: 'p-1234' }); // printed for nobody, so /seen never came
    }
    r.restart();
    assert.match((await r.send('It is ten euros.')).text, /did go out: run gc whatsapp read .* first \(nothing sent\)/, how);
    r.clock.advance(11 * MINUTE);
    assert.match((await r.send('Ten euros.')).text, /it had gone out before: nothing went twice/, how);
    assert.equal(r.gw.sends.length, 1, how);
    assert.equal((await r.send('And two for delivery.')).exit, 0, how);
  }
});

test('what cannot be read or written on the box is said with its reason, and nothing is sent', async (t) => {
  const r = await doorLine(t);
  await r.ready();
  fs.writeFileSync(path.join(r.dir, 'talk', r.talks()[0]), 'zebrawords\n');
  for (const [verb, body] of [['send', { text: 'Ten euros.' }], ['read', {}]]) {
    const got = await r.run(verb, { chat: 'p-1234', ...body });
    assert.equal(got.exit, 3, verb);
    assert.match(got.text, /^ERR a talk cannot be read; it is left as it is \(nothing (sent|read)\)$/);
  }
  assert.equal(r.gw.sends.length, 0);
});

test('what was never sent leaves no line in the talk, and the person still wants an answer', async (t) => {
  const r = await doorLine(t);
  await r.ready();
  r.gw.sendBehaviour = ['lost', 'ok'];
  await r.send('Ten euros.');
  r.restart();
  r.clock.advance(MINUTE);
  const got = await r.read();
  assert.deepEqual(r.rows(got).map((l) => l.who), ['person']);
  assert.ok(!/no known end/.test(got.text));
  assert.equal(await r.state(), 'read');
  assert.equal(r.gw.sends.length, 0, 'the question about it sends nothing');
});

test('for a minute a send that the gateway does not know may still be on its way there: that is what is said', async (t) => {
  const r = await doorLine(t);
  await r.ready();
  r.gw.sendBehaviour = ['lost', 'ok'];
  await r.send('Ten euros.');
  assert.match((await r.read()).text, /a line of yours from 15:00Z has no known end/);
  r.clock.advance(MINUTE);
  assert.doesNotMatch((await r.read()).text, /no known end/);
  assert.deepEqual(r.kept().sends, {});
});

test('a line that went out and could not be put into the talk is put there by the next command', async (t) => {
  const r = await doorLine(t);
  await r.ready();
  const real = r.line.people.wrote;
  r.line.people.wrote = () => { throw Object.assign(new Error('the disk is full'), { code: 'ENOSPC' }); };
  assert.equal((await r.send('Ten euros.')).exit, 0);
  r.line.people.wrote = real;
  assert.deepEqual(r.rows(await r.read()).map((l) => l.text), ['How much is it?', 'Ten euros.']);
  assert.equal(r.gw.sends.length, 1);
  assert.equal(await r.state(), 'quiet');
});

test('when Meta itself gave no answer nobody knows: it is said, not sent again, and --again is a new message', async (t) => {
  const r = await doorLine(t);
  await r.ready();
  r.gw.sendBehaviour = ['unknown', 'ok'];
  const first = await r.send('Ten euros.');
  assert.equal(first.exit, 5);
  assert.match(first.text, /^UNSURE: WhatsApp did not say whether it took the line.*dest=p-1234$/);
  r.restart();
  for (let i = 0; i < 2; i += 1) assert.deepEqual([(await r.send('Ten euros.')).exit, r.gw.sends.length], [5, 0]);
  const talk = await r.read();
  assert.match(talk.out.at(-2), /^a line of yours from 15:00Z has no known end/);
  assert.equal(await r.state(), 'read', 'nobody can say that it was answered');
  const keys = Object.keys(r.kept().sends);
  assert.equal((await r.send('Ten euros.', { again: true })).exit, 0);
  assert.ok(!keys.includes(r.gw.sends[0].idempotency_key));
});

test('a second try that does not reach the gateway says nothing about the first', async (t) => {
  const r = await doorLine(t);
  await r.ready();
  r.gw.sendBehaviour = ['taken', 'ok'];
  await r.send('Ten euros.');
  const real = r.line.gateway.send;
  r.line.gateway.send = async () => { throw Object.assign(new Error('no answer: ECONNREFUSED'), { noAnswer: true, notSent: true }); };
  const again = await r.send('Ten euros.');
  assert.equal(again.exit, 5);
  assert.ok(!/nothing sent/.test(again.text), again.text);
  const other = await r.send('Another one.');
  assert.deepEqual([other.exit, /cut off, and nobody can say yet .*nothing sent/.test(other.text)], [4, true], other.text);
  r.line.gateway.send = real;
  assert.match((await r.send('Ten euros.')).text, /it had gone out before/);
  assert.equal(r.gw.sends.length, 1);
});

test('Meta refuses it: nothing went out, it is said with Meta\'s code, and the tool does not try again', async (t) => {
  const r = await doorLine(t);
  await r.ready();
  r.gw.sendBehaviour = [400, 'ok'];
  const got = await r.send('Ten euros.');
  assert.deepEqual([got.exit, got.out], [4, ['ERR Meta refused it (400, code 131000) (nothing sent); dest=p-1234']]);
  assert.equal(r.calls('POST /v1/send').length, 1);
  assert.deepEqual(r.kept().sends, {});
});

test('a send that cannot be written down does not go out', async (t) => {
  const r = await doorLine(t);
  await r.ready();
  fs.mkdirSync(path.join(r.dir, 'sent.json.new')); // the file's new version cannot be made
  const got = await r.send('Ten euros.');
  assert.equal(got.exit, 4);
  assert.match(got.text, /^ERR sent\.json could not be written \(EISDIR\), and nothing goes out that is not written down/);
  assert.equal(r.calls('POST /v1/send').length, 0);
});

test('who is forgotten leaves nothing in sent.json either, an open send least of all', async (t) => {
  const r = await doorLine(t);
  await r.ready();
  r.says(BEN, 'and me?');
  await r.read('p-5678');
  await r.run('send', { chat: 'p-5678', text: 'You too.' });
  r.gw.sendBehaviour = ['lost', 'ok'];
  await r.send('Zebrawords of ours.');
  assert.match(r.file('sent.json'), /Zebra/, 'kept while nobody knows, for the talk');
  await r.ask('POST /forget', { chat: 'p-1234' });
  assert.ok(!r.file('sent.json').includes('Zebra'));
  assert.equal(Object.keys(r.kept().sends).length, 1);
  await r.ask('POST /forget', { all: true });
  assert.deepEqual(r.kept().sends, {});
});

test('an entry of sent.json goes after its day on a quiet line too, and with its person whoever forgot them', async (t) => {
  const r = await doorLine(t);
  const one = () => assert.equal(Object.keys(r.kept().sends).length, 1);
  const sent = async () => { await r.ready('And now?'); assert.equal((await r.send('Ten euros.')).exit, 0); one(); };
  await sent();
  await r.runs(DAY - 60 * MINUTE, 60 * MINUTE);
  one();
  await r.runs(60 * MINUTE, 10 * MINUTE);
  assert.deepEqual(r.kept().sends, {}, 'in the loop');
  await sent();
  r.clock.advance(DAY + MINUTE); // the box was off
  r.restart();
  r.gw.revoked = true;
  await assert.rejects(r.line.pass());
  assert.deepEqual(r.kept().sends, {}, 'at the start, before the gateway answers');
  r.gw.revoked = false;
  await sent();
  r.line.people.forget([ANA.id]); // as the 90 days do
  await r.line.pass();
  assert.deepEqual(r.kept().sends, {}, 'with the person');
});

test('a send that the gateway can still tell about outlives its day, so that the same command later does not send it twice', async (t) => {
  for (const next of ['the same', 'another', 'nobody can tell']) {
    const r = await doorLine(t);
    await r.ready();
    r.gw.sendBehaviour = [next === 'nobody can tell' ? 'unknown' : 'taken', 'ok'];
    assert.equal((await r.send('Ten euros.')).exit, 5);
    await r.runs(2 * DAY, 60 * MINUTE);
    r.restart();
    r.says(ANA, 'Hello?');
    await r.line.pass();
    if (next === 'nobody can tell') { // Meta gave no answer
      assert.deepEqual(r.kept().sends, {});
      continue;
    }
    const real = r.line.gateway.send;
    r.line.gateway.send = async () => { throw Object.assign(new Error('no answer'), { noAnswer: true }); };
    assert.match((await r.send('It is ten euros.')).text, /what you sent them at 2026-11-04T15:00Z was cut off, and nobody can say yet/);
    r.line.gateway.send = real;
    if (next === 'the same') assert.match((await r.send('Ten euros.')).text, /it had gone out before: nothing went twice/);
    else assert.match((await r.send('It is ten euros.')).text, /no read has shown you/);
    assert.deepEqual(r.rows(await r.read()).map((l) => l.text), ['How much is it?', 'Hello?', 'Ten euros.'], next);
    assert.deepEqual(r.kept().sends, {}, 'known now, and its day is over');
    assert.equal(r.gw.sends.length, 1, next);
  }
});

test('sent.json holds no word, no number and no id once the end is known, and nothing after a day', async (t) => {
  const r = await doorLine(t);
  await r.ready();
  await r.send('Zebrawords of ours.');
  const file = path.join(r.dir, 'sent.json');
  const text = fs.readFileSync(file, 'utf8');
  for (const word of ['Zebra', '1234', ANA.id, 'wamid']) assert.ok(!text.includes(word), word);
  assert.equal(fs.statSync(file).mode & 0o777, 0o600);
  r.clock.advance(DAY + MINUTE);
  await r.ready('A new day');
  await r.send('Good morning.');
  assert.equal(Object.keys(r.kept().sends).length, 1);
  fs.writeFileSync(file, '{"sends": Zebrawords');
  assert.throws(() => r.restart(), (err) => /sent\.json cannot be read/.test(err.message) && !err.message.includes('Zebra'));
});

