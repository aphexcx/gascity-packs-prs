// clients-rig.js — a clients' line inside the test's own process, against the
// stand-in gateway and gc over real HTTP, one pass at a time on a clock the test
// moves; so no test waits for time to go by. clients.test.js starts the line as
// gc does.

import fs from 'node:fs';
import path from 'node:path';

import { createLine } from '../src/clients.js';
import { CITY, CREDENTIAL, startFakeGateway, startFakeGc, tempDir } from './fakes.js';

export const MINUTE = 60 * 1000;
export const HOUR = 60 * MINUTE;
export const DAY = 24 * HOUR;
export const ANA = { id: 'US.1000000000000777', number: '15550101234' };
export const BEN = { id: 'US.1000000000000888', number: '15550105678' };
export const NIL = { id: 'US.100000000000aB9z', number: null }; // Meta gives no number
export const WORDS = 'zebrawords of a client';

export async function clientsLine(t) {
  const dir = tempDir();
  let now = Date.parse('2026-11-04T15:00:00Z');
  const clock = { now: () => now, advance(ms) { now += ms; } };
  const gw = await startFakeGateway({ clock });
  const gc = await startFakeGc({ clock });
  // Five seconds by default, and a loaded machine can stop a test for longer:
  // then a kept connection is cut in the middle of a call.
  gw.server.keepAliveTimeout = 60000;
  gc.server.keepAliveTimeout = 60000;
  // The gateway's clients' mode: only people of the last 24 hours, each with
  // whose chat it is and the code that a send would be refused with.
  const refused = new Map();
  const plain = gw.windowFor;
  gw.windowFor = (id) => ({ ...plain(id), whose: refused.get(id) === 'office_chat' ? 'office' : 'assistant', refused: refused.get(id) ?? null });
  const inDay = () => { for (const [id, at] of gw.lastInbound) if (at <= clock.now() - DAY) gw.bound.delete(id); };
  const logs = [];
  const cfg = { city: CITY, gcAPIBase: gc.url, dir: path.join(dir, 'data'), files: path.join(dir, '.wa-media'), gatewayURL: gw.url, credential: CREDENTIAL };
  const open = (more) => createLine({ cfg: { ...cfg, ...more }, clock: clock.now, log: (...args) => logs.push(args.join(' ')) });
  const begun = clock.now();
  let k = 0;
  const r = {
    dir: cfg.dir, clock, gw, gc, logs, refused, open,
    line: open(),
    restart: () => { r.line = open(); },
    says(who, body = WORDS, message = {}) {
      k += 1;
      const before = gw.lastInbound.get(who.id);
      const id = gw.addDelivery({
        conversation_id: who.id, user_id: who.id, wa_id: who.number, profile_name: 'Zebra Name',
        message: { id: `wamid.in.${k}`, from_user_id: who.id, timestamp: String(Math.floor(clock.now() / 1000)), type: 'text', ...(body === null ? {} : { text: { body } }), ...message },
      });
      // What is no line of theirs moves no clock and makes nobody known at the
      // gateway; a message that was not passed on is one from a stranger alone.
      const line = !['reaction', 'edit', 'revoke', 'unsupported'].includes(message.type) || (before === undefined && message.errors?.[0].code === 131060);
      if (!line && before) gw.lastInbound.set(who.id, before);
      else if (!line) { gw.lastInbound.delete(who.id); gw.bound.delete(who.id); }
      // Never ahead of the gateway's own clock.
      else gw.lastInbound.set(who.id, Math.max(before ?? 0, Math.min(gw.lastInbound.get(who.id), clock.now())));
      return id;
    },
    // A pass at every step, as long as is said.
    async runs(ms, step = MINUTE / 2) {
      for (let left = ms; left > 0; left -= step) {
        clock.advance(step);
        inDay();
        await r.line.pass();
      }
    },
    ask: async (route, body) => {
      try { return await r.line.routes[route](body); } catch (err) { return { status: err.status ?? 500, json: { error: err.message } }; }
    },
    people: async () => { inDay(); return (await r.ask('GET /people')).json; },
    states: async () => Object.fromEntries((await r.people()).people.map((p) => [p.chat, p.state])),
    talk: async (chat, lines) => { inDay(); return (await r.ask('POST /talk', { chat, lines })).json; },
    read: async (chat) => r.ask('POST /seen', { chat, upto: (await r.talk(chat)).upto }),
    // [minutes since the start, how many people] of each wake that was posted.
    wakes: () => gc.posts.map((p) => [Math.round((p.at - begun) / MINUTE * 10) / 10, p.text.match(/^(\d+) (?:person|people)/)[1]]),
    // Whose session each wake went to.
    told: () => gc.pastes.map((p) => p.session),
    file: (name) => fs.readFileSync(path.join(cfg.dir, name), 'utf8'),
    talks: () => fs.readdirSync(path.join(cfg.dir, 'talk')),
  };
  t.after(async () => { await gw.close(); await gc.close(); fs.rmSync(dir, { recursive: true, force: true }); });
  return r;
}
