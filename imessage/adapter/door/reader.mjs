import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import { setTimeout as delay } from 'node:timers/promises';
import { check, fileBytes, hash, present } from '../state.mjs';

const appleEpoch = Date.UTC(2001, 0, 1);
const nanos = ms => BigInt(ms - appleEpoch) * 1000000n;
const lowerDate = q => q.floorNanos && BigInt(q.floorNanos) > nanos(q.since)
  ? BigInt(q.floorNanos) : nanos(q.since);
const kinds = { 45: 'dm', 43: 'group' };

// The program holds the floors in every query. It refuses a request without them.
// It shows only what is above its row floor. The watch names the first message as its floor, and
// a later change of that message must come back too, so its floor lies one row lower.
function floorOf(q) {
  const row = q.floor == null ? q.after : q.floor - 1;
  return { row, chat: q.chatFloor, date: String(lowerDate(q)), refused: q.refused ?? [] };
}

// The program names a received file. Its type, size and place are this pack's
// own rules, so they are checked here before the bytes are read.
function files(found, root, policy) {
  return found.map(row => {
    try {
      check(policy.types.includes(row.type) && row.size > 0 && row.size <= policy.maxBytes, 'file');
      const realRoot = fs.realpathSync(root);
      const input = row.name.startsWith('~' + path.sep)
        ? path.join(os.homedir(), row.name.slice(2)) : path.resolve(root, row.name);
      check(input.startsWith(root + path.sep), 'file');
      const location = fs.realpathSync(input);
      check(location.startsWith(realRoot + path.sep), 'file');
      const st = fs.statSync(location);
      check(st.isFile() && st.size === row.size, 'file');
      return { type: row.type, data: fs.readFileSync(location).toString('base64') };
    } catch { return {}; }
  });
}

export function createDoor({ program, build, disk, dir, mediaRoot, waitMs = 8000 }) {
  const { pin, policy } = disk;
  const account = { id: pin.accountID, login: pin.account, line: pin.line };
  let latest, tail;
  function call(request) {
    const answer = program.call(request);
    check(!answer.refused, answer.refused);
    return answer;
  }
  const ask = (op, q, more) => call({
    op, generation: q.generation, floor: floorOf(q), account, ...more });

  // A withheld row is a number and a date. The null account makes the core refuse it.
  function normalize(row, q) {
    const base = { id: row.id, at: Number(BigInt(row.nanos) / 1000000n) + appleEpoch,
      dateNanos: row.nanos, chatFloor: q.chatFloor, mutation: row.mutation };
    if (row.withheld) return { ...base, guid: 'withheld', event: 'message', account: null, line: null };
    const attachments = files(row.files, mediaRoot, policy);
    return {
      ...base, guid: row.guid, text: row.text, event: row.event, revision: row.revision,
      target: row.target, kind: kinds[row.style] ?? null, chat: row.chat, name: row.name,
      sender: row.sender, members: row.members, account: pin.account, line: pin.line,
      mine: row.mine, sent: row.sent, delivered: row.delivered, error: row.error,
      service: row.service, files: attachments,
      fileHash: attachments.length === 1 && attachments[0].data
        ? hash(Buffer.from(attachments[0].data, 'base64')) : undefined,
    };
  }
  const rows = (q, chat) => ask('rows', q, { chat: Number(chat) }).rows.map(row => normalize(row, q));

  const reader = {
    async inspect() {
      const version = build();
      if (version !== policy.version || program.fault()) return { version, store: false };
      latest = call({ op: 'inspect' });
      // The mayor records the exact native account ID beside the login and line
      // on the founder's confirmation. A missing reading is never an approval.
      const confirmed = present(pin.accountID) && latest.accountID === pin.accountID;
      return { ...latest, version, account: confirmed ? pin.account : null, line: confirmed ? pin.line : null };
    },
    watch(q) {
      const rises = q.floor == null;
      if (rises) {
        check(q.start || latest?.store, 'store');
        tail ??= q.start ?? { after: latest.newest, chatFloor: latest.newestChat };
        q = { ...q, after: q.after ?? tail.after, chatFloor: tail.chatFloor };
      }
      const found = ask('watch', q, { after: q.after, floor: { ...floorOf(q), rises } });
      if (found.early) return { rejected: found.first, rows: [], start: tail };
      return { rows: found.rows.map(row => normalize(row, q)), start: tail };
    },
    history: q => rows(q, q.chat),
    async receipts(q) {
      const deadline = Date.now() + waitMs;
      for (;;) {
        const found = rows(q, q.chat).filter(row => row.mine);
        if (found.some(r => r.error || r.sent || r.delivered) || Date.now() >= deadline) return found;
        await delay(250);
      }
    },
    target(chat, q) {
      check(/^[1-9]\d*$/.test(chat), 'chat');
      const { target } = ask('target', q, { chat: Number(chat) });
      return { ...pin, chat, guid: target.guid, kind: kinds[target.style], members: target.members,
        service: 'iMessage' };
    },
    countOlder: q => ask('early', q).early,
    checkFloor(s, generation) {
      check(s.floor && s.generation === generation && !s.sends.length && !(s.unreviewed ?? s.rejected), 'floor');
      check(reader.countOlder({ after: s.floor, since: Date.parse(pin.minute), floorNanos: s.floorNanos,
        chatFloor: s.chatFloor, generation, refused: s.refused }) === 0, 'boundary');
    },
  };

  // The store and the live app are checked inside the program, in the same call
  // as the send. The arm and the wire are private files that it does not know.
  async function sender(request) {
    disk.verify();
    const arm = disk.arm();
    check(arm.epoch === request.epoch && arm.accountID === pin.accountID &&
      !disk.read('tripwire', true), 'disarmed');
    let file;
    if (request.file) {
      const bytes = fileBytes(request.file, policy);
      check(hash(bytes) === request.fileHash, 'file');
      const ext = policy.extensions?.[request.file.type];
      check(typeof ext === 'string' && /^[a-z0-9]{1,10}$/.test(ext), 'type');
      file = path.join(dir, 'out-' + hash(request.key) + '.' + ext);
      fs.writeFileSync(file, bytes, { mode: 0o600, flag: 'wx', flush: true });
    }
    const { submitted } = ask('send', request.bounds, { chat: Number(request.chat), message: {
      epoch: request.epoch, guid: request.binding, style: request.kind === 'dm' ? 45 : 43,
      members: request.members, newest: request.after, text: file ? undefined : request.text, file,
    } });
    check(submitted, 'refused');
  }
  return { reader, sender, fault: program.fault };
}
