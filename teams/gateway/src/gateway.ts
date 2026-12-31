/**
 * The Teams ingress. Microsoft Graph posts each box's change notifications to that box's own two
 * addresses here. The Worker answers Graph's validation request, stores each other POST as
 * received, and answers 202 before doing anything else. The box lists, fetches and acknowledges
 * them. The contract (v1) is README.md's "The contract"; MEASURE.md records what it is shaped on
 * (whatsapp/gateway at 9aed2533, and Microsoft's pages).
 *
 * No key, no decryption: Graph encrypts each message to the box's own certificate, and the Worker
 * holds nothing that opens it. It reads two fields of a POST: each item's clientState, only to
 * hash it for rule A (README.md, "Rule A"), and whether the list of validation tokens has one.
 *
 * Durability: the Worker keeps nothing between requests. A notification is answered 202 only once
 * its row has committed. A failed write is answered 500, and Graph retries for up to 4 hours.
 *
 * Logs: fixed event names and counts only. Never a body, a hook, a validation token, a credential,
 * a clientState or any id Graph sends, and never an error's message.
 */
import { sameSecret, sha256Hex } from "./secrets.js";
import type { Wake } from "./wake-client.js";

const DAY = 86_400;

/** Graph's POST bodies are stored whole; D1 holds a value up to 2 MB (whatsapp/gateway's bound). */
export const MAX_BODY_BYTES = 1_900_000;
/** Held notifications per city before Graph is told to retry later (503). */
export const MAX_HELD = 5000;
/** Held body bytes per city before Graph is told to retry later (503). */
export const MAX_HELD_BYTES = 64 * 1024 * 1024;
/** How long a notification is held without an ack: a Teams chatMessage subscription's longest life. */
export const HOLD_SECONDS = 3 * DAY;
/** A page of the inbox stops after the row that passes this many body bytes (it always holds one). */
export const PAGE_BYTES = 4 * 1024 * 1024;
/** A clientState set holds at most this many hashes (a box's current one, and its last during a rotation). */
export const MAX_CLIENT_STATES = 8;
export const ENROLL_SECONDS = 3 * DAY;
const ENROLL_CODES_KEEP_SECONDS = 30 * DAY;
const MAX_JSON_BYTES = 256 * 1024;
const MAX_ACK_IDS = 500;

export type LogEvent = Record<string, string | number | boolean>;

export interface Limits {
  maxBodyBytes: number;
  maxHeld: number;
  maxHeldBytes: number;
  pageBytes: number;
}

export interface GatewayConfig {
  adminToken: string;
  /** The https origin a box names in its Graph subscription. */
  publicUrl: string;
  /** Test overrides of the bounds above. */
  limits?: Partial<Limits>;
}

export interface Deps {
  db: D1Database;
  config: GatewayConfig;
  /** Epoch seconds. */
  now(): number;
  log(event: LogEvent): void;
  /** Work that runs after the answer (the Worker's waitUntil). */
  defer(work: Promise<unknown>): void;
  wake?: Wake;
}

class HttpError extends Error {
  readonly status: number;
  readonly code: string;
  constructor(status: number, code: string) {
    super(code);
    this.status = status;
    this.code = code;
  }
}

type Obj = Record<string, unknown>;
const isObj = (v: unknown): v is Obj => typeof v === "object" && v !== null && !Array.isArray(v);
const json = (data: unknown, status = 200) =>
  Response.json(data, { status, headers: { "cache-control": "no-store" } });
const fail = (status: number, error: string) => json({ error }, status);
const errorName = (e: unknown) => (e instanceof Error ? e.name : typeof e);
const changes = (r: D1Result | undefined) => r?.meta.changes ?? 0;
const textDecoder = new TextDecoder();
/** A body that is not UTF-8 is not JSON Graph sent; decoding it fails rather than replacing bytes. */
const strictDecoder = new TextDecoder("utf-8", { fatal: true, ignoreBOM: true });

const CROCKFORD = "0123456789ABCDEFGHJKMNPQRSTVWXYZ";
const ENROLL_CODE = /^[0-9A-HJKMNP-TV-Z]{16}$/;
/** A hook: 32 random bytes in base64url, no padding. */
const HOOK = /^[A-Za-z0-9_-]{43}$/;
const SHA256_HEX = /^[0-9a-fA-F]{64}$/;
/** /graph/<hook>/notifications and /graph/<hook>/lifecycle. */
const GRAPH_PATH = /^\/graph\/([^/]+)\/(notifications|lifecycle)$/;
const KIND = { notifications: "notification", lifecycle: "lifecycle" } as const;
/**
 * The rows of stats that belong to one city: this and the city's id. How many notifications came
 * without a validation token since the last one that had one, and when the newest of them came.
 */
const TOKENLESS = "tokenless:";
const TOKENLESS_AT = "tokenless_at:";

function randomBytes(n: number): Uint8Array {
  return crypto.getRandomValues(new Uint8Array(n));
}

function base64url(bytes: Uint8Array): string {
  return btoa(String.fromCharCode(...bytes)).replace(/\+/g, "-").replace(/\//g, "_").replace(/=+$/, "");
}

/** 16 Crockford base32 characters (80 bits), stored bare, shown as XXXX-XXXX-XXXX-XXXX. */
function newEnrollCode(): string {
  return [...randomBytes(16)].map((b) => CROCKFORD[b & 31]).join("");
}

function showEnrollCode(code: string): string {
  return code.match(/.{4}/g)?.join("-") ?? code;
}

function cleanName(v: unknown): string | null {
  if (typeof v !== "string") return null;
  const s = v.trim();
  // biome-ignore lint/suspicious/noControlCharactersInRegex: a name carries no control characters
  return s.length >= 1 && s.length <= 100 && !/[\u0000-\u001f\u007f]/.test(s) ? s : null;
}

function bearer(request: Request): string | null {
  return /^Bearer +(\S+)\s*$/i.exec(request.headers.get("authorization") ?? "")?.[1] ?? null;
}

function intParam(url: URL, name: string, fallback: number, min: number, max: number): number {
  const raw = url.searchParams.get(name);
  if (raw === null) return fallback;
  if (!/^\d{1,16}$/.test(raw)) throw new HttpError(400, "bad_request");
  const n = Number(raw);
  if (!Number.isSafeInteger(n) || n < min || n > max) throw new HttpError(400, "bad_request");
  return n;
}

/**
 * The request body, read as a stream and abandoned the moment it passes max bytes (null), so an
 * unauthenticated sender cannot make the isolate buffer more than the cap, declared length or not.
 */
async function readCapped(request: Request, max: number): Promise<Uint8Array | null> {
  if (Number(request.headers.get("content-length") ?? "0") > max) return null;
  if (!request.body) return new Uint8Array(0);
  const reader = request.body.getReader();
  const chunks: Uint8Array[] = [];
  let total = 0;
  for (;;) {
    const { done, value } = await reader.read();
    if (done) break;
    total += value.byteLength;
    if (total > max) {
      await reader.cancel();
      return null;
    }
    chunks.push(value);
  }
  const out = new Uint8Array(total);
  let offset = 0;
  for (const c of chunks) {
    out.set(c, offset);
    offset += c.byteLength;
  }
  return out;
}

async function readJson(request: Request): Promise<Obj> {
  const buf = await readCapped(request, MAX_JSON_BYTES);
  if (!buf) throw new HttpError(413, "too_large");
  let v: unknown;
  try {
    v = JSON.parse(textDecoder.decode(buf));
  } catch {
    throw new HttpError(400, "bad_request");
  }
  if (!isObj(v)) throw new HttpError(400, "bad_request");
  return v;
}

/**
 * Rule A's input: the distinct clientState strings of the items in value[]. Null when the body is
 * not UTF-8 JSON with a value list, which no registered clientState can match. hasToken says that
 * the list of validation tokens holds one, whatever it is worth: only the box checks it.
 */
function clientStatesOf(raw: Uint8Array): { text: string; states: string[]; hasToken: boolean } | null {
  let text: string;
  let payload: unknown;
  try {
    text = strictDecoder.decode(raw);
    payload = JSON.parse(text);
  } catch {
    return null;
  }
  if (!isObj(payload) || !Array.isArray(payload.value)) return null;
  const states = new Set<string>();
  for (const item of payload.value) {
    if (isObj(item) && typeof item.clientState === "string") states.add(item.clientState);
  }
  const tokens = payload.validationTokens;
  return { text, states: [...states], hasToken: Array.isArray(tokens) && tokens.some((t) => typeof t === "string" && t !== "") };
}

export function createGateway(deps: Deps) {
  const { db, config: cfg } = deps;
  const log = (e: LogEvent) => deps.log(e);
  const limits: Limits = {
    maxBodyBytes: MAX_BODY_BYTES,
    maxHeld: MAX_HELD,
    maxHeldBytes: MAX_HELD_BYTES,
    pageBytes: PAGE_BYTES,
    ...cfg.limits,
  };

  async function cityOf(request: Request): Promise<string> {
    const token = bearer(request);
    if (!token) throw new HttpError(401, "unauthorized");
    const row = await db
      .prepare("SELECT city_id FROM credentials WHERE token_sha256 = ? AND revoked_at IS NULL")
      .bind(await sha256Hex(token))
      .first<{ city_id: string }>();
    if (!row) throw new HttpError(401, "unauthorized");
    return row.city_id;
  }

  async function requireAdmin(request: Request): Promise<void> {
    const token = bearer(request);
    if (!token || !(await sameSecret(token, cfg.adminToken))) throw new HttpError(401, "unauthorized");
  }

  // ---------------------------------------------------------------- Graph side

  /**
   * A POST to one of a city's two addresses. With validationToken in the query it is Graph's
   * validation request: 200 text/plain with the URL-decoded token, nothing stored. Any other POST is
   * stored as received (one row) and answered 202, and the wake runs after the answer.
   */
  async function graphPost(request: Request, url: URL, hook: string, kind: keyof typeof KIND): Promise<Response> {
    const city = HOOK.test(hook)
      ? await db
          .prepare(
            `SELECT c.id, (SELECT json_group_array(s.state_sha256) FROM client_states s WHERE s.city_id = c.id) AS states,
               EXISTS (SELECT 1 FROM stats WHERE name = ?2 || c.id) AS counting
             FROM cities c WHERE c.hook = ?1`,
          )
          .bind(hook, TOKENLESS)
          .first<{ id: string; states: string; counting: number }>()
      : null;
    if (!city) {
      log({ event: "graph_refused", reason: "unknown_address" });
      return fail(404, "not_found");
    }
    const token = url.searchParams.get("validationToken");
    if (token !== null) {
      log({ event: "graph_validation", kind: KIND[kind] });
      return new Response(token, {
        status: 200,
        headers: {
          "content-type": "text/plain; charset=utf-8",
          "x-content-type-options": "nosniff",
          "cache-control": "no-store",
        },
      });
    }
    const raw = await readCapped(request, limits.maxBodyBytes);
    if (!raw) {
      log({ event: "graph_refused", reason: "too_large" });
      return fail(413, "too_large");
    }
    const now = deps.now();
    const parsed = clientStatesOf(raw);
    const registered = new Set(JSON.parse(city.states) as string[]);
    const hashes = parsed ? await Promise.all(parsed.states.map((s) => sha256Hex(s))) : [];
    if (!parsed || !hashes.some((h) => registered.has(h))) {
      // Rule A: answered 202 all the same, so the answer says nothing about the check.
      try {
        await db
          .prepare("UPDATE cities SET dropped = dropped + 1, last_dropped_at = ?1 WHERE id = ?2")
          .bind(now, city.id)
          .run();
      } catch (e) {
        log({ event: "stats_write_failed", error: errorName(e) });
      }
      log({ event: "notification_dropped", kind: KIND[kind], reason: parsed ? "unregistered" : "malformed" });
      return new Response(null, { status: 202 });
    }
    let stored: D1Result[];
    try {
      stored = await db.batch([
        // The bound is checked inside the write, so two POSTs at once cannot both pass it.
        db
          .prepare(
            `INSERT INTO notifications (city_id, received_at, kind, bytes, body)
             SELECT ?1, ?2, ?3, ?4, ?5
             WHERE (SELECT COUNT(*) FROM notifications WHERE city_id = ?1) < ?6
               AND (SELECT COALESCE(SUM(bytes), 0) FROM notifications WHERE city_id = ?1) + ?4 <= ?7`,
          )
          .bind(city.id, now, KIND[kind], raw.byteLength, parsed.text, limits.maxHeld, limits.maxHeldBytes),
        // Both times move only when this city holds a row received now: true after the insert above
        // and never otherwise, whether this insert or an earlier one in the same second wrote it.
        db
          .prepare(
            `UPDATE cities SET last_received_at = ?1
             WHERE id = ?2 AND EXISTS (SELECT 1 FROM notifications WHERE city_id = ?2 AND received_at = ?1)`,
          )
          .bind(now, city.id),
        db
          .prepare(
            `INSERT INTO stats (name, value)
             SELECT 'last_notification_at', ?1 WHERE EXISTS (SELECT 1 FROM notifications WHERE city_id = ?2 AND received_at = ?1)
             ON CONFLICT (name) DO UPDATE SET value = excluded.value`,
          )
          .bind(now, city.id),
      ]);
    } catch (e) {
      log({ event: "store_failed", kind: KIND[kind], error: errorName(e) });
      return fail(500, "store_failed");
    }
    if (changes(stored[0]) !== 1) {
      log({ event: "notification_deferred", kind: KIND[kind], reason: "held_cap" });
      return fail(503, "held_cap");
    }
    log({ event: "notification_stored", kind: KIND[kind], bytes: raw.byteLength });
    // A lifecycle notice comes without a token by design.
    if (kind === "notifications" && (!parsed.hasToken || city.counting)) deps.defer(countToken(city.id, parsed.hasToken, now));
    if (deps.wake) deps.defer((async () => (await import("./wake-client.js")).wakeCity(deps, city.id))());
    return new Response(null, { status: 202 });
  }

  /**
   * Counts a stored notification that came without a validation token, or ends the count at one with
   * a token. The box drops the first kind, and the operator's list says so. It runs after the
   * answer, and a failure costs the count and no notification.
   */
  async function countToken(cityId: string, hasToken: boolean, now: number): Promise<void> {
    const names = [TOKENLESS + cityId, TOKENLESS_AT + cityId] as const;
    try {
      if (hasToken) {
        await db.prepare("DELETE FROM stats WHERE name IN (?, ?)").bind(...names).run();
        return;
      }
      await db.batch([
        db.prepare("INSERT INTO stats (name, value) VALUES (?, 1) ON CONFLICT (name) DO UPDATE SET value = value + 1").bind(names[0]),
        db
          .prepare("INSERT INTO stats (name, value) VALUES (?, ?) ON CONFLICT (name) DO UPDATE SET value = MAX(value, excluded.value)")
          .bind(names[1], now),
      ]);
    } catch (e) {
      log({ event: "stats_write_failed", error: errorName(e) });
    }
  }

  // ---------------------------------------------------------------- City side

  async function enroll(request: Request): Promise<Response> {
    const body = await readJson(request);
    const name = cleanName(body.name);
    if (typeof body.code !== "string" || !name) throw new HttpError(400, "bad_request");
    const code = body.code.toUpperCase().replace(/[\s-]/g, "");
    if (!ENROLL_CODE.test(code)) throw new HttpError(403, "forbidden");
    const now = deps.now();
    const cityId = `city_${[...randomBytes(12)].map((b) => b.toString(16).padStart(2, "0")).join("")}`;
    const credential = `tgc_${base64url(randomBytes(32))}`;
    const hook = base64url(randomBytes(32));
    const results = await db.batch([
      db
        .prepare(
          `INSERT INTO cities (id, name, box_name, hook, created_at)
           SELECT ?1, city_name, ?2, ?5, ?3 FROM enroll_codes WHERE code = ?4 AND used_at IS NULL AND expires_at > ?3`,
        )
        .bind(cityId, name, now, code, hook),
      db
        .prepare(
          `UPDATE enroll_codes SET used_at = ?1, city_id = ?2
           WHERE code = ?3 AND used_at IS NULL AND EXISTS (SELECT 1 FROM cities WHERE id = ?2)`,
        )
        .bind(now, cityId, code),
      db
        .prepare("INSERT INTO credentials (token_sha256, city_id, created_at) SELECT ?1, id, ?2 FROM cities WHERE id = ?3")
        .bind(await sha256Hex(credential), now, cityId),
    ]);
    if (changes(results[0]) !== 1) {
      log({ event: "enroll_refused" });
      throw new HttpError(403, "forbidden");
    }
    log({ event: "city_enrolled" });
    return json({ city_id: cityId, credential });
  }

  async function addresses(request: Request): Promise<Response> {
    const cityId = await cityOf(request);
    const origin = cfg.publicUrl.replace(/\/+$/, "");
    if (!/^https:\/\/[^/?#]+$/.test(origin)) throw new HttpError(503, "not_configured");
    const row = await db.prepare("SELECT hook FROM cities WHERE id = ?").bind(cityId).first<{ hook: string }>();
    if (!row) throw new HttpError(401, "unauthorized");
    return json({
      notification_url: `${origin}/graph/${row.hook}/notifications`,
      lifecycle_url: `${origin}/graph/${row.hook}/lifecycle`,
    });
  }

  async function clientStates(request: Request): Promise<Response> {
    const cityId = await cityOf(request);
    const body = await readJson(request);
    const list = body.sha256;
    if (!Array.isArray(list) || list.length > MAX_CLIENT_STATES || !list.every((h) => typeof h === "string" && SHA256_HEX.test(h))) {
      throw new HttpError(400, "bad_request");
    }
    const hashes = [...new Set((list as string[]).map((h) => h.toLowerCase()))];
    const now = deps.now();
    await db.batch([
      db.prepare("DELETE FROM client_states WHERE city_id = ?").bind(cityId),
      ...hashes.map((h) =>
        db.prepare("INSERT INTO client_states (city_id, state_sha256, created_at) VALUES (?, ?, ?)").bind(cityId, h, now),
      ),
    ]);
    log({ event: "client_states_set", count: hashes.length });
    return json({ ok: true, count: hashes.length });
  }

  async function inbox(request: Request, url: URL): Promise<Response> {
    const cityId = await cityOf(request);
    if (deps.wake?.enabled === false) await (await import("./wake-client.js")).closeCity(deps, cityId);
    const after = intParam(url, "after", 0, 0, Number.MAX_SAFE_INTEGER);
    const limit = intParam(url, "limit", 100, 1, 200);
    const { results } = await db
      .prepare(
        // A page stops after the row whose body passes the byte budget; the first row always fits.
        `SELECT id, received_at, kind, body FROM (
           SELECT id, received_at, kind, body, SUM(bytes) OVER (ORDER BY id) - bytes AS before
           FROM notifications WHERE city_id = ?1 AND id > ?2 ORDER BY id LIMIT ?3
         ) WHERE before < ?4 ORDER BY id`,
      )
      .bind(cityId, after, limit, limits.pageBytes)
      .all<{ id: number; received_at: number; kind: string; body: string }>();
    // Each body is Graph's JSON exactly as received (it parsed when it was stored), so it goes out
    // as the payload unchanged, never parsed and re-serialized.
    const items = results.map(
      (r) => `{"id":${r.id},"received_at":${r.received_at},"kind":${JSON.stringify(r.kind)},"payload":${r.body}}`,
    );
    const cursor = results.at(-1)?.id ?? after;
    return new Response(`{"notifications":[${items.join(",")}],"cursor":${cursor}}`, {
      status: 200,
      headers: { "content-type": "application/json", "cache-control": "no-store" },
    });
  }

  async function ack(request: Request): Promise<Response> {
    const cityId = await cityOf(request);
    const body = await readJson(request);
    const ids = body.ids;
    if (
      !Array.isArray(ids) ||
      ids.length < 1 ||
      ids.length > MAX_ACK_IDS ||
      !ids.every((i) => typeof i === "number" && Number.isSafeInteger(i) && i > 0)
    ) {
      throw new HttpError(400, "bad_request");
    }
    // Exactly the listed rows of THIS city are deleted; an id already deleted (acknowledged, or
    // past the hold) or another city's is a no-op.
    const r = await db
      .prepare("DELETE FROM notifications WHERE city_id = ?1 AND id IN (SELECT value FROM json_each(?2))")
      .bind(cityId, JSON.stringify(ids))
      .run();
    log({ event: "ack", listed: ids.length, deleted: changes(r) });
    return json({ ok: true });
  }

  async function status(request: Request): Promise<Response> {
    const cityId = await cityOf(request);
    const row = await db
      .prepare(
        `SELECT
           (SELECT COUNT(*) FROM notifications WHERE city_id = c.id) AS held,
           (SELECT COALESCE(SUM(bytes), 0) FROM notifications WHERE city_id = c.id) AS held_bytes,
           (SELECT MIN(received_at) FROM notifications WHERE city_id = c.id) AS oldest_received_at,
           c.last_received_at, c.dropped, c.last_dropped_at,
           (SELECT COUNT(*) FROM client_states WHERE city_id = c.id) AS client_states
         FROM cities c WHERE c.id = ?`,
      )
      .bind(cityId)
      .first();
    return json(row);
  }

  async function healthz(): Promise<Response> {
    const row = await db
      .prepare(
        `SELECT (SELECT COUNT(*) FROM notifications) AS held_total,
                (SELECT value FROM stats WHERE name = 'last_notification_at') AS last_notification_at`,
      )
      .first<{ held_total: number; last_notification_at: number | null }>();
    return json({ ok: true, held_total: row?.held_total ?? 0, last_notification_at: row?.last_notification_at ?? null });
  }

  // ---------------------------------------------------------------- Operator side

  async function mintEnrollCode(request: Request): Promise<Response> {
    await requireAdmin(request);
    const body = await readJson(request);
    const cityName = cleanName(body.city_name);
    if (!cityName) throw new HttpError(400, "bad_request");
    const now = deps.now();
    const code = newEnrollCode();
    await db
      .prepare("INSERT INTO enroll_codes (code, city_name, created_at, expires_at) VALUES (?, ?, ?, ?)")
      .bind(code, cityName, now, now + ENROLL_SECONDS)
      .run();
    log({ event: "enroll_code_minted" });
    return json({ code: showEnrollCode(code), expires_at: now + ENROLL_SECONDS });
  }

  async function listCities(request: Request): Promise<Response> {
    await requireAdmin(request);
    const [cities, stats] = await db.batch([
      db
        .prepare(
          `SELECT c.id, c.name, c.box_name, c.created_at, c.last_received_at, c.dropped, c.last_dropped_at,
             COALESCE((SELECT value FROM stats WHERE name = ?1 || c.id), 0) AS tokenless,
             (SELECT value FROM stats WHERE name = ?2 || c.id) AS last_tokenless_at,
             (SELECT COUNT(*) FROM notifications n WHERE n.city_id = c.id) AS held,
             (SELECT COALESCE(SUM(bytes), 0) FROM notifications n WHERE n.city_id = c.id) AS held_bytes,
             (SELECT COUNT(*) FROM credentials k WHERE k.city_id = c.id AND k.revoked_at IS NULL) AS credentials,
             (SELECT COUNT(*) FROM client_states s WHERE s.city_id = c.id) AS client_states
           FROM cities c ORDER BY c.created_at, c.id`,
        )
        .bind(TOKENLESS, TOKENLESS_AT),
      db.prepare("SELECT name, value FROM stats WHERE name NOT LIKE '%:%' ORDER BY name"),
    ]);
    const counters: Record<string, number> = {};
    for (const s of (stats?.results ?? []) as Array<{ name: string; value: number }>) counters[s.name] = s.value;
    return json({ cities: cities?.results ?? [], stats: counters });
  }

  /**
   * Ends every live credential of one city. It takes the id alone, for two cities can have one name.
   * The city, its addresses and its held notifications stay. The city's sockets are closed before
   * the answer. A second call ends none, and closes what the first could not.
   */
  async function endCredentials(request: Request): Promise<Response> {
    await requireAdmin(request);
    const { city_id: cityId } = await readJson(request);
    if (typeof cityId !== "string") throw new HttpError(400, "bad_request");
    const [city, ended] = await db.batch([
      db.prepare("SELECT id FROM cities WHERE id = ?").bind(cityId),
      db.prepare("UPDATE credentials SET revoked_at = ? WHERE city_id = ? AND revoked_at IS NULL").bind(deps.now(), cityId),
    ]);
    if (!city?.results.length) throw new HttpError(404, "unknown_city");
    log({ event: "credentials_ended", count: changes(ended) });
    const { wakeCity } = await import("./wake-client.js");
    return json({ ended: changes(ended), sockets_closed: await wakeCity(deps, cityId) });
  }

  // ---------------------------------------------------------------- Router

  type Handler = (request: Request, url: URL) => Promise<Response>;
  const routes: Record<string, Partial<Record<string, Handler>>> = {
    "/healthz": { GET: () => healthz() },
    "/v1/enroll": { POST: (r) => enroll(r) },
    "/v1/addresses": { GET: (r) => addresses(r) },
    "/v1/client-states": { PUT: (r) => clientStates(r) },
    "/v1/inbox": { GET: inbox },
    "/v1/inbox/ack": { POST: (r) => ack(r) },
    "/v1/status": { GET: (r) => status(r) },
    "/v1/wake": {
      GET: async (r) => {
        if (!deps.wake || deps.wake.enabled === false) return fail(404, "not_found");
        const city = await cityOf(r);
        if (r.headers.get("upgrade")?.toLowerCase() !== "websocket") return fail(426, "upgrade_required");
        return deps.wake.open(city, await sha256Hex(bearer(r)!));
      },
    },
    "/v1/admin/enroll-codes": { POST: (r) => mintEnrollCode(r) },
    "/v1/admin/cities": { GET: (r) => listCities(r) },
    "/v1/admin/end-credentials": { POST: (r) => endCredentials(r) },
  };

  async function handle(request: Request): Promise<Response> {
    const url = new URL(request.url);
    const path = url.pathname;
    const graph = GRAPH_PATH.exec(path);
    // The route as logged: a Graph address is named by its kind, never by its hook.
    const route = graph ? `/graph/:hook/${graph[2]}` : Object.hasOwn(routes, path) ? path : "unknown";
    try {
      if (graph) {
        if (request.method !== "POST") return fail(405, "method_not_allowed");
        return await graphPost(request, url, graph[1]!, graph[2] as keyof typeof KIND);
      }
      // Own properties only: a path or a method named like an Object.prototype key is not a route.
      const methods = Object.hasOwn(routes, path) ? routes[path] : undefined;
      if (!methods) return fail(404, "not_found");
      const handler = Object.hasOwn(methods, request.method) ? methods[request.method] : undefined;
      if (!handler) return fail(405, "method_not_allowed");
      return await handler(request, url);
    } catch (e) {
      if (e instanceof HttpError) return fail(e.status, e.code);
      log({ event: "internal_error", route, error: errorName(e) });
      return fail(500, "internal");
    }
  }

  /** The daily cron: notifications past the 72-hour hold, and aged enrollment codes. */
  async function maintain(): Promise<Record<string, number>> {
    const now = deps.now();
    const [expired, codes] = await db.batch([
      db.prepare("DELETE FROM notifications WHERE received_at <= ?").bind(now - HOLD_SECONDS),
      db.prepare("DELETE FROM enroll_codes WHERE expires_at <= ?").bind(now - ENROLL_CODES_KEEP_SECONDS),
    ]);
    return { notifications_expired: changes(expired), enroll_codes_deleted: changes(codes) };
  }

  return { handle, maintain };
}
