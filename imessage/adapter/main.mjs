import path from 'node:path';
import { createAdapter } from './core.mjs';
import { gcClient, service } from './service.mjs';
import { check, present } from './state.mjs';

// The portable build has no system door. A fake must never be a runtime fallback.
const unavailable = () => { throw new Error('door unavailable'); };

export async function run({ reader, sender }, env = process.env) {
  const { GC_CITY_PATH: base, GC_CITY_NAME: city, GC_SERVICE_SOCKET: socket,
    GC_API_BASE_URL: api, GC_SERVICE_URL_PREFIX: prefix } = env;
  check([base, city, socket, api, prefix].every(present) && path.isAbsolute(socket), 'configuration');
  const gc = gcClient(api, city, prefix);
  const adapter = createAdapter({ dir: path.join(base, '.gc', 'imessage'), city, reader, sender, gc });
  const server = service(adapter);
  // Only the owner of the supervised socket may start the reader.
  await new Promise((resolve, reject) => server.once('error', reject).listen(socket, resolve));
  let registered = false;
  async function poll() {
    try {
      if (!registered) { await gc.register(); registered = true; }
      await adapter.poll();
    } catch { registered = false; }
    setTimeout(poll, 2000);
  }
  await poll();
}

run({ reader: { inspect: unavailable }, sender: unavailable }).catch(() => {
  console.error('iMessage service refused startup. Check private settings, pin and socket.');
  process.exitCode = 1;
});
