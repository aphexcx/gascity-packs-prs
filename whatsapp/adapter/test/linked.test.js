// linked.test.js — which file the process of a clients' line runs as the linked road's
// tool (src/linked.js): never one from a folder into which a session writes, neither
// when it is named nor when it already stands in the settings.

import assert from 'node:assert/strict';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import { test } from 'node:test';

import { loadConfig } from '../src/clients.js';
import { linkedTool } from '../src/linked.js';
import { HANDOVER, handoverLine } from './handover-rig.js';
import { tempDir } from './fakes.js';

const WRITTEN = /lies in a folder into which a session writes/;
const NONE = /there is no such file/;

// A made-up box: the kit where nobody writes, a session's folder, and links between them.
function box(t) {
  const root = fs.realpathSync(tempDir());
  t.after(() => fs.rmSync(root, { recursive: true, force: true }));
  const at = (...parts) => path.join(root, ...parts);
  for (const folder of ['kit', 'city/.gc/worktrees/clients', 'city/.gc/worktrees-kit']) fs.mkdirSync(at(folder), { recursive: true });
  for (const file of ['kit/wa.py', 'city/.gc/worktrees/clients/wa.py', 'city/.gc/worktrees-kit/wa.py']) fs.writeFileSync(at(file), 'print("sent")\n');
  fs.symlinkSync(at('kit/wa.py'), at('city/.gc/worktrees/clients/good.py'));
  fs.symlinkSync(at('city/.gc/worktrees/clients/wa.py'), at('kit/bad.py'));
  fs.symlinkSync(at('city/.gc/worktrees/clients'), at('kit/folder'));
  return { at, never: [at('city/.gc/worktrees'), at('not-there')] };
}

test('the file itself is what counts, after every link', (t) => {
  const { at, never } = box(t);
  assert.equal(linkedTool(at('kit/wa.py'), never), at('kit/wa.py'));
  assert.equal(linkedTool(at('city/.gc/worktrees/clients/good.py'), never), at('kit/wa.py'));
  assert.equal(linkedTool(at('city/.gc/worktrees-kit/wa.py'), never), at('city/.gc/worktrees-kit/wa.py'), 'a folder that only begins alike is another one');
  for (const bad of ['city/.gc/worktrees/clients/wa.py', 'kit/bad.py', 'kit/folder/wa.py', 'kit/../city/.gc/worktrees/clients/wa.py']) assert.throws(() => linkedTool(at(bad), never), WRITTEN, bad);
  for (const bad of [at('kit'), at('kit/none.py'), 'kit/wa.py', '', undefined, 7]) assert.throws(() => linkedTool(bad, never), NONE, String(bad));
  // A disk that takes A for a: it is the same file.
  const other = at('city/.GC/Worktrees/clients/wa.py');
  if (fs.existsSync(other)) assert.throws(() => linkedTool(other, never), WRITTEN);
  // The forbidden folder can itself be named by a link.
  fs.symlinkSync(at('city'), at('town'));
  assert.throws(() => linkedTool(at('city/.gc/worktrees/clients/wa.py'), [at('town/.gc/worktrees')]), WRITTEN);
});

test('on a box these are the sessions\' folders, the line\'s own data, the media folder and the temporary ones', () => {
  const { noTools, dir } = loadConfig({ GC_CITY_NAME: 'c', GC_CITY_PATH: '/city', GC_API_BASE_URL: 'http://127.0.0.1:9', WHATSAPP_GATEWAY_URL: 'https://wa.example', GC_SERVICE_SOCKET: '/s' });
  for (const folder of ['/city/.gc/worktrees', dir, '/city/.wa-media', os.tmpdir(), '/tmp', '/var/tmp', '/dev/shm']) assert.ok(noTools.includes(folder), folder);
});

test('a tool from there is not taken at the set-up, neither for the owner\'s chat nor for the team\'s group', async (t) => {
  const r = await handoverLine(t);
  r.line = r.open({ noTools: [path.dirname(r.tool)] });
  const owner = await r.ask('POST /door/owner', { linked: r.tool, lang: 'en' });
  assert.deepEqual([owner.json.code, r.line.door.owner], [2, null]);
  assert.match(owner.json.say[0], WRITTEN);
  const team = await r.team();
  assert.equal(team.exit, 2);
  assert.match(team.text, WRITTEN);
  assert.match((await r.set('team', { tool: '/none/wa.py', group: 'team' })).text, NONE);
  assert.match((await r.ask('POST /door/owner', { linked: '/none/wa.py', lang: 'en' })).json.say[0], NONE);
});

test('one that stands in the settings already is not run: the hand-over stands, and why the team was not told is said', async (t) => {
  for (const settle of [(r) => r.team(), () => {}]) { // the team's group, and the owner's own chat
    const r = await handoverLine(t);
    r.owned();
    await settle(r);
    r.line = r.open({ noTools: [path.dirname(r.tool)] });
    await r.ready('Can I speak to somebody?');
    assert.equal((await r.hand()).exit, 0);
    await r.turn();
    assert.deepEqual(r.runs(), []);
    assert.equal(r.gw.sends.at(-1).text, HANDOVER.pt.client.handover);
    assert.match(r.notes().notice.why, /^the linked road's tool is not run: this one lies in a folder/);
    r.restart(); // the same settings where that folder is no session's
    r.later(6 * 60 * 1000);
    await r.turn();
    assert.equal(r.runs().length, 1);
  }
});

test('nor is it asked for the owner\'s lines: the door says why, and nothing opens', async (t) => {
  const r = await handoverLine(t);
  r.owned();
  Object.assign(r.door, { state: 'closed', opened_at: null, changed_at: null, why: 'never_opened' });
  r.line = r.open({ noTools: [path.dirname(r.tool)] });
  const { json } = await r.ask('POST /door/open', {});
  assert.equal(json.code, 3);
  assert.match(json.say[0], /the linked road's tool is not run: this one lies in a folder/);
  assert.deepEqual([r.runs(), r.door.state], [[], 'closed']);
});

test('nor to ask the owner anew after a close: no question is left standing that never went out', async (t) => {
  const r = await handoverLine(t);
  r.owned();
  Object.assign(r.door, { state: 'closed', changed_at: r.sec() - 60 });
  r.line = r.open({ noTools: [path.dirname(r.tool)] });
  const { json } = await r.ask('POST /door/open', {});
  assert.equal(json.code, 3);
  assert.match(json.say[0], /^ERR the question was not sent, so none stands: the linked road's tool is not run/);
  assert.deepEqual([r.runs(), r.door.state, JSON.parse(r.file('door.json')).ask], [[], 'closed', null]);
});
