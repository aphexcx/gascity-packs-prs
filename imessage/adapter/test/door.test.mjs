import test from 'node:test';
import assert from 'node:assert/strict';
import path from 'node:path';
import fs from 'node:fs';
import { DatabaseSync } from 'node:sqlite';
import { createAdapter } from '../core.mjs';
import { fixture } from './fake.mjs';

async function prepare(t) {
  const { createDoor } = await import('../door/reader.mjs');
  const f = fixture(t);
  const dbFile = path.join(f.dir, 'made-up.sqlite');
  const db = new DatabaseSync(dbFile);
  t.after(() => db.close());
  db.exec(
    'CREATE TABLE chat (id INTEGER PRIMARY KEY AUTOINCREMENT, guid, display_name, account_login, account_id, last_addressed_handle, service_name, style);' +
    'CREATE TABLE handle (id TEXT); CREATE TABLE chat_handle_join (chat_id, handle_id);' +
    'CREATE TABLE chat_message_join (chat_id, message_id);' +
    'CREATE TABLE message (id INTEGER PRIMARY KEY AUTOINCREMENT, guid, date INTEGER, text, service, is_from_me, handle_id, error, is_sent, is_delivered, date_edited, date_retracted, associated_message_guid, associated_message_type, associated_message_emoji, thread_originator_guid, account, destination_caller_id);' +
    'CREATE TABLE attachment (filename, mime_type, total_bytes); CREATE TABLE message_attachment_join (message_id, attachment_id);');
  const handle = f.policy.founders[0];
  db.prepare('INSERT INTO handle VALUES (?)').run(handle);
  const accountID = 'iMessage;+;' + f.pin.account;
  f.pin.accountID = accountID;
  f.write('pin', f.pin);
  delete f.policy.proofChat;
  f.write('policy', f.policy);
  f.write('arm', { ...f.arm, accountID, mode: 'watched' });
  function chat(guid, account = f.pin.account, kind = 45) {
    const id = db.prepare('INSERT INTO chat VALUES(NULL,?,?,?,?,?,?,?)')
      .run(guid, 'invented', account, accountID, f.pin.line, 'iMessage', kind).lastInsertRowid;
    db.prepare('INSERT INTO chat_handle_join VALUES(?,1)').run(id);
    return id;
  }
  function add(id, text, { mine = false, at = f.now(), service = 'iMessage', error = 0,
    account = f.pin.account, line = f.pin.line } = {}) {
    const date = BigInt(at - Date.UTC(2001, 0, 1)) * 1000000n;
    const guid = 'row-' + (++f.meta.newest);
    const mid = db.prepare('INSERT INTO message VALUES(NULL,?,?,?,?,?,1,?,1,1,0,0,NULL,0,NULL,NULL,?,?)')
      .run(guid, date, text, service, +mine, error, account, line).lastInsertRowid;
    db.prepare('INSERT INTO chat_message_join VALUES(?,?)').run(id, mid);
    return mid;
  }
  const old = chat('old-target', 'old-account');
  add(old, 'never read', { at: 1, account: 'old-account' });
  const script = {
    inspect: () => ({ ...f.meta, accountID }),
    send: request => {
      f.sent.push(request);
      add(Number(request.chat), request.text, { mine: true });
    },
  };
  const options = { dbFile, script, pin: f.pin, policy: f.policy, mediaRoot: f.dir, waitMs: 0 };
  function restart() {
    const door = createDoor(options);
    return { door, a: createAdapter({ ...f.options, ...door }) };
  }
  const { a, door } = restart();
  await a.poll();
  assert.equal(f.posts.length, 0);
  return { f, db, dbFile, add, chat, old, a, door, script, restart };
}

const send = id => ({ chat: String(id), key: 'test-key', text: 'private payload', word: 'arm-test' });

test('normal arm cannot skip the first witnessed native reply', async t => {
  const { f, chat, add, a } = await prepare(t);
  const id = chat('fresh');
  add(id, f.policy.opening);
  await a.poll();
  f.write('arm', { ...f.arm, accountID: f.pin.accountID });
  await assert.rejects(a.send(send(id)), /watched/);
  assert.equal(f.sent.length, 0);
});

test('same initial batch cannot project a body dated before its first message', async t => {
  const { f, chat, add, a } = await prepare(t);
  const id = chat('fresh');
  add(id, f.policy.opening);
  add(id, 'forbidden', { at: f.now() - 60000 });
  await a.poll();
  assert.equal(a.status().state, 'refused');
  assert.doesNotMatch(JSON.stringify(f.posts), /forbidden/);
});

test('new chat and message on the pinned identity, read-only receipt and no duplicate after restart', async t => {
  const { f, add, chat, a, restart } = await prepare(t);
  const fresh = chat('fresh-target');
  add(fresh, f.policy.opening);
  await a.poll();
  assert.equal(f.posts.length, 1);
  assert.equal((await a.send(send(fresh))).state, 'delivered');
  assert.equal(f.sent[0].guid, 'fresh-target');
  assert.equal(f.sent[0].account, f.pin.account);
  assert.equal(f.sent[0].service, 'iMessage');
  const b = restart().a;
  await b.poll();
  await b.send(send(fresh));
  assert.equal(f.sent.length, 1);
  assert.equal(f.posts.length, 1);
});

for (const kind of [45, 43]) {
  test('fresh inbound cannot authorize pre-floor chat style ' + kind, async t => {
    const { f, old, db, add, a } = await prepare(t);
    db.prepare('UPDATE chat SET account_login=?,style=? WHERE ROWID=?').run(f.pin.account, kind, old);
    add(old, f.policy.opening);
    await a.poll();
    await assert.rejects(a.send(send(old)));
    assert.equal(f.sent.length, 0);
  });
}

for (const reason of ['absent', 'wrong', 'ambiguous', 'stopped', 'other-chat-account']) {
  test('refuses unverified live binding ' + reason, async t => {
    const { f, chat, add, a, db, script } = await prepare(t);
    const id = chat('new-target');
    add(id, f.policy.opening);
    await a.poll();
    if (reason === 'absent') script.inspect = () => ({ ...f.meta, account: undefined });
    if (reason === 'wrong') f.meta.account = 'other-account';
    if (reason === 'ambiguous') chat('new-target');
    if (reason === 'stopped') f.meta.running = false;
    if (reason === 'other-chat-account') db.exec("UPDATE chat SET account_id='different'");
    await assert.rejects(a.send(send(id)));
    assert.equal(f.sent.length, 0);
  });
}

for (const [name, options] of Object.entries({
  'old date': { at: 1 }, 'wrong account': { account: 'old-account' },
  'wrong line': { line: 'other-line' }, green: { service: 'SMS', mine: true },
  error: { mine: true, error: 4 },
})) {
  test('store trips without passing on ' + name, async t => {
    const { f, chat, add, a } = await prepare(t);
    const id = chat('fresh');
    add(id, f.policy.opening);
    await a.poll();
    add(id, 'hidden row', options);
    await a.poll();
    assert.equal(a.status().state, 'refused');
    assert.equal(f.posts.length, 1);
    assert.doesNotMatch(JSON.stringify(f.read('state')), /hidden row/);
    await assert.rejects(a.send(send(id)));
    assert.equal(f.sent.length, 0);
  });
}

test('a different stored native account ID blocks the turn despite matching display fields', async t => {
  const { f, chat, add, a, db } = await prepare(t);
  const id = chat('fresh');
  db.prepare("UPDATE chat SET account_id='foreign-native' WHERE ROWID=?").run(id);
  add(id, f.policy.opening);
  await a.poll();
  assert.equal(a.status().state, 'refused');
  assert.equal(f.posts.length, 0);
});

test('a delayed delivery error trips even when the row number does not change', async t => {
  const { f, chat, add, a, db } = await prepare(t);
  const id = chat('fresh');
  add(id, f.policy.opening);
  await a.poll();
  await a.send(send(id));
  await a.poll();
  db.exec('UPDATE message SET error=4 WHERE is_from_me=1');
  await a.poll();
  assert.equal(a.status().state, 'refused');
  assert.equal(f.alerts.length, 1);
});

test('an edit to stop cannot slip between polls without advancing the cursor', async t => {
  const { f, chat, add, a, db } = await prepare(t);
  const id = chat('fresh');
  add(id, f.policy.opening);
  await a.poll();
  const next = add(id, 'earlier');
  await a.poll();
  db.prepare("UPDATE message SET date_edited=2,text='stop' WHERE ROWID=?").run(next);
  await assert.rejects(a.send(send(id)), /closed/);
  assert.equal(f.sent.length, 0);
});

test('pre-floor edits are never queried or replayed, newer edits reach gc once', async t => {
  const { f, chat, add, a, db, restart } = await prepare(t);
  const id = chat('fresh');
  add(id, f.policy.opening);
  await a.poll();
  f.tick();
  const next = add(id, 'before');
  await a.poll();
  db.exec("UPDATE message SET date_edited=1,text='forbidden' WHERE ROWID=1");
  db.prepare("UPDATE message SET date_edited=2,text='changed' WHERE ROWID=?").run(next);
  const b = restart().a;
  await b.poll();
  await b.poll();
  const turns = f.posts.map(x => x.turn.text);
  assert.equal(turns.filter(x => x.includes('changed')).length, 1);
  assert.doesNotMatch(JSON.stringify(turns), /forbidden/);
  assert.equal(b.status().state, 'ready');
});

const clearWire = f => fs.unlinkSync(path.join(f.dir, 'tripwire.json'));

for (const reason of ['old chat', 'wrong login', 'wrong line', 'wrong native id', 'early date',
  'first edit', 'first reaction', 'first account', 'first batch date']) {
  test('clearing passes only the refused row: ' + reason, async t => {
    const { f, chat, add, old, db, a, restart } = await prepare(t);
    const good = chat('allowed');
    const other = chat('unverified');
    const first = reason.startsWith('first');
    if (!first || reason === 'first batch date') add(good, f.policy.opening);
    if (!first) await a.poll();
    const before = a.status().row;
    const bad = add(reason === 'old chat' ? old : other, f.policy.opening + ' withheld', {
      ...(['wrong login', 'first account'].includes(reason) && { account: 'unverified' }),
      ...(reason === 'wrong line' && { line: 'mismatch' }),
      ...(reason.endsWith('date') && { at: f.now() - 1 }),
    });
    if (reason === 'wrong native id') db.prepare("UPDATE chat SET account_id='mismatch' WHERE ROWID=?").run(other);
    if (reason === 'first edit') db.prepare('UPDATE message SET date_edited=1 WHERE ROWID=?').run(bad);
    if (reason === 'first reaction') db.prepare('UPDATE message SET associated_message_type=2001 WHERE ROWID=?').run(bad);
    await a.poll();
    assert.equal(f.read('tripwire').reads, true);
    assert.equal(a.status().row, before);
    const later = add(good, f.policy.opening + ' later');
    await a.poll();
    assert.equal(a.status().row, before);
    assert.equal(a.status().rejected, 1);
    await assert.rejects(a.send(send(good)), /wire/);
    clearWire(f);
    const b = reason === 'first edit' ? a : restart().a;
    await b.poll();
    const snapshot = () => [b.status().row, b.status().rejected, f.posts.length, f.alerts.length];
    assert.deepEqual(snapshot(), [later, 1, first && reason !== 'first batch date' ? 1 : 2, 1]);
    assert.equal(b.status().state, 'ready');
    assert.match(f.posts.at(-1).turn.text, /later/);
    assert.deepEqual(b.list(), [{ chat: String(good), kind: 'dm' }]);
    assert.equal(Object.keys(f.read('state').chats).length, 1);
    db.prepare('UPDATE message SET date_edited=2 WHERE ROWID=?').run(bad);
    const c = restart().a;
    await c.poll();
    assert.equal(c.status().state, 'ready');
    assert.equal(c.status().rejected, 1);
    assert.equal(f.posts.length, Object.keys(f.read('state').journal).length);
    assert.doesNotMatch(JSON.stringify([f.posts, f.read('state'), f.alerts]), /withheld/);
  });
}

test('reviewed rows stay out of an open chat even after a later edit fixes their binding', async t => {
  const { f, chat, add, db, a, restart } = await prepare(t);
  const id = chat('fresh');
  add(id, f.policy.opening);
  await a.poll();
  const bad = add(id, 'withheld row', { line: 'other' });
  const good = add(id, 'visible row');
  await a.poll();
  clearWire(f);
  db.prepare('UPDATE message SET destination_caller_id=?, date_edited=1 WHERE ROWID=?').run(f.pin.line, bad);
  const b = restart().a;
  await b.poll();
  const history = await b.read(String(id));
  assert.deepEqual(history.map(row => row.text), ['visible row']);
  assert.deepEqual([b.status().row, b.status().rejected, f.posts.length], [good, 1, 2]);
  assert.doesNotMatch(JSON.stringify([f.read('state'), f.posts]), /withheld row/);
});

test('install floor counts only unreviewed refusals and still checks new early dates', async t => {
  const { f, chat, add, a, door } = await prepare(t);
  const id = chat('fresh');
  add(id, f.policy.opening);
  await a.poll();
  add(id, 'too early', { at: 1 });
  await a.poll();
  const stopped = f.read('state');
  clearWire(f);
  await a.poll();
  const s = f.read('state');
  assert.deepEqual([stopped.unreviewed, s.unreviewed, s.rejected, s.cursor], [1, 0, 1, s.floor + 1]);
  assert.throws(() => door.reader.checkFloor(stopped, s.generation), /floor/);
  door.reader.checkFloor(s, s.generation);
  add(id, 'new early date', { at: 1 });
  assert.throws(() => door.reader.checkFloor(s, s.generation), /boundary/);
});

for (const cause of ['messages-closed', 'scripting-permission']) {
  test('unavailable reading holds only sends: ' + cause, async t => {
    const { f, chat, add, a, script } = await prepare(t);
    const id = chat('fresh');
    const live = script.inspect;
    script.inspect = () => ({ ...f.meta, account: null, line: null, running: cause !== 'messages-closed', scripting: false });
    add(id, f.policy.opening);
    await a.poll();
    await assert.rejects(a.send(send(id)));
    assert.deepEqual([a.status().rejected, f.posts.length, f.sent.length, f.alerts.map(x => x.kind)], [0, 1, 0, [cause]]);
    assert.equal((await a.doctor()).accountCause, cause);
    assert.equal((await a.doctor()).wire, 'green');
    script.inspect = live;
    await a.poll();
    assert.equal((await a.doctor()).account, 'green');
    assert.equal((await a.send(send(id))).state, 'delivered');
    assert.equal(f.sent.length, 1);
    script.inspect = () => ({ ...live(), accountID: 'different', account: null, line: null });
    await a.poll();
    assert.equal(f.read('tripwire').reads, true);
  });
}

test('replaced store blocks reading and dispatch', async t => {
  const { f, chat, add, a, dbFile } = await prepare(t);
  const id = chat('fresh');
  add(id, f.policy.opening);
  await a.poll();
  fs.renameSync(dbFile, dbFile + '.previous');
  fs.copyFileSync(dbFile + '.previous', dbFile);
  await a.poll();
  assert.equal(a.status().state, 'refused');
  await assert.rejects(a.send(send(id)));
  assert.equal(f.sent.length, 0);
});

test('operator scripts are separate, require explicit consent and contain no live settings', async () => {
  for (const name of ['measure', 'install', 'first-send']) {
    const code = fs.readFileSync('../../operator/' + name + '.mjs', 'utf8');
    assert.match(code, /confirm\(/);
    assert.doesNotMatch(code, /execSync|child_process/);
  }
});
