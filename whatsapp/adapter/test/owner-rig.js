// owner-rig.js — the door of a clients' line (src/owner.js) in the real line
// (src/clients.js, with its people and its read) inside the test's own process, over
// real HTTP against one stand-in for both sides: the line's gateway (its inbox, door,
// marks and stops, by the rules of gateway/README.md) and gc (its record of the
// owner's chat on the Dynasty number, and that adapter's /publish). The clock moves
// only when a test moves it. Nothing leaves this machine.

import assert from 'node:assert/strict';
import crypto from 'node:crypto';
import fs from 'node:fs';
import http from 'node:http';
import path from 'node:path';

import { createLine } from '../src/clients.js';
import { accountKey } from '../src/owner-words.js';
import { adapterRequest, tempDir } from './fakes.js';

export const CITY = 'fixture-city';
export const OWNER = 'US.1000000000000001';
export const OTHER = 'US.1000000000000002';
export const ANA = { id: 'US.1000000000000777', number: '15550101234' };
export const BEN = { id: 'US.1000000000000888', number: '15550105678' };
export const NIL = { id: 'US.100000000000aB9z', number: null };
export const BIA = { id: 'US.1000000000000999', number: '551187650123' };
export const T0 = Date.parse('2026-11-04T15:00:00Z') / 1000;

export async function doorRig(t, { joined = T0 - 3600 } = {}) {
  const dir = tempDir();
  let now = T0;
  const s = {
    door: { state: 'closed', opened_at: null, changed_at: null, why: 'never_opened', words: null, dropped: 0, answers_last_day: 0, joined_at: joined,
      figures: { lines: 3, day: 500, quiet_days: null }, health: { checked_at: now, fault: null, mark: 'GREEN', card_missing: false } },
    chats: new Map(), stops: new Map(), records: [], published: [], calls: [],
    behind: 0, // seconds by which the gateway's clock is behind the box's
    down: false, gcDown: false, answer: null, hold: null,
    hides: {}, // by Meta's id, a number that the gateway alone knows
    inbox: [], // what lies at the gateway and the box has not fetched
    draws: [], // the next numbers that the door draws for a code; then they count on
  };
  const send = (res, status, json) => res.writeHead(status, { 'Content-Type': 'application/json' }).end(JSON.stringify(json));
  const changeDoor = (b) => {
    const d = s.door;
    if (b.state === 'open' && d.state === 'held') return [409, { error: 'door_held' }];
    if (b.state && b.state !== d.state && d.state !== 'held') Object.assign(d, { state: b.state, changed_at: now, why: 'owner', words: null, ...(b.state === 'open' ? { opened_at: now } : {}) });
    for (const k of ['lines', 'day', 'quiet_days']) if (k in b) d.figures[k] = b[k];
    return [200, d];
  };
  // One row a person and the newest word wins, at the same second the shut one.
  const markChat = ({ to, whose, keep, since = now - s.behind }) => {
    if (!to || (keep && whose !== 'office') || since > now - s.behind) return [400, { error: 'bad_request' }];
    const had = s.chats.get(to);
    if (!had || since > had.since || (since === had.since && whose === 'office')) s.chats.set(to, { whose, since, kept: Boolean(keep) });
    const { whose: w, since: at, kept } = s.chats.get(to);
    return [200, { whose: w, since: at, ...(kept ? { kept } : {}) }];
  };
  // By the number where the person has one, under the name of the linked road's file.
  const numberOf = (to) => s.hides[to] ?? r.people.all().find((p) => p.id === to)?.number ?? (/^\d+$/.test(to) ? to : null);
  const markStop = ({ to, key = numberOf(to) ? stopKey(numberOf(to)) : to, ends = (numberOf(to) ?? String(to)).slice(-4), stop, since }) => {
    if ((stop === false && since === undefined) || since > now - s.behind || (to === undefined && !/^[0-9a-f]{32}$/.test(key))) return [400, { error: 'bad_request' }];
    const row = s.stops.get(key) ?? { key, ends, since: 0, off: 0, by: 'box' };
    if (stop) row.since = Math.max(row.since, since ?? now - s.behind); else if (row.since) row.off = Math.max(row.off, since);
    row.stopped = row.since > 0 && row.since >= row.off;
    if (row.since) s.stops.set(key, row);
    return [200, row];
  };
  const refusedOf = (id) => {
    if (s.door.state !== 'open') return 'door_closed';
    if (s.stops.get(numberOf(id) ? stopKey(numberOf(id)) : id)?.stopped) return 'stopped';
    return s.chats.get(id)?.whose === 'office' ? 'office_chat' : null;
  };
  const server = http.createServer(async (req, res) => {
    const chunks = [];
    for await (const c of req) chunks.push(c);
    const body = chunks.length ? JSON.parse(Buffer.concat(chunks)) : undefined;
    const url = new URL(req.url, 'http://x');
    const route = `${req.method} ${url.pathname}`;
    if (url.pathname.startsWith('/v1/')) {
      s.calls.push([route, body]);
      if (s.down) return req.socket.destroy();
      if (route === 'POST /v1/door' && s.hold) await s.hold;
      if (route === 'GET /v1/door') { const answer = structuredClone(s.door); await s.slow; return send(res, 200, answer); }
      if (route === 'POST /v1/door') return send(res, ...changeDoor(body));
      if (route === 'POST /v1/chats' && s.chatsFail) return send(res, 500, { error: 'internal' });
      if (route === 'POST /v1/chats') return send(res, ...markChat(body));
      if (route === 'GET /v1/chats' && s.noChats) return send(res, 405, { error: 'method_not_allowed' });
      if (route === 'GET /v1/chats') return send(res, 200, { chats: [...s.chats].filter(([, m]) => m.whose === 'office').map(([to, m]) => ({ to, ends: m.ends ?? (numberOf(to) ?? to).slice(-4), kept: m.kept, since: m.since })) });
      if (route === 'GET /v1/inbox') return send(res, 200, { deliveries: s.inbox });
      if (route === 'POST /v1/inbox/ack') {
        s.inbox = s.inbox.filter(({ id }) => !body.ids.includes(id));
        return send(res, 200, {});
      }
      if (route === 'GET /v1/window') return send(res, 200, { windows: r.people.all().map((p) => ({ conversation_id: p.id, last_inbound_at: p.last, refused: refusedOf(p.id) })) });
      if (route === 'POST /v1/send') return send(res, 200, { message_id: 'wamid.sent' });
      if (route === 'POST /v1/read') return send(res, 200, { ok: true });
      if (route === 'GET /v1/stops') return send(res, 200, { stops: [...s.stops.values()] });
      if (route === 'POST /v1/stops') return send(res, ...markStop(body));
    }
    if (s.gcDown) return req.socket.destroy();
    // gc's proxy to the line's own process, where a test runs one.
    const mine = `/v0/city/${CITY}/svc/whatsapp-clients`;
    if (r.socket && url.pathname.startsWith(mine)) {
      const { status, json } = await adapterRequest(r.socket, req.method, url.pathname.slice(mine.length), body);
      return send(res, status, json);
    }
    if (route === `GET /v0/city/${CITY}/extmsg/transcript`) {
      const q = url.searchParams;
      let items = s.records.filter((r) => r.Conversation.conversation_id === q.get('conversation_id') && q.get('account_id') === 'dynasty' && r.Sequence > Number(q.get('after_sequence') ?? 0));
      if (q.get('order') === 'desc') items = items.reverse();
      return send(res, 200, { items: items.slice(0, Number(q.get('limit') ?? 100)) });
    }
    if (route === `POST /v0/city/${CITY}/svc/whatsapp/publish`) {
      if (s.answer) return send(res, 200, s.answer);
      s.published.push(body);
      // As outbound.js: only a publish of the command's kind is written into gc's record.
      if (body.metadata?.origin === 'cli') r.record('outbound', body.text, { conversation: body.conversation.conversation_id, actor: 'whatsapp-adapter' });
      return send(res, 200, { delivered: true, message_id: `wamid.out.${s.published.length}` });
    }
    return send(res, 404, { error: `no route ${route}` });
  });
  await new Promise((resolve) => { server.listen(0, '127.0.0.1', resolve); });
  const url = `http://127.0.0.1:${server.address().port}`;
  const data = path.join(dir, 'data');
  fs.mkdirSync(data);
  const logs = [];
  const stopFolder = path.join(dir, 'home', '.whatsapp-stopped');
  let drawn = 0;
  const cfg = {
    city: CITY, gcAPIBase: url, dir: data, files: path.join(dir, '.wa-media'), gatewayURL: url, credential: 'c', stopFolder,
    random: (n) => (s.draws.shift() ?? (drawn += 1)) % n,
  };
  let seq = 0;
  let wamid = 0;
  const r = {
    s, dir, url, logs, stopFolder, line: null, people: null, door: null, socket: null,
    now: () => now,
    later(seconds) { now += seconds; },
    restart() {
      r.line = createLine({ cfg, clock: () => now * 1000, log: (...a) => logs.push(a.join(' ')) });
      Object.assign(r, { people: r.line.people, door: r.line.door });
    },
    record(kind, text, { conversation = OWNER, actor = conversation, bot = false, at = now, id } = {}) {
      seq += 1;
      wamid += 1;
      s.records.push({ Sequence: seq, Kind: kind, Conversation: { scope_id: CITY, provider: 'whatsapp', account_id: 'dynasty', conversation_id: conversation, kind: 'dm' }, ProviderMessageID: id ?? `wamid.${wamid}`, Actor: { id: actor, display_name: 'Zebra', is_bot: bot }, Text: text, CreatedAt: new Date(at * 1000).toISOString() });
    },
    // The owner writes in their own chat on the Dynasty number.
    owner: (text, more) => r.record('inbound', text, more),
    // gc's store is put back to an older copy, and counts on from there.
    gcRestored(n) { s.records.length = n; seq = n; },
    // A client writes: the box has it, or (lies) it is still at the gateway.
    writes(who, text) { r.lies(who, text); r.people.take(s.inbox.splice(0)); },
    lies(who, text = 'zebrawords of a client') {
      wamid += 1;
      s.inbox.push({ id: wamid, kind: 'message', conversation_id: who.id, user_id: who.id, wa_id: who.number, message: { id: `wamid.${wamid}`, timestamp: String(now), type: 'text', text: { body: text } } });
    },
    // `gc whatsapp read`: the lines are printed, and then they count as shown (read.sh).
    async read(chat) {
      const got = (await r.line.routes['POST /verb/read']({ chat })).json;
      assert.equal(got.exit, 0, got.out.join('\n'));
      assert.equal((await r.line.routes['POST /seen']({ chat: got.chat, called: got.called, who: got.who, upto: got.upto })).status, 200);
    },
    // Somebody said stop, on this number or on another one of this box.
    saidStop: (number, since = now) => s.stops.set(stopKey(number), { key: stopKey(number), ends: number.slice(-4), since, off: 0, stopped: true, by: 'person' }),
    stopped: (who) => s.stops.get(who.number ? stopKey(who.number) : who.id)?.stopped,
    // A stop in the linked road's folder, as that road writes it.
    linkedStop(number, at = now) {
      fs.mkdirSync(stopFolder, { recursive: true });
      fs.writeFileSync(r.stopFile(number), JSON.stringify({ ends: number.slice(-4), utc: `${new Date(at * 1000).toISOString().slice(0, 19)}Z`, by: 'their word' }));
    },
    // One command: {code, out}.
    async run(verb, body) {
      const { json } = await r.door.routes[`POST /door/${verb}`](body ?? {});
      return { code: json.code, out: json.say.join('\n') };
    },
    turn: () => r.door.turn(),
    code: () => r.file().ask.code,
    file: () => JSON.parse(fs.readFileSync(path.join(data, 'door.json'), 'utf8')),
    // The owner's chat is named, and the door stands open by a yes of theirs.
    async opened() {
      await r.named();
      await r.run('open');
      r.later(60);
    },
    async named(lang = 'en') {
      r.owner('hello');
      await r.run('owner', { to: OWNER, lang });
      r.later(5);
    },
    stopFile: (number) => path.join(stopFolder, `${stopKey(number)}.json`),
    posts: (route) => s.calls.filter(([x]) => x === `POST ${route}`).map(([, body]) => body),
  };
  r.restart();
  t.after(() => { server.closeAllConnections(); server.close(); fs.rmSync(dir, { recursive: true, force: true }); });
  return r;
}

// The linked road's name for a number's file (door.py stop_file).
export const stopKey = (number) => crypto.createHash('sha256').update(`wwk-stopped:${accountKey(number)}`).digest('hex').slice(0, 32);
