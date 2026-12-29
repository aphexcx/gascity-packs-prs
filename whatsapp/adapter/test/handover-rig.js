// handover-rig.js — a clients' line (door-rig.js) whose gateway also has its door,
// its marks and its stops, beside the two roads to the office: a stand-in for the
// linked road's tool, which writes down what it was asked to send, and the
// Dynasty number's /publish at gc. Nothing leaves this machine.

import fs from 'node:fs';
import path from 'node:path';

import { doorLine } from './door-rig.js';

export const OWNER = 'US.1000000000000001';
export const HANDOVER = JSON.parse(fs.readFileSync(new URL('../../handover-words.json', import.meta.url), 'utf8'));

// It ends as `answers` says, one line a run: an exit code, and what it prints.
const TOOL = `import json, os, sys, time
here = os.path.dirname(os.path.abspath(__file__))
words = sys.argv[1:]
line = {'line': words[1]} if words[0] == '--line' else {}
words = words[2:] if line else words
text = open(words[1]).read()
answers = os.path.join(here, 'answers')
rows = open(answers).read().splitlines() if os.path.exists(answers) else []
code, said = (rows[0].split(' ', 1) if rows else ['0', 'sent'])
with open(answers, 'w') as f:
    f.write(''.join(row + '\\n' for row in rows[1:]))
with open(os.path.join(here, 'runs'), 'a') as f:
    f.write(json.dumps({'words': [words[0]] + words[2:], 'text': text, 'env': sorted(k for k in os.environ if k.startswith('WHATSAPP_')), **line}) + '\\n')
print(said)
if code == 'dies':
    os.kill(os.getpid(), 9)
sys.exit(int(code))
`;

export async function handoverLine(t) {
  // A hand-over tells the team behind the command's back: a test that is over waits for
  // that before its folder goes.
  let r;
  const after = (clean) => t.after(async () => { await r?.line.handover.turn(); await clean(); });
  r = await doorLine({ mock: t.mock, after });
  const sec = () => Math.floor(r.clock.now() / 1000);
  const door = {
    state: 'open', opened_at: sec() - 5 * 86400, changed_at: sec() - 5 * 86400, why: 'owner', words: null, dropped: 0, answers_last_day: 0,
    joined_at: sec() - 6 * 86400, figures: { lines: 3, day: 500, quiet_days: null },
    health: { checked_at: sec(), fault: null, mark: 'GREEN', card_missing: false }, no_training: null,
  };
  const marks = new Map();
  const stops = [];
  const mark = (to, whose, since = sec()) => {
    marks.set(to, { whose, since });
    if (whose === 'office') r.refused.set(to, 'office_chat'); else r.refused.delete(to);
    return { whose, since };
  };
  Object.assign(r, {
    door, marks, stops, mark, sec,
    chatsDown: 0, // so many calls to /v1/chats that the gateway answers with 503
    published: [], // what the owner reads there: one for each key
    publishing: [], // what the Dynasty number's adapter answers next, in place of delivered: a reason, or an HTTP status
    asked: [], // every key and text that /publish was asked with, also when it did not answer
  });
  r.gw.more = (route, body) => {
    if (route === 'GET /v1/door') return r.doorDown ? [503, { error: 'internal' }] : [200, door];
    if (route === 'GET /v1/stops') return [200, { stops }];
    if (route === 'POST /v1/chats' && r.chatsDown > 0) { r.chatsDown -= 1; return [503, { error: 'internal' }]; }
    if (route === 'POST /v1/chats') return [200, mark(body.to, body.whose, body.since)];
    if (route === 'GET /v1/chats') return [200, { chats: [...marks].filter(([, m]) => m.whose === 'office').map(([to, m]) => ({ to, ends: to.slice(-4), kept: false, since: m.since })) }];
    return null;
  };
  r.gc.more = (route, body) => {
    if (route !== 'POST /svc/whatsapp/publish') return null;
    r.asked.push([body.idempotency_key, body.text]);
    const refusal = r.publishing.shift();
    if (typeof refusal === 'number') return [refusal, { error: 'service unavailable' }];
    // As outbound.js answers a key that was used for another message.
    if (refusal === 'idempotency_conflict') return [409, { delivered: false, error: refusal, metadata: { reason: refusal } }];
    if (refusal) return [200, { delivered: false, error: refusal, metadata: { reason: refusal } }];
    if (!r.published.some((p) => p.idempotency_key === body.idempotency_key)) r.published.push(body);
    return [200, { delivered: true, message_id: `wamid.dyn.${r.published.length}` }];
  };
  // gc takes the next message for the Dynasty number and is gone before it answers.
  r.gcGoes = () => {
    const { more } = r.gc;
    r.gc.more = (route, body) => {
      const answer = more(route, body);
      if (route === 'POST /svc/whatsapp/publish') { r.gc.more = more; void r.gc.down(); }
      return answer;
    };
  };
  const tools = path.join(path.dirname(r.dir), 'linked');
  fs.mkdirSync(tools);
  r.tool = path.join(tools, 'wa.py');
  fs.writeFileSync(r.tool, TOOL);
  const matter = 'quer remarcar a consulta';
  return Object.assign(r, {
    // As the set-up leaves it: where the owner's chat is, their language and hour.
    owned({ road = 'linked', line, lang = 'en', hour = null } = {}) {
      const owner = road === 'linked' ? { road, tool: r.tool, ...(line ? { line } : {}) } : road && { road, conversation_id: OWNER };
      fs.writeFileSync(path.join(r.dir, 'door.json'), JSON.stringify({ owner, lang, hour }));
      r.restart();
    },
    set: (name, more) => r.run('handover-set', { name, ...more }),
    team: () => r.set('team', { tool: r.tool, group: 'team' }),
    hand: (chat = 'p-1234', more) => r.run('handover', { chat, lang: 'pt', matter, ...more }),
    turn: () => r.line.handover.turn(),
    day: () => r.run('day'),
    later(ms) { r.clock.advance(ms); },
    // What the linked road's tool ends with, run by run.
    ends: (...rows) => fs.writeFileSync(path.join(tools, 'answers'), rows.map((row) => `${row}\n`).join('')),
    runs: () => (fs.existsSync(path.join(tools, 'runs')) ? fs.readFileSync(path.join(tools, 'runs'), 'utf8').trim().split('\n').map(JSON.parse) : []),
    notes: () => JSON.parse(r.file('handover.json')),
    // The wakes for the owner's assistant.
    news: () => r.gc.posts.filter((p) => p.message.conversation.conversation_id === 'line-news').map((p) => p.text),
  });
}
