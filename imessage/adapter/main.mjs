import path from 'node:path';
import { createAdapter } from './core.mjs';
import { gcClient, gcSettings, service } from './service.mjs';
import { check, need, Refusal, storage } from './state.mjs';
import { macDoor } from './door/settings.mjs';

export async function run(env = process.env) {
  const { GC_CITY_PATH: base, GC_SERVICE_SOCKET: socket, GC_SERVICE_URL_PREFIX: prefix } = env;
  need({ GC_CITY_PATH: base, GC_SERVICE_SOCKET: socket, GC_SERVICE_URL_PREFIX: prefix });
  check(path.isAbsolute(socket), 'configuration');
  const { dir, city, api } = gcSettings(base);
  // gc names its city in the prefix. Another name would post this line's messages elsewhere.
  const [, segment] = /^\/v0\/city\/([^/]+)\/svc\/imessage\/?$/.exec(prefix) ?? [];
  if (!segment) throw new Refusal('GC_SERVICE_URL_PREFIX is not the path of this service.');
  if (decodeURIComponent(segment) !== city) throw new Refusal('gc.json names another city.');
  const gc = gcClient(api, city);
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

run().catch(e => {
  console.error('iMessage service refused startup.',
    e instanceof Refusal ? e.message : 'Check private settings, pin and socket.');
  process.exitCode = 1;
});
