// The door of a clients' line (src/owner.js), first part: the yes and the closing.
// The worst that can happen, in this order: people are answered with no yes of the
// owner's; the owner closed and somebody is still answered. The cases follow the
// linked road's own (wwk/tests/test_door_open.py, test_door_words.py).

import assert from 'node:assert/strict';
import fs from 'node:fs';
import { test } from 'node:test';
import { ANA, OTHER, OWNER, T0, doorRig } from './owner-rig.js';

const words = JSON.parse(fs.readFileSync(new URL('../../door-words.json', import.meta.url), 'utf8'));

// --- where the owner's chat is -----------------------------------------------------

test('the owner\'s chat is one that gc knows, and it is changed only while the door is closed', async (t) => {
  const r = await doorRig(t);
  assert.equal((await r.run('owner', { to: OWNER, lang: 'pt' })).code, 2, 'nobody wrote there');
  await r.named('pt');
  assert.deepEqual([r.door.owner, r.door.lang], [{ road: 'dynasty', conversation_id: OWNER }, 'pt']);
  for (const bad of [{}, { to: OWNER, lang: 'xx' }, { to: OWNER, linked: '/x/wa.py', lang: 'en' }, { linked: 'wa.py', lang: 'en' }, { linked: '/nowhere/wa.py', lang: 'en' }]) assert.equal((await r.run('owner', bad)).code, 2);
  await r.run('open');
  r.owner('hi', { conversation: OTHER });
  assert.equal((await r.run('owner', { to: OTHER, lang: 'en' })).code, 2);
  assert.equal(r.door.owner.conversation_id, OWNER);
});

// --- the yes -------------------------------------------------------------------------

test('the first yes is the sitting: the door opens at once and nothing is asked', async (t) => {
  const r = await doorRig(t);
  await r.named();
  const { code, out } = await r.run('open');
  assert.equal(code, 0, out);
  assert.equal(r.s.door.state, 'open');
  assert.equal(r.s.published.length, 0);
  assert.match((await r.run('open')).out, /is open since 2026-11-04T15:00:05Z/);
  assert.equal(r.posts('/v1/door').length, 1);
});

test('an opening less than one working day after the sitting says so, and opens all the same', async (t) => {
  const HOUR = 3600;
  // T0 is a Wednesday, 15:00 UTC.
  for (const [ago, opensAt, says] of [[1 * HOUR, 0, true], [23 * HOUR, 0, true], [25 * HOUR, 0, false],
    [1 * HOUR, 5 * 24 * HOUR - 2 * HOUR, false], // days later
    [70 * HOUR, 5 * 24 * HOUR - 4 * HOUR, true], // from Friday afternoon to Monday morning
    [74 * HOUR, 5 * 24 * HOUR, false]]) {
    const joined = opensAt && ago > 24 * HOUR ? T0 + opensAt - ago : T0 - ago;
    const r = await doorRig(t, { joined });
    await r.named();
    r.later(opensAt);
    const { code, out } = await r.run('open');
    assert.equal(code, 0, out);
    assert.equal(r.s.door.state, 'open');
    assert.equal(/less than one working day old/.test(out), says, `${new Date(joined * 1000).toISOString()} to ${new Date(r.now() * 1000).toISOString()}`);
  }
});

for (const [why, joined] of [['before the sitting', null], ['when the gateway does not say', undefined]]) {
  test(`${why} the owner is asked, and the door stays closed`, async (t) => {
    const r = await doorRig(t, { joined: joined === undefined ? null : joined });
    if (joined === undefined) delete r.s.door.joined_at;
    await r.named();
    const { code, out } = await r.run('open');
    assert.equal(code, 0, out);
    assert.match(out, /NOTHING IS OPEN YET/);
    assert.equal(r.s.door.state, 'closed');
    assert.equal(r.s.published.length, 1);
  });
}

async function asked(t, lang) {
  const r = await doorRig(t);
  await r.named(lang);
  await r.run('open');
  await r.run('close');
  r.later(60);
  assert.equal((await r.run('open', { session_id: 's-1' })).code, 0);
  r.later(20);
  return r;
}

test('after a close one fixed question goes into the owner\'s own chat, once, in their language', async (t) => {
  const r = await asked(t, 'pt');
  const [question] = r.s.published;
  assert.equal(question.text, words.pt.question.replace('{code}', r.code()));
  assert.match(r.code(), /^[A-HJ-NP-Z][2-9][A-HJ-NP-Z][2-9]$/);
  assert.deepEqual([question.conversation.conversation_id, question.conversation.account_id, question.session_id], [OWNER, 'dynasty', 's-1']);
  // It stands in gc's record of the owner's chat, as what `gc whatsapp publish` sends does.
  assert.equal(r.s.records.filter((x) => x.Kind === 'outbound' && x.Text === question.text).length, 1);
  const again = await r.run('open');
  assert.equal(again.code, 4);
  assert.ok(again.out.includes(r.code()));
  assert.deepEqual([r.s.published.length, r.s.door.state], [1, 'closed']);
});

test('the code alone, in the owner\'s own chat, opens it within one turn', async (t) => {
  for (const say of [(c) => c, (c) => ` ${c.toLowerCase()}. `, (c) => `[redelivery wamid.1: a first copy may have reached you; if you already answered it, do nothing]\n${c}`]) {
    const r = await asked(t);
    r.owner(say(r.code()));
    await r.turn();
    assert.equal(r.s.door.state, 'open');
    assert.equal(r.file().ask, null);
    assert.match((await r.run('open')).out, /is open since/);
  }
});

test('the command finds the owner\'s answer itself, without a turn before it', async (t) => {
  const r = await asked(t);
  r.owner(r.code());
  const { code, out } = await r.run('open');
  assert.equal(code, 0, out);
  assert.equal(r.s.door.state, 'open');
});

test('nothing else opens it', async (t) => {
  const r = await asked(t);
  const c = r.code();
  assert.notEqual(c, 'A2B3');
  for (const text of ['yes', `yes ${c}`, `${c}?`, `${c}\nor not`, 'A2B3', `${c} ${c}`, `ok ${c}`]) r.owner(text);
  r.record('outbound', c); // a word of the assistant's
  r.owner(c, { conversation: OTHER }); // somebody else on the Dynasty number
  r.owner(c, { actor: 'keeper', bot: true }); // the window-keeper posts there too
  r.owner(c, { actor: 'keeper' });
  r.owner(c, { bot: true });
  r.owner(c, { id: 'wamid.9:status:failed' });
  await r.turn();
  const { code } = await r.run('open');
  assert.deepEqual([code, r.s.door.state], [4, 'closed']);
});

test('a code counts for its own question alone', async (t) => {
  const r = await asked(t);
  const old = r.code();
  await r.run('close');
  r.later(60);
  await r.run('open');
  assert.notEqual(r.code(), old);
  r.owner(old);
  await r.turn();
  assert.equal(r.s.door.state, 'closed');
});

test('a new code is none of the last ones, also after a restart', async (t) => {
  const r = await doorRig(t, { joined: null });
  await r.named();
  const codes = [];
  for (const draws of [[1, 1, 1, 1], [1, 1, 1, 1, 2, 2, 2, 2], [2, 2, 2, 2, 1, 1, 1, 1, 3, 3, 3, 3]]) {
    r.s.draws = draws;
    await r.run('open');
    codes.push(r.code());
    await r.run('close');
    r.restart();
  }
  assert.deepEqual(codes, ['B3B3', 'C4C4', 'D5D5']);
});

test('a line after the code that takes it back keeps the door shut, and a new yes needs a new code', async (t) => {
  for (const no of ['no', 'wait', 'cancel', 'don\'t open', 'não, espera', 'peraí', 'ciérralo', '\u{1F44E}', 'close the door']) {
    for (const heard of ['by the command', 'by itself', 'by itself, long before the command']) {
      const r = await asked(t);
      const old = r.code();
      r.owner(old);
      r.later(3);
      r.owner(no);
      r.later(3);
      r.owner(old); // the same code once more is no new yes
      if (heard !== 'by the command') await r.turn();
      if (/long/.test(heard)) { r.later(600); r.restart(); }
      // The command says so once, and asks nobody again in that minute.
      for (const wait of [0, 50]) {
        r.later(wait);
        const { code, out } = await r.run('open');
        assert.match(`${code} ${out}`, /^4 .*took it back.*no question stands any more/, `${no}, ${heard}`);
      }
      assert.deepEqual([r.s.door.state, r.file().ask, r.s.published.length], ['closed', null, 1]);
      r.later(10);
      assert.equal((await r.run('open')).code, 0);
      assert.equal(r.s.published.length, 2);
      assert.notEqual(r.code(), old);
    }
  }
});

test('a yes that was taken back before the sitting is no news after the door was open', async (t) => {
  const r = await doorRig(t, { joined: null });
  await r.named();
  await r.run('open');
  r.owner(r.code());
  r.owner('no, wait');
  await r.turn();
  r.later(600);
  r.s.door.joined_at = r.now();
  assert.match((await r.run('open')).out, /is open since/);
  await r.run('close');
  assert.match((await r.run('open')).out, /NOTHING IS OPEN YET/);
});

test('what is no taking back leaves the yes as it is', async (t) => {
  for (const text of ['keep 1234\nkeep 5678', 'thank you', 'ok, tomorrow I am away', '800 answers a day', '[1 WhatsApp file attached]\n  1. image not saved: too large', '[reaction \u{1F44D} to wamid.2]']) {
    const r = await asked(t);
    r.owner(r.code());
    r.owner(text, { at: r.now() + 1 });
    await r.turn();
    assert.equal(r.s.door.state, 'open', text);
  }
});

test('what takes a code back counts by its own time, and also when it came only while the gateway was away', async (t) => {
  for (const [at, state] of [[-5, 'open'], [0, 'closed'], [5, 'closed']]) {
    const r = await asked(t);
    r.owner(r.code());
    r.owner('no, wait', { at: r.now() + at });
    r.later(10);
    await r.turn();
    assert.equal(r.s.door.state, state, `${at} seconds after the code`);
  }
  // So much came after the code that nobody can tell whether a no is among it.
  const old = await asked(t);
  old.owner(old.code());
  old.owner('no, wait');
  while (old.s.records.length < 205) old.record('outbound', 'x');
  await old.turn();
  assert.deepEqual([old.s.door.state, old.file().ask], ['closed', null]);
  const r = await asked(t);
  r.owner(r.code());
  const real = r.line.gateway.door;
  r.line.gateway.door = async (change) => { if (change?.state === 'open') throw Object.assign(new Error('x'), { status: 500 }); return real(change); };
  await r.turn();
  r.line.gateway.door = real;
  r.later(10);
  r.owner('no, wait');
  await r.turn();
  assert.deepEqual([r.s.door.state, r.file().ask], ['closed', null]);
});

test('a question that surely did not go out does not stand; one whose fate nobody knows does', async (t) => {
  for (const [reason, stands] of [['window_closed', false], ['not_bound', false], ['outcome_unknown', true], ['gateway_unavailable', true]]) {
    const r = await doorRig(t, { joined: null });
    await r.named();
    r.s.answer = { delivered: false, error: 'the reason it gives', metadata: { reason } };
    const { code, out } = await r.run('open');
    assert.equal(code, 3, reason);
    assert.match(out, /the reason it gives/);
    assert.equal(Boolean(r.file().ask), stands, reason);
  }
});

test('with nobody named the first yes still opens, and a later one says what is missing', async (t) => {
  const r = await doorRig(t);
  assert.match((await r.run('open')).out, /gc whatsapp door owner/);
  assert.equal(r.s.door.state, 'open');
  await r.run('close');
  const { code, out } = await r.run('open');
  assert.equal(code, 2);
  assert.match(out, /gc whatsapp door owner/);
  assert.equal(r.s.door.state, 'closed');
});

test('a held door is not opened, and the gateway\'s own sentence is printed', async (t) => {
  const r = await asked(t);
  Object.assign(r.s.door, { state: 'held', why: 'us', words: 'We stopped the assistant on this number ourselves.' });
  const { code, out } = await r.run('open');
  assert.equal(code, 2);
  assert.match(out, /We stopped the assistant on this number ourselves\./);
  // A yes that comes while it is held opens nothing, then or later, and holds up no later word.
  r.owner(r.code());
  r.owner('keep +15550101234');
  await r.turn();
  assert.equal(r.s.chats.get(ANA.number).whose, 'office');
  Object.assign(r.s.door, { state: 'closed', why: 'let_go', words: null });
  await r.turn();
  assert.equal(r.s.door.state, 'closed');
  assert.match((await r.run('open')).out, /NOTHING IS OPEN YET/);
});

test('a door that we held and let go again asks the owner anew, though they never closed it', async (t) => {
  const r = await doorRig(t);
  await r.opened();
  Object.assign(r.s.door, { state: 'closed', why: 'let_go', words: 'The stop is lifted. The door is closed until you open it again.' });
  assert.match((await r.run('open')).out, /NOTHING IS OPEN YET/);
  assert.deepEqual([r.s.door.state, r.s.published.length], ['closed', 1]);
});

test('a gc that does not answer: nobody can tell what the owner wrote, and nothing opens', async (t) => {
  const r = await asked(t);
  r.owner(r.code());
  r.s.gcDown = true;
  assert.equal((await r.run('open')).code, 3);
  assert.equal(r.s.door.state, 'closed');
});

// --- closing -------------------------------------------------------------------------

test('the command closes at once and asks nobody', async (t) => {
  const r = await doorRig(t);
  await r.opened();
  r.s.gcDown = true;
  const { code, out } = await r.run('close');
  assert.equal(code, 0, out);
  assert.equal(r.s.door.state, 'closed');
  assert.match(out, /Only a new yes of your owner's opens it/);
  assert.equal((await r.run('close')).code, 0, 'and again does no harm');
});

test('the owner\'s words close it by themselves within one turn', async (t) => {
  for (const text of ['Close the door', 'please close the door now!', 'FECHE A PORTA', 'pare tudo', 'close the door\nI\'ll answer them myself']) {
    const r = await doorRig(t);
    await r.opened();
    r.owner(text);
    await r.turn();
    assert.equal(r.s.door.state, 'closed', text);
    assert.equal(r.file().history.at(-1).by, 'your owner wrote it');
  }
});

test('what does not close it: other words, the assistant\'s own, and somebody else\'s', async (t) => {
  const r = await doorRig(t);
  await r.opened();
  r.owner('is the door still open?');
  r.record('outbound', 'close the door');
  r.owner('close the door', { conversation: OTHER });
  await r.turn();
  assert.equal(r.s.door.state, 'open');
});

test('a close counts whatever the clocks say: it was written before the yes and comes after it', async (t) => {
  const r = await doorRig(t);
  await r.opened();
  r.owner('close the door', { at: T0 - 600 });
  await r.turn();
  assert.equal(r.s.door.state, 'closed');
});

test('an owner who closes before the first opening is asked too', async (t) => {
  for (const close of [(r) => r.run('close'), async (r) => { r.owner('close the door'); await r.turn(); }]) {
    const r = await doorRig(t);
    await r.named();
    await close(r);
    assert.match((await r.run('open')).out, /NOTHING IS OPEN YET/);
    assert.equal(r.s.door.state, 'closed');
  }
});

test('a close that comes while the command opens wins, wherever the opening stands', async (t) => {
  const r = await doorRig(t);
  await r.named();
  // The gateway takes its time to say how the door stands; the owner closes in between.
  let go;
  r.s.slow = new Promise((resolve) => { go = resolve; });
  const open = r.run('open');
  await new Promise((resolve) => { setTimeout(resolve, 100); });
  assert.equal((await r.run('close')).code, 0);
  go();
  const { code, out } = await open;
  assert.equal(code, 3, out);
  assert.equal(r.s.door.state, 'closed');
});

test('another language for the question leaves no line of the owner\'s unread', async (t) => {
  const r = await doorRig(t);
  await r.opened();
  r.owner('close the door');
  assert.equal((await r.run('owner', { to: OWNER, lang: 'es' })).code, 0);
  assert.equal(r.door.lang, 'es');
  await r.turn();
  assert.equal(r.s.door.state, 'closed');
});

test('a close the gateway does not hear stands, is said, and is tried until it is done', async (t) => {
  const r = await doorRig(t);
  await r.opened();
  r.s.down = true;
  const { code, out } = await r.run('close');
  assert.equal(code, 3);
  assert.match(out, /SEND NOTHING/);
  assert.equal(r.door.closing, true);
  r.restart();
  assert.equal(r.door.closing, true, 'also after a restart');
  await r.turn();
  assert.equal(r.door.closing, true);
  r.s.down = false;
  await r.turn();
  assert.deepEqual([r.s.door.state, r.door.closing], ['closed', false]);
});

test('until a close is carried out this process lets no answer and no read out, whoever asks for one', async (t) => {
  const r = await doorRig(t);
  await r.opened();
  assert.ok((await r.line.gateway.send({ to: ANA.id, type: 'text', text: 'x', idempotency_key: 'k1' })).message_id);
  r.s.down = true;
  await r.run('close');
  r.s.down = false; // it is back, and does not know of the close yet
  for (const act of [() => r.line.gateway.send({ to: ANA.id, type: 'text', text: 'x', idempotency_key: 'k2' }), () => r.line.gateway.read('wamid.1', ANA.id)]) {
    // The words of a closed door, but 403 and not 422: the gateway has not looked the key
    // up, so for a repeat it says nothing of what became of the first try.
    await assert.rejects(act, (err) => err.status === 403 && err.json.error === 'door_closed' && /^The door is closed: .* Nothing was sent\.$/.test(err.json.words));
  }
  assert.equal(r.posts('/v1/send').length, 1);
  assert.equal(r.posts('/v1/read').length, 0);
  await r.turn();
  assert.equal(r.s.door.state, 'closed');
});

test('the owner\'s own close is held the same way, and nothing opens while it waits', async (t) => {
  const r = await doorRig(t);
  await r.opened();
  r.owner('close the door');
  r.s.down = true;
  await r.turn();
  assert.equal(r.door.closing, true);
  r.s.down = false;
  assert.equal((await r.run('open')).code, 0); // it closes first, and then asks anew
  assert.deepEqual([r.s.door.state, r.s.published.length], ['closed', 1]);
});

test('a close in the middle of an opening wins', async (t) => {
  const r = await asked(t);
  let go;
  r.s.hold = new Promise((resolve) => { go = resolve; });
  r.owner(r.code());
  const turn = r.turn();
  await new Promise((resolve) => { setTimeout(resolve, 100); });
  const close = r.run('close');
  await new Promise((resolve) => { setTimeout(resolve, 50); });
  r.s.hold = null;
  go();
  await turn;
  assert.equal((await close).code, 0);
  assert.equal(r.s.door.state, 'closed');
});

test('a close takes a question away', async (t) => {
  for (const close of [(r) => r.run('close'), (r) => r.owner('close the door')]) {
    const r = await asked(t);
    const code = r.code();
    await close(r);
    r.owner(code);
    await r.turn();
    assert.deepEqual([r.s.door.state, r.file().ask], ['closed', null]);
  }
});

test('the lines are read once, in their order, also over a restart and when gc\'s store is put back', async (t) => {
  const r = await doorRig(t);
  await r.opened();
  const kept = r.s.records.length;
  r.owner('keep +15550101234');
  r.owner('keep +15550105678');
  await r.turn();
  r.restart();
  await r.turn();
  assert.equal(r.posts('/v1/chats').length, 2);
  r.gcRestored(kept);
  r.later(60);
  r.owner('close the door');
  await r.turn();
  assert.equal(r.s.door.state, 'closed');
});

test('a close is heard when gc\'s older copy has as many new lines as it lost', async (t) => {
  const r = await doorRig(t);
  await r.opened();
  const kept = r.s.records.length;
  r.owner('one');
  r.owner('two');
  await r.turn();
  r.gcRestored(kept);
  r.later(60);
  r.owner('three');
  r.owner('close the door');
  await r.turn();
  assert.equal(r.s.door.state, 'closed');
});

test('a close does not wait behind a "keep" that the gateway does not take, and is carried out once', async (t) => {
  const r = await doorRig(t);
  await r.opened();
  r.s.chatsFail = true;
  r.owner('keep +1 555 010-1234');
  r.owner('close the door');
  await r.turn();
  assert.equal(r.s.door.state, 'closed');
  await r.turn();
  await r.turn();
  assert.equal(r.posts('/v1/door').filter((b) => b.state === 'closed').length, 1);
  r.s.chatsFail = false;
  await r.turn();
  assert.equal(r.s.chats.get(ANA.number).whose, 'office', 'and the keep comes after it');
});

test('a yes that waits for the gateway is written into the history once', async (t) => {
  const r = await asked(t);
  r.owner(r.code());
  const real = r.line.gateway.door;
  r.line.gateway.door = async (change) => { if (change?.state === 'open') throw Object.assign(new Error('x'), { status: 500 }); return real(change); };
  for (let i = 0; i < 5; i += 1) await r.turn();
  r.line.gateway.door = real;
  await r.turn();
  assert.equal(r.s.door.state, 'open');
  assert.equal(r.file().history.filter((h) => h.what === 'yes').length, 2, 'the sitting and this one');
});

test('after a restored record of exactly one page a new line counts, whatever its hour', async (t) => {
  const r = await doorRig(t);
  await r.opened();
  while (r.s.records.length < 200) r.record('outbound', 'x');
  r.owner('one');
  await r.turn();
  r.gcRestored(200);
  await r.turn();
  r.owner('close the door', { at: r.now() - 600 });
  await r.turn();
  assert.equal(r.s.door.state, 'closed');
});

test('an old "close the door" that gc\'s older copy brings back closes nothing a second time', async (t) => {
  const r = await doorRig(t);
  await r.opened();
  r.owner('close the door');
  await r.turn();
  const kept = r.s.records.length;
  r.later(60);
  await r.run('open');
  r.later(60);
  r.owner(r.code());
  await r.turn();
  assert.equal(r.s.door.state, 'open');
  r.gcRestored(kept);
  await r.turn();
  await r.turn();
  assert.equal(r.s.door.state, 'open');
  r.later(60);
  r.owner('close the door');
  await r.turn();
  assert.equal(r.s.door.state, 'closed');
});
