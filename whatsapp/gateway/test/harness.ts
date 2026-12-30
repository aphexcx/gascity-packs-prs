/**
 * The test harness: a gateway on the real D1 (miniflare's SQLite in workerd) with a test clock, a
 * fake Graph API that records every call, signed Meta webhooks built from Meta's own fixtures, and
 * helpers for the city side. Each test makes its own cities and phones, so tests never share a
 * row they assert on.
 */
import { env } from "cloudflare:test";
import { createGateway, type Deps, type GatewayConfig, type LogEvent } from "../src/gateway.js";
import { signatureHeader } from "../src/meta.js";
import { sealKey } from "../src/signup.js";
import { createWake } from "../src/wake-client.js";
import audioFixture from "./fixtures/audio.json";
import imageFixture from "./fixtures/image.json";
import reactionFixture from "./fixtures/reaction.json";
import statusBsuidFixture from "./fixtures/status-delivered-bsuid.json";
import statusFixture from "./fixtures/status-sent.json";
import changedNumberFixture from "./fixtures/system-user-changed-number.json";
import changedUserIdFixture from "./fixtures/system-user-changed-user-id.json";
import textFixture from "./fixtures/text.json";
import textPhoneBsuidFixture from "./fixtures/text-phone-bsuid.json";

export const PNID = "106540352242922";
export const SECRETS = {
  app: "test-app-secret-harness",
  verify: "test-verify-token-harness",
  access: "test-access-token-harness",
  admin: "test-admin-token-harness",
};
export const T0 = 1_800_000_000;
/** What a customer's own line (src/signup.ts) has beside the settings of setup(). */
export const LINE_CONFIG = {
  lineMode: "clients",
  metaAppId: "100000000000001",
  wrapKey: "dGVzdC13cmFwLWtleS1oYXJuZXNzLTMyLWJ5dGVzLS0",
  publicUrl: "https://wa-a1b2c3d4.whatsapp.test",
};
export const HOUR = 3600;
export const DAY = 86_400;
const ORIGIN = "https://whatsapp.test";

let counter = 0;
export function uniq(): string {
  counter += 1;
  return `${counter}${crypto.randomUUID().replaceAll("-", "").slice(0, 10)}`;
}

/** A fresh Brazilian-shaped wa_id (13 digits) no other test uses. */
export function phone(): string {
  const n = crypto.getRandomValues(new Uint32Array(2));
  return `55${String(n[0]).padStart(10, "0").slice(0, 6)}${String(n[1]).padStart(10, "0").slice(0, 5)}`;
}

/** A fresh business-scoped user id in the shape of Meta's examples: a country code, a period, 20 digits. */
export function bsuid(): string {
  const n = crypto.getRandomValues(new Uint32Array(2));
  return `US.${String(n[0]).padStart(10, "0")}${String(n[1]).padStart(10, "0")}`;
}

const usersByPhone = new Map<string, string>();

/**
 * The user id Meta names the person on this phone by: one per phone, the same for every payload
 * of a test file. Since early April 2026 Meta puts it on every message ("BSUID will be assigned
 * to the user_id parameter and appear in all messages webhooks"; the design note, section 2), so
 * the payload builders below that take a number carry it too. numberOnly() strips it.
 */
export function userOf(wa: string): string {
  let user = usersByPhone.get(wa);
  if (!user) {
    user = bsuid();
    usersByPhone.set(wa, user);
  }
  return user;
}

/** Meta's shape since April 2026 on a payload built from a number-only fixture: the sender's user id beside its number. */
function withUser(p: any, from: string) {
  const value = p.entry[0].changes[0].value;
  value.contacts[0].user_id = userOf(from);
  value.messages[0].from_user_id = userOf(from);
  return p;
}

/** The ids a payload names its WhatsApp user by; one left out is deleted, as Meta omits it. */
export interface Ids {
  wa?: string | null;
  user?: string | null;
  username?: string | null;
}

export interface GraphCall {
  url: URL;
  method: string;
  authorization: string | null;
  body: Record<string, any> | null;
}

type Failure = { status: number; body: unknown } | "network";

/** Meta's Graph API, faked: answers sends, mark-as-read, the media mint and the media bytes. */
export function fakeGraph() {
  const calls: GraphCall[] = [];
  const failures: Failure[] = [];
  const media = new Map<string, { mime: string; bytes: Uint8Array }>();
  /** Runs after Meta "accepts" a send and before the answer leaves (a status can race the send). */
  const hooks: { onSend: ((wamid: string) => Promise<void>) | null; onUpload: (() => Promise<void>) | null } = { onSend: null, onUpload: null };
  let sent = 0;
  const impl = async (input: RequestInfo | URL, init?: RequestInit): Promise<Response> => {
    const req = new Request(input, init);
    const url = new URL(req.url);
    if (req.method === "POST" && url.pathname.endsWith("/media")) {
      const record = { url, method: req.method, authorization: req.headers.get("authorization"),
        body: { chunks: [] as Uint8Array[], complete: false } };
      calls.push(record);
      const reader = req.body!.getReader();
      for (;;) {
        const { value, done } = await reader.read();
        if (done) break;
        record.body.chunks.push(value);
      }
      record.body.complete = true;
      if (hooks.onUpload) await hooks.onUpload();
      const failure = failures.shift();
      if (failure === "network") throw new TypeError("fetch failed");
      if (failure) return Response.json(failure.body, { status: failure.status });
      return Response.json({ id: `upload-${uniq()}` });
    }
    const body = req.method === "POST" ? ((await req.json()) as Record<string, any>) : null;
    calls.push({ url, method: req.method, authorization: req.headers.get("authorization"), body });
    const failure = failures.shift();
    if (failure === "network") throw new TypeError("fetch failed");
    if (failure) return Response.json(failure.body, { status: failure.status });
    if (url.hostname === "graph.facebook.com" && url.pathname.endsWith("/messages")) {
      if (body?.status === "read") return Response.json({ success: true });
      sent += 1;
      const wamid = `wamid.OUT${sent}x${uniq()}`;
      if (hooks.onSend) await hooks.onSend(wamid);
      return Response.json({
        messaging_product: "whatsapp",
        contacts: [{ input: body?.to, wa_id: body?.to }],
        messages: [{ id: wamid }],
      });
    }
    if (url.hostname === "graph.facebook.com") {
      const id = url.pathname.split("/").pop() ?? "";
      const m = media.get(id);
      if (!m) {
        return Response.json({ error: { code: 100, message: "Unsupported get request" } }, { status: 400 });
      }
      return Response.json({
        messaging_product: "whatsapp",
        url: `https://lookaside.fbsbx.com/whatsapp_business/attachments/?mid=${id}`,
        mime_type: m.mime,
        sha256: "x",
        file_size: m.bytes.length,
        id,
      });
    }
    if (url.hostname === "lookaside.fbsbx.com") {
      const m = media.get(url.searchParams.get("mid") ?? "");
      if (!m) return new Response("gone", { status: 404 });
      return new Response(m.bytes, { headers: { "content-type": m.mime } });
    }
    return new Response("no such host in the fake", { status: 599 });
  };
  return {
    fetch: impl as typeof fetch,
    calls,
    media,
    hooks,
    failNext(...f: Failure[]) {
      failures.push(...f);
    },
    /** Message sends only (text, reaction, template), not mark-as-read and not media. */
    sends(): GraphCall[] {
      return calls.filter((c) => c.url.pathname.endsWith("/messages") && c.body?.status !== "read");
    },
    reads(): GraphCall[] {
      return calls.filter((c) => c.body?.status === "read");
    },
  };
}

/**
 * The real D1 behind a switch: arm(k) lets k more batch() calls through, then fails the next one
 * (once). Everything else is the real database.
 */
export function flakyDb() {
  let allow: number | null = null;
  const db = {
    prepare: (q: string) => env.DB.prepare(q),
    batch: async (statements: D1PreparedStatement[]) => {
      if (allow !== null) {
        if (allow === 0) {
          allow = null;
          throw new Error("D1_ERROR: storage unavailable");
        }
        allow -= 1;
      }
      return env.DB.batch(statements);
    },
    exec: (q: string) => env.DB.exec(q),
  } as unknown as D1Database;
  return {
    db,
    arm(k: number) {
      allow = k;
    },
  };
}

export interface Answer {
  status: number;
  body: any;
  headers: Headers;
}

export interface City {
  id: string;
  token: string;
  name: string;
}

interface InboundOpts {
  wamid?: string;
  ts?: number;
  name?: string;
  pnid?: string;
}

function clone<T>(v: T): T {
  return JSON.parse(JSON.stringify(v)) as T;
}

/** Meta's text fixture, re-addressed, with the phone's user id (userOf). */
export function textPayload(from: string, text: string, o: InboundOpts & { wamid: string; ts: number }) {
  const p = clone(textFixture) as any;
  const value = p.entry[0].changes[0].value;
  value.metadata.phone_number_id = o.pnid ?? PNID;
  value.contacts[0].wa_id = from;
  value.contacts[0].profile.name = o.name ?? "Owner Name";
  Object.assign(value.messages[0], { from, id: o.wamid, timestamp: String(o.ts) });
  value.messages[0].text.body = text;
  return withUser(p, from);
}

/** Meta's reaction fixture, re-addressed, with the phone's user id (userOf). */
export function reactionPayload(from: string, target: string, o: { wamid: string; ts: number }) {
  const p = clone(reactionFixture) as any;
  const value = p.entry[0].changes[0].value;
  value.contacts[0].wa_id = from;
  Object.assign(value.messages[0], { from, id: o.wamid, timestamp: String(o.ts) });
  value.messages[0].reaction.message_id = target;
  return withUser(p, from);
}

/** Meta's image or audio fixture, re-addressed, with the phone's user id (userOf). */
export function mediaPayload(kind: "image" | "audio", from: string, mediaId: string, o: { wamid: string; ts: number }) {
  const p = clone(kind === "image" ? imageFixture : audioFixture) as any;
  const value = p.entry[0].changes[0].value;
  value.contacts[0].wa_id = from;
  Object.assign(value.messages[0], { from, id: o.wamid, timestamp: String(o.ts) });
  value.messages[0][kind].id = mediaId;
  return withUser(p, from);
}

export function statusPayload(wamid: string, status: string, recipient: string, ts: number) {
  const p = clone(statusFixture) as any;
  Object.assign(p.entry[0].changes[0].value.statuses[0], {
    id: wamid,
    status,
    recipient_id: recipient,
    timestamp: String(ts),
  });
  return p;
}

/** Meta's text with both ids (text-phone-bsuid.json), re-addressed to these ids. */
export function textAs(ids: Ids, text: string, o: InboundOpts & { wamid: string; ts: number }) {
  const p = clone(textPhoneBsuidFixture) as any;
  const value = p.entry[0].changes[0].value;
  value.metadata.phone_number_id = o.pnid ?? PNID;
  const contact = value.contacts[0];
  const m = value.messages[0];
  contact.profile.name = o.name ?? "Owner Name";
  if (ids.username) contact.profile.username = ids.username;
  if (ids.wa) {
    contact.wa_id = ids.wa;
    m.from = ids.wa;
  } else {
    delete contact.wa_id;
    delete m.from;
  }
  if (ids.user) {
    contact.user_id = ids.user;
    m.from_user_id = ids.user;
  } else {
    delete contact.user_id;
    delete m.from_user_id;
  }
  Object.assign(m, { id: o.wamid, timestamp: String(o.ts) });
  m.text.body = text;
  return p;
}

/** Meta's delivered-to-a-BSUID status (status-delivered-bsuid.json), re-addressed to these ids. */
export function statusAs(wamid: string, status: string, ids: Ids, ts: number) {
  const p = clone(statusBsuidFixture) as any;
  const value = p.entry[0].changes[0].value;
  const s = value.statuses[0];
  Object.assign(s, { id: wamid, status, timestamp: String(ts) });
  if (ids.wa) {
    s.recipient_id = ids.wa;
    value.contacts[0].wa_id = ids.wa;
  }
  if (ids.user) {
    s.recipient_user_id = ids.user;
    value.contacts[0].user_id = ids.user;
  } else {
    delete s.recipient_user_id;
    delete value.contacts[0].user_id;
  }
  return p;
}

/** A number-change system notice (Meta's syntax block, filled; SOURCES.md), re-addressed. */
export function changeAs(
  type: "user_changed_number" | "user_changed_user_id",
  ids: { from?: string | null; previousUser: string; newUser: string; newWa?: string | null },
  o: { wamid: string; ts: number },
) {
  const p = clone(type === "user_changed_number" ? changedNumberFixture : changedUserIdFixture) as any;
  const m = p.entry[0].changes[0].value.messages[0];
  Object.assign(m, { id: o.wamid, timestamp: String(o.ts) });
  if (ids.from) m.from = ids.from;
  else delete m.from;
  m.system.user_id = ids.newUser;
  m.system.previous_user_id = ids.previousUser;
  if (ids.newWa) m.system.wa_id = ids.newWa;
  else delete m.system.wa_id;
  m.system.body = `User changed from ${ids.from ?? ids.previousUser} to ${ids.newWa ?? ids.newUser}`;
  return p;
}

/** Meta's image fixture, re-addressed to these ids (either may be absent, as in Meta's BSUID payloads). */
export function imageAs(ids: Ids, mediaId: string, o: { wamid: string; ts: number }) {
  const p = clone(imageFixture) as any;
  const value = p.entry[0].changes[0].value;
  const contact = value.contacts[0];
  const m = value.messages[0];
  if (ids.wa) {
    contact.wa_id = ids.wa;
    m.from = ids.wa;
  } else {
    delete contact.wa_id;
    delete m.from;
  }
  if (ids.user) {
    contact.user_id = ids.user;
    m.from_user_id = ids.user;
  } else {
    delete contact.user_id;
    delete m.from_user_id;
  }
  Object.assign(m, { id: o.wamid, timestamp: String(o.ts) });
  m.image.id = mediaId;
  return p;
}

/**
 * The same payload as a message naming no user id: every from_user_id and contacts user_id
 * dropped, and on a number-change notice its system.user_id and system.previous_user_id. This is
 * the shape the design note's acceptance tests call number-only (design-bsuid-pairing-and-spans.md
 * section 4): a message Meta has not sent since early April 2026, kept as the hostile form.
 */
export function numberOnly<T>(payload: T): T {
  const p = clone(payload) as any;
  for (const entry of p.entry ?? []) {
    for (const change of entry.changes ?? []) {
      const value = change.value ?? {};
      for (const c of value.contacts ?? []) delete c.user_id;
      for (const m of value.messages ?? []) {
        delete m.from_user_id;
        if (m.system) {
          delete m.system.user_id;
          delete m.system.previous_user_id;
        }
      }
    }
  }
  return p;
}

/**
 * An owner row as PR 73's gateway (schema v1, then 0002) leaves one: bound by its phone number
 * alone, with no user_id. The code of this branch binds no such row, so a test that needs one
 * writes it straight to D1, as the deployed gateway would have.
 */
export async function legacyBind(db: D1Database, cityId: string, wa: string, at = T0): Promise<void> {
  await db
    .prepare(
      `INSERT INTO phones (conversation_id, wa_id, user_id, city_id, profile_name, bound_at, bound_wamid, last_inbound_at)
       VALUES (?1, ?1, NULL, ?2, 'Legacy Owner', ?3, ?4, ?3)`,
    )
    .bind(wa, cityId, at, `wamid.LEGACY${uniq()}`)
    .run();
}

/** The store of a customer's own line as it was born: every table empty but the two of one row. */
export async function emptyLine(db: D1Database): Promise<void> {
  const tables = ["credentials", "enroll_codes", "invite_codes", "phones", "deliveries", "media", "sends", "orphan_statuses",
    "unknown_senders", "stats", "links", "unbinds", "marks", "code_attempt_wamids", "uploads", "chats", "stops", "door", "signup", "health", "cities"];
  await db.batch([
    ...tables.map((t) => db.prepare(`DELETE FROM ${t}`)),
    db.prepare("INSERT INTO door (one) VALUES (1)"),
    db.prepare("INSERT INTO signup (one) VALUES (1)"),
    db.prepare("INSERT INTO health (one) VALUES (1)"),
  ]);
}

/** A line whose sign-up is over: the harness's key, sealed, and its number. */
export async function joinLine(db: D1Database): Promise<void> {
  await db
    .prepare(
      `UPDATE signup SET stage = 'done', sealed = ?, waba_id = '200000000000002', phone_number_id = ?, taken_at = ?, joined_at = ?
       WHERE one = 1`,
    )
    .bind(await sealKey(SECRETS.access, LINE_CONFIG.wrapKey), PNID, T0, T0)
    .run();
}

export function setup(opts: { config?: Partial<GatewayConfig>; db?: D1Database; line?: Deps["line"] } = {}) {
  const clock = { now: T0 };
  const graph = fakeGraph();
  const logs: LogEvent[] = [];
  const config: GatewayConfig = {
    metaAccessToken: SECRETS.access,
    metaAppSecret: SECRETS.app,
    metaVerifyToken: SECRETS.verify,
    metaPhoneNumberId: PNID,
    adminToken: SECRETS.admin,
    graphVersion: "v26.0",
    displayName: "Dynasty",
    ...opts.config,
  };
  const deps: Deps = {
    db: opts.db ?? env.DB,
    wake: createWake(env.CITY_WAKE, env.WAKE),
    config,
    now: () => clock.now,
    fetch: graph.fetch,
    log: (e) => logs.push(e),
    line: opts.line,
  };
  const gateway = createGateway(deps);

  async function call(
    method: string,
    path: string,
    o: { token?: string | null; body?: unknown; raw?: BodyInit; headers?: Record<string, string> } = {},
  ): Promise<Answer> {
    const headers: Record<string, string> = { ...o.headers };
    if (o.token) headers.authorization = `Bearer ${o.token}`;
    let body: BodyInit | undefined = o.raw;
    if (o.body !== undefined) {
      body = JSON.stringify(o.body);
      headers["content-type"] = "application/json";
    }
    const res = await gateway.handle(new Request(`${ORIGIN}${path}`, { method, headers, body }));
    const type = res.headers.get("content-type") ?? "";
    const parsed = type.includes("json") ? await res.json() : await res.text();
    return { status: res.status, body: parsed, headers: res.headers };
  }

  const admin = (method: string, path: string, body?: unknown) =>
    call(method, path, { token: SECRETS.admin, body });

  async function enrollCode(cityName: string): Promise<string> {
    const r = await admin("POST", "/v1/admin/enroll-codes", { city_name: cityName });
    if (r.status !== 200) throw new Error(`enroll-codes answered ${r.status}`);
    return r.body.code as string;
  }

  async function enrollCity(name = `City ${uniq()}`): Promise<City> {
    const code = await enrollCode(name);
    const r = await call("POST", "/v1/enroll", { body: { code, name: `box-${uniq()}` } });
    if (r.status !== 200) throw new Error(`enroll answered ${r.status}`);
    return { id: r.body.city_id, token: r.body.credential, name };
  }

  async function webhook(payload: unknown, signature?: string | null): Promise<Answer> {
    const raw = new TextEncoder().encode(JSON.stringify(payload));
    const header = signature === undefined ? await signatureHeader(raw, SECRETS.app) : signature;
    return call("POST", "/meta/webhook", {
      raw,
      headers: header === null ? {} : { "x-hub-signature-256": header },
    });
  }

  async function say(from: string, text: string, o: InboundOpts = {}) {
    const wamid = o.wamid ?? `wamid.IN${uniq()}`;
    const res = await webhook(textPayload(from, text, { ...o, wamid, ts: o.ts ?? clock.now }));
    return { res, wamid };
  }

  /** A text from a user named by these ids (either may be absent, as in Meta's BSUID payloads). */
  async function sayAs(ids: Ids, text: string, o: InboundOpts = {}) {
    const wamid = o.wamid ?? `wamid.IN${uniq()}`;
    const res = await webhook(textAs(ids, text, { ...o, wamid, ts: o.ts ?? clock.now }));
    return { res, wamid };
  }

  async function invite(city: City): Promise<string> {
    const r = await call("POST", "/v1/invites", { token: city.token });
    if (r.status !== 200) throw new Error(`invites answered ${r.status}`);
    return r.body.code as string;
  }

  /** Binds a fresh phone to the city by its invite code; returns the phone. */
  async function join(city: City, wa = phone()): Promise<string> {
    const code = await invite(city);
    const { res } = await say(wa, code);
    if (res.status !== 200) throw new Error(`join webhook answered ${res.status}`);
    return wa;
  }

  /** Binds an owner named by these ids to the city by its invite code. */
  async function joinAs(city: City, ids: Ids, o: InboundOpts = {}): Promise<void> {
    const code = await invite(city);
    const { res } = await sayAs(ids, code, o);
    if (res.status !== 200) throw new Error(`join webhook answered ${res.status}`);
  }

  const inbox = (city: City, query = "") => call("GET", `/v1/inbox${query}`, { token: city.token });
  const ack = (city: City, ids: unknown) => call("POST", "/v1/inbox/ack", { token: city.token, body: { ids } });
  const send = (city: City, body: Record<string, unknown>) =>
    call("POST", "/v1/send", { token: city.token, body });
  const window = (city: City) => call("GET", "/v1/window", { token: city.token });

  /**
   * The operator's unbind, as the README's runbook gives it at this head: POST /v1/admin/unbind
   * (the write that records every id the binding answered to, gp-lv49). Where that route does not
   * exist (404 not_found, PR 76's draft at e39c0b90), the runbook is the raw DELETE of
   * README :565 there, and the test runs that instead. Any other answer fails the test.
   */
  async function unbind(id: string): Promise<{ route: "admin" | "raw-delete" }> {
    const r = await admin("POST", "/v1/admin/unbind", { id });
    if (r.status === 200) return { route: "admin" };
    if (r.status !== 404 || r.body?.error !== "not_found") throw new Error(`unbind answered ${r.status}`);
    await deps.db.prepare("DELETE FROM phones WHERE conversation_id = ?1 OR wa_id = ?1 OR user_id = ?1").bind(id).run();
    return { route: "raw-delete" };
  }

  /** A counter's value (0 when it was never bumped). */
  async function stat(name: string): Promise<number> {
    return (await deps.db.prepare("SELECT value FROM stats WHERE name = ?").bind(name).first<{ value: number }>())?.value ?? 0;
  }

  /** Every held delivery of the city, oldest first, read straight from D1. */
  async function held(city: City) {
    const { results } = await deps.db
      .prepare("SELECT id, kind, wamid, status FROM deliveries WHERE city_id = ? AND body IS NOT NULL ORDER BY id")
      .bind(city.id)
      .all<{ id: number; kind: string; wamid: string; status: string }>();
    return results;
  }

  return {
    clock,
    graph,
    logs,
    config,
    deps,
    gateway,
    call,
    admin,
    enrollCode,
    enrollCity,
    webhook,
    say,
    sayAs,
    invite,
    join,
    joinAs,
    inbox,
    ack,
    send,
    window,
    held,
    unbind,
    stat,
  };
}
