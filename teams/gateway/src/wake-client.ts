/**
 * The wake's client, adapted from whatsapp/gateway/src/wake-client.ts at 9aed2533. createWake,
 * closeCity and the bounded dispatch are the same. One thing differs: a Graph POST lands in
 * exactly one city (its address names it), so wakeCity hints that one city, and the gateway runs
 * it after its answer to Graph (Deps.defer), never before. It also says whether the hint arrived,
 * for the operator who ends a credential: that hint closes the city's sockets.
 */
import type { CityWake } from "./wake.js";
import type { Deps } from "./gateway.js";

export interface Wake {
  enabled?: boolean;
  open(city: string, credentialHash: string): Promise<Response>;
  notify(city: string, liveHashes: string[]): Promise<void>;
}

export function createWake(namespace?: DurableObjectNamespace<CityWake>, mode?: string): Wake | undefined {
  if (!namespace) return undefined;
  // The one parse of WAKE: off in any case and with spaces is off; anything else,
  // absent included, is on (false, 0 and no too: the contract's one word). An
  // unquoted wrangler.toml value arrives as JSON, not a string: it reads on.
  const off = String(mode ?? "").trim().toLowerCase() === "off";
  const object = (city: string) => namespace.get(namespace.idFromName(city));
  return {
    enabled: !off,
    open: (city, hash) => object(city).fetch(new Request("https://wake.internal/", {
      headers: { upgrade: "websocket", "x-wake-credential": hash },
    })),
    notify: (city, liveHashes) => off ? object(city).closeAll() : object(city).wake(liveHashes),
  };
}

/**
 * A hint to one city: its live sockets get "wake", and those of an ended credential are closed.
 * Failures never escape, and never touch what was stored; false says that there was one.
 */
export async function wakeCity(deps: Deps, city: string): Promise<boolean> {
  if (!deps.wake) return true;
  return dispatchHints(deps, async () => {
    const rows = await deps.db.prepare(
      `SELECT c.id AS city_id, k.token_sha256
       FROM cities c LEFT JOIN credentials k ON k.city_id = c.id AND k.revoked_at IS NULL
       WHERE c.id = ?`,
    ).bind(city).all<Target>();
    return rows.results;
  });
}

/** An idle city's inbox read also returns it to ordinary polling during rollback. */
export async function closeCity(deps: Deps, city: string): Promise<void> {
  if (deps.wake?.enabled !== false) return;
  await dispatchHints(deps, async () => [{ city_id: city, token_sha256: null }]);
}

type Target = { city_id: string; token_sha256: string | null };

async function dispatchHints(deps: Deps, targets: () => Promise<Target[]>): Promise<boolean> {
  const deadline = performance.now() + 2000;
  let expired = false;
  let outstanding = 0;
  let failed = 0;
  let timer: ReturnType<typeof setTimeout> | undefined;
  try {
    const dispatch = async () => {
      const rows = await targets();
      if (expired) return;
      const cities = new Map<string, string[]>();
      for (const row of rows) {
        if (!cities.has(row.city_id)) cities.set(row.city_id, []);
        if (row.token_sha256) cities.get(row.city_id)!.push(row.token_sha256);
      }
      outstanding = cities.size;
      await Promise.all([...cities].map(async ([city, hashes]) => {
        try { await deps.wake!.notify(city, hashes); }
        catch { if (!expired) failed += 1; }
        finally { if (!expired) outstanding -= 1; }
      }));
    };
    await Promise.race([
      dispatch(),
      new Promise<never>((_resolve, reject) => {
        // Reserve the last 100 ms of the total budget for best-effort failure accounting.
        timer = setTimeout(() => { expired = true; reject(new Error("wake_deadline")); }, 1900);
      }),
    ]);
  } catch {
    failed += Math.max(1, outstanding);
  } finally {
    if (timer !== undefined) clearTimeout(timer);
  }
  if (failed) {
    deps.log({ event: "wake_failed", count: failed });
    try {
      await Promise.race([
        deps.db.prepare("INSERT INTO stats (name, value) VALUES ('wake_failed', ?) ON CONFLICT (name) DO UPDATE SET value = value + excluded.value")
          .bind(failed).run(),
        new Promise<void>((resolve) => { timer = setTimeout(resolve, Math.max(0, deadline - performance.now())); }),
      ]);
    } catch { /* The notification already committed; accounting must not change it. */ }
    finally { if (timer !== undefined) clearTimeout(timer); }
  }
  return failed === 0;
}
