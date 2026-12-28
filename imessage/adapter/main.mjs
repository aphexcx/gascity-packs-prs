import path from 'node:path';
import { createAdapter } from './core.mjs';
import { gcClient, service } from './service.mjs';
import { check, present, storage } from './state.mjs';
import { macDoor } from './door/settings.mjs';

export async function run(env = process.env) {
  const { GC_CITY_PATH: base, GC_CITY_NAME: city, GC_SERVICE_SOCKET: socket,
    GC_API_BASE_URL: api, GC_SERVICE_URL_PREFIX: prefix } = env;
  check([base, city, socket, api, prefix].every(present) && path.isAbsolute(socket), 'configuration');
  const gc = gcClient(api, city, prefix);
  const dir = path.join(base, '.gc', 'imessage');
  const disk = storage(dir);
  const { reader, sender, fault } = macDoor(dir, disk);
  const adapter = createAdapter({ dir, city, reader, sender, gc });
  // The store row says when the program is absent or is not the recorded build.
  const doctor = async () => ({ ...await adapter.doctor(), storeCause: fault() });
  const server = service({ ...adapter, doctor });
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

run().catch(() => {
  console.error('iMessage service refused startup. Check private settings, pin and socket.');
  process.exitCode = 1;
});
