import test from 'node:test';
import assert from 'node:assert/strict';
import { execFile } from 'node:child_process';
import { promisify } from 'node:util';
import http from 'node:http';
import fs from 'node:fs';
import path from 'node:path';
import { fixture } from './fake.mjs';
import { createAdapter } from '../core.mjs';

async function listening(t, server) {
  await new Promise(resolve => server.listen(0, '127.0.0.1', resolve));
  t.after(() => server.close());
  return 'http://127.0.0.1:' + server.address().port;
}

test('gc private callback uses the same guards, refuses multi-targets, returns only safe errors', async t => {
  const { service } = await import('../service.mjs');
  const f = fixture(t);
  const a = createAdapter(f.options);
  f.row({ chat: 'outside', kind: 'group', members: ['fixture-founder', 'guest-test'] });
  await a.poll();
  const url = await listening(t, service(a));
  const post = async body => fetch(url + '/publish', { method: 'POST', body: JSON.stringify(body) });
  const pub = { conversation: { conversation_id: 'outside' }, text: 'outbound-private', idempotency_key: 'key1' };
  const refused = await post(pub);
  assert.equal(refused.ok, false);
  assert.doesNotMatch(await refused.text(), /guest-test|outbound-private/);
  assert.equal((await post({ ...pub, conversation: { conversation_id: ['outside'] } })).ok, false);
  const accepted = await post({ ...pub, metadata: { word_ref: 'test-ref' } });
  assert.equal((await accepted.json()).delivered, true);
  assert.equal(f.sent.length, 1);
  assert.equal((await fetch(url + '/healthz')).status, 200);
});

test('health reports the oldest owed time and count without message details', async t => {
  const { service } = await import('../service.mjs');
  const url = await listening(t, service({ status: () => ({
    state: 'ready', owed: 1, owedSince: 1234, private: 'not published',
  }) }));
  const response = await fetch(url + '/healthz');
  assert.deepEqual(await response.json(), { state: 'ready', owed: 1, owedSince: 1234 });
  assert.equal(response.headers.get('X-GC-Health'), 'degraded');
});

test('CLI posts one keyed request via gc and rejects duplicate flags before network', async t => {
  const requests = [];
  const api = await listening(t, http.createServer(async (req, res) => {
    let body = '';
    for await (const part of req) body += part;
    requests.push([req.url, JSON.parse(body), req.headers['x-gc-request']]);
    res.end('{"state":"sent"}');
  }));
  const f = fixture(t);
  const body = path.join(f.dir, 'body');
  fs.writeFileSync(body, 'private text\n');
  const run = (...args) => promisify(execFile)('../../commands/publish.sh', args, {
    env: { PATH: process.env.PATH, GC_CITY_NAME: 'fixture', GC_API_BASE_URL: api },
  });
  const args = ['--chat', 'room', '--key', 'id', '--body-file', body, '--word-ref', 'decision'];
  const { stdout } = await run(...args);
  assert.doesNotMatch(stdout, /private text/);
  await assert.rejects(run(...args, '--chat', 'more'));
  assert.deepEqual(requests, [['/v0/city/fixture/svc/imessage/commands/publish',
    { chat: 'room', key: 'id', text: 'private text\n', word: 'decision' }, 'gc-imessage']]);
});

test('gc client sends native envelopes and pending receipt reads', async t => {
  const { gcClient } = await import('../service.mjs');
  const paths = [];
  const api = await listening(t, http.createServer(async (req, res) => {
    paths.push(req.url);
    res.end('{"delivery":{"status":"delivered"}}');
  }));
  const gc = gcClient(api, 'fixture', '/svc/imessage');
  await gc.register();
  await gc.post({ text: 'fixture' });
  await gc.receipt('pending');
  assert.deepEqual(paths, ['adapters', 'inbound', 'inbound/receipts/pending']
    .map(tail => '/v0/city/fixture/extmsg/' + tail));
});
