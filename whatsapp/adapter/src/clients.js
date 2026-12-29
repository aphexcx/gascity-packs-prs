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
// Nothing here posts to gc yet, and nothing takes a message from the gateway.
// Before the first post the city needs a route of its own for the account
// `clients`: the route that every box has gives all accounts of whatsapp to
// the owner's session, and gc keeps the first one that a conversation got.
//
// Env (run.sh sources it from this line's own file; before that it drops the
// Dynasty number's values from the supervisor's environment, by name):
//   GC_CITY_NAME, GC_API_BASE_URL     the gc city and its API
//   WHATSAPP_GATEWAY_URL              this line's own gateway
//   WHATSAPP_GATEWAY_CREDENTIAL       what `gc whatsapp enroll --line clients` got from it
//   GC_SERVICE_SOCKET                 gc's; commands reach it at /svc/whatsapp-clients

import fs from 'node:fs';
import http from 'node:http';
import { pathToFileURL } from 'node:url';

const MAX_BODY_BYTES = 1024 * 1024;
const DYNASTY_GATEWAY = 'whatsapp.dynasty.computer';

export function loadConfig(env = process.env) {
  const missing = ['GC_CITY_NAME', 'GC_API_BASE_URL', 'WHATSAPP_GATEWAY_URL', 'GC_SERVICE_SOCKET'].filter((name) => !env[name]);
  if (missing.length) throw new Error(`missing required env vars: ${missing.join(', ')}`);
  if (!URL.canParse(env.WHATSAPP_GATEWAY_URL)) throw new Error('WHATSAPP_GATEWAY_URL is not an address');
  if (new URL(env.WHATSAPP_GATEWAY_URL).hostname.replace(/\.$/, '') === DYNASTY_GATEWAY) {
    throw new Error('WHATSAPP_GATEWAY_URL is the Dynasty number\'s gateway; a clients\' line has one of its own');
  }
  return { city: env.GC_CITY_NAME, socket: env.GC_SERVICE_SOCKET, credential: env.WHATSAPP_GATEWAY_CREDENTIAL || '' };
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

function log(...args) {
  console.log(new Date().toISOString(), ...args);
}

export function main() {
  const cfg = loadConfig();
  const health = () => ({ ok: true, line: 'clients', city: cfg.city, gateway_auth: cfg.credential ? 'not tried' : 'not enrolled' });
  const server = http.createServer(createListener({
    'GET /healthz': async () => ({ status: 200, json: health() }),
    'GET /status': async () => ({ status: 200, json: { line: 'clients', health: health(), taking: false } }),
  }));
  server.headersTimeout = 10000;
  server.requestTimeout = 60000;
  fs.rmSync(cfg.socket, { force: true });
  server.listen(cfg.socket, () => log(`clients' line: listening on ${cfg.socket}; no message is taken from the gateway yet`));
  let stopping = false;
  for (const signal of ['SIGTERM', 'SIGINT']) {
    process.on(signal, () => {
      if (stopping) return;
      stopping = true;
      log(`${signal}: stopping`);
      // gc kills what still runs after two seconds: a request that is being
      // answered gets most of them.
      server.close(() => process.exit(0));
      setTimeout(() => process.exit(0), 1500).unref();
    });
  }
}

if (process.argv[1] && import.meta.url === pathToFileURL(fs.realpathSync(process.argv[1])).href) {
  try { main(); } catch (err) {
    log(`fatal: ${err.message}`);
    process.exit(1);
  }
}
