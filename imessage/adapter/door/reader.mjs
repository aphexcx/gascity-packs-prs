import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import { DatabaseSync } from 'node:sqlite';
import { setTimeout as delay } from 'node:timers/promises';
import { check, hash, same, present } from '../state.mjs';

const appleEpoch = Date.UTC(2001, 0, 1);
const nanos = ms => BigInt(ms - appleEpoch) * 1000000n;
const lowerDate = q => q.floorNanos && BigInt(q.floorNanos) > nanos(q.since)
  ? BigInt(q.floorNanos) : nanos(q.since);
const identity = file => {
  const st = fs.lstatSync(file, { bigint: true });
  check(st.isFile(), 'store');
  return [st.dev, st.ino, st.birthtimeNs].join('-');
};
const sequence = (db, table) => {
  const value = db.prepare('SELECT seq FROM sqlite_sequence WHERE name=?').get(table)?.seq;
  check(Number.isSafeInteger(value) && value >= 0, 'store sequence');
  return value;
};

// Body columns appear only in the query bounded by both row number and date.
// The independent chat sequence excludes a new message in an old conversation.
function selection(db, q, mutations = false) {
  check(Number.isSafeInteger(q.after) && Number.isSafeInteger(q.chatFloor) &&
    Number.isSafeInteger(q.since), 'boundary');
  const sql = [
    'SELECT m.ROWID AS id, m.guid, m.date / 1000000 AS millis, CAST(m.date AS TEXT) AS dateNanos, m.text, m.service,',
    'm.is_from_me AS mine, m.error, m.is_sent AS sent, m.is_delivered AS delivered,',
    'CAST(m.date_edited AS TEXT) AS edited, CAST(m.date_retracted AS TEXT) AS retracted,',
    'm.associated_message_guid AS parent, m.associated_message_type AS reaction,',
    'm.associated_message_emoji AS emoji, m.thread_originator_guid AS thread,',
    'm.account AS account, m.destination_caller_id AS line, h.id AS sender,',
    'j.chat_id AS chat, c.account_login AS login, c.account_id AS nativeID, c.last_addressed_handle AS alias,',
    'c.style, c.display_name AS name, c.service_name AS chatService',
    'FROM message m LEFT JOIN chat_message_join j ON j.message_id=m.ROWID',
    'LEFT JOIN chat c ON c.ROWID=j.chat_id AND c.ROWID>?',
    'LEFT JOIN handle h ON h.ROWID=m.handle_id',
    'WHERE m.ROWID>? AND m.date>=? AND m.ROWID NOT IN (SELECT value FROM json_each(?))',
  ];
  const args = [q.chatFloor, q.after, lowerDate(q), JSON.stringify(q.refused ?? [])];
  if (q.chat) { sql.push('AND j.chat_id=?'); args.push(Number(q.chat)); }
  if (mutations) {
    sql.push("AND m.ROWID<=? AND (m.date_edited>0 OR m.date_retracted>0 OR " +
      "(m.is_from_me=1 AND (m.error<>0 OR m.service<>'iMessage')))");
    args.push(q.through);
  }
  sql.push('ORDER BY m.ROWID');
  return db.prepare(sql.join(' ')).all(...args);
}

function members(db, id) {
  return db.prepare('SELECT h.id FROM chat_handle_join j LEFT JOIN handle h ON h.ROWID=j.handle_id WHERE j.chat_id=? ORDER BY h.id')
    .all(id).map(x => x.id);
}
const kind = style => style === 45 ? 'dm' : style === 43 ? 'group' : null;
function files(db, id, root, policy) {
  const rows = db.prepare('SELECT a.filename,a.mime_type AS type,a.total_bytes AS size FROM attachment a ' +
    'JOIN message_attachment_join j ON j.attachment_id=a.ROWID WHERE j.message_id=?').all(id);
  return rows.map(row => {
    try {
      check(policy.types.includes(row.type) && row.size > 0 && row.size <= policy.maxBytes, 'file');
      const realRoot = fs.realpathSync(root);
      const input = row.filename.startsWith('~' + path.sep)
        ? path.join(os.homedir(), row.filename.slice(2)) : path.resolve(root, row.filename);
      check(input.startsWith(root + path.sep), 'file');
      const location = fs.realpathSync(input);
      check(location.startsWith(realRoot + path.sep), 'file');
      const st = fs.statSync(location);
      check(st.isFile() && st.size === row.size, 'file');
      return { type: row.type, data: fs.readFileSync(location).toString('base64') };
    } catch { return {}; }
  });
}

function normalize(db, item, q, root, policy, pin) {
  const reaction = Number(item.reaction);
  const event = Number(item.retracted) > 0 ? 'unsend' : Number(item.edited) > 0 ? 'edit'
    : reaction ? 'reaction' : 'message';
  const own = item.mine === 1;
  const account = present(pin.accountID) && item.nativeID === pin.accountID &&
    item.login === pin.account && item.account === pin.account ? pin.account : null;
  const line = item.alias === pin.line && item.line === pin.line ? pin.line : null;
  const valid = account && line && item.service === 'iMessage' && item.chatService === 'iMessage';
  const attachments = valid ? files(db, item.id, root, policy) : [];
  const standard = ['love', 'like', 'dislike', 'laugh', 'emphasis', 'question'];
  const text = event === 'unsend' ? '' : event === 'reaction'
    ? (reaction >= 3000 ? 'removed ' : '') + (item.emoji || standard[reaction % 1000] || 'unknown')
    : item.text ?? '';
  return {
    id: item.id, guid: item.guid, at: Number(item.millis) + appleEpoch, dateNanos: item.dateNanos, text, event,
    revision: [item.edited, item.retracted].join('/'), target: item.parent || item.thread,
    kind: kind(item.style), chat: String(item.chat), name: item.name, sender: item.sender,
    members: valid ? members(db, item.chat) : [], account, line, chatFloor: q.chatFloor,
    mine: own, sent: !!item.sent, delivered: !!item.delivered, error: item.error,
    service: item.service, files: attachments,
    fileHash: attachments.length === 1 && attachments[0].data
      ? hash(Buffer.from(attachments[0].data, 'base64')) : undefined,
  };
}

export function createDoor({ dbFile, script, pin, policy, mediaRoot, waitMs = 8000 }) {
  let tail;
  function query(generation, fn) {
    const before = identity(dbFile);
    check(!generation || before === generation, 'generation');
    const db = new DatabaseSync(dbFile, { readOnly: true, allowExtension: false });
    try {
      db.exec('PRAGMA query_only=ON; PRAGMA trusted_schema=OFF; BEGIN');
      const value = fn(db, before);
      check(before === identity(dbFile), 'generation');
      return value;
    } finally { db.close(); }
  }
  const rows = (db, q, mutations) => selection(db, q, mutations)
    .map(item => normalize(db, item, q, mediaRoot, policy, pin));
  // Locate a date refusal without projecting its body or skipping an earlier good row.
  const rejected = (db, q) => db.prepare('SELECT count(*) AS n, min(ROWID) AS id FROM message ' +
    'WHERE ROWID>? AND (date IS NULL OR date<?) AND ROWID NOT IN (SELECT value FROM json_each(?))')
    .get(q.after, lowerDate(q), JSON.stringify(q.refused ?? []));
  const reader = {
    async inspect() {
      const live = await script.inspect();
      if (live.version !== policy.version) return { ...live, store: false };
      try {
        return query(null, (db, generation) => {
          const newest = sequence(db, 'message');
          // Prepare, without stepping, so a schema drift fails before the watch.
          db.prepare('SELECT m.account,m.destination_caller_id,c.account_id,c.last_addressed_handle FROM message m,chat c LIMIT 0');
          return { ...live, generation, newest, store: true };
        });
      } catch { return { ...live, store: false }; }
    },
    watch(q) {
      return query(q.generation, db => {
        if (q.floor == null) {
          tail ??= q.start ?? { after: sequence(db, 'message'), chatFloor: sequence(db, 'chat') };
          q = { ...q, after: q.after ?? tail.after, chatFloor: tail.chatFloor };
          // Establish the date bound before projecting any bodies in this batch.
          q.floorNanos = db.prepare('SELECT CAST(date AS TEXT) AS stamp FROM message WHERE ROWID>? AND date>=? ' +
            'AND ROWID NOT IN (SELECT value FROM json_each(?)) ORDER BY ROWID LIMIT 1')
            .get(q.after, nanos(q.since), JSON.stringify(q.refused ?? []))?.stamp;
        }
        const refusal = rejected(db, q);
        if (refusal.n) return { rejected: refusal.id, rows: [], start: tail };
        const batch = rows(db, q);
        if (q.floor != null) {
          const changes = rows(db, { ...q, after: q.floor, through: q.after }, true);
          batch.push(...changes.map(row => ({ ...row, mutation: true })));
        }
        return { rows: batch, start: tail };
      });
    },
    history: q => query(q.generation, db => rows(db, q)),
    async receipts(q) {
      const deadline = Date.now() + waitMs;
      for (;;) {
        const found = query(q.generation, db => rows(db, q)).filter(row => row.mine);
        if (found.some(r => r.error || r.sent || r.delivered) || Date.now() >= deadline) return found;
        await delay(250);
      }
    },
    target(chat, q) {
      return query(q.generation, db => {
        check(Number.isSafeInteger(q.chatFloor) && /^[1-9]\d*$/.test(chat), 'chat');
        const row = db.prepare('SELECT guid,style,account_id AS accountID,account_login AS account,' +
          'last_addressed_handle AS line,service_name AS service FROM chat WHERE ROWID=? AND ROWID>?')
          .get(Number(chat), q.chatFloor);
        check(row && same(row, pin) && present(row.guid) && present(row.accountID) && kind(row.style)
          && row.service === 'iMessage', 'target');
        const matches = db.prepare('SELECT count(*) AS n FROM chat WHERE ROWID>? AND guid=?')
          .get(q.chatFloor, row.guid).n;
        check(matches === 1, 'ambiguous');
        return { ...row, chat, kind: kind(row.style), members: members(db, Number(chat)) };
      });
    },
    countOlder: q => query(q.generation, db => rejected(db, q).n),
    checkFloor(s, generation) {
      check(s.floor && s.generation === generation && !s.sends.length && !(s.unreviewed ?? s.rejected), 'floor');
      check(reader.countOlder({ after: s.floor, since: Date.parse(pin.minute), floorNanos: s.floorNanos,
        generation, refused: s.refused }) === 0, 'boundary');
    },
  };
  async function sender(request) {
    const live = await reader.inspect();
    const dest = reader.target(request.chat, request.bounds);
    check(live.store && live.generation === request.bounds.generation && live.newest === request.after &&
      live.epoch === request.epoch && live.running && live.scripting && same(live, pin) &&
      live.accountID === dest.accountID && dest.guid === request.binding &&
      dest.kind === request.kind && JSON.stringify(dest.members) === JSON.stringify(request.members), 'binding');
    await script.send({ ...request, ...dest });
  }
  return { reader, sender };
}
