import http from 'node:http';
import path from 'node:path';
import { execFile } from 'node:child_process';
import { promisify } from 'node:util';
import { check, need, present, storage } from './state.mjs';

export function cityRoot(api, city) {
  check(present(api) && present(city), 'city');
  return api.replace(/\/$/, '') + '/v0/city/' + encodeURIComponent(city);
}

// gc gives the city's name and the address of its API to a pack's commands, but not to a service
// or a doctor script. Both of those read them here, from the operator's gc.json and nowhere else.
export function gcSettings(base) {
  const dir = path.join(base, '.gc', 'imessage');
  const { city, api } = storage(dir, { settingsOnly: true }).read('gc', true) ?? {};
  need({ 'city in gc.json': city, 'api in gc.json': api });
  return { dir, city, api };
}

export function doctorRows(base) {
  const { api, city } = gcSettings(base);
  return request(cityRoot(api, city) + '/svc/imessage/doctor');
}

export async function request(url, body) {
  const response = await fetch(url, {
    method: body === undefined ? 'GET' : 'POST', redirect: 'error',
    headers: { 'X-GC-Request': 'gc-imessage', 'Content-Type': 'application/json' },
    body: JSON.stringify(body), signal: AbortSignal.timeout(30000),
  });
  const value = await response.json();
  if (!response.ok) throw new Error('request refused');
  return value;
}

export function gcClient(api, city, prefix) {
  const url = cityRoot(api, city) + '/extmsg';
  return {
    register: () => request(url + '/adapters', {
      name: 'imessage-adapter', provider: 'imessage', account_id: 'line',
      callback_url: api.replace(/\/$/, '') + prefix,
      reply_instructions: 'Use gc imessage reply-current --to {message_ts} --key KEY --body-file FILE with the required founder reference.',
      capabilities: { SupportsChildConversations: false, SupportsAttachments: true },
    }),
    post: message => request(url + '/inbound', { message }),
    receipt: id => request(url + '/inbound/receipts/' + encodeURIComponent(id)),
    notify: ({ kind, count, at }) => promisify(execFile)('gc', [
      'mail', 'send', 'mayor', '--notify', '-s', 'iMessage ' + kind,
      '-m', JSON.stringify({ kind, count, at }),
    ], { timeout: 30000 }),
  };
}

async function command(a, verb, b) {
  switch (verb) {
    case 'list': return a.list();
    case 'status': return a.status();
    case 'read': return a.read(b.chat);
    case 'open': return a.open(b.chat, b.word, b.askFirst);
    case 'close': return a.close(b.chat);
    case 'resolve': return a.resolve(b.key, b.outcome);
    case 'proof': return a.send({ proof: true, chat: b.chat, word: b.word, key: b.key });
    case 'reply-current':
      check(present(b.to) && b.chat === undefined, 'reply');
      return a.send({ to: b.to, key: b.key, text: b.text, word: b.word });
    case 'publish':
      check(present(b.chat) && !b.to, 'chat');
      return a.send({ chat: b.chat, key: b.key, text: b.text, word: b.word });
    case 'upload':
      check(present(b.chat) && !b.to && b.file, 'file');
      return a.send({ chat: b.chat, key: b.key, file: b.file, word: b.word });
    default: throw new Error('verb');
  }
}

export function service(a) {
  return http.createServer(async (req, res) => {
    function reply(code, value) {
      res.writeHead(code, { 'Content-Type': 'application/json', 'Cache-Control': 'no-store' });
      res.end(JSON.stringify(value ?? { ok: true }));
    }
    try {
      if (req.method === 'GET' && req.url === '/healthz') {
        const { state, owed, owedSince } = a.status();
        if (state !== 'ready' || owed) res.setHeader('X-GC-Health', 'degraded');
        return reply(200, { state, owed, owedSince });
      }
      if (req.method === 'GET' && req.url === '/doctor') return reply(200, await a.doctor());
      if (req.method !== 'POST') return reply(404, { error: 'route' });
      let size = 0;
      const chunks = [];
      for await (const chunk of req) {
        size += chunk.length;
        check(size <= 16 * 1024 * 1024, 'size');
        chunks.push(chunk);
      }
      const b = JSON.parse(Buffer.concat(chunks).toString('utf8'));
      if (req.url === '/publish') {
        const chat = b.conversation?.conversation_id;
        check(present(chat) && !b.attachments && !b.file, 'chat');
        const r = await a.send({ chat, key: b.idempotency_key, text: b.text,
          word: b.metadata?.word_ref, replyId: b.reply_to_message_id });
        return reply(200, { delivered: ['sent', 'delivered'].includes(r.state),
          idempotency_key: b.idempotency_key, message_id: r.id, metadata: { state: r.state } });
      }
      const match = /^\/commands\/([a-z-]+)$/.exec(req.url);
      if (!match) return reply(404, { error: 'route' });
      return reply(200, await command(a, match[1], b));
    } catch (e) {
      // A door, filesystem or parse error can contain a path, handle or message.
      const safe = ['held', 'closed', 'word required', 'word used', 'wire', 'arm', 'key conflict',
        'first file', 'first link', 'broadcast', 'awaiting answer', 'catching-up', 'warmup', 'membership'];
      reply(409, { delivered: false, error: safe.includes(e.message) ? e.message : 'refused' });
    }
  });
}
