// harness.js — one adapter wired to the fakes, for the tests that follow a
// message from LINE's webhook to gc and an answer back out.

import path from 'node:path';

import { createApp } from '../src/app.js';
import {
  ACCOUNT, CHANNEL_ID, CITY, OWNER, SECRET,
  createClock, createFakeGc, createFakeLine, signed, tempDir,
} from './fakes.js';

export const WEBHOOK_PATH = '/line/webhook/test-path-0123456789abcdef';

export async function setup({ config = {}, names = {}, content = {}, owners = [OWNER] } = {}) {
  const line = await createFakeLine({ names, content });
  const gc = await createFakeGc();
  const dir = tempDir();
  const clock = createClock();
  const logs = [];
  const mail = [];
  const app = createApp({
    config: {
      city: CITY,
      accountId: ACCOUNT,
      stateDir: path.join(dir, 'state'),
      mediaDir: path.join(dir, 'media'),
      channelId: CHANNEL_ID,
      channelSecret: SECRET,
      lineApiBase: line.url,
      lineDataBase: line.url,
      gcApiBase: gc.url,
      webhookPath: WEBHOOK_PATH,
      push: true,
      language: 'ja',
      retryLadderMs: [0, 0, 0],
      ...config,
    },
    clock,
    log: (...args) => logs.push(args.join(' ')),
    tellMayor: async (subject, body) => { mail.push({ subject, body }); },
  });
  for (const id of owners) app.access.addOwner(id);

  // One webhook as LINE would send it: signed, its reply tokens live at the
  // fake LINE, taken in, and every event worked through.
  async function deliver(name, edit) {
    const post = signed(name, edit);
    line.issueReplyTokens(post.body);
    const result = await app.inbound.intake(post.raw, post.signature);
    await app.inbound.drain();
    return result;
  }

  async function publish(body) {
    return app.publisher.handlePublish(JSON.stringify({
      conversation: { scope_id: CITY, provider: 'line', account_id: ACCOUNT, conversation_id: body.to, kind: 'dm' },
      text: body.text,
      idempotency_key: body.key ?? `key-${Math.random().toString(16).slice(2)}`,
      ...(body.replyTo ? { reply_to_message_id: body.replyTo } : {}),
      ...(body.session ? { session_id: body.session, metadata: { origin: 'cli' } } : {}),
    }));
  }

  async function close() {
    app.close();
    await line.close();
    await gc.close();
  }

  return { app, line, gc, dir, clock, logs, mail, deliver, publish, close };
}
