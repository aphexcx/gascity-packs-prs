import test from 'node:test';
import assert from 'node:assert/strict';
import fs from 'node:fs';
import path from 'node:path';
import { fixture } from './fake.mjs';

const start = async f => (await import('../core.mjs')).createAdapter(f.options);
const msg = (patch = {}) => ({ chat: 'direct', key: 'one', text: 'fixture payload', ...patch });
const group = { chat: 'group', kind: 'group', members: ['fixture-founder', 'external-test'] };
async function setup(t, policy, patch) {
  const f = fixture(t, policy);
  const a = await start(f);
  f.row(patch);
  await a.poll();
  return { f, a };
}

test('journal and posted boundary precede gc, only delivered settles, restart reads receipt', async t => {
  const f = fixture(t);
  const post = f.gc.post;
  f.gc.post = async turn => {
    await post(turn);
    return { delivery: { status: 'pending', receipt_id: 'fixture-receipt' } };
  };
  const a = await start(f);
  f.row();
  await a.poll();
  const [{ turn, saved }] = f.posts;
  assert.equal(saved.journal[turn.dedup_key].state, 'posted');
  assert.equal(f.read('state').journal[turn.dedup_key].state, 'pending');
  assert.match(turn.text, /reply-current/);
  assert.equal(turn.actor.id, f.policy.founders[0]);
  const b = await start(f);
  await b.poll();
  assert.equal(f.read('state').journal[turn.dedup_key].state, 'done');
  await (await start(f)).poll();
  assert.equal(f.posts.length, 1);
});

test('lost gc response waits for backoff and no_route is dead', async t => {
  const f = fixture(t);
  let calls = 0;
  f.gc.post = async () => {
    if (++calls === 1) throw Error('lost');
    return { delivery: { status: 'no_route' } };
  };
  f.row();
  await (await start(f)).poll();
  f.row({ chat: 'unknown', text: 'unopened' });
  const b = await start(f);
  await b.poll();
  assert.equal(calls, 2);
  assert.equal(b.status().held.length, 1);
  assert.equal(b.status().dead.length, 1);
  f.tick();
  await b.poll();
  await (await start(f)).poll();
  assert.deepEqual([calls, b.status().dead.length, f.alerts.map(x => x.kind)], [3, 2, ['dead', 'dead']]);
});

for (const fault of ['failed', 'partial', 'connection error', 'timeout before acceptance',
  'timeout after acceptance', 'kill before post']) {
  test('retry keeps the original turn: ' + fault, async t => {
    const f = fixture(t);
    const calls = [], session = new Set();
    let posted;
    const saved = new Promise(resolve => { posted = resolve; });
    f.gc.post = async turn => {
      calls.push(structuredClone(turn));
      const key = JSON.stringify([turn.conversation, turn.provider_message_id]);
      if (calls.length === 1) {
        if (fault === 'kill before post') { posted(); return new Promise(() => {}); }
        if (fault === 'failed' || fault === 'partial') return { delivery: { status: fault } };
        if (fault === 'timeout after acceptance') session.add(key);
        throw new Error(fault);
      }
      // An already delivered message with a retained receipt suppresses fan-out.
      if (session.has(key)) return { delivery: { status: 'no_route' } };
      session.add(key);
      return { delivery: { status: 'delivered' } };
    };
    f.row();
    const attempt = (await start(f)).poll();
    if (fault === 'kill before post') await saved;
    else await attempt;
    const b = await start(f);
    await b.poll();
    assert.equal(calls.length, 1);
    f.tick();
    await b.poll();
    f.tick(300000);
    await (await start(f)).poll();
    const duplicate = fault === 'timeout after acceptance';
    const entry = f.read('state').journal[calls[0].dedup_key];
    assert.deepEqual([calls.length, session.size, entry.state, f.alerts.map(x => x.kind)],
      [2, 1, duplicate ? 'dead' : 'done', duplicate ? ['dead'] : []]);
    assert.deepEqual(calls[1], calls[0]);
  });
}

test('pending polls its receipt, retries a failed receipt and alerts once for a terminal hold', async t => {
  const f = fixture(t);
  const calls = [];
  f.gc.post = async turn => {
    calls.push(turn);
    if (calls.length === 1) return { delivery: { status: 'pending', receipt_id: 'ticket' } };
    return { delivery: { status: 'pending', terminal: true } };
  };
  let polls = 0;
  f.gc.receipt = async id => {
    assert.equal(id, 'ticket');
    return ++polls === 1 ? { state: 'pending' } : { delivery: { status: 'failed' } };
  };
  f.row();
  const a = await start(f);
  for (let i = 0; i < 3; i++) { await a.poll(); f.tick(); }
  assert.equal(calls.length, 1);
  await a.poll();
  f.tick(300000);
  await (await start(f)).poll();
  assert.deepEqual([polls, calls.length, f.alerts.map(x => x.kind)], [2, 2, ['held']]);
  assert.deepEqual(calls[1], calls[0]);
  assert.deepEqual(Object.keys(f.alerts[0]).sort(), ['at', 'count', 'kind']);
});

test('a lost receipt after an in-flight post resumes the same turn', async t => {
  const f = fixture(t);
  const post = f.gc.post;
  f.gc.post = async turn => {
    await post(turn);
    return { delivery: { status: 'pending', receipt_id: 'lost' } };
  };
  f.gc.receipt = async () => ({ state: 'unknown' });
  f.row();
  const a = await start(f);
  await a.poll();
  await a.poll();
  f.gc.post = post;
  f.tick();
  await (await start(f)).poll();
  assert.equal(f.posts.length, 2);
  assert.deepEqual(f.posts[0].turn, f.posts[1].turn);
  assert.equal(f.read('state').journal[f.posts[0].turn.dedup_key].state, 'done');
});

const member = (delivered_bytes, expected_bytes = 12, status = 'pending') =>
  ({ status, delivered_bytes, expected_bytes });

test('a whole member copy in the post survives restart and a lost receipt', async t => {
  const f = fixture(t);
  const post = f.gc.post;
  f.gc.post = async turn => {
    await post(turn);
    return { delivery: { status: 'pending', receipt_id: 'mixed',
      members: [member(3, 12, 'partial'), member(12, 12, 'delivered')] } };
  };
  f.gc.receipt = async () => ({ state: 'unknown' });
  f.row();
  await (await start(f)).poll();
  const key = f.posts[0].turn.dedup_key;
  assert.equal(f.read('state').journal[key].state, 'pending');
  const a = await start(f);
  await a.poll();
  f.tick();
  await a.poll();
  assert.equal(f.posts.length, 1);
  assert.equal(f.read('state').journal[key].state, 'done');
  assert.equal(a.status().owed, 0);
  assert.deepEqual(f.alerts, []);
});

test('a whole copy confirmed by a pending receipt reaches the session once over three hours', async t => {
  const f = fixture(t);
  const hour = 60 * 60 * 1000;
  const session = [];
  let receipt, expired = 0;
  const post = f.gc.post;
  f.gc.post = async turn => {
    await post(turn);
    if (!receipt) {
      session.push(turn.provider_message_id);
      receipt = { id: 'receipt-' + session.length, at: f.now() };
    }
    return { delivery: { status: 'pending', receipt_id: receipt.id } };
  };
  f.gc.receipt = async id => {
    if (f.now() - receipt.at > hour) {
      receipt = null;
      expired++;
      return { state: 'unknown', receipt_id: id };
    }
    return { state: 'concluded', delivery: { status: 'pending', receipt_id: id, members: [member(12)] } };
  };
  f.row();
  const a = await start(f);
  await a.poll();
  for (let minute = 1; minute <= 180; minute++) {
    f.tick(60000);
    await a.poll();
  }
  assert.deepEqual([f.posts.length, session.length, expired], [1, 1, 1]);
  assert.equal(f.read('state').journal[f.posts[0].turn.dedup_key].state, 'done');
  assert.equal(a.status().owed, 0);
  assert.deepEqual(f.alerts, []);
});

for (const [reason, members] of [
  ['no members', []],
  ['queued for replacement', [member(0)]],
  ['zero expected bytes', [member(0, 0)]],
  ['contradictory counts', [member(13), member(11)]],
  ['missing counts', [{ status: 'pending' }]],
  ['no whole member despite matching totals', [member(12, 12, 'failed')]],
]) {
  test('an expired ambiguous receipt backs off and stops after delivery: ' + reason, async t => {
    const f = fixture(t);
    const post = f.gc.post;
    f.gc.post = async turn => {
      await post(turn);
      return { delivery: { status: 'pending', receipt_id: 'uncertain' } };
    };
    f.gc.receipt = async () => ({ state: 'concluded', delivery: { status: 'pending', members } });
    f.row();
    const a = await start(f);
    await a.poll();
    await a.poll();
    f.gc.receipt = async () => ({ state: 'unknown' });
    await a.poll();
    f.gc.post = post;
    f.tick(1999);
    await a.poll();
    assert.equal(f.posts.length, 1);
    f.tick(1);
    await a.poll();
    f.tick(3600000);
    await a.poll();
    assert.equal(f.posts.length, 2);
    assert.deepEqual(f.posts[1].turn, f.posts[0].turn);
    assert.equal(f.read('state').journal[f.posts[0].turn.dedup_key].state, 'done');
    assert.equal(a.status().owed, 0);
  });
}

test('spent retries leave an owed turn across restart and resume without an operator', async t => {
  const f = fixture(t);
  const since = f.now();
  const calls = [];
  f.gc.post = async turn => { calls.push(turn); throw new Error('timeout'); };
  f.row();
  const a = await start(f);
  await a.poll();
  for (const ms of [2000, 15000, 60000, 120000]) {
    const n = calls.length;
    f.tick(ms - 1);
    await a.poll();
    assert.equal(calls.length, n);
    f.tick(1);
    await a.poll();
  }
  const b = await start(f);
  assert.deepEqual([calls.length, b.status().owed, b.status().owedSince, f.alerts.map(x => x.kind)], [5, 1, since, ['held']]);
  assert.equal(b.status().held.length, 1);
  f.gc.post = async turn => { calls.push(turn); return { delivery: { status: 'delivered' } }; };
  await b.poll();
  assert.deepEqual([calls.length, b.status().owed, b.status().owedSince, f.alerts.length], [6, 0, null, 1]);
  assert.ok(calls.every(turn => turn.dedup_key === calls[0].dedup_key));
  assert.equal(f.read('state').journal[calls[0].dedup_key].state, 'done');
});

test('one turn alerts once even across exhausted cycles and a final refusal', async t => {
  const f = fixture(t);
  f.gc.post = async () => ({ delivery: { status: 'failed' } });
  f.row();
  const a = await start(f);
  for (let i = 0; i < 10; i++) {
    await a.poll();
    f.tick(120000);
  }
  assert.equal(a.status().owed, 1);
  f.gc.post = async () => ({ delivery: { status: 'no_route' } });
  const b = await start(f);
  await b.poll();
  assert.deepEqual([b.status().owed, b.status().dead.length, f.alerts.length], [0, 1, 1]);
});

test('pin gates every reader and doctor, arm gates sends, non-Mac is red', async t => {
  const f = fixture(t);
  fs.unlinkSync(path.join(f.dir, 'pin.json'));
  let calls = 0;
  const inspect = f.reader.inspect;
  f.reader.inspect = () => { calls++; return inspect(); };
  await assert.rejects(start(f), /pin/);
  assert.equal(calls, 0);
  f.write('pin', f.pin);
  f.options.platform = 'linux';
  const off = await start(f);
  assert.equal((await off.doctor()).platform, 'red');
  assert.equal(calls, 0);
  f.options.platform = 'darwin';
  const a = await start(f);
  f.row();
  await a.poll();
  fs.unlinkSync(path.join(f.dir, 'arm.json'));
  await assert.rejects(a.send(msg()), /arm/);
  fs.unlinkSync(path.join(f.dir, 'pin.json'));
  await assert.rejects(a.poll(), /pin/);
  await assert.rejects(a.doctor(), /pin/);
  assert.equal(f.sent.length, 0);
});

test('closed text stays private, groups require actual founder, outside approvals bind one intent', async t => {
  const { f, a } = await setup(t, {}, { ...group, sender: 'external-test', text: 'closed secret' });
  assert.doesNotMatch(JSON.stringify(f.posts), /closed secret/);
  await assert.rejects(a.send(msg({ chat: 'group' })), /closed/);
  await assert.rejects(a.open('group', 'decision'), /direct/);
  f.row(group);
  await a.poll();
  await assert.rejects(a.send(msg({ chat: 'group' })), /word/);
  const req = msg({ chat: 'group', word: 'decision' });
  await a.send(req);
  f.tick();
  await assert.rejects(a.send({ ...req, key: 'two', text: 'different' }), /word/);
  await assert.rejects(a.send({ ...req, key: 'three' }), /word/);
  await assert.rejects(a.send({ ...req, text: 'different' }), /conflict/);
  assert.equal(f.sent.length, 1);
  const [intent] = f.sent[0].saved.sends;
  assert.equal(intent.word, req.word);
  assert.equal(intent.state, 'intent');
  assert.match(intent.hash, /^[a-f0-9]{64}$/);
});

test('fresh membership must agree, missing members never qualify as inside', async t => {
  const { f, a } = await setup(t, {}, { ...group, members: ['fixture-founder', 'member-test'] });
  f.targets.set('group', { ...f.targets.get('group'), ...group });
  await assert.rejects(a.send(msg({ chat: 'group' })), /membership/);
  f.row({ ...group, members: [] });
  await a.poll();
  await assert.rejects(a.send(msg({ chat: 'group', word: 'decision' })), /closed|membership/);
  assert.equal(f.sent.length, 0);
});

test('first contact requires its own word, plain text, daytime, then an answer', async t => {
  const { f, a } = await setup(t);
  await a.open('internal', 'open-ref');
  const first = msg({ chat: 'internal', word: 'first' });
  await assert.rejects(a.send({ ...first, word: undefined }), /word/);
  for (const text of ['https://example.invalid', 'www.example.invalid', 'a.example.invalid/foo'])
    await assert.rejects(a.send({ ...first, text }), /link/);
  await assert.rejects(a.send({ ...first, text: undefined, file: { type: 'text/plain', data: 'eA==' } }), /file/);
  await a.send(first);
  f.tick();
  await assert.rejects(a.send({ ...first, key: 'later', word: 'later' }), /answer/);
  f.row({ chat: 'internal', sender: 'member-test', members: ['member-test'], text: 'answer' });
  await a.poll();
  await a.send(msg({ chat: 'internal', key: 'later' }));
  assert.equal(f.sent.length, 2);
});

for (const cap of ['day', 'chatHour', 'gapMs', 'firstDay', 'firstWeek', 'from', 'until']) {
  test('cap ' + cap + ' holds once without a timed send', async t => {
    const { f, a } = await setup(t, { [cap]: cap === 'gapMs' ? 9000 : cap === 'from' ? 14 : cap === 'until' ? 8 : 1 });
    const first = cap.startsWith('first');
    if (first || ['from', 'until'].includes(cap)) await a.open('other', 'ref-open');
    if (first) await a.open('third', 'ref-next');
    if (first) await a.send(msg({ chat: 'third', word: 'ref-one' }));
    else if (!['from', 'until'].includes(cap)) await a.send(msg());
    f.tick();
    const request = msg({ key: 'next', text: 'second', chat: first || ['from', 'until'].includes(cap) ? 'other' : 'direct', word: 'ref-two' });
    for (let i = 0; i < 2; i++) await assert.rejects(a.send(request), /held/);
    assert.equal(a.status().held.length, 1);
    assert.equal(f.alerts.length, 1);
    f.tick(90000000);
    await a.poll();
    assert.ok(f.sent.length <= 1);
  });
}

test('no broadcast and no second send on concurrent or restarted retry', async t => {
  const { f, a } = await setup(t);
  f.row(group);
  await a.poll();
  await Promise.all([a.send(msg()), a.send(msg())]);
  const b = await start(f);
  await b.send(msg());
  await assert.rejects(b.send(msg({ key: 'new' })), /catching-up/);
  await b.poll();
  f.tick();
  await assert.rejects(b.send(msg({ chat: 'group', key: 'two', word: 'ref' })), /broadcast/);
  assert.equal(f.sent.length, 1);
  assert.equal(f.sent[0].request.service, 'iMessage');
});

for (const found of [true, false]) {
  test('crash after handoff reconciles once, row found = ' + found, async t => {
    const { f, a } = await setup(t);
    await a.send(msg());
    f.write('state', f.sent[0].saved);
    if (!found) f.rows.length = 0;
    const b = await start(f);
    await b.poll();
    assert.equal((await b.send(msg())).state, found ? 'delivered' : 'unsure');
    if (!found) {
      await b.resolve('one', 'sent');
      assert.equal((await b.send(msg())).state, 'sent');
    }
    assert.equal(f.sent.length, 1);
  });
}

test('unsure limit latches once and forbids further sends across restart', async t => {
  const f = fixture(t);
  f.options.sender = () => {};
  const a = await start(f);
  f.row();
  await a.poll();
  for (const key of ['k1', 'k2']) {
    assert.equal((await a.send(msg({ key }))).state, 'unsure');
    f.tick();
  }
  const b = await start(f);
  await assert.rejects(b.send(msg()), /wire/);
  assert.equal(f.alerts.length, 1);
  assert.ok(fs.existsSync(path.join(f.dir, 'tripwire.json')));
  assert.equal((await b.doctor()).wire, 'red');
});

for (const [reason, patch] of Object.entries({
  account: { account: 'foreign' }, line: { line: 'foreign' }, green: { mine: true, service: 'SMS' },
  failed: { mine: true, error: 9 }, old: { at: 1 }, edit: { event: 'edit', id: 11 },
})) {
  test('trip on ' + reason + ' without forwarding', async t => {
    const { f, a } = await setup(t);
    f.row({ ...patch, text: 'must stay private' });
    await a.poll();
    await assert.rejects(a.send(msg()), /wire/);
    assert.equal(f.alerts.length, 1);
    assert.equal(f.posts.length, 1);
    assert.doesNotMatch(JSON.stringify([f.alerts, f.read('state')]), /must stay private/);
    f.row({ text: 'after' });
    await a.poll();
    assert.equal(f.posts.length, ['failed', 'green'].includes(reason) ? 2 : 1);
  });
}

test('generation change and cursor rewind stop before scanning', async t => {
  for (const change of [{ generation: 'replaced' }, { newest: 0 }]) {
    const { f, a } = await setup(t);
    const count = f.queries.length;
    Object.assign(f.meta, change);
    await a.poll();
    assert.equal(f.queries.length, count);
    await assert.rejects(a.send(msg()), /wire/);
  }
});

test('floor, recovery and history stay bounded to opened chats, edits dedup, stop closes', async t => {
  const { f, a } = await setup(t);
  assert.equal(f.queries[0][1].after, null);
  const base = f.row({ text: 'newer' });
  await a.poll();
  f.history.push({ ...base, event: 'edit', text: 'edited', revision: 'rev' });
  const b = await start(f);
  await b.poll();
  await b.read('direct');
  const history = f.queries.filter(([kind]) => kind === 'history');
  assert.ok(history.length >= 2);
  assert.ok(history.every(([, q]) => q.chat === 'direct' && q.after === 101 && q.since >= Date.parse(f.pin.minute)));
  assert.equal(f.posts.filter(p => p.turn.text.includes('edited')).length, 1);
  f.row({ text: '  Unsubscribe ' });
  await b.poll();
  await assert.rejects(b.send(msg()), /closed/);
  await assert.rejects(b.read('direct'), /closed/);
  assert.equal(f.alerts.length, 1);
});

for (const [why, patch] of Object.entries({
  stop: { event: 'edit', revision: 'rev', mutation: true, text: ' Stop ' },
  service: { service: 'SMS' },
  members: { members: ['external-test'] },
  kind: { kind: 'group' },
})) {
  test('a closed chat names the entry that closed it, its event and its cause: ' + why, async t => {
    const { f, a } = await setup(t);
    f.tick();
    f.row({ text: 'private words', ...patch });
    await a.poll();
    const { chats, journal } = f.read('state');
    const [c] = Object.values(chats);
    const { state, chat, event, why: cause } = journal[c.closed.by];
    assert.deepEqual([c.open, c.closed.at, c.closed.why], [false, f.now(), why]);
    assert.deepEqual([state, chat, event, cause], ['done', 'direct', patch.event ?? 'message', why]);
    // An entry with a guid can be answered.
    assert.equal('guid' in journal[c.closed.by], false);
    assert.doesNotMatch(JSON.stringify([chats, journal]), /private words| Stop /);
    // A later stop finds the chat closed. It is not the cause, but its own entry says what it was.
    f.tick();
    f.row({ text: 'stop' });
    await a.poll();
    assert.deepEqual(Object.values(f.read('state').chats)[0].closed, c.closed);
    assert.equal(Object.values(f.read('state').journal).at(-1).why, 'stop');
    // An open chat names no closing, whoever opened it. The entry keeps its cause.
    f.row();
    await a.poll();
    assert.deepEqual(a.list(), [{ chat: 'direct', kind: 'dm' }]);
    assert.equal('closed' in Object.values(f.read('state').chats)[0], false);
    assert.equal(f.read('state').journal[c.closed.by].why, why);
  });
}

test('a close by command is told from a stop, and an open by command removes it', async t => {
  const { f, a } = await setup(t);
  const [entry] = Object.values(f.read('state').journal);
  assert.deepEqual([entry.event, 'why' in entry], ['message', false]);
  await a.close('direct');
  const closed = () => Object.values(f.read('state').chats)[0].closed;
  assert.deepEqual(closed(), { at: f.now(), by: 'operator', why: 'close' });
  await a.open('direct', 'reference');
  assert.equal(closed(), undefined);
});

test('proof is on demand after warmup, reply follows the recorded id, status and alerts redact', async t => {
  const { f, a } = await setup(t);
  await assert.rejects(a.send({ proof: true, key: 'proof' }), /warm/);
  f.tick(9001);
  await a.send({ proof: true, key: 'proof' });
  f.row({ text: 'reply' });
  await a.poll();
  assert.ok(a.status().proof.answered);
  f.tick();
  await a.send(msg({ chat: undefined, to: f.posts[0].turn.provider_message_id }));
  assert.doesNotMatch(JSON.stringify([a.status(), await a.doctor(), f.alerts]), /fixture-founder|line-0000|fixture payload|fixture place|test-account/);
});

test('inbound files, reactions and unsends are represented without a path supplied by the sender', async t => {
  const { f, a } = await setup(t);
  f.row({ files: [{ type: 'text/plain', data: 'eA==', name: '../../outside' }] });
  f.row({ event: 'reaction', target: 'id-102', text: '🫧' });
  f.row({ event: 'unsend', target: 'id-102', text: '' });
  await a.poll();
  assert.ok(f.posts[1].turn.text.includes(path.join(f.dir, 'media')));
  assert.match(f.posts[2].turn.text, /reaction.*id-102/);
  assert.match(f.posts[3].turn.text, /unsend.*id-102/);
});

test('corrupt or lost state cannot silently reset the ledger', async t => {
  const { f } = await setup(t);
  f.write('state', {});
  await assert.rejects(start(f), /state/);
  fs.unlinkSync(path.join(f.dir, 'state.json'));
  await assert.rejects(start(f), /state/);
});
