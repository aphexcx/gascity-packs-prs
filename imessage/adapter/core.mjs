import { randomBytes } from 'node:crypto';
import { storage, copyMedia, fileBytes, hash, same, check, present } from './state.mjs';
import { calendar, authorize, membersOf, usage, week } from './guards.mjs';

const chatKey = id => hash('chat:' + id);
const age = (time, now) => time == null ? null : Math.max(0, now - time);
const result = x => ({ state: x.state, id: x.id });
const token = s => present(s) && /^[a-zA-Z0-9_.:-]+$/.test(s);
const stop = text => /^(stop|unsubscribe|do not text me)$/i.test(text.trim());
const retryDelays = [2000, 15000, 60000, 120000];

export function createAdapter({ dir, reader, sender, gc, now = Date.now, platform = process.platform, city }) {
  const disk = storage(dir);
  const { state: s, policy: p, pin, minute } = disk;
  const local = calendar(p.zone);
  const started = now();
  let recovering = true, broken = false, health = 'catching-up';
  let tail = Promise.resolve();
  let accountCause;

  // Poll, control and publish share one writer, including across asynchronous door calls.
  const serial = fn => (...args) => {
    const task = tail.then(() => {
      check(!broken, 'state');
      disk.verify();
      return fn(...args);
    });
    tail = task.catch(() => {});
    return task;
  };
  function save() {
    try { disk.write('state', s); }
    catch { broken = true; throw new Error('state'); }
  }
  const wire = () => disk.read('tripwire', true);
  const counts = () => usage(s.sends, now(), local);
  const chats = () => Object.values(s.chats).filter(c => c.open);
  async function alert(kind, count = 1) {
    try { await gc.notify({ kind, count, at: now() }); }
    catch { s.alertFailed = true; save(); }
  }
  async function trip(kind, reads = false, id) {
    const existing = wire();
    if (reads) {
      s.rejected++;
      s.unreviewed = (s.unreviewed ?? 0) + 1;
      if (Number.isSafeInteger(id) && id > 0) (s.refused ??= []).push(id);
    }
    if (!existing || (reads && !existing.reads)) {
      try { disk.write('tripwire', { kind, reads, at: now(), count: s.rejected || 1 }, !existing); }
      catch { broken = true; throw new Error('wire'); }
    }
    save();
    if (!existing) await alert(kind, s.rejected || 1);
  }
  async function inspect() {
    check(platform === 'darwin', 'Mac required');
    disk.verify();
    if (wire()?.reads) return null;
    const m = await reader.inspect();
    if (m.version !== p.version || !m.store) {
      health = m.store ? 'refused' : 'permission-missing';
      return null;
    }
    if (!present(m.generation) || !Number.isSafeInteger(m.newest) ||
        (s.generation && m.generation !== s.generation) || m.newest < (s.cursor ?? 0)) {
      await trip('store', true);
      return null;
    }
    const unavailable = m.account == null && m.accountID === undefined
      ? (m.running === false ? 'messages-closed' : m.scripting === false ? 'scripting-permission' : undefined)
      : undefined;
    if (unavailable && accountCause !== unavailable) await alert(unavailable);
    accountCause = unavailable;
    if (!accountCause && ((m.account !== undefined && !same(m, pin)) ||
        (pin.accountID && m.accountID != null && m.accountID !== pin.accountID))) {
      health = 'needs-sign-in';
      await trip('account', true);
      return null;
    }
    return m;
  }
  async function safe(row, query = {}) {
    if (s.refused?.includes(row.id)) return false;
    if (!Number.isSafeInteger(row.id) || row.id < 1 || !present(row.guid)
        || !Number.isSafeInteger(row.at) || row.at < Math.max(minute, query.since ?? 0)
        || (query.after != null && row.id <= query.after)
        || (query.chat && row.chat !== query.chat)
        || (s.floor !== null && row.id < s.floor)
        || (s.floor === null && row.event !== 'message')) {
      await trip('boundary', true, row.id);
      return false;
    }
    if (!same(row, pin)) {
      await trip('account', true, row.id);
      return false;
    }
    if (row.mine && (row.service !== 'iMessage' || row.error)) {
      const fault = hash(JSON.stringify([row.guid, row.service, row.error]));
      s.faults ??= {};
      if (!s.faults[fault]) {
        s.faults[fault] = true;
        await trip(row.error ? 'failed' : 'green');
      }
      return false;
    }
    return true;
  }
  async function hold(entry, state, owed = false) {
    entry.state = state;
    entry.owed = owed;
    entry.attempts = 0;
    delete entry.next;
    const notify = !entry.alerted;
    entry.alerted = true;
    save();
    if (notify) await alert(state);
  }
  async function handover(entry) {
    let answer;
    if (entry.state === 'pending') {
      try { answer = await gc.receipt(entry.receipt); }
      catch { return; }
      if (answer?.state === 'pending' && !answer.delivery) return;
    } else {
      if (!['received', 'posted'].includes(entry.state) && !(entry.state === 'held' && entry.owed)) return;
      if (entry.next > now()) return;
      // A restart can find a saved attempt with no reply. Replay the saved
      // envelope intact, including its conversation, provider ID and dedup key.
      if (entry.attempts > retryDelays.length) return hold(entry, 'held', true);
      entry.state = 'posted';
      entry.attempts = (entry.attempts ?? 0) + 1;
      entry.next = now() + (retryDelays[entry.attempts - 1] ?? 0);
      delete entry.receipt;
      delete entry.wholeCopy;
      save();
      try { answer = await gc.post(entry.turn); }
      catch { /* Unknown arrival follows the same schedule as failed delivery. */ }
    }
    const d = answer?.delivery;
    const lostReceipt = entry.state === 'pending' && !d && answer?.state === 'unknown';
    if (d?.status === 'delivered' || (lostReceipt && entry.wholeCopy)) {
      entry.state = 'done';
      delete entry.turn;
      delete entry.owed;
      delete entry.next;
    } else if (d?.status === 'no_route') return hold(entry, 'dead');
    else if (d?.status === 'pending') {
      if (d.terminal || !present(d.receipt_id ?? entry.receipt)) return hold(entry, 'held');
      entry.state = 'pending';
      entry.receipt = d.receipt_id ?? entry.receipt;
      // A running fan-out can report pending before any paste. Remember only
      // a whole copy at one member, never the sum across different members.
      if (Array.isArray(d.members) && d.members.some(m =>
        (m?.status === 'pending' || m?.status === 'delivered') &&
        Number.isSafeInteger(m.expected_bytes) && m.expected_bytes > 0 &&
        m.delivered_bytes === m.expected_bytes)) entry.wholeCopy = true;
    } else {
      if (entry.state === 'pending' && !d && !lostReceipt) return hold(entry, 'held');
      const delay = retryDelays[(entry.attempts ?? 1) - 1];
      if (delay == null) return hold(entry, 'held', true);
      entry.state = 'posted';
      entry.next = now() + delay;
    }
    save();
  }
  async function ingest(row, query, late) {
    if (!await safe(row, query)) {
      if (!wire()?.reads && row.id > s.cursor) { s.cursor = row.id; save(); }
      return;
    }
    if (s.floor === null) {
      delete s.start;
      s.floor = row.id;
      s.floorAt = row.at;
      s.floorNanos = row.dateNanos;
      s.chatFloor = row.chatFloor;
    }
    s.cursor = Math.max(s.cursor ?? 0, row.id);
    if (row.mine) {
      s.lastRow = now();
      if (row.delivered) s.delivered = Math.max(s.delivered ?? 0, row.at);
      save();
      return;
    }
    check(token(row.chat) && present(row.sender) && typeof row.text === 'string', 'row');
    const event = row.event;
    check(['message', 'edit', 'unsend', 'reaction'].includes(event), 'event');
    const id = hash(JSON.stringify([row.chat, row.guid, event, row.revision ?? null]));
    const rid = 'imessage:' + id;
    if (s.journal[rid]) return;
    s.lastRow = now();
    const key = chatKey(row.chat);
    const members = membersOf(row);
    const valid = members?.includes(row.sender) && row.service === 'iMessage';
    const c = s.chats[key] ??= { chat: row.chat, open: false, kind: row.kind };
    const wasOpen = c.open;
    const opens = valid && event === 'message' && p.founders.includes(row.sender)
      && row.text.startsWith(p.opening) && now() - row.at <= week;
    if (!valid || c.kind !== row.kind) c.open = false;
    if (opens && !c.open) Object.assign(c, { open: true, closed: undefined, since: row.at, kind: row.kind });
    if (opens && row.kind === 'dm') s.proofChat ??= row.chat;
    if (valid) Object.assign(c, { members, service: row.service });
    if (valid && event === 'message') c.answered = true;
    const stopped = stop(row.text);
    if (stopped) c.open = false;
    const closes = wasOpen && !c.open;
    const why = stopped ? 'stop' : !closes ? undefined
      : row.service !== 'iMessage' ? 'service' : valid ? 'kind' : 'members';
    if (closes) c.closed = { at: now(), by: rid, why };
    if (s.proof?.chat === row.chat && event === 'message' && row.at >= s.proof.at
        && p.founders.includes(row.sender)) s.proof.answered = true;
    s.inbound = row.at;
    const old = now() - row.at > week;
    const opened = c.open && row.at >= c.since && !old;
    if (old) late.count++;
    const turn = {
      provider_message_id: id, dedup_key: rid, received_at: new Date(row.at).toISOString(),
      conversation: { provider: 'imessage', account_id: 'line', scope_id: city,
        conversation_id: row.chat, kind: row.kind },
      actor: { id: opened ? row.sender : 'notice', is_bot: false },
      text: old ? 'Late messages' : 'Closed chat activity',
    };
    if (opened) {
      const files = [];
      for (const file of row.files ?? []) {
        try { files.push(copyMedia(dir, file, p)); }
        catch { files.push('[file withheld]'); }
      }
      turn.text = [row.name || row.chat, row.sender, event + ' ' + (row.target || row.guid),
        row.text, ...files, 'gc imessage reply-current --to ' + id + ' --key KEY --body-file FILE'].join('\n');
      if (row.target) turn.reply_to_message_id = row.target;
    }
    const entry = s.journal[rid] = { state: old ? 'late' : 'received', at: now(), chat: row.chat,
      event, why, guid: opened ? row.guid : undefined, turn };
    save();
    if (stopped) await alert('stop');
    if (!old) await handover(entry);
  }

  function bounds(c) {
    return { chat: c.chat, after: s.floor, since: Math.max(minute, s.floorAt, c.since),
      floorNanos: s.floorNanos, chatFloor: s.chatFloor, generation: s.generation, refused: s.refused };
  }
  async function history(c, replay, late) {
    check(c?.open && s.floor !== null, 'closed');
    const q = bounds(c);
    const found = await reader.history(q);
    const visible = [];
    for (const row of found) {
      if (!c.open || wire()?.reads) break;
      // The history snapshot may be newer than the watch snapshot. Only the
      // ordered stream may advance the cursor past unprocessed creations.
      if (replay && row.id > s.cursor) continue;
      if (!await safe(row, q)) continue;
      if (replay && ['edit', 'unsend'].includes(row.event)) await ingest(row, q, late);
      if (!replay) visible.push({ id: row.guid, event: row.event, at: row.at, text: row.text });
    }
    return visible;
  }
  async function poll() {
    const meta = await inspect();
    if (!meta) return;
    s.generation = meta.generation;
    // inspect refused a changed store and any outstanding read wire. Only
    // now may the ordered scan pass rows reviewed by removing that wire.
    s.unreviewed = 0;
    health = 'catching-up';
    for (const x of s.sends.filter(x => x.state === 'intent')) {
      await reconcile(x);
      if (wire()?.reads) return;
    }
    for (const entry of Object.values(s.journal)) await handover(entry);
    const q = { after: s.cursor, since: Math.max(minute, s.floorAt ?? minute),
      floor: s.floor, floorNanos: s.floorNanos, chatFloor: s.chatFloor, generation: s.generation,
      start: s.start, refused: s.refused };
    const batch = await reader.watch(q);
    if (s.floor === null && batch.start) s.start = batch.start;
    if (batch.rejected) return trip('boundary', true, batch.rejected);
    const late = { count: 0 };
    for (const row of batch.rows) {
      if (wire()?.reads) return;
      await ingest(row, row.event === 'message' && !row.mutation ? q : { since: q.since }, late);
    }
    if (wire()?.reads) return;
    // A bad date can be in the middle of a batch. Pass it only after the
    // complete scan processed every valid row before it, even on restart.
    if (!batch.overflow) {
      for (const id of s.refused ?? []) if (id > s.cursor && id <= meta.newest) s.cursor = id;
    }
    if (recovering || batch.overflow) {
      for (const c of chats()) {
        if (wire()?.reads) return;
        if (s.floor !== null) await history(c, true, late);
      }
    }
    const pending = Object.values(s.journal).filter(x => x.state === 'late');
    if (pending.length) {
      for (const x of pending) x.state = 'summarized';
      const entry = pending[0];
      entry.state = 'received';
      entry.turn.text = 'Late messages: ' + pending.length;
      save();
      await handover(entry);
    }
    recovering = Boolean(batch.overflow);
    if (!recovering) health = 'ready';
    save();
    return true;
  }

  async function reconcile(x) {
    const q = { chat: x.chat, since: x.at, after: x.after, chatFloor: s.chatFloor, generation: s.generation,
      refused: s.refused };
    let rows = [];
    try { rows = await reader.receipts(q); } catch { /* no receipt is unsure */ }
    const matches = [];
    for (const row of rows) {
      if (!await safe(row, q)) {
        x.state = 'failed';
        save();
        return result(x);
      }
      if (row.mine && (x.file ? row.fileHash : hash(row.text ?? '')) === x.hash
        && !s.sends.some(other => other.id === row.guid)) matches.push(row);
    }
    const row = matches.length === 1 ? matches[0] : undefined;
    if (row && (row.sent || row.delivered)) {
      x.id = row.guid;
      x.state = row.delivered ? 'delivered' : 'sent';
      if (row.delivered) s.delivered = row.at;
      s.accountOK = true;
    } else {
      x.state = 'unsure';
      x.wasUnsure = true;
      if (counts().unsureDay >= p.unsureDay) await trip('unsure', false);
    }
    save();
    return result(x);
  }

  async function send(request) {
    const { key, word, file, proof } = request;
    const to = request.to ?? request.replyId;
    check(token(key), 'key');
    const reply = to && s.journal['imessage:' + to];
    if (to) check(token(to) && reply?.guid &&
      (request.to ? !request.chat : request.chat === reply.chat), 'reply');
    const proofChat = p.proofChat ?? s.proofChat;
    const chat = reply?.chat ?? request.chat ?? (proof && proofChat);
    check(token(chat), 'chat');
    const c = s.chats[chatKey(chat)];
    const bytes = file && fileBytes(file, p);
    check(proof ? !file && !request.text : file ? request.text == null : present(request.text), 'payload');
    const body = proof ? 'Proof ' + randomBytes(5).toString('hex') : request.text;
    const digest = hash(bytes || body);
    const signature = hash(JSON.stringify([chat, to, word, proof ? 'proof' : digest, file?.type]));
    const existing = s.sends.find(x => x.key === key);
    const held = s.held[hash(key)];
    check(!(existing || held) || (existing || held).signature === signature, 'key conflict');
    if (existing) return result(existing);
    check(!wire(), 'wire');
    const arm = disk.arm();
    check(!recovering && health === 'ready' && s.floor !== null, 'catching-up');
    check(!s.sends.some(v => v.watched && local(v.at).day === local(now()).day), 'watched day');
    if (proof) {
      check(now() - started >= p.proofDelayMs, 'warmup');
      check(c?.kind === 'dm' && p.founders.includes(c.members?.[0]), 'proof target');
    }
    const x = { key, word, chat, signature, hash: digest, file: !!file, state: 'intent', at: now() };
    const reason = authorize(c, x, request, p, s.sends, now(), local);
    if (reason) {
      if (!held) {
        s.held[hash(key)] = { signature, reason, at: now() };
        save();
        await alert(reason);
      }
      throw new Error('held');
    }
    // A stop edit or a late delivery error need not advance the row number. Only a poll that
    // reached its end has looked for them. A good inspection after a poll that gave up has not.
    const looked = await poll();
    const meta = await inspect();
    check(meta && !wire(), 'wire or platform');
    check(looked && !recovering && meta.newest === s.cursor, 'catching-up');
    check(!authorize(c, x, request, p, s.sends, now(), local), 'held');
    check(meta.running && meta.scripting && meta.epoch === arm.epoch, 'restart or permission');
    x.watched = arm.mode === 'watched';
    check(same(meta, pin), 'account unverifiable');
    if (pin.accountID) {
      check(meta.accountID === pin.accountID && arm.accountID === pin.accountID, 'account');
      check(x.watched || (s.sends[0]?.watched && ['sent', 'delivered'].includes(s.sends[0].state)),
        'watched start required');
    }
    if (x.watched) {
      check(!s.sends.length && chat === proofChat && c.kind === 'dm' && p.founders.includes(c.members[0])
        && !file && !proof && word === arm.word, 'watched founder only');
    }
    const target = await reader.target(chat, bounds(c));
    check(target?.chat === chat && target.kind === c.kind && target.service === 'iMessage'
      && same(target, pin) && target.accountID === meta.accountID, 'target');
    check(JSON.stringify(membersOf(target)) === JSON.stringify(c.members), 'membership');
    const final = await inspect();
    check(final?.running && final.scripting && final.epoch === meta.epoch
      && final.account === meta.account && final.accountID === meta.accountID
      && final.newest === s.cursor, 'restart or permission');
    check(!authorize(c, x, request, p, s.sends, now(), local), 'held');
    disk.verify();
    check(!wire() && JSON.stringify(disk.arm()) === JSON.stringify(arm), 'arm or wire');
    Object.assign(x, { members: c.members, after: Math.max(s.cursor, meta.newest), epoch: meta.epoch, at: now() });
    delete s.held[hash(key)];
    s.sends.push(x);
    if (proof) s.proof = { chat, at: x.at, answered: false };
    save();
    try {
      await sender({ chat, kind: c.kind, members: c.members, service: 'iMessage', epoch: meta.epoch,
        text: body, file, fileHash: file && digest, target: reply?.guid, key,
        bounds: bounds(c), after: x.after, binding: target.guid });
    } catch { /* A lost answer is never authority to send again. */ }
    return reconcile(x);
  }

  function status() {
    const time = now();
    const { perChat, ...caps } = counts();
    const ages = entries => entries.map(x => age(x.at, time));
    const entries = Object.values(s.journal);
    const owed = entries.filter(x => x.owed);
    return {
      state: broken || wire() ? 'refused' : health,
      row: s.cursor, rowAge: age(s.lastRow, time), rejected: s.rejected,
      owed: owed.length, owedSince: owed.length ? owed.reduce((at, x) => Math.min(at, x.at), Infinity) : null,
      inboundAge: age(s.inbound, time), deliveredAge: age(s.delivered, time),
      caps: { ...caps, chatHour: [...perChat.values()], limits: Object.fromEntries(
        ['day', 'firstDay', 'firstWeek', 'gapMs', 'chatHour', 'unsureDay'].map(k => [k, p[k]])) },
      opened: { dm: chats().filter(c => c.kind === 'dm').length, group: chats().filter(c => c.kind === 'group').length },
      held: ages([...Object.values(s.held), ...entries.filter(x => ['posted', 'held', 'pending'].includes(x.state))]),
      unsure: ages(s.sends.filter(x => x.state === 'unsure')),
      dead: ages(entries.filter(x => x.state === 'dead')),
      proof: s.proof && { age: age(s.proof.at, time), answered: s.proof.answered },
      alertFailed: !!s.alertFailed,
    };
  }
  async function doctor() {
    const m = platform === 'darwin' && await inspect();
    const data = status();
    const light = ok => ok ? 'green' : 'red';
    return {
      platform: light(platform === 'darwin' && m?.version === p.version),
      store: light(m?.store), scripting: light(m?.scripting && m.running),
      account: light(m && same(m, pin)), accountCause,
      wire: light(!wire()),
      activity: [data.inboundAge, data.deliveredAge].some(a => a == null || a > p.staleMs) ? 'yellow' : 'green',
      backlog: data.held.length || data.unsure.length || data.dead.length ? 'yellow' : 'green',
      caps: data.caps.day >= p.day ? 'yellow' : 'green',
    };
  }
  return {
    poll: serial(poll), send: serial(send), doctor: serial(doctor), status,
    list: () => chats().map(({ chat, kind }) => ({ chat, kind })),
    read: serial(async id => {
      check(await inspect(), 'refused');
      return history(s.chats[chatKey(id)], false);
    }),
    open: serial((chat, word, askFirst = false) => {
      check(token(chat) && present(word), 'word');
      const key = chatKey(chat);
      const c = s.chats[key];
      const member = c?.members?.[0] ?? (Object.hasOwn(p.contacts ?? {}, chat) && p.contacts[chat]);
      check((!c || (c.kind === 'dm' && c.service === 'iMessage')) && present(member), 'direct only');
      s.chats[key] = { ...c, chat, kind: 'dm', members: [member], service: 'iMessage',
        open: true, closed: undefined, since: now(), word, askFirst };
      save();
    }),
    close: serial(chat => {
      const c = s.chats[chatKey(chat)];
      check(c?.open, 'closed');
      c.open = false;
      c.closed = { at: now(), by: 'operator', why: 'close' };
      save();
    }),
    resolve: serial((key, outcome) => {
      const x = s.sends.find(x => x.key === key);
      check(x?.state === 'unsure' && ['sent', 'failed'].includes(outcome), 'unsure');
      x.state = outcome;
      save();
      return result(x);
    }),
  };
}
