// door-rig.js — a clients' line (clients-rig.js) with the commands on it, as
// commands/*.sh ask for them, and with the gateway's rules on who is answered.

import assert from 'node:assert/strict';
import fs from 'node:fs';

import { ANA, DAY, clientsLine } from './clients-rig.js';

// The gateway's own sentences (gateway/src/clients.ts).
export const SAYS = {
  office_chat: 'The office answered here; nothing sent. The chat is theirs until your owner gives it back.',
  door_closed: 'The door is closed: nobody is answered on this number until it is opened again. Nothing was sent.',
  no_line: 'They have not written since the door was opened. Nothing was sent.',
  stopped: 'They said stop, and that holds until your owner allows them again. Nothing was sent.',
  window_closed: 'Their last line is more than 24 hours old, and nobody is written to so late. Nothing was sent.',
  lines_spent: '3 of your lines stand after their last one: nothing more until they write again. Nothing was sent.',
  day_spent: 'This number has sent its 500 answers of the last 24 hours, your owner\'s figure. Nothing was sent.',
};
const OUT_OF_THE_CHAT = ['door_closed', 'no_line', 'stopped', 'office_chat'];

export async function doorLine(t) {
  // No test here cuts the power, and a sync of each line takes most of the time.
  t.mock.method(fs, 'fsyncSync', () => {});
  const r = await clientsLine(t);
  const { gw, refused } = r;
  gw.replayHeaders = { 'x-gc-replayed': 'true' };
  // Who last wrote a day ago is not in the gateway's list any more; a send still
  // gets the first rule that forbids it.
  const late = (id) => gw.lastInbound.get(id) <= r.clock.now() - DAY;
  const listed = gw.windowFor;
  gw.windowFor = (id) => (late(id) ? null : listed(id));
  gw.verdict = (id, { read }) => {
    const error = refused.get(id) ?? (late(id) ? 'window_closed' : undefined);
    return error && !(read && !OUT_OF_THE_CHAT.includes(error)) ? { status: 422, error, words: SAYS[error] } : null;
  };
  return Object.assign(r, {
    files: r.dir.replace(/data$/, '.wa-media'),
    // A command that prints its answer says so (commands/common.sh wa_verb).
    async run(verb, body) {
      const got = await r.unheard(verb, body);
      if (got.told) await r.line.routes['POST /verb/told']({ key: got.told });
      return got;
    },
    // One that ended before the answer came: gc's proxy or the command itself was gone.
    unheard: async (verb, body) => {
      const { status, json } = await r.line.routes[['people', 'day'].includes(verb) ? `GET /verb/${verb}` : `POST /verb/${verb}`](body);
      assert.equal(status, 200);
      assert.ok(json.out.every((l) => !l.includes('\n')), 'a line is one line');
      return { ...json, text: json.out.join('\n') };
    },
    // As the command does it: the lines are printed, and then they count as shown.
    async read(chat = 'p-1234', lines) {
      const got = await r.run('read', { chat, lines });
      if (got.upto !== undefined) assert.equal((await r.shown(got)).status, 200, 'the lines count as read');
      return got;
    },
    // What commands/read.sh says once the lines stand in front of the reader.
    shown: ({ chat, called, who, upto }) => r.ask('POST /seen', { chat, called, who, upto }),
    send: (text, more) => r.run('send', { chat: 'p-1234', text, ...more }),
    // Somebody wrote, and it was read.
    async ready(...lines) {
      for (const line of lines.length ? lines : ['How much is it?']) r.says(ANA, line);
      await r.read();
    },
    rows: (got) => got.out.filter((l) => l.startsWith('{')).map((l) => JSON.parse(l)),
    calls: (route) => gw.requests.filter((q) => q.route === route),
    kept: () => (fs.existsSync(`${r.dir}/sent.json`) ? JSON.parse(r.file('sent.json')) : { sends: {} }),
    state: async (chat = 'p-1234') => (await r.states())[chat],
    media() { fs.mkdirSync(r.files); return r.files; },
  });
}
