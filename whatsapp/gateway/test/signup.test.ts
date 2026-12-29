/**
 * The sign-up of a customer's own number and the way out (src/signup.ts), against a stand-in for
 * Meta that keeps what it is told: the subscription, both overrides, the key, the code that works
 * once. It calls the gateway's own handshake before it takes an address, as Meta does.
 */
import { applyD1Migrations, env } from "cloudflare:test";
import { beforeAll, beforeEach, describe, expect, it, vi } from "vitest";
import worker, { type Env } from "../src/index.js";
import { NotSignedUp } from "../src/signup.js";
import { bsuid, DAY, emptyLine, HOUR, LINE_CONFIG, phone, SECRETS, setup, T0, textAs, uniq } from "./harness.js";

const db = env.CLIENTS_DB;
const PAGE = "https://dynasty.computer";
const HERE = `${LINE_CONFIG.publicUrl}/meta/webhook`;
const WABA = "200000000000002";
const NUMBER = "300000000000003";
const NAME = "Padaria do Exemplo Ltda.";
const KEY = "EAAJBcustomerKeyThatNobodyMaySee0123456789";

beforeAll(async () => {
  await applyD1Migrations(db, env.TEST_MIGRATIONS);
});
beforeEach(() => emptyLine(db));

type Fault = { status: number; code?: number } | "network";
type Gateway = ReturnType<typeof setup>;

/** Meta: one customer's account with one number, and a code that gives the key once. */
function standIn() {
  const meta = {
    code: "code-1" as string | null,
    keyGood: true,
    numbers: [NUMBER],
    onBizApp: true,
    /** Answers the question about the app with an object that says nothing. */
    blank: false,
    subscribed: false,
    accountOverride: null as string | null,
    numberOverride: null as string | null,
    /** An app of somebody else's on the same account: never ours to count or to remove. */
    others: [{ whatsapp_business_api_data: { id: "999", name: "Another" }, override_callback_uri: "https://elsewhere.example/hook" }],
    calls: [] as string[],
    faults: [] as Array<{ on: RegExp; fault: Fault; times: number }>,
    before: null as null | ((call: string) => Promise<void>),
    /** Says yes to an address and does not keep it. */
    forgetful: false,
    gateway: null as Gateway | null,
    fail(on: RegExp, fault: Fault, times = 1) {
      meta.faults.push({ on, fault, times });
    },
    fetch: (async (input: RequestInfo | URL, init?: RequestInit) => {
      const req = new Request(input, init);
      const url = new URL(req.url);
      const path = url.pathname.replace(/^\/v26\.0\//, "");
      const text = await req.text();
      const body = text ? (JSON.parse(text) as Record<string, any>) : null;
      const call = `${req.method} ${path}${body ? " +" : ""}`;
      meta.calls.push(call);
      if (meta.before) await meta.before(call);
      const planned = meta.faults.find((f) => f.times > 0 && f.on.test(call));
      if (planned) {
        planned.times -= 1;
        if (planned.fault === "network") throw new TypeError("fetch failed");
        const { status, code = 1 } = planned.fault;
        return Response.json({ error: { ...(code < 0 ? {} : { code }), message: `no: ${KEY}` } }, { status });
      }
      const no = (status: number, code: number) => Response.json({ error: { code } }, { status });
      if (path === "oauth/access_token") {
        const q = url.searchParams;
        if (q.get("client_id") !== LINE_CONFIG.metaAppId || q.get("client_secret") !== SECRETS.app) return no(400, 1);
        if (meta.code === null || q.get("code") !== meta.code) return no(400, 100);
        meta.code = null;
        return Response.json({ access_token: KEY, token_type: "bearer" });
      }
      if (req.headers.get("authorization") !== `Bearer ${KEY}` || !meta.keyGood) return no(401, 190);
      /** Meta asks the address itself, with the word it was given, before it takes it. */
      const answers = async (uri: string, word: string) => {
        if (!uri.startsWith(`${LINE_CONFIG.publicUrl}/`)) return false;
        const at = `${new URL(uri).pathname}?hub.mode=subscribe&hub.challenge=77&hub.verify_token=${encodeURIComponent(word)}`;
        const r = await meta.gateway!.call("GET", at);
        return r.status === 200 && r.body === "77";
      };
      if (path === `${WABA}/phone_numbers`) return Response.json({ data: meta.numbers.map((id) => ({ id })) });
      if (path === `${WABA}/subscribed_apps`) {
        if (req.method === "DELETE") Object.assign(meta, { subscribed: false, accountOverride: null });
        if (req.method === "POST") {
          if (body && !(await answers(body.override_callback_uri, body.verify_token))) return no(400, 2200);
          Object.assign(meta, { subscribed: true, accountOverride: body && !meta.forgetful ? body.override_callback_uri : null });
        }
        if (req.method !== "GET") return Response.json({ success: true });
        const ours = { whatsapp_business_api_data: { id: LINE_CONFIG.metaAppId, name: "Ours" },
          ...(meta.accountOverride ? { override_callback_uri: meta.accountOverride } : {}) };
        return Response.json({ data: [...meta.others, ...(meta.subscribed ? [ours] : [])] });
      }
      if (path === NUMBER) {
        if (req.method === "POST") {
          const { override_callback_uri: uri, verify_token: word } = body!.webhook_configuration;
          if (uri !== "" && !(await answers(uri, word))) return no(400, 2200);
          meta.numberOverride = uri === "" || meta.forgetful ? null : uri;
          return Response.json({ success: true });
        }
        if (url.searchParams.get("fields") === "is_on_biz_app") return Response.json(meta.blank ? {} : { id: NUMBER, is_on_biz_app: meta.onBizApp });
        return Response.json({ id: NUMBER, webhook_configuration: { application: "https://app.example/meta/webhook",
          ...(meta.numberOverride ? { phone_number: meta.numberOverride } : {}) } });
      }
      if (path === `${NUMBER}/messages`) return Response.json({ messages: [{ id: `wamid.OUT${uniq()}` }] });
      return no(400, 100);
    }) as typeof fetch,
  };
  return meta;
}
type Meta = ReturnType<typeof standIn>;

function line(store: D1Database = db, config: Record<string, unknown> = {}) {
  const meta = standIn();
  // The keys of the Dynasty number's mode are set to values no call may carry.
  const g = setup({ db: store, config: { ...LINE_CONFIG, metaAccessToken: "never-this-key", metaPhoneNumberId: "1", ...config } });
  g.deps.fetch = meta.fetch;
  meta.gateway = g;
  return { g, meta };
}
async function ticketOf(g: Gateway): Promise<string> {
  const r = await g.admin("POST", "/v1/admin/signup-tickets", { name: NAME });
  if (r.status !== 200) throw new Error(`signup-tickets answered ${r.status}`);
  return r.body.ticket as string;
}
/** An answer of the page's route without the business's name, which stands beside every state but `ended`. */
function nameless<T extends { status: number; body: any }>(r: T): T {
  if (r.status !== 200) return r;
  const { name, ...body } = r.body;
  expect(name, `beside ${body.state}`).toBe(body.state === "ended" ? undefined : NAME);
  return { ...r, body };
}
const ask = async (g: Gateway, ticket: string | null) => nameless(await g.call("GET", "/v1/signup", { token: ticket }));
const SIGN_UP = { code: "code-1", phone_number_id: NUMBER, account_ids: [WABA] };
const post = async (g: Gateway, ticket: string | null, body: unknown = SIGN_UP) => nameless(await g.call("POST", "/v1/signup", { token: ticket, body }));
const trades = (meta: Meta) => meta.calls.filter((c) => c.includes("oauth")).length;
const row = async () => (await db.prepare("SELECT * FROM signup").first<Record<string, unknown>>())!;
const hold = () => db.prepare("UPDATE door SET state = 'held', why = 'us' WHERE one = 1").run();
const leave = (g: Gateway, step: unknown) => g.admin("POST", "/v1/admin/leave", { step });
const standing = (meta: Meta) => ({ subscribed: meta.subscribed, account: meta.accountOverride, number: meta.numberOverride });
const NOTHING = { subscribed: false, account: null, number: null };

/** Everything the store holds, as text. */
async function wholeStore(): Promise<string> {
  const { results } = await db.prepare("SELECT name FROM sqlite_master WHERE type = 'table' AND name NOT LIKE '\\_%' ESCAPE '\\' AND name NOT LIKE 'sqlite_%'").all<{ name: string }>();
  const rows = await Promise.all(results.map(async ({ name }) => (await db.prepare(`SELECT * FROM "${name}"`).all()).results));
  return JSON.stringify(rows);
}
async function signedUp(store: D1Database = db) {
  const l = line(store);
  const ticket = await ticketOf(l.g);
  const r = await post(l.g, ticket);
  if (r.body.state !== "done") throw new Error(`the sign-up says ${r.body.state}`);
  return { ...l, ticket };
}

describe("a gateway without a sign-up", () => {
  it("answers its health, Meta's check and the admin's routes, and takes no notice", async () => {
    const { g } = line();
    expect((await g.call("GET", "/healthz")).status).toBe(200);
    const check = await g.call("GET", `/meta/webhook?hub.mode=subscribe&hub.challenge=5&hub.verify_token=${SECRETS.verify}`);
    expect([check.status, check.body]).toEqual([200, "5"]);
    expect((await g.admin("GET", "/v1/admin/cities")).status).toBe(200);
    expect((await g.sayAs({ user: bsuid() }, "hello", { pnid: NUMBER })).res.status).toBe(503);
  });

  it("sends nothing, also with a key and a number in its settings", async () => {
    const { g, meta } = line();
    const box = await g.enrollCity();
    await g.call("POST", "/v1/door", { token: box.token, body: { state: "open" } });
    const user = bsuid();
    await db.prepare(`INSERT INTO phones (conversation_id, user_id, city_id, bound_at, bound_wamid, last_inbound_at, bound_stamp)
      VALUES (?1, ?1, ?2, ?3, 'wamid.X', ?3, ?3)`).bind(user, box.id, T0 + 5).run();
    g.clock.now += 10;
    const r = await g.send(box, { to: user, idempotency_key: "k", type: "text", text: "hi" });
    expect([r.status, r.body.error]).toEqual([503, "not_configured"]);
    expect(meta.calls).toEqual([]);
  });

  it("has none of these routes in the Dynasty number's mode", async () => {
    const g = setup();
    for (const [m, p] of [["GET", "/v1/signup"], ["POST", "/v1/signup"], ["OPTIONS", "/v1/signup"], ["POST", "/v1/admin/signup-tickets"], ["POST", "/v1/admin/leave"]] as const) {
      expect((await g.admin(m, p, m === "POST" ? {} : undefined)).status, `${m} ${p}`).toBe(404);
    }
  });
});

describe("the ticket", () => {
  it("is the admin key's to ask for, 32 random bytes, and kept as its SHA-256 alone", async () => {
    const { g } = line();
    expect((await g.call("POST", "/v1/admin/signup-tickets", { body: {} })).status).toBe(401);
    const r = await g.admin("POST", "/v1/admin/signup-tickets", { name: NAME });
    expect(r.body).toEqual({ ticket: expect.stringMatching(/^[A-Za-z0-9_-]{43}$/), expires_at: T0 + 3 * DAY, name: NAME });
    expect(await wholeStore()).not.toContain(r.body.ticket);
    expect((await ask(g, r.body.ticket)).body).toEqual({ state: "open" });
  });

  it.each<[string, string]>([["an accent and a sign", "Café & Cia. São João"], ["80 signs outside the first plane", "\u{1F35E}".repeat(80)], ["one sign", "X"]])(
    "carries the business's name to the page as it was given: %s", async (_what, name) => {
      const { g } = line();
      const r = await g.admin("POST", "/v1/admin/signup-tickets", { name });
      expect([r.status, r.body.name]).toEqual([200, name]);
      expect((await g.call("GET", "/v1/signup", { token: r.body.ticket })).body).toEqual({ state: "open", name });
    });

  it.each<[string, unknown]>([["none", undefined], ["no text", 7], ["an empty one", ""], ["81 signs", "x".repeat(81)], ["two lines", "Padaria\nExemplo"],
    ["a line separator", "Padaria\u2028Exemplo"], ["a tab", "Padaria\tExemplo"], ["a space at its end", "Padaria "], ["a space before it", " Padaria"], ["half a sign", "Padaria \ud83c"]])(
    "is not made without a name the page can show: %s", async (_what, name) => {
      const { g } = line();
      const good = await ticketOf(g);
      const r = await g.admin("POST", "/v1/admin/signup-tickets", { name });
      expect([r.status, r.body.error]).toEqual([400, "bad_request"]);
      expect((await ask(g, good)).body).toEqual({ state: "open" });
    });

  it("a newer ticket brings its own name", async () => {
    const { g } = line();
    await ticketOf(g);
    const r = await g.admin("POST", "/v1/admin/signup-tickets", { name: "Another" });
    expect((await g.call("GET", "/v1/signup", { token: r.body.ticket })).body).toEqual({ state: "open", name: "Another" });
  });

  it("ends when it is too old, when a newer one is made, and for whoever has none of ours: one answer", async () => {
    const { g, meta } = line();
    const first = await ticketOf(g);
    const second = await ticketOf(g);
    for (const t of [first, "A".repeat(43), null]) {
      expect((await ask(g, t)).body).toEqual({ state: "ended" });
      expect((await post(g, t)).body).toEqual({ state: "ended" });
    }
    g.clock.now += 3 * DAY;
    expect((await ask(g, second)).body).toEqual({ state: "ended" });
    expect((await post(g, second)).body).toEqual({ state: "ended" });
    expect(meta.calls).toEqual([]);
  });

  it.each([["wrapKey", ""], ["wrapKey", "too-short"], ["metaAppId", ""], ["metaAppSecret", ""], ["metaVerifyToken", ""], ["publicUrl", ""]])(
    "is not given by a gateway that could not finish a sign-up: %s is '%s'", async (name, value) => {
      const { g } = line(db, { [name]: value });
      const r = await g.admin("POST", "/v1/admin/signup-tickets", { name: NAME });
      expect([r.status, r.body.error]).toEqual([503, "not_configured"]);
    });

  it("is not given while a key is held", async () => {
    const { g } = await signedUp();
    const r = await g.admin("POST", "/v1/admin/signup-tickets", { name: NAME });
    expect([r.status, r.body.error]).toEqual([409, "signed_up"]);
  });
});

describe("the sign-up", () => {
  it("trades the code, subscribes our app, sets both addresses and reads them back", async () => {
    const { g, meta } = line();
    const ticket = await ticketOf(g);
    expect((await post(g, ticket)).body).toEqual({ state: "done" });
    expect(standing(meta)).toEqual({ subscribed: true, account: HERE, number: HERE });
    expect(meta.calls.slice(-2)).toEqual([`GET ${WABA}/subscribed_apps`, `GET ${NUMBER}`]);
    expect(await row()).toMatchObject({ stage: "done", waba_id: WABA, phone_number_id: NUMBER, joined_at: T0, accounts: null });
    // A subscribe without the address would take the account's away; nobody registers, or copies the chats.
    expect(meta.calls.filter((c) => c.startsWith("POST"))).toEqual([`POST ${WABA}/subscribed_apps +`, `POST ${NUMBER} +`]);
  });

  it("puts the key in no answer, no log line and no row", async () => {
    const { g, meta } = line();
    const ticket = await ticketOf(g);
    const said: unknown[] = [];
    meta.fail(/subscribed_apps/, { status: 500 });
    said.push(await post(g, ticket), await ask(g, ticket), await ask(g, ticket));
    said.push(await g.admin("GET", "/v1/admin/cities"), await g.call("GET", "/healthz"));
    await hold();
    meta.fail(/DELETE/, { status: 500 });
    for (const step of ["overrides", "subscription"]) said.push(await leave(g, step));
    const store = await wholeStore();
    for (const secret of [KEY, SECRETS.app, LINE_CONFIG.wrapKey, ticket]) {
      expect(JSON.stringify([said, g.logs])).not.toContain(secret);
      expect(store).not.toContain(secret);
    }
    expect(JSON.stringify(g.logs)).not.toContain(WABA);
    expect(JSON.stringify(g.logs)).not.toContain(NUMBER);
  });

  it("seals the same key differently each time, and opens it under its own wrap key alone", async () => {
    const { g } = await signedUp();
    const first = (await row()).sealed;
    await emptyLine(db);
    await signedUp();
    expect((await row()).sealed).not.toBe(first);
    expect((await g.gateway.line!.graph()).accessToken).toBe(KEY);
    for (const wrapKey of ["B".repeat(43), ""]) await expect(line(db, { wrapKey }).g.gateway.line!.graph()).rejects.toThrow(NotSignedUp);
  });

  it("leaves the ticket open when Meta does not take the code, and a good code then works", async () => {
    const { g, meta } = line();
    const ticket = await ticketOf(g);
    expect((await post(g, ticket, { ...SIGN_UP, code: "stale" })).body).toEqual({ state: "open", error: "code" });
    expect((await ask(g, ticket)).body).toEqual({ state: "open" });
    expect(meta.calls).toEqual(["GET oauth/access_token"]);
    expect((await post(g, ticket)).body).toEqual({ state: "done" });
  });

  it.each<[string, Fault]>([["no answer", "network"], ["a fault of theirs", { status: 500 }], ["too many calls", { status: 429 }],
    ["too many calls, said with a 400", { status: 400, code: 4 }], ["too many for one account", { status: 400, code: 80008 }], ["an account in maintenance", { status: 400, code: 131057 }], ["a 400 without a code", { status: 400, code: -1 }]])(
    "says it was not reached on %s to the trade, and the same body again goes through", async (_what, fault) => {
      const { g, meta } = line();
      const ticket = await ticketOf(g);
      meta.fail(/oauth/, fault);
      const r = await post(g, ticket);
      expect([r.status, r.body.error]).toEqual([502, "meta_error"]);
      expect((await post(g, ticket)).body).toEqual({ state: "done" });
    });

  it("trades once for two at the same moment, and the other hears `working`", async () => {
    const { g, meta } = line();
    const ticket = await ticketOf(g);
    let second: unknown;
    meta.before = async (call) => {
      if (!call.includes("oauth") || second) return;
      second = (await post(g, ticket)).body;
      expect((await ask(g, ticket)).body).toEqual({ state: "working" });
    };
    expect((await post(g, ticket)).body).toEqual({ state: "done" });
    expect(second).toEqual({ state: "working" });
    expect(trades(meta)).toBe(1);
  });

  it("trades nothing for a caller who was let in just before the first one's key was sealed", async () => {
    let first: Promise<unknown> | null = null;
    let armed = false;
    const store = new Proxy(db, {
      get(target, name) {
        if (name !== "prepare") return Reflect.get(target, name).bind(target);
        return (q: string) => {
          const real = target.prepare(q);
          if (!armed || !q.startsWith("UPDATE signup SET busy_until = ?1 WHERE one = 1 AND busy_until <=")) return real;
          armed = false;
          return { bind: (...v: unknown[]) => ({ run: async () => {
            await (first = post(l.g, ticket));
            return real.bind(...v).run();
          } }) };
        };
      },
    });
    const l = line(store);
    const ticket = await ticketOf(l.g);
    armed = true;
    expect((await post(l.g, ticket, { ...SIGN_UP, code: "another" })).body).toEqual({ state: "done" });
    expect(((await first) as unknown as { body: unknown }).body).toEqual({ state: "done" });
    expect(trades(l.meta)).toBe(1);
  });

  it("trades nothing on `working` and on `done`", async () => {
    const { g, meta } = line();
    const ticket = await ticketOf(g);
    meta.fail(/POST/, "network", 2);
    expect((await post(g, ticket)).body).toEqual({ state: "working" });
    expect((await post(g, ticket)).body).toEqual({ state: "working" });
    expect((await post(g, ticket)).body).toEqual({ state: "done" });
    expect((await post(g, ticket, { nonsense: true })).body).toEqual({ state: "done" });
    expect(trades(meta)).toBe(1);
  });

  it("goes on by itself: a question of the page, or the timed job, after any fault on the way", async () => {
    const steps = [/phone_numbers/, new RegExp(`GET ${NUMBER}`), /GET .*subscribed_apps/, /POST .*subscribed_apps \+/, new RegExp(`POST ${NUMBER} \\+`)];
    for (const [i, on] of steps.entries()) {
      await emptyLine(db);
      const { g, meta } = line();
      const ticket = await ticketOf(g);
      meta.fail(on, i % 2 ? "network" : { status: 503 });
      expect((await post(g, ticket)).body, String(on)).toEqual({ state: "working" });
      if (i % 2) await g.gateway.line!.settle();
      expect((await ask(g, ticket)).body, String(on)).toEqual({ state: "done" });
      expect(standing(meta)).toEqual({ subscribed: true, account: HERE, number: HERE });
      expect(trades(meta)).toBe(1);
    }
  });

  it("finishes after the ticket's own days are over, and the page still hears it", async () => {
    const { g, meta } = line();
    const ticket = await ticketOf(g);
    meta.fail(/subscribed_apps/, { status: 500 });
    await post(g, ticket);
    g.clock.now += 5 * DAY;
    await g.gateway.line!.settle();
    expect((await ask(g, ticket)).body).toEqual({ state: "done" });
  });

  it("has an error with a name of its own for a line that is not signed up", async () => {
    await expect(line().g.gateway.line!.graph()).rejects.toMatchObject({ name: "NotSignedUp" });
  });

  it("is not done while Meta reads back another address than it was told", async () => {
    const { g, meta } = line();
    meta.forgetful = true;
    const ticket = await ticketOf(g);
    expect((await post(g, ticket)).body).toEqual({ state: "working" });
    expect((await row()).joined_at).toBeNull();
    expect(g.logs).toContainEqual({ event: "signup_waits", reason: "not_read_back" });
    meta.forgetful = false;
    expect((await ask(g, ticket)).body).toEqual({ state: "done" });
  });

  it("is run to its end when the page has gone", async () => {
    const { g } = line();
    const kept: Promise<unknown>[] = [];
    g.deps.waitUntil = (p) => void kept.push(p);
    const ticket = await ticketOf(g);
    void post(g, ticket);
    await new Promise((r) => setTimeout(r, 0));
    for (let i = 0; i < 500 && !kept.length; i += 1) await new Promise((r) => setTimeout(r, 1));
    expect(kept).toHaveLength(1);
    await Promise.all(kept);
    expect((await row()).stage).toBe("done");
  });

  it("does not lose the key to one failed write", async () => {
    let failures = 2;
    const flaky = new Proxy(db, {
      get(target, name) {
        if (name !== "prepare") return Reflect.get(target, name).bind(target);
        return (q: string) => {
          if (q.includes("sealed = ?") && failures-- > 0) throw new Error("D1_ERROR: storage unavailable");
          return target.prepare(q);
        };
      },
    });
    const { g, meta } = line(flaky);
    expect((await post(g, await ticketOf(g))).body).toEqual({ state: "done" });
    expect(trades(meta)).toBe(1);
  });

  it("keeps no key for a ticket that was replaced during the trade", async () => {
    const { g, meta } = line();
    const ticket = await ticketOf(g);
    meta.before = async (call) => {
      if (call.includes("oauth")) await ticketOf(g);
    };
    expect((await post(g, ticket)).body).toEqual({ state: "ended" });
    expect(await row()).toMatchObject({ stage: "none", sealed: null });
  });

  it.each<[string, unknown]>([
    ["no code", { ...SIGN_UP, code: "" }],
    ["a code of 5,000 signs", { ...SIGN_UP, code: "x".repeat(5000) }],
    ["a number id that is a path", { ...SIGN_UP, phone_number_id: "1/../me" }],
    ["no account", { ...SIGN_UP, account_ids: [] }],
    ["an account that is a path", { ...SIGN_UP, account_ids: ["me/accounts"] }],
    ["six accounts", { ...SIGN_UP, account_ids: ["1", "2", "3", "4", "5", "6"] }],
  ])("refuses %s before anything is asked of Meta", async (_what, body) => {
    const { g, meta } = line();
    const ticket = await ticketOf(g);
    const r = await post(g, ticket, body);
    expect([r.status, r.body.error]).toEqual([400, "bad_request"]);
    expect(meta.calls).toEqual([]);
    expect((await ask(g, ticket)).body).toEqual({ state: "open" });
  });
});

describe("the number, by Meta's own word", () => {
  it("is looked for in each account the browser named", async () => {
    const { g } = line();
    expect((await post(g, await ticketOf(g), { ...SIGN_UP, account_ids: ["111", WABA] })).body).toEqual({ state: "done" });
    expect((await row()).waba_id).toBe(WABA);
  });

  it.each<[string, (m: Meta) => void]>([
    ["under none of the accounts", (m) => { m.numbers = ["77"]; }],
    ["not in the Business app", (m) => { m.onBizApp = false; }],
  ])("%s: asked again for ten minutes, then the key goes and the ticket is open", async (_what, wrong) => {
    const { g, meta } = line();
    wrong(meta);
    const ticket = await ticketOf(g);
    expect((await post(g, ticket)).body).toEqual({ state: "working" });
    expect((await g.sayAs({ user: bsuid() }, "hello", { pnid: NUMBER })).res.status).toBe(503);
    g.clock.now += 599;
    expect((await ask(g, ticket)).body).toEqual({ state: "working" });
    g.clock.now += 1;
    expect((await ask(g, ticket)).body).toEqual({ state: "open", error: "number" });
    expect((await ask(g, ticket)).body).toEqual({ state: "open", error: "number" });
    expect(await row()).toMatchObject({ stage: "none", sealed: null, phone_number_id: null, accounts: null });
    expect(meta.calls.filter((c) => c.startsWith("POST"))).toEqual([]);
    // The right number, by the same ticket.
    Object.assign(meta, { code: "code-2", numbers: [NUMBER], onBizApp: true });
    expect((await post(g, ticket, { ...SIGN_UP, code: "code-2" })).body).toEqual({ state: "done" });
  });

  it("is taken when Meta was only slow to say so", async () => {
    const { g, meta } = line();
    meta.onBizApp = false;
    const ticket = await ticketOf(g);
    await post(g, ticket);
    meta.onBizApp = true;
    g.clock.now += 700;
    expect((await ask(g, ticket)).body).toEqual({ state: "done" });
  });

  it("is not given up on an answer that is not about this number", async () => {
    const { g, meta } = line();
    meta.blank = true;
    const ticket = await ticketOf(g);
    expect((await post(g, ticket)).body).toEqual({ state: "working" });
    g.clock.now += 700;
    expect((await ask(g, ticket)).body).toEqual({ state: "working" });
    expect((await row()).sealed).not.toBeNull();
    meta.blank = false;
    expect((await ask(g, ticket)).body).toEqual({ state: "done" });
  });

  it("is given up when the key itself is refused for ten minutes", async () => {
    const { g, meta } = line();
    const ticket = await ticketOf(g);
    meta.keyGood = false;
    expect((await post(g, ticket)).body).toEqual({ state: "working" });
    g.clock.now += 600;
    expect((await ask(g, ticket)).body).toEqual({ state: "open", error: "number" });
    expect(await row()).toMatchObject({ stage: "none", sealed: null, waba_id: null, phone_number_id: null });
    expect((await g.admin("POST", "/v1/admin/signup-tickets", { name: NAME })).status).toBe(200);
  });

  it("keeps the key when Meta refuses our address, also in the very run that confirms the number", async () => {
    const { g, meta } = line();
    meta.onBizApp = false;
    const ticket = await ticketOf(g);
    await post(g, ticket);
    meta.onBizApp = true;
    g.clock.now += 900;
    meta.fail(new RegExp(`POST ${NUMBER} `), { status: 400, code: 2200 }, 2);
    for (let i = 0; i < 2; i += 1) {
      expect((await ask(g, ticket)).body).toEqual({ state: "working" });
      expect(await row()).toMatchObject({ stage: "set", waba_id: WABA, sealed: expect.any(String) });
    }
    expect((await ask(g, ticket)).body).toEqual({ state: "done" });
  });

  it("keeps a dead key once something of ours may stand at Meta, and the way out says what is left there", async () => {
    const { g, meta } = line();
    const ticket = await ticketOf(g);
    meta.fail(new RegExp(`POST ${NUMBER} `), "network");
    await post(g, ticket);
    meta.keyGood = false;
    g.clock.now += HOUR;
    expect((await ask(g, ticket)).body).toEqual({ state: "working" });
    await hold();
    for (const step of ["overrides", "subscription"]) expect((await leave(g, step)).body).toMatchObject({ step, result: "key_refused" });
    expect((await leave(g, "key")).body.result).toBe("gone");
    expect((await g.admin("POST", "/v1/admin/signup-tickets", { name: NAME })).status).toBe(200);
  });

  it("keeps a key it cannot open: the wrap key may only be set wrongly", async () => {
    const { g, meta } = line();
    const ticket = await ticketOf(g);
    meta.fail(/subscribed_apps/, "network");
    await post(g, ticket);
    const other = line(db, { wrapKey: "B".repeat(43) });
    other.g.clock.now += HOUR;
    expect((await ask(other.g, ticket)).body).toEqual({ state: "working" });
    expect((await ask(g, ticket)).body).toEqual({ state: "done" });
  });

  it("is not given up because Meta does not answer", async () => {
    const { g, meta } = line();
    meta.fail(/phone_numbers/, "network", 2);
    const ticket = await ticketOf(g);
    await post(g, ticket);
    g.clock.now += 2 * HOUR;
    expect((await ask(g, ticket)).body).toEqual({ state: "working" });
    expect((await ask(g, ticket)).body).toEqual({ state: "done" });
  });
});

describe("the one page that may call", () => {
  const cors = (r: { headers: Headers }) => [r.headers.get("access-control-allow-origin"), r.headers.get("cache-control")];

  it("is asked for by the browser first", async () => {
    const r = await line().g.call("OPTIONS", "/v1/signup", { headers: { origin: "https://evil.example" } });
    expect(r.status).toBe(204);
    expect(cors(r)).toEqual([PAGE, "no-store"]);
    expect(r.headers.get("access-control-allow-methods")).toBe("GET, POST");
    expect(r.headers.get("access-control-allow-headers")).toBe("authorization, content-type");
  });

  it("is named on every answer of these calls, a refusal too, and on no other route", async () => {
    const { g, meta } = line();
    const ticket = await ticketOf(g);
    const said = [await ask(g, ticket), await ask(g, null), await post(g, ticket, { code: 1 }), await g.call("PUT", "/v1/signup")];
    said.push(await g.call("POST", "/v1/signup", { token: ticket, raw: "{" }));
    meta.fail(/oauth/, "network");
    said.push(await post(g, ticket));
    expect(said.map((r) => r.status)).toEqual([200, 200, 400, 405, 400, 502]);
    for (const r of said) expect(cors(r)).toEqual([PAGE, "no-store"]);
    for (const path of ["/healthz", "/v1/door", "/v1/admin/signup-tickets"]) {
      expect((await g.call("GET", path)).headers.get("access-control-allow-origin")).toBeNull();
    }
  });
});

describe("the line once it is signed up", () => {
  it("answers with the customer's key and number, and takes that number's notices alone", async () => {
    const { g, meta } = await signedUp();
    const box = await g.enrollCity();
    await g.call("POST", "/v1/door", { token: box.token, body: { state: "open" } });
    g.clock.now += 60;
    const user = bsuid();
    await g.webhook(textAs({ user, wa: phone() }, "hi", { wamid: "wamid.A1", ts: g.clock.now, pnid: "1" }));
    expect((await g.window(box)).body.windows).toEqual([]);
    expect(await g.stat("dropped_wrong_number")).toBe(1);
    await g.webhook(textAs({ user, wa: phone() }, "hi", { wamid: "wamid.A2", ts: g.clock.now, pnid: NUMBER }));
    g.clock.now += 1;
    const r = await g.send(box, { to: user, idempotency_key: "k1", type: "text", text: "Good morning" });
    expect(r.status).toBe(200);
    expect(meta.calls.at(-1)).toBe(`POST ${NUMBER}/messages +`);
  });

  it("tells what the admin's list needs, and nothing secret", async () => {
    const { g, meta } = line();
    const facts = () => g.gateway.line!.facts();
    expect(await facts()).toEqual({ key: "none", waba_id: null, joined_at: null, overrides: "none", subscribed: false });
    meta.fail(/POST/, "network");
    const ticket = await ticketOf(g);
    await post(g, ticket);
    expect(await facts()).toEqual({ key: "held", waba_id: WABA, joined_at: null, overrides: "none", subscribed: false });
    await expect(g.gateway.line!.look()).rejects.toThrow(NotSignedUp);
    await ask(g, ticket);
    expect(await facts()).toEqual({ key: "held", waba_id: WABA, joined_at: T0, overrides: "set", subscribed: true });
  });

  it("tells the box when the number joined, in the door's answer", async () => {
    const { g } = line();
    const box = await g.enrollCity();
    const joinedAt = async () => (await g.call("GET", "/v1/door", { token: box.token })).body.joined_at;
    expect(await joinedAt()).toBeNull();
    await post(g, await ticketOf(g));
    expect(await joinedAt()).toBe(T0);
    await hold();
    for (const step of ["overrides", "subscription", "key"]) await leave(g, step);
    expect(await joinedAt()).toBeNull();
  });

  it("says where each address points, and puts a lost one back", async () => {
    const { g, meta } = await signedUp();
    expect(await g.gateway.line!.look()).toEqual({ subscribed: true, account: true, number: true });
    Object.assign(meta, { numberOverride: null, accountOverride: "https://elsewhere.example/x" });
    expect(await g.gateway.line!.look()).toEqual({ subscribed: true, account: false, number: false });
    expect(await g.gateway.line!.mend()).toBe(true);
    expect(standing(meta)).toEqual({ subscribed: true, account: HERE, number: HERE });
  });
});

describe("the way out", () => {
  it("goes in its order, each step read back, and leaves no key, no id and no ticket", async () => {
    const { g, meta, ticket } = await signedUp();
    await hold();
    expect((await leave(g, "overrides")).body).toEqual({ step: "overrides", result: "gone" });
    expect(standing(meta)).toEqual({ subscribed: true, account: null, number: null });
    expect(await g.gateway.line!.facts()).toMatchObject({ key: "held", joined_at: T0, overrides: "none", subscribed: true });
    expect((await ask(g, ticket)).body).toEqual({ state: "ended" });
    expect((await leave(g, "subscription")).body).toEqual({ step: "subscription", result: "gone" });
    expect(standing(meta)).toEqual(NOTHING);
    expect(meta.others).toHaveLength(1);
    expect((await leave(g, "key")).body).toEqual({ step: "key", result: "gone" });
    expect(await row()).toEqual({ one: 1, stage: "wiped", ticket_sha256: null, ticket_expires_at: null, name: null, sealed: null, accounts: null,
      waba_id: null, phone_number_id: null, taken_at: null, joined_at: null, refused: null, not_taken: "{}", busy_until: 0 });
    expect(await g.gateway.line!.facts()).toEqual({ key: "wiped", waba_id: null, joined_at: null, overrides: "none", subscribed: false });
    const asked = meta.calls.length;
    for (const step of ["overrides", "subscription", "key"]) expect((await leave(g, step)).body).toEqual({ step, result: "gone" });
    expect(meta.calls).toHaveLength(asked);
  });

  it("is the admin's alone, asks for a held door, and refuses a step before its turn", async () => {
    const { g, meta } = await signedUp();
    expect((await g.call("POST", "/v1/admin/leave", { body: { step: "key" } })).status).toBe(401);
    expect((await leave(g, "all")).status).toBe(400);
    const asked = meta.calls.length;
    for (const state of ["closed", "open"]) {
      await db.prepare("UPDATE door SET state = ? WHERE one = 1").bind(state).run();
      const r = await leave(g, "overrides");
      expect([r.status, r.body.error]).toEqual([409, "not_held"]);
    }
    await hold();
    for (const step of ["subscription", "key"]) {
      const r = await leave(g, step);
      expect([r.status, r.body.error]).toEqual([409, "out_of_order"]);
    }
    await leave(g, "overrides");
    expect((await leave(g, "key")).body.error).toBe("out_of_order");
    expect(meta.calls.length).toBeGreaterThan(asked);
    expect((await row()).sealed).not.toBeNull();
  });

  it("does nothing on a gateway that does not know our app's id, so that no key goes while our app is still on the account", async () => {
    const { ticket } = await signedUp();
    await hold();
    const before = await row();
    const { g, meta } = line(db, { metaAppId: "" });
    for (const step of ["overrides", "subscription", "key"]) {
      const r = await leave(g, step);
      expect([r.status, r.body.error]).toEqual([503, "not_configured"]);
    }
    expect(await row()).toEqual(before);
    expect(meta.calls).toEqual([]);
    expect((await ask(g, ticket)).body).toEqual({ state: "done" });
  });

  it("takes away no address that points elsewhere", async () => {
    const elsewhere = "https://elsewhere.example/hook";
    for (const [number, account] of [[elsewhere, HERE], [HERE, elsewhere], [elsewhere, elsewhere]] as const) {
      await emptyLine(db);
      const { g, meta } = await signedUp();
      Object.assign(meta, { numberOverride: number, accountOverride: account });
      await hold();
      const asked = meta.calls.length;
      expect((await leave(g, "overrides")).body).toEqual({ step: "overrides", result: "gone" });
      const kept = (address: string) => (address === HERE ? null : address);
      expect(standing(meta)).toEqual({ subscribed: true, account: kept(account), number: kept(number) });
      expect(meta.calls.slice(asked).filter((c) => c.startsWith("POST"))).toHaveLength([number, account].filter((a) => a === HERE).length);
    }
  });

  it("says `none` for a line that never had a sign-up, and its open ticket ends", async () => {
    const { g, meta } = line();
    const ticket = await ticketOf(g);
    await hold();
    for (const step of ["overrides", "subscription", "key"]) expect((await leave(g, step)).body).toEqual({ step, result: "none" });
    expect((await ask(g, ticket)).body).toEqual({ state: "ended" });
    expect(meta.calls).toEqual([]);
  });

  it("marks nothing as done without Meta's answer, and the same step again goes through", async () => {
    const { g, meta } = await signedUp();
    await hold();
    for (const [step, on] of [["overrides", new RegExp(`POST ${NUMBER} `)], ["subscription", /DELETE/]] as const) {
      for (const [fault, status] of [["network", 0], [{ status: 500, code: 2 }, 500], [{ status: 429, code: 4 }, 429], [{ status: 400, code: 80007 }, 400],
        [{ status: 500, code: 100 }, 500], [{ status: 429, code: 200 }, 429],
        [{ status: 400, code: 131057 }, 400], [{ status: 400, code: 2494100 }, 400], [{ status: 403, code: 133004 }, 403]] as const) {
        const before = (await row()).stage;
        meta.fail(on, fault);
        const r = await leave(g, step);
        expect([r.status, r.body.error, r.body.meta_status]).toEqual([502, "meta_error", status]);
        expect((await row()).stage).toBe(before);
      }
      expect((await leave(g, step)).body.result).toBe("gone");
    }
    expect(standing(meta)).toEqual(NOTHING);
  });

  it("does not believe a yes that Meta does not read back", async () => {
    const { g, meta } = await signedUp();
    await hold();
    meta.before = async (call) => {
      if (call.startsWith("GET")) Object.assign(meta, { numberOverride: HERE });
    };
    expect((await leave(g, "overrides")).status).toBe(502);
    expect((await row()).stage).toBe("done");
    meta.before = null;
    await leave(g, "overrides");
    meta.before = async (call) => {
      if (call.startsWith("GET")) meta.subscribed = true;
    };
    expect((await leave(g, "subscription")).status).toBe(502);
    expect((await row()).stage).toBe("overrides_gone");
  });

  it("goes on past a key Meta no longer takes, and says so", async () => {
    const { g, meta } = await signedUp();
    await hold();
    meta.keyGood = false;
    expect((await leave(g, "overrides")).body).toMatchObject({ step: "overrides", result: "key_refused", meta_status: 401, meta_code: 190 });
    expect((await leave(g, "subscription")).body).toMatchObject({ result: "key_refused" });
    expect((await leave(g, "key")).body).toEqual({ step: "key", result: "gone" });
    expect(await wholeStore()).not.toContain(WABA);
  });

  it("goes on past a refusal of the act, still does the other half, and says so", async () => {
    const { g, meta } = await signedUp();
    await hold();
    meta.fail(new RegExp(`POST ${NUMBER} `), { status: 400, code: 100 });
    expect((await leave(g, "overrides")).body).toEqual({ step: "overrides", result: "refused", meta_status: 400, meta_code: 100 });
    expect(meta.accountOverride).toBeNull();
    meta.fail(/subscribed_apps/, { status: 403, code: 200 });
    expect((await leave(g, "subscription")).body).toMatchObject({ result: "refused", meta_code: 200 });
    expect((await leave(g, "key")).body.result).toBe("gone");
  });

  it("asks Meta again for a step it refused, and never calls it gone before Meta does", async () => {
    const { g, meta } = await signedUp();
    await hold();
    const refused = { step: "overrides", result: "refused", meta_status: 400, meta_code: 100 };
    meta.fail(new RegExp(`POST ${NUMBER} `), { status: 400, code: 100 }, 2);
    expect((await leave(g, "overrides")).body).toEqual(refused);
    expect(await g.gateway.line!.facts()).toMatchObject({ overrides: "set", subscribed: true });
    expect((await leave(g, "overrides")).body).toEqual(refused);
    meta.fail(/DELETE/, { status: 403, code: 200 });
    expect((await leave(g, "subscription")).body.result).toBe("refused");
    expect(await g.gateway.line!.facts()).toMatchObject({ overrides: "set", subscribed: true });
    // Said again after a later step, it neither goes back a stage nor subscribes us again.
    expect((await leave(g, "overrides")).body).toEqual({ step: "overrides", result: "gone" });
    expect((await row()).stage).toBe("unsubscribed");
    expect((await leave(g, "subscription")).body).toEqual({ step: "subscription", result: "gone" });
    expect((await leave(g, "overrides")).body).toEqual({ step: "overrides", result: "gone" });
    expect(standing(meta)).toEqual(NOTHING);
    expect(await g.gateway.line!.facts()).toMatchObject({ overrides: "none", subscribed: false });
    expect((await leave(g, "key")).body.result).toBe("gone");
  });

  it("still says what Meta refused when the key is gone and nobody can ask again", async () => {
    const { g, meta } = await signedUp();
    await hold();
    meta.fail(new RegExp(`POST ${NUMBER} `), { status: 400, code: 368 });
    for (const step of ["overrides", "subscription", "key"]) await leave(g, step);
    const asked = meta.calls.length;
    expect((await leave(g, "overrides")).body).toEqual({ step: "overrides", result: "refused", meta_status: 400, meta_code: 368 });
    expect((await leave(g, "subscription")).body).toEqual({ step: "subscription", result: "gone" });
    expect(meta.calls).toHaveLength(asked);
    expect(await g.gateway.line!.facts()).toMatchObject({ key: "wiped", overrides: "set", subscribed: false });
    // The next sign-up starts clean.
    Object.assign(meta, { code: "code-1", numberOverride: null });
    meta.fail(/phone_numbers/, "network");
    const again = await ticketOf(g);
    await post(g, again);
    expect(await g.gateway.line!.facts()).toMatchObject({ key: "held", overrides: "none", subscribed: false });
    await ask(g, again);
    for (const step of ["overrides", "subscription", "key"]) expect((await leave(g, step)).body).toEqual({ step, result: "gone" });
  });

  it("does not wait for a key it cannot open, and does not call that Meta's refusal", async () => {
    await signedUp();
    await hold();
    const { g, meta } = line(db, { wrapKey: "B".repeat(43) });
    for (const step of ["overrides", "subscription"]) expect((await leave(g, step)).body).toEqual({ step, result: "key_unreadable" });
    expect(meta.calls).toEqual([]);
    expect((await leave(g, "key")).body.result).toBe("gone");
  });

  it("ends a sign-up that is still under way, and nothing of ours sets an address again", async () => {
    const { g, meta } = line();
    meta.fail(new RegExp(`POST ${NUMBER} `), "network", 1);
    await post(g, await ticketOf(g));
    expect(standing(meta)).toEqual({ subscribed: true, account: HERE, number: null });
    await hold();
    expect((await leave(g, "overrides")).body.result).toBe("gone");
    await g.gateway.line!.settle();
    await expect(g.gateway.line!.mend()).rejects.toThrow(NotSignedUp);
    expect(standing(meta)).toEqual({ subscribed: true, account: null, number: null });
  });

  it("waits for its turn while the gateway is asking Meta, and for no longer than two minutes", async () => {
    const { g, meta } = line();
    const ticket = await ticketOf(g);
    await hold();
    let during: unknown;
    meta.before = async (call) => {
      if (!call.endsWith("phone_numbers") || during) return;
      expect((await row()).busy_until).toBe(g.clock.now + 120);
      during = (await leave(g, "overrides")).body;
    };
    await post(g, ticket);
    expect(during).toEqual({ error: "busy" });
    await db.prepare("UPDATE signup SET busy_until = ? WHERE one = 1").bind(g.clock.now + 120).run(); // a Worker that died
    expect((await leave(g, "overrides")).status).toBe(409);
    g.clock.now += 120;
    expect((await leave(g, "overrides")).body.result).toBe("gone");
  });

  it("lets the same gateway be signed up again", async () => {
    const { g, meta } = await signedUp();
    await hold();
    for (const step of ["overrides", "subscription", "key"]) await leave(g, step);
    meta.code = "code-1";
    expect((await post(g, await ticketOf(g))).body).toEqual({ state: "done" });
  });
});

it("the whole life of a line: joined, opened, stopped by us, left, joined again, let go, opened, and a client is answered", async () => {
  const { g, meta } = line();
  const box = await g.enrollCity();
  const door = (state: string) => g.call("POST", "/v1/door", { token: box.token, body: { state } });
  const ours = async (state: string) => (await g.admin("POST", "/v1/admin/door", { state })).body.door.state;
  const client = { wa: phone(), user: bsuid() };
  /** The client writes, and the assistant answers. */
  const talk = async (key: string) => {
    g.clock.now += 60;
    const { res } = await g.sayAs(client, "Are you open today?", { pnid: NUMBER });
    g.clock.now += 1;
    const r = await g.send(box, { to: client.user, idempotency_key: key, type: "text", text: "Until six." });
    return [res.status, r.status === 200 ? "sent" : r.body.error];
  };

  expect((await post(g, await ticketOf(g))).body).toEqual({ state: "done" });
  expect((await door("open")).status).toBe(200);
  expect(await talk("k1")).toEqual([200, "sent"]);
  expect(await g.gateway.check()).toMatchObject({ signed_up: true });

  expect((await leave(g, "overrides")).body.error).toBe("not_held");
  expect(await ours("held")).toBe("held");
  expect((await door("open")).body.error).toBe("door_held");
  expect(await talk("k2")).toEqual([200, "door_closed"]);
  for (const step of ["overrides", "subscription", "key"]) expect((await leave(g, step)).body).toEqual({ step, result: "gone" });
  expect(standing(meta)).toEqual(NOTHING);
  expect((await talk("k3"))[0]).toBe(503);
  expect(await g.gateway.check()).toMatchObject({ signed_up: false });

  meta.code = "code-1";
  expect((await post(g, await ticketOf(g))).body).toEqual({ state: "done" });
  // A new sign-up does not take our stop away: nobody is answered until we let go and the owner opens.
  expect((await door("open")).body.error).toBe("door_held");
  expect(await talk("k4")).toEqual([200, "door_closed"]);
  expect(await ours("closed")).toBe("closed");
  expect(await talk("k5")).toEqual([200, "door_closed"]);
  expect((await door("open")).status).toBe(200);
  expect(await talk("k6")).toEqual([200, "sent"]);
  expect(meta.calls.at(-1)).toBe(`POST ${NUMBER}/messages +`);
});

describe("the Worker's entry", () => {
  it("hands the settings to the sign-up, and the timed job finishes one", async () => {
    const settings = { ...env, DB: db, LINE_MODE: "clients", META_APP_ID: LINE_CONFIG.metaAppId, WRAP_KEY: LINE_CONFIG.wrapKey } as unknown as Env;
    const kept: Promise<unknown>[] = [];
    const ctx = { waitUntil: (p: Promise<unknown>) => void kept.push(p), passThroughOnException() {} } as unknown as ExecutionContext;
    const call = (path: string, init: RequestInit) => worker.fetch(new Request(`https://x${path}`, init), settings, ctx);
    const made = await call("/v1/admin/signup-tickets", { method: "POST", body: JSON.stringify({ name: NAME }), headers: { authorization: "Bearer test-admin-token-entry" } });
    expect(made.status).toBe(200);
    const { ticket } = (await made.json()) as { ticket: string };
    const r = await call("/v1/signup", { headers: { authorization: `Bearer ${ticket}` } });
    expect(await r.json()).toEqual({ state: "open", name: NAME });
    expect(kept).toHaveLength(1);
  });

  it("finishes a sign-up in the timed job, with the page long closed", async () => {
    const { g, meta } = line();
    const ticket = await ticketOf(g);
    meta.fail(/subscribed_apps/, "network");
    expect((await post(g, ticket)).body).toEqual({ state: "working" });
    const settings = { ...env, DB: db, LINE_MODE: "clients", META_APP_ID: LINE_CONFIG.metaAppId, WRAP_KEY: LINE_CONFIG.wrapKey,
      META_VERIFY_TOKEN: SECRETS.verify, PUBLIC_URL: LINE_CONFIG.publicUrl } as unknown as Env;
    vi.stubGlobal("fetch", meta.fetch);
    try {
      await worker.scheduled({ scheduledTime: T0 * 1000 } as ScheduledController, settings);
    } finally {
      vi.unstubAllGlobals();
    }
    expect((await row()).stage).toBe("done");
    expect(standing(meta)).toEqual({ subscribed: true, account: HERE, number: HERE });
  });
});
