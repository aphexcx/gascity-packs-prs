// clients.js — the whole process of a clients' line: a business's own number,
// to which its clients write. run.sh starts it in place of index.js when gc's
// name for the service is whatsapp-clients; that name is the line's kind, and
// no setting changes it.
//
// The people here are strangers to the city's owner. So what index.js does for
// owners is not switched off here but absent: the window-keeper, never-silent,
// the arrival reaction, voice notes, mail about given-up messages, and the
// hand-over of each message to gc.
//
// What it does: it asks the gateway what came in, writes each line into the
// file of the person who wrote it, and only then confirms it (people.js). When
// somebody waits, the session `clients` gets one wake with a count (wake.js);
// what was written it reads by the commands, through the routes below. No
// client's word goes to gc, in either direction.
//
// Only one process at a time has the files: a new one waits for the lock (lock.js)
// before it reads them.
//
// A piece of its own file adds its routes in createLine, with one line:
// Object.assign(routes, itsRoutes(line)).
//
// Env (run.sh sources it from this line's own file; before that it drops the
// Dynasty number's values from the supervisor's environment, by name):
//   GC_CITY_NAME, GC_API_BASE_URL     the gc city and its API
//   WHATSAPP_GATEWAY_URL              this line's own gateway
//   WHATSAPP_GATEWAY_CREDENTIAL       what `gc whatsapp enroll --line clients` got from it
//   GC_SERVICE_SOCKET                 gc's; commands reach it at /svc/whatsapp-clients
//   GC_CITY_PATH                      gc's; the files are in its .gc/services/whatsapp-clients/data
//   HOME                              the linked road's list of those who said stop is in it (owner.js)
//   WHATSAPP_POLL_MS (15000)          how often the gateway is asked; a command asks at once
//   WHATSAPP_TEST_CLOCK               test-only; unset in production

import fs from 'node:fs';
import http from 'node:http';
import os from 'node:os';
import path from 'node:path';
import { setTimeout as sleep } from 'node:timers/promises';
import { pathToFileURL } from 'node:url';

import { statusRoutes } from './clients-status.js';
import { createClock } from './clock.js';
import { createDoor } from './door.js';
import { createGatewayClient, readWholeInbox } from './gateway.js';
import { createGcClient } from './gc.js';
import { createHandover } from './handover.js';
import { ladderDelay } from './http.js';
import { waitForLock } from './lock.js';
import { HEAR_MS, openDoor } from './owner.js';
import { changes, notPassedOn, openPeople, OURS } from './people.js';
import { ACCOUNT, createWake } from './wake.js';

const MAX_BODY_BYTES = 1024 * 1024;
const DYNASTY_GATEWAY = 'whatsapp.dynasty.computer';
const ACK_IDS = 500; // the gateway's most in one call
const REFUSED_POLL_MS = 5 * 60 * 1000;
const WAITING = 'waiting for the adapter before me';
const HOLD_MS = 15000;
const MINUTE = 60; // the times of the files and of the gateway are seconds
const DAY = 24 * 60 * MINUTE;

export function loadConfig(env = process.env) {
  const missing = ['GC_CITY_NAME', 'GC_CITY_PATH', 'GC_API_BASE_URL', 'WHATSAPP_GATEWAY_URL', 'GC_SERVICE_SOCKET'].filter((name) => !env[name]);
  if (missing.length) throw new Error(`missing required env vars: ${missing.join(', ')}`);
  if (!URL.canParse(env.WHATSAPP_GATEWAY_URL)) throw new Error('WHATSAPP_GATEWAY_URL is not an address');
  if (new URL(env.WHATSAPP_GATEWAY_URL).hostname.replace(/\.$/, '') === DYNASTY_GATEWAY) {
    throw new Error('WHATSAPP_GATEWAY_URL is the Dynasty number\'s gateway; a clients\' line has one of its own');
  }
  return {
    city: env.GC_CITY_NAME,
    gcAPIBase: env.GC_API_BASE_URL,
    dir: path.join(env.GC_CITY_PATH, '.gc', 'services', 'whatsapp-clients', 'data'),
    files: path.join(env.GC_CITY_PATH, '.wa-media'),
    socket: env.GC_SERVICE_SOCKET,
    gatewayURL: env.WHATSAPP_GATEWAY_URL,
    credential: env.WHATSAPP_GATEWAY_CREDENTIAL || '',
    pollMs: Number(env.WHATSAPP_POLL_MS) || 15000,
    // The linked road's list of those who said stop, for all numbers of the box.
    stopFolder: env.HOME ? path.join(env.HOME, '.whatsapp-stopped') : '',
    // Where sessions write: no program is run from there (linked.js).
    noTools: [path.join(env.GC_CITY_PATH, '.gc', 'worktrees'), path.join(env.GC_CITY_PATH, '.gc', 'services', 'whatsapp-clients', 'data'),
      path.join(env.GC_CITY_PATH, '.wa-media'), os.tmpdir(), '/tmp', '/var/tmp', '/dev/shm'],
  };
}

async function readJSON(req) {
  const chunks = [];
  let size = 0;
  for await (const chunk of req) {
    size += chunk.length;
    if (size > MAX_BODY_BYTES) throw Object.assign(new Error('body too large'), { status: 413 });
    chunks.push(chunk);
  }
  try { return JSON.parse(Buffer.concat(chunks).toString('utf8')); } catch { throw Object.assign(new Error('the body must be JSON'), { status: 400 }); }
}

// routes: 'METHOD /path' -> async (body) => ({ status, json }); body is the
// parsed JSON of a POST. An error answers its status, or 500, with its message.
export function createListener(routes) {
  return async (req, res) => {
    let answer;
    try {
      const handler = routes[`${req.method} ${new URL(req.url, 'http://adapter').pathname}`];
      answer = handler ? await handler(req.method === 'POST' ? await readJSON(req) : undefined) : { status: 404, json: { error: 'not found' } };
    } catch (err) {
      answer = { status: err.status ?? 500, json: { error: err.message } };
    }
    res.writeHead(answer.status, { 'Content-Type': 'application/json' }).end(JSON.stringify(answer.json));
  };
}

// What answers while the process before this one still runs. The health check gets
// a 2xx with gc's advisory header, so gc sees no failed start and sends the commands
// here. A command is kept until this process has the files; after holdMs it gets the
// 503 that gc itself gives for a service that is not ready, and nothing was done.
export function createWaitingListener({ running, holdMs, city }) {
  return async (req, res) => {
    if (req.method === 'GET' && req.url === '/healthz') {
      res.writeHead(200, { 'Content-Type': 'application/json', 'X-GC-Health': 'degraded', 'X-GC-Health-Reason': WAITING })
        .end(JSON.stringify({ ok: true, line: 'clients', city, waiting: WAITING }));
      return;
    }
    const listener = await Promise.race([running, sleep(holdMs, undefined, { ref: false })]);
    // The caller gave up and may have asked again: it must not be done late.
    if (res.destroyed) return;
    if (listener) await listener(req, res);
    else res.writeHead(503, { 'Content-Type': 'application/json' }).end(JSON.stringify({ error: `service unavailable: ${WAITING}` }));
  };
}

function log(...args) {
  console.log(new Date().toISOString(), ...args);
}

// Whether the gateway's last word on a person was asked for after the newest that they said.
const upToDate = (person) => person.word_on >= person.said;

// What a chat is now: the gateway's word on it (w, its entry in GET /v1/window),
// then ours on what is still open. When the last line is a day old the gateway says
// nothing more, and its last word stands while nothing has come since: the office can
// have taken the chat over, or given it back.
function stateOf(person, w) {
  const told = w?.refused !== undefined;
  const word = told ? w.refused : person.word;
  const refused = !upToDate(person) && (!told || OURS.has(word)) ? 'not_known'
    : told || !OURS.has(word) ? word : w ? 'not_told' : 'window_closed';
  if (refused === 'office_chat') return { state: 'office', refused };
  if (refused !== null) return { state: 'refused', refused };
  return { state: person.unread ? 'waits' : person.in > person.done ? 'read' : 'quiet', refused };
}

// The line without its socket and its timer. clock: () => milliseconds.
export function createLine({ cfg, clock, log: say = log }) {
  const now = () => Math.floor(clock() / 1000);
  fs.mkdirSync(cfg.dir, { recursive: true, mode: 0o700 });
  const people = openPeople({ dir: cfg.dir, now });
  const gateway = createGatewayClient({ url: cfg.gatewayURL, credential: cfg.credential });
  const gc = createGcClient({ base: cfg.gcAPIBase, city: cfg.city, account: ACCOUNT });
  const wake = createWake({ dir: cfg.dir, now, gc, city: cfg.city, log: say });
  let auth = cfg.credential ? 'not tried' : 'not enrolled';
  let took = null;
  let stuck = 0;

  async function takeAll() {
    try {
      const deliveries = await readWholeInbox(gateway);
      stuck = deliveries.length; // until they are written down
      const word = deliveries.some(notPassedOn) ? await windows() : new Map();
      let notices = 0;
      const safe = people.take(deliveries, {
        // The gateway moves this second to a line, never ahead of its own clock.
        counted: ({ conversation_id: id, message, received_at: received }) => word.get(id)?.last_inbound_at >= Math.min(Number(message.timestamp) || received, received),
        onNotice: () => { notices += 1; },
        onFault: (err) => say(`messages stay at the gateway, they cannot be written down: ${err.code ?? err.message}`),
      });
      stuck -= safe.length;
      if (notices) say(`${notices} notice of a message that WhatsApp did not pass on, about nobody who is known here or can be answered: not kept`);
      for (let i = 0; i < safe.length; i += ACK_IDS) await gateway.ack(safe.slice(i, i + ACK_IDS));
      auth = 'ok';
      took = now();
    } catch (err) {
      if (err.auth && cfg.credential) auth = 'revoked or not enrolled';
      throw err;
    }
  }
  // One at a time. A look that is under way can have asked before the newest line
  // came, so whoever calls then gets the next one.
  let taking;
  let next;
  function take() {
    if (!taking) return (taking = takeAll().finally(() => { taking = undefined; }));
    next ??= taking.catch(() => {}).then(() => { next = undefined; return take(); });
    return next;
  }

  // By person, the gateway's word on everybody whose last line is less than a day old.
  // Asked once more when somebody wrote meanwhile: the answer does not speak for that line.
  async function windows(once = false) {
    const asked = new Map(people.all().map((p) => [p.id, p.said]));
    const { windows: list } = await gateway.window();
    people.heard(list, asked);
    if (!once && people.all().some((p) => p.said !== asked.get(p.id))) return windows(true);
    return new Map(list.map((w) => [w.conversation_id, w]));
  }
  const waiting = (word) => people.all().filter((p) => stateOf(p, word.get(p.id)).state === 'waits');

  // For a command: what lies at the gateway is taken in, and then the gateway
  // is asked. Without its answer nobody can say who may be answered.
  async function fresh() {
    const ask = async () => { await take(); return windows(); };
    try {
      // A kept connection that the other side has closed shows only at its next
      // use: asked once more.
      return await ask().catch((err) => { if (err.noAnswer) return ask(); throw err; });
    } catch (err) {
      throw Object.assign(new Error(err.auth ? 'the gateway does not know this box: gc whatsapp enroll --line clients'
        : `the gateway did not answer, so nobody can say who waits (${err.message})`), { status: 502 });
    }
  }

  const line = {
    gateway,
    people,
    clock,
    log: say,
    dir: cfg.dir,
    noTools: cfg.noTools,
    take,
    async standing(id) {
      const w = (await windows()).get(id);
      return { ...stateOf(people.all().find((p) => p.id === id) ?? {}, w), closes: w?.window_closes_at ?? null };
    },
  };

  const health = () => ({ ok: true, line: 'clients', city: cfg.city, gateway_auth: auth });
  const routes = {
    'GET /healthz': async () => ({ status: 200, json: health() }),
    // From the files alone, so that it answers without the gateway too.
    'GET /status': async () => {
      const unread = people.all().filter((p) => p.unread);
      return {
        status: 200,
        json: {
          line: 'clients', health: health(), taking: true, took, stuck,
          people: people.all().length, unread: unread.length, since: Math.min(...unread.map((p) => p.since)) || null, wake: wake.status(),
        },
      };
    },
    'GET /people': async () => {
      const word = await fresh();
      // Beside them whoever wrote something on which the gateway can give no word any more.
      const list = people.all().filter((p) => word.has(p.id) || (p.unread && !upToDate(p)))
        .map((p) => ({ chat: people.nameOf(p.id), ...stateOf(p, word.get(p.id)), since: p.since, unread: p.unread, first: p.first, last: p.last }))
        .sort((a, b) => (a.since ?? Infinity) - (b.since ?? Infinity) || b.last - a.last);
      return { status: 200, json: { waiting: list.filter((p) => p.state === 'waits').length, people: list } };
    },
    'POST /talk': async ({ chat, lines: most = 30 }) => {
      if (!Number.isInteger(most) || most < 1 || most > 200) return { status: 400, json: { error: 'lines is a number from 1 to 200' } };
      const word = await fresh();
      const person = people.find(chat);
      const standing = stateOf(person, word.get(person.id));
      if (standing.refused === 'not_known') {
        throw Object.assign(new Error(`it is not known whose chat ${person.chat} is: the gateway has not said it since they last wrote, and the office may have it. `
          + 'Nothing of it is shown. Hand this person over, or wait for their next message'), { status: 409 });
      }
      const all = OURS.has(standing.refused) || standing.refused === 'not_told' ? people.talk(person.id) : [];
      // The newest lines, and always from the first one on that no read has shown.
      const news = person.unread || all.some((l) => l.n > person.seen && changes(l));
      const unread = news ? all.findIndex((l) => l.n > person.seen) : all.length;
      const from = Math.max(0, Math.min(all.length - most, unread));
      const lines = all.slice(from, from + 200);
      return {
        status: 200,
        json: {
          chat: person.chat, who: person.who, ...standing, since: person.since, unread: person.unread,
          lines, earlier: from, later: all.length - from - lines.length, upto: lines.at(-1)?.n ?? 0,
          // What the office typed there never comes to the box: how much, and when.
          office: { lines: word.get(person.id)?.office_lines ?? 0, last: word.get(person.id)?.office_last ?? null },
        },
      };
    },
    // who: as the talk came with it; called: the name it was asked for by. Without
    // `who` the lines count as read, and no name counts as shown.
    'POST /seen': async ({ chat, called = chat, who, upto }) => {
      if (!Number.isInteger(upto) || upto < 0) return { status: 400, json: { error: 'upto is the number that the talk came with' } };
      const person = people.find(chat);
      if (who && who !== person.who) return { status: 409, json: { error: `${person.chat} is somebody else now` } };
      return { status: 200, json: { chat: person.chat, unread: people.seen(person.id, upto, who ? [...new Set([chat, called])] : []).unread } };
    },
    'POST /forget': async ({ chat, all }) => {
      if (all && chat) return { status: 400, json: { error: 'one person or everybody, not both' } };
      // What still lies at the gateway would bring them back with their old words.
      // It holds up nobody's word when the gateway does not answer.
      const whole = await take().then(() => stuck === 0, () => false);
      const forgotten = all === true ? people.forgetAll() : people.forget([people.find(chat).id]);
      say(`forgot ${forgotten} at the owner's word`);
      return { status: 200, json: { forgotten, whole } };
    },
  };
  const door = createDoor(line, { routes, files: cfg.files });
  Object.assign(routes, door.routes);

  line.door = openDoor(line, cfg);
  Object.assign(routes, line.door.routes);

  line.handover = createHandover(line, { routes, client: door, gc, city: cfg.city });
  Object.assign(routes, line.handover.routes);
  line.owed = line.handover.owed;

  Object.assign(routes, statusRoutes(line, routes));

  // Whom the gateway refused at the last look, and when that was.
  let notNow = { at: 0, ids: new Set() };

  return {
    ...line,
    routes,
    refused: () => auth === 'revoked or not enrolled' || auth === 'not enrolled',

    // One turn of the loop.
    async pass() {
      await door.tidy();
      await take();
      // Only now: somebody can have written again while the box was off.
      const old = people.forgetOld();
      if (old) say(`forgot ${old} whose last line is 90 days old`);
      // The gateway is asked who may be answered only when a wake would go, and once
      // a minute about those whom it refused, or of whom it has said nothing since they
      // last wrote. After a day nobody is answered, and it says nothing more.
      const lately = now() >= notNow.at && now() < notNow.at + MINUTE;
      const open = people.all().filter((p) => p.unread && p.last > now() - DAY);
      const unsaid = !lately && people.all().some((p) => p.last > now() - DAY && !upToDate(p));
      if (unsaid || wake.due(open.filter((p) => !(lately && notNow.ids.has(p.id))))) {
        const told = waiting(await windows());
        const may = new Set(told.map((p) => p.id));
        notNow = { at: now(), ids: new Set(open.map((p) => p.id).filter((id) => !may.has(id))) };
        if (wake.due(told) && await wake.tell(told)) people.told(told, now());
      }
      // The gateway's word on the people, also what a command was told, is written
      // down here alone.
      people.keep();
    },
  };
}

export async function main() {
  const cfg = loadConfig();
  let listener;
  const server = http.createServer((req, res) => listener(req, res));
  server.headersTimeout = 10000;
  server.requestTimeout = 60000;
  const listen = () => {
    fs.rmSync(cfg.socket, { force: true });
    server.listen(cfg.socket, () => log(`clients' line: listening on ${cfg.socket}`));
  };
  // Before the files are read, so that they are as the process before this one left
  // them. That one lets go of the lock only by its end, after its last write.
  let run;
  const running = new Promise((resolve) => { run = resolve; });
  await waitForLock({
    stateDir: cfg.dir,
    log,
    onWait: () => {
      listener = createWaitingListener({ running, holdMs: HOLD_MS, city: cfg.city });
      listen();
    },
  });
  const line = createLine({ cfg, clock: createClock() });
  listener = createListener(line.routes);
  run(listener);
  if (!server.listening) listen();

  let timer;
  let failed = 0;
  async function turn() {
    let next = cfg.pollMs;
    try {
      await line.pass();
      failed = 0;
    } catch (err) {
      // Never a client's word: an error's message has none (http.js, people.js).
      log(`the gateway or the files did not do their part: ${err.message}`);
      next = line.refused() ? REFUSED_POLL_MS : Math.max(cfg.pollMs, ladderDelay(failed));
      failed += 1;
    }
    timer = setTimeout(turn, next);
  }
  void turn();
  const hearing = setInterval(() => { void line.door.turn(); void line.handover.turn(); }, HEAR_MS);

  let stopping = false;
  for (const signal of ['SIGTERM', 'SIGINT']) {
    process.on(signal, () => {
      if (stopping) return;
      stopping = true;
      log(`${signal}: stopping`);
      clearTimeout(timer);
      clearInterval(hearing);
      // What a command learned since the last turn is written down as a turn would.
      const end = () => {
        try { line.people.keep(); } catch (err) { log(`the gateway's word on the people could not be written down: ${err.message}`); }
        process.exit(0);
      };
      // gc kills what still runs after two seconds: a request that is being
      // answered gets most of them.
      server.close(end);
      setTimeout(end, 1500).unref();
    });
  }
}

if (process.argv[1] && import.meta.url === pathToFileURL(fs.realpathSync(process.argv[1])).href) {
  main().catch((err) => {
    log(`fatal: ${err.message}`);
    process.exit(1);
  });
}
