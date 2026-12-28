import assert from 'node:assert/strict';
import fs from 'node:fs';
import path from 'node:path';
import { DatabaseSync } from 'node:sqlite';
import { program } from '../door/program.mjs';
import { hash } from '../state.mjs';
import { automation, floorViews } from './patch.mjs';

// Stands in for the patched program where no Swift compiler is at hand. The floors are the
// patch's own SQL. Everything else is a model of the program and proves nothing about it:
// imsg/test.sh runs the same door tests against the patched source itself.
const identity = file => {
  const st = fs.lstatSync(file, { bigint: true });
  return [st.dev, st.ino, st.birthtimeNs].join('-');
};
// The program reads one native ID. An account that a test calls wrong has another one.
function reading(script) {
  const { running, scripting, epoch, accountID, ...live } = script.inspect();
  const wrong = live.account && accountID !== undefined && !accountID.endsWith(live.account);
  const absent = 'account' in live && live.account === undefined;
  return { running, scripting, epoch,
    accountID: absent ? undefined : wrong ? 'iMessage;+;' + live.account : accountID };
}
class Refusal extends Error {}
const need = (ok, reason) => { if (!ok) throw new Refusal(reason); };

export function standin({ dbFile, script }) {
  function read(request, floor, fn) {
    const { generation } = request;
    need(generation === undefined || generation === identity(dbFile), 'generation');
    const db = new DatabaseSync(dbFile, { readOnly: true });
    try {
      let date = floor.date;
      if (floor.rises) date = db.prepare('SELECT CAST(date AS TEXT) AS d FROM message WHERE ROWID>? AND date>=? ' +
        'AND ROWID NOT IN (SELECT value FROM json_each(?)) ORDER BY ROWID LIMIT 1')
        .get(floor.row, BigInt(date), JSON.stringify(floor.refused))?.d ?? date;
      db.exec(floorViews({ ...floor, date }));
      return fn(db);
    } finally { db.close(); }
  }
  const floored = (request, fn) => {
    need([request.floor?.row, request.floor?.chat].every(Number.isSafeInteger), 'floor');
    need(request.generation, 'generation');
    return read(request, request.floor, fn);
  };
  function sequence(db, table) {
    const found = db.prepare('SELECT seq FROM sqlite_sequence WHERE name=?').get(table)?.seq;
    need(Number.isSafeInteger(found), 'store sequence');
    return found;
  }
  const members = (db, chat) => db.prepare('SELECT h.id FROM chat_handle_join j LEFT JOIN handle h ' +
    'ON h.ROWID=j.handle_id WHERE j.chat_id=? ORDER BY h.id').all(chat).map(x => x.id);

  function rows(db, { id, login, line }, condition, ...args) {
    return db.prepare('SELECT m.ROWID AS row,CAST(m.date AS TEXT) AS nanos,m.guid,m.text,m.service,m.is_from_me,' +
      'm.error,m.is_sent,m.is_delivered,m.date_edited,m.date_retracted,m.associated_message_guid,' +
      'm.associated_message_type,m.thread_originator_guid,h.id AS sender,j.chat_id AS chat,' +
      "(m.service='iMessage' AND c.service_name='iMessage') AS blue," + 'c.style,c.display_name AS name,(c.account_id=? AND c.account_login=? AND m.account=? AND ' +
      'c.last_addressed_handle=? AND m.destination_caller_id=?) AS bound FROM message m ' +
      'JOIN chat_message_join j ON j.message_id=m.ROWID JOIN chat c ON c.ROWID=j.chat_id ' +
      'LEFT JOIN handle h ON h.ROWID=m.handle_id WHERE ' + condition + ' ORDER BY m.ROWID')
      .all(id, login, login, line, line, ...args).map(m => {
        const base = { id: m.row, nanos: m.nanos, withheld: !m.bound, mutation: false };
        if (!m.bound) return base;
        const type = m.associated_message_type;
        const reaction = type >= 2000 && type <= 3006;
        const event = m.date_retracted > 0 ? 'unsend' : m.date_edited > 0 ? 'edit' : reaction ? 'reaction' : 'message';
        const word = ['love', 'like', 'dislike', 'laugh', 'emphasis', 'question'][type % 1000];
        return { ...base, guid: m.guid, event, revision: m.date_edited + '/' + m.date_retracted,
          text: event === 'unsend' ? '' : event === 'reaction' ? (type >= 3000 ? 'removed ' : '') + word : m.text ?? '',
          target: m.associated_message_guid ?? m.thread_originator_guid ?? undefined,
          service: m.service, sender: m.sender ?? undefined, chat: String(m.chat), name: m.name ?? undefined,
          style: m.style, error: m.error, mine: !!m.is_from_me, sent: !!m.is_sent, delivered: !!m.is_delivered,
          members: m.blue ? members(db, m.chat) : [], files: !m.blue ? [] : db.prepare('SELECT a.filename AS name,a.mime_type AS type,' +
            'a.total_bytes AS size FROM message_attachment_join j JOIN attachment a ON a.ROWID=j.attachment_id ' +
            'WHERE j.message_id=?').all(m.row) };
      });
  }
  const early = db => db.prepare('SELECT count(*) AS early,min(ROWID) AS first FROM withheld WHERE early').get();
  function target(db, request) {
    const { id, login, line } = request.account;
    const row = db.prepare("SELECT guid,style FROM chat c WHERE ROWID=? AND service_name='iMessage' AND " +
      'account_id=? AND account_login=? AND last_addressed_handle=? AND style IN (43,45) AND ' +
      '(SELECT count(*) FROM chat o WHERE o.guid=c.guid)=1').get(request.chat, id, login, line);
    need(row?.guid, 'target');
    return { ...row, members: members(db, request.chat) };
  }

  const operations = {
    inspect() {
      const live = { runner: 'standin', ...reading(script), store: false };
      try {
        const [newest, newestChat] = read({}, { row: 0, chat: 0, date: '0', refused: [] },
          db => [sequence(db, 'message'), sequence(db, 'chat')]);
        return { ...live, store: true, generation: identity(dbFile), newest, newestChat };
      } catch { return live; }
    },
    early: request => floored(request, early),
    watch: request => floored(request, db => {
      const found = early(db);
      if (found.early) return { ...found, rows: [] };
      const fresh = [...rows(db, request.account, 'm.ROWID>?', request.after),
        ...db.prepare('SELECT ROWID AS id,CAST(date AS TEXT) AS nanos FROM withheld WHERE NOT early AND ROWID>?')
          .all(request.after).map(row => ({ ...row, withheld: true, mutation: false }))].sort((a, b) => a.id - b.id);
      const changed = rows(db, request.account, "m.ROWID<=? AND (m.date_edited>0 OR m.date_retracted>0 OR " +
        "(m.is_from_me=1 AND (m.error<>0 OR m.service<>'iMessage')))", request.after);
      return { early: 0, rows: [...fresh, ...changed.map(row => ({ ...row, mutation: true }))] };
    }),
    rows: request => floored(request, db => ({ rows: rows(db, request.account, 'j.chat_id=?', request.chat) })),
    target: request => floored(request, db => ({ target: target(db, request) })),
    send(request) {
      const { message, account } = request;
      need((message.text === undefined) !== (message.file === undefined) && message.members.length, 'message');
      floored(request, db => {
        const chat = target(db, request);
        need(chat.guid === message.guid && chat.style === message.style &&
          JSON.stringify(chat.members) === JSON.stringify(message.members), 'binding');
        need(sequence(db, 'message') === message.newest, 'newer row');
      });
      script.send({ chat: String(request.chat), guid: message.guid, text: message.text, file: message.file,
        account: account.login, accountID: account.id, service: 'iMessage', members: message.members });
      return { submitted: true };
    },
  };
  return {
    fault: () => undefined,
    call(request) {
      try { return operations[request.op](JSON.parse(JSON.stringify(request))); }
      catch (e) {
        if (e instanceof Refusal) return { refused: e.message };
        throw e;
      }
    },
  };
}

// The patched source itself, built with a script runner that only writes to a file.
// A send is asked for only when the program says that it holds that runner.
export function testBuild({ file, dbFile, script }) {
  const folder = path.dirname(dbFile);
  const real = program({ file, sha256: hash(fs.readFileSync(file)), store: dbFile });
  const say = value => fs.writeFileSync(path.join(folder, 'answer.json'), JSON.stringify(value));
  return {
    fault: real.fault,
    call(request) {
      process.env.LINE_TEST_FOLDER = folder;
      say(reading(script));
      if (request.op !== 'send') return real.call(request);
      assert.equal(real.call({ op: 'inspect' }).runner, 'file', 'not the file runner');
      say({ submitted: true });
      const answer = real.call(request);
      if (!answer.submitted) return answer;
      const handed = JSON.parse(fs.readFileSync(path.join(folder, 'handed.json'), 'utf8'));
      assert.equal(handed.source, automation);
      const { filePath, ...input } = JSON.parse(handed.input);
      script.send({ ...input, file: filePath, chat: String(request.chat),
        account: request.account.login, service: 'iMessage' });
      return answer;
    },
  };
}

export const chosen = options => process.env.IMSG_LINE_TEST_BUILD
  ? testBuild({ file: process.env.IMSG_LINE_TEST_BUILD, ...options }) : standin(options);
