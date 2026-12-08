// index.js — process concerns: config from the env, the two listeners, the
// gc registration, the tick loop, signals. The adapter itself is app.js.
//
// Env (names only; values live in the env file run.sh sources):
//   GC_CITY_NAME, GC_API_BASE_URL       the gc city and its API (required)
//   GC_SERVICE_SOCKET, GC_SERVICE_URL_PREFIX   controller-injected (supervised)
//   LISTEN_INTERNAL                     TCP bind when no socket (dev); default 127.0.0.1:8792
//   GC_CITY_PATH                        the city root; state under <city>/.gc/line
//   LINE_CHANNEL_ID, LINE_CHANNEL_SECRET   the Messaging API channel's two values (required)
//   LINE_CHANNEL_ACCESS_TOKEN           optional: a token used as it is, instead of minting
//   LINE_WEBHOOK_LISTEN                 host:port of the PUBLIC listener (required)
//   LINE_WEBHOOK_PATH                   its one route, /line/webhook/<16 or more random characters> (required)
//   LINE_PUSH (on)                      off: never push; late answers wait for the next message
//   LINE_LANGUAGE (ja)                  the language of the adapter's own fixed lines: ja or en
//   LINE_ACCOUNT_ID (main)              gc's account id for this official account
//   LINE_REPLY_WINDOW_MS (50000), LINE_HELD_MAX_AGE_MS (86400000), LINE_INBOUND_MAX_AGE_MS (86400000), LINE_TICK_MS (1000),
//   LINE_MEDIA_DIR (<city>/.gc/line-media/inbound), LINE_MEDIA_MAX_BYTES (26214400),
//   LINE_STATE_DIR                      override of the state dir (tests)
//   NEVER_SILENT (off), MAYOR_HEALTH_FILE, NEVER_SILENT_OPERATOR_CONTEXT, NEVER_SILENT_OPERATOR_AGENT
//   LINE_API_BASE_URL, LINE_DATA_API_BASE_URL   test-only: http on loopback, nothing else is accepted

import { execFile } from 'node:child_process';
import fs from 'node:fs';
import http from 'node:http';
import os from 'node:os';
import path from 'node:path';
import { setTimeout as sleep } from 'node:timers/promises';
import { pathToFileURL } from 'node:url';
import { promisify } from 'node:util';

import { createApp } from './app.js';
import { MAX_MESSAGES_PER_REQUEST, MAX_TEXT_UNITS } from './count.js';

const exec = promisify(execFile);

function getenv(env, name, fallback = '') {
  const value = env[name];
  return value === undefined || value === '' ? fallback : value;
}

function intEnv(env, name, fallback) {
  const raw = getenv(env, name);
  if (raw === '') return fallback;
  const value = Number(raw);
  if (!Number.isFinite(value) || value < 0) throw new Error(`${name} must be a non-negative number`);
  return value;
}

// on and off only; anything else is refused at start, so a mistyped switch
// is never silently "on".
function onOff(env, name, fallback) {
  const raw = getenv(env, name, fallback).trim().toLowerCase();
  if (raw !== 'on' && raw !== 'off') throw new Error(`${name} must be on or off`);
  return raw === 'on';
}

export function loadConfig(env = process.env) {
  const cityPath = getenv(env, 'GC_CITY_PATH', path.join(os.homedir(), 'city'));
  const cfg = {
    city: getenv(env, 'GC_CITY_NAME'),
    gcApiBase: getenv(env, 'GC_API_BASE_URL').replace(/\/+$/, ''),
    serviceSocket: getenv(env, 'GC_SERVICE_SOCKET'),
    serviceURLPrefix: getenv(env, 'GC_SERVICE_URL_PREFIX').replace(/\/+$/, ''),
    listenInternal: getenv(env, 'LISTEN_INTERNAL', '127.0.0.1:8792'),
    registerOnStart: getenv(env, 'REGISTER_ON_START', 'true') !== 'false',
    stateDir: getenv(env, 'LINE_STATE_DIR', path.join(cityPath, '.gc', 'line')),
    mediaDir: getenv(env, 'LINE_MEDIA_DIR', path.join(cityPath, '.gc', 'line-media', 'inbound')),
    mediaMaxBytes: intEnv(env, 'LINE_MEDIA_MAX_BYTES', 25 * 1024 * 1024),
    channelId: getenv(env, 'LINE_CHANNEL_ID'),
    channelSecret: getenv(env, 'LINE_CHANNEL_SECRET'),
    accessToken: getenv(env, 'LINE_CHANNEL_ACCESS_TOKEN'),
    lineApiBase: getenv(env, 'LINE_API_BASE_URL'),
    lineDataBase: getenv(env, 'LINE_DATA_API_BASE_URL'),
    webhookListen: getenv(env, 'LINE_WEBHOOK_LISTEN'),
    webhookPath: getenv(env, 'LINE_WEBHOOK_PATH'),
    push: onOff(env, 'LINE_PUSH', 'on'),
    language: getenv(env, 'LINE_LANGUAGE', 'ja'),
    accountId: getenv(env, 'LINE_ACCOUNT_ID', 'main'),
    replyWindowMs: intEnv(env, 'LINE_REPLY_WINDOW_MS', 50000),
    heldMaxAgeMs: intEnv(env, 'LINE_HELD_MAX_AGE_MS', 24 * 60 * 60 * 1000),
    inboundMaxAgeMs: intEnv(env, 'LINE_INBOUND_MAX_AGE_MS', 24 * 60 * 60 * 1000),
    tickMs: intEnv(env, 'LINE_TICK_MS', 1000),
    neverSilent: onOff(env, 'NEVER_SILENT', 'off'),
    healthFile: getenv(env, 'MAYOR_HEALTH_FILE', path.join(cityPath, '.gc', 'mayor-health.json')),
    operatorContext: getenv(env, 'NEVER_SILENT_OPERATOR_CONTEXT'),
    operatorAgent: getenv(env, 'NEVER_SILENT_OPERATOR_AGENT', 'mayor'),
    routeAgent: getenv(env, 'LINE_ROUTE_AGENT', 'mayor'),
    gcBin: getenv(env, 'GC_BIN', 'gc'),
    callbackURL: '',
  };
  const required = { city: 'GC_CITY_NAME', gcApiBase: 'GC_API_BASE_URL', channelId: 'LINE_CHANNEL_ID', channelSecret: 'LINE_CHANNEL_SECRET', webhookListen: 'LINE_WEBHOOK_LISTEN', webhookPath: 'LINE_WEBHOOK_PATH' };
  const missing = Object.entries(required).filter(([key]) => !cfg[key]).map(([, name]) => name);
  if (missing.length) throw new Error(`missing required env vars: ${missing.join(', ')}`);
  if (!/^\/line\/webhook\/[A-Za-z0-9_-]{16,}$/.test(cfg.webhookPath)) throw new Error('LINE_WEBHOOK_PATH must be /line/webhook/ followed by 16 or more letters, digits, - or _');
  if (!/^[^:]+:\d+$/.test(cfg.webhookListen)) throw new Error('LINE_WEBHOOK_LISTEN must be host:port');
  if (!['ja', 'en'].includes(cfg.language)) throw new Error('LINE_LANGUAGE must be ja or en');
  if (cfg.replyWindowMs > 60000) throw new Error('LINE_REPLY_WINDOW_MS cannot exceed 60000: LINE gives a reply token one minute');
  if (cfg.serviceSocket) {
    if (!cfg.serviceURLPrefix) throw new Error('GC_SERVICE_SOCKET is set but GC_SERVICE_URL_PREFIX is empty; controller-injected env is incomplete');
    cfg.callbackURL = cfg.gcApiBase + cfg.serviceURLPrefix; // gc appends /publish itself
  } else {
    cfg.callbackURL = `http://${cfg.listenInternal}`;
  }
  return cfg;
}

function log(...args) {
  console.log(new Date().toISOString(), ...args);
}

async function registerUntilDone(app, cfg, isStopping) {
  let delay = 5000;
  while (!isStopping()) {
    try {
      await app.gc.register({
        provider: 'line',
        account_id: cfg.accountId,
        name: 'line-adapter',
        callback_url: cfg.callbackURL,
        // gc renders this into every inbound paste; file-based so reply text
        // never has to survive shell quoting.
        reply_instructions: 'Reply: write the reply to a file, then run: gc line publish --to {conversation_id} --reply-to {message_ts} --text-file <path>',
        capabilities: {
          SupportsChildConversations: false,
          SupportsAttachments: false,
          MaxMessageLength: MAX_TEXT_UNITS * MAX_MESSAGES_PER_REQUEST,
        },
      });
      log(`registered with gc as provider=line account=${cfg.accountId}`);
      return;
    } catch (err) {
      log(`adapter registration failed (${err.message}); retrying in ${delay / 1000}s`);
      await sleep(delay);
      delay = Math.min(delay * 2, 60000);
    }
  }
}

export async function main() {
  const cfg = loadConfig();
  const mail = (args) => exec(cfg.gcBin, ['mail', 'send', ...args], { timeout: 10000, maxBuffer: 16384 });
  const app = createApp({
    config: cfg,
    log,
    tellMayor: (subject, body) => mail([cfg.routeAgent, '-s', subject, '-m', body]),
    tellOperator: (m) => mail(['--context', cfg.operatorContext, cfg.operatorAgent, '--dedup', m.key, '-s', m.subject, '-m', m.body]),
  });

  const internal = http.createServer(app.internal);
  internal.headersTimeout = 10000;
  internal.requestTimeout = 60000;
  if (cfg.serviceSocket) {
    try { fs.unlinkSync(cfg.serviceSocket); } catch { /* ENOENT is fine */ }
    internal.listen(cfg.serviceSocket, () => log(`internal listener on UDS ${cfg.serviceSocket}`));
  } else {
    const [host, port] = cfg.listenInternal.split(':');
    internal.listen(Number(port), host, () => log(`internal listener on ${cfg.listenInternal}`));
  }

  // The public listener: one route, short deadlines, small bodies.
  const webhook = http.createServer(app.webhook);
  webhook.headersTimeout = 5000;
  webhook.requestTimeout = 10000;
  webhook.keepAliveTimeout = 5000;
  webhook.maxHeadersCount = 64;
  const [whHost, whPort] = cfg.webhookListen.split(':');
  webhook.listen(Number(whPort), whHost, () => log(`webhook listener on ${cfg.webhookListen} (one route; the path is not logged)`));

  let stopping = false;
  const stop = (signal) => {
    if (stopping) return;
    stopping = true;
    log(`${signal}: stopping`);
    webhook.close();
    internal.close();
    app.close();
    setTimeout(() => process.exit(0), 200).unref();
  };
  process.on('SIGTERM', () => stop('SIGTERM'));
  process.on('SIGINT', () => stop('SIGINT'));

  if (!cfg.push) log('LINE_PUSH=off: no push is ever sent; late answers wait for the next message');
  if (cfg.registerOnStart) void registerUntilDone(app, cfg, () => stopping);

  while (!stopping) {
    try { await app.tick(); } catch (err) { log(`tick failed: ${err.message}`); }
    await sleep(cfg.tickMs);
  }
}

if (process.argv[1] && import.meta.url === pathToFileURL(fs.realpathSync(process.argv[1])).href) {
  main().catch((err) => {
    log(`fatal: ${err.message}`);
    process.exit(1);
  });
}
