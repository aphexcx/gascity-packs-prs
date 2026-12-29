/**
 * The clients' mode (LINE_MODE = "clients"): one gateway on a customer's own number. Who is taken,
 * what is kept, and every refusal of a send. A clients' gateway has a store of its own, so these
 * tests run on a D1 of their own (CLIENTS_DB), emptied before each test: the door is one row.
 */
import { applyD1Migrations, env } from "cloudflare:test";
import { beforeAll, beforeEach, describe, expect, it } from "vitest";
import worker, { type Env } from "../src/index.js";
import { bsuid, changeAs, type City, DAY, emptyLine, HOUR, imageAs, joinLine, LINE_CONFIG, phone, setup, statusAs, T0, textAs, uniq } from "./harness.js";

const db = env.CLIENTS_DB;
const TABLES = ["credentials", "enroll_codes", "invite_codes", "phones", "deliveries", "media", "sends", "orphan_statuses",
  "unknown_senders", "stats", "links", "unbinds", "marks", "code_attempt_wamids", "uploads", "chats", "cities"];

beforeAll(async () => {
  await applyD1Migrations(db, env.TEST_MIGRATIONS);
});
beforeEach(async () => {
  await emptyLine(db);
  await joinLine(db);
});

type Gateway = ReturnType<typeof setup>;
interface Person {
  wa: string | null;
  user: string;
}
const person = (): Person => ({ wa: phone(), user: bsuid() });

/** Runs `before` once, right before the statement that claims a send: what happens between a check and the claim. */
function beforeClaim(before: () => Promise<unknown>): D1Database {
  let armed = true;
  return {
    prepare: (q: string) => {
      const real = db.prepare(q);
      if (!q.trimStart().startsWith("INSERT INTO sends")) return real;
      return { bind: (...v: unknown[]) => ({ run: async () => {
        if (armed) {
          armed = false;
          await before();
        }
        return real.bind(...v).run();
      } }) };
    },
    batch: (s: D1PreparedStatement[]) => db.batch(s),
  } as unknown as D1Database;
}

/** A clients' gateway with its one box, the door still as it was born. */
async function newLine(store: D1Database = db): Promise<{ g: Gateway; box: City }> {
  const g = setup({ db: store, config: { ...LINE_CONFIG } });
  return { g, box: await g.enrollCity() };
}
const door = (g: Gateway, box: City, body?: unknown) =>
  g.call(body === undefined ? "GET" : "POST", "/v1/door", { token: box.token, body });
const chat = (g: Gateway, box: City, body: unknown) => g.call("POST", "/v1/chats", { token: box.token, body });

/** The same with the door open since T0, and the clock a minute later. */
async function openLine(store: D1Database = db) {
  const l = await newLine(store);
  const r = await door(l.g, l.box, { state: "open" });
  if (r.status !== 200) throw new Error(`door answered ${r.status}`);
  l.g.clock.now += 60;
  return l;
}
/** The door open, and one person who wrote just now. */
async function talking(store: D1Database = db) {
  const l = await openLine(store);
  const who = person();
  await l.g.sayAs(who, "Good morning, are you open today?");
  l.g.clock.now += 1;
  return { ...l, who };
}
const text = (to: string, more: Record<string, unknown> = {}) =>
  ({ to, idempotency_key: `k-${uniq()}`, type: "text", text: "Yes, until six.", ...more });
const count = async (table: string) => (await db.prepare(`SELECT COUNT(*) AS n FROM ${table}`).first<{ n: number }>())!.n;
const lastLine = async (who: Person) =>
  (await db.prepare("SELECT last_inbound_at AS at FROM phones WHERE user_id = ?").bind(who.user).first<{ at: number | null }>())?.at;
/** A message of another type from this person, in the shape of Meta's text. */
function typed(who: Person, type: string, extra: Record<string, unknown>, ts: number) {
  const p = textAs(who, "x", { wamid: `wamid.IN${uniq()}`, ts });
  const m = p.entry[0].changes[0].value.messages[0];
  delete m.text;
  Object.assign(m, { type, ...extra });
  return p;
}

describe("the switch", () => {
  it("off: the clients' routes do not exist and an invite is minted as before", async () => {
    const g = setup({ db });
    const city = await g.enrollCity();
    expect((await door(g, city)).status).toBe(404);
    expect((await door(g, city, { state: "open" })).status).toBe(404);
    expect((await chat(g, city, { to: phone(), whose: "office" })).status).toBe(404);
    expect((await g.call("POST", "/v1/invites", { token: city.token })).status).toBe(200);
  });

  it.each(["client", "Clients", " clients", "owners", "on", false, 0, true, null] as string[])("LINE_MODE %j is no mode: 503 everywhere but /healthz, nothing stored", async (lineMode) => {
    const g = setup({ db, config: { lineMode } });
    const r = await g.sayAs(person(), "hello");
    expect([r.res.status, r.res.body]).toEqual([503, { error: "not_configured" }]);
    for (const [method, path] of [["POST", "/v1/send"], ["GET", "/v1/inbox"], ["GET", "/v1/door"], ["GET", "/v1/admin/cities"], ["GET", "/v1/media/x"]] as const) {
      expect((await g.call(method, path)).status).toBe(503);
    }
    expect((await g.call("GET", "/healthz")).status).toBe(200);
    expect(await count("deliveries") + await count("marks") + await count("stats")).toBe(0);
    expect(g.graph.calls).toEqual([]);
  });

  it("the Worker takes it from the var LINE_MODE", async () => {
    const ask = (mode?: string) => worker.fetch(new Request("https://line.test/v1/door"), { ...env, DB: db, LINE_MODE: mode } as unknown as Env);
    expect((await ask()).status).toBe(404);
    expect((await ask("")).status).toBe(404);
    expect((await ask("clients")).status).toBe(401);
    expect((await ask("nonsense")).status).toBe(503);
    // LINE_MODE = false or 0 without quotes in wrangler.toml reaches the Worker as that value.
    expect((await ask(false as unknown as string)).status).toBe(503);
    expect((await ask(0 as unknown as string)).status).toBe(503);
  });

  it("no invite codes, and the gateway writes no line of its own, the door shut or open", async () => {
    const { g, box } = await newLine();
    expect((await g.call("POST", "/v1/invites", { token: box.token })).status).toBe(404);
    for (const said of ["hello", "123456"]) await g.sayAs(person(), said);
    await door(g, box, { state: "open" });
    g.clock.now += 1;
    for (const said of ["hello", "123456", "123 456"]) await g.sayAs(person(), said);
    expect(g.graph.calls).toEqual([]);
    expect(await count("unknown_senders") + await count("code_attempt_wamids")).toBe(0);
    expect((await g.inbox(box)).body.deliveries.map((d: any) => [d.kind, d.message.text.body]))
      .toEqual([["message", "hello"], ["message", "123456"], ["message", "123 456"]]);
  });

  it("a notice for another number is still dropped", async () => {
    const { g, box } = await openLine();
    await g.sayAs(person(), "hello", { pnid: "999999999999999" });
    expect(await g.stat("dropped_wrong_number")).toBe(1);
    expect((await g.inbox(box)).body.deliveries).toEqual([]);
  });
});

describe("the door", () => {
  it("is born closed", async () => {
    const { g, box } = await newLine();
    expect(await door(g, box)).toMatchObject({ status: 200, body: {
      state: "closed", opened_at: null, why: "never_opened", dropped: 0, answers_last_day: 0, figures: { lines: 3, day: 500 },
    } });
  });

  it("opens, stays open as it is when told again, closes, and opens afresh", async () => {
    const { g, box } = await newLine();
    expect((await door(g, box, { state: "open" })).body).toMatchObject({ state: "open", opened_at: T0, changed_at: T0, why: "owner" });
    g.clock.now += HOUR;
    expect((await door(g, box, { state: "open" })).body).toMatchObject({ state: "open", opened_at: T0, changed_at: T0 });
    expect((await door(g, box, { state: "closed" })).body).toMatchObject({ state: "closed", changed_at: T0 + HOUR, why: "owner" });
    g.clock.now += HOUR;
    expect((await door(g, box, { state: "closed" })).body).toMatchObject({ state: "closed", changed_at: T0 + HOUR });
    expect((await door(g, box, { state: "open" })).body).toMatchObject({ state: "open", opened_at: T0 + 2 * HOUR });
    expect((await door(g, box)).body).toMatchObject({ state: "open", opened_at: T0 + 2 * HOUR });
  });

  it("held: the box can neither open it nor turn it into a plain close", async () => {
    const { g, box, who } = await talking();
    await db.prepare("UPDATE door SET state = 'held', why = 'check'").run();
    expect(await door(g, box, { state: "open" })).toMatchObject({ status: 409, body: { error: "door_held" } });
    expect((await door(g, box, { state: "closed" })).body).toMatchObject({ state: "held", why: "check" });
    await g.sayAs(who, "still there?");
    expect((await door(g, box)).body).toMatchObject({ state: "held", dropped: 1 });
  });

  it("answers to the box that opened it first and to no other", async () => {
    const { g, box, who } = await talking();
    const other = await g.enrollCity();
    for (const r of [await door(g, other), await door(g, other, { state: "closed" }), await door(g, other, { day: null }),
      await chat(g, other, { to: who.user, whose: "office" })]) {
      expect([r.status, r.body.error]).toEqual([403, "other_box"]);
    }
    expect((await g.send(other, text(who.user))).status).toBe(403);
    expect((await g.window(other)).body.windows).toEqual([]);
    expect((await door(g, box)).body).toMatchObject({ state: "open", figures: { lines: 3, day: 500 } });
    expect((await door(g, { ...box, token: "wrong" })).status).toBe(401);
  });

  it("keeps the owner's figures, each changed alone", async () => {
    const { g, box } = await newLine();
    expect((await door(g, box, { day: null })).body.figures).toMatchObject({ lines: 3, day: null });
    expect((await door(g, box, { lines: 5 })).body.figures).toMatchObject({ lines: 5, day: null });
    expect((await door(g, box, { state: "open", day: 0 })).body).toMatchObject({ state: "open", figures: { lines: 5, day: 0 } });
    expect((await door(g, box)).body.figures).toMatchObject({ lines: 5, day: 0 });
  });

  it.each([[{}], [{ state: "held" }], [{ state: "ajar" }], [{ state: null }], [{ lines: 0 }], [{ lines: 100 }], [{ lines: null }], [{ lines: "3" }],
    [{ lines: 1.5 }], [{ day: -1 }], [{ day: 100_000 }], [{ day: "none" }], [{ state: "open", day: "x" }], [{ figures: { day: 5 } }]])(
    "refuses %j and changes nothing", async (body) => {
      const { g, box } = await newLine();
      expect(await door(g, box, body)).toMatchObject({ status: 400, body: { error: "bad_request" } });
      expect((await door(g, box)).body).toMatchObject({ state: "closed", opened_at: null, figures: { lines: 3, day: 500 } });
    });
});

describe("a line that comes in", () => {
  it("open: a stranger's first line goes to the one box as a message, and so does the next", async () => {
    const { g, box } = await openLine();
    const who = person();
    const one = await g.sayAs(who, "Do you have a table for two?", { name: "A Client" });
    g.clock.now += 5;
    const two = await g.sayAs(who, "At eight.");
    const { deliveries } = (await g.inbox(box)).body;
    expect(deliveries.map((d: any) => [d.kind, d.message.id, d.message.text.body, d.conversation_id, d.user_id, d.wa_id])).toEqual([
      ["message", one.wamid, "Do you have a table for two?", who.user, who.user, who.wa],
      ["message", two.wamid, "At eight.", who.user, who.user, who.wa],
    ]);
    expect(await lastLine(who)).toBe(T0 + 65);
  });

  it("a new person's first two lines both reach the box when Meta brings the second one first", async () => {
    const { g, box } = await openLine();
    const who = person();
    await g.sayAs(who, "Do you have a table?", { ts: T0 + 60 });
    await g.sayAs(who, "Hi!", { ts: T0 + 59 });
    expect((await g.inbox(box)).body.deliveries.map((d: any) => d.message.text.body)).toEqual(["Do you have a table?", "Hi!"]);
    expect(await lastLine(who)).toBe(T0 + 60);
    expect(await g.stat("unrouted_messages")).toBe(0);
  });

  it("the person's name is not kept beyond the delivery", async () => {
    const { g, box } = await openLine();
    const who = person();
    await g.sayAs({ ...who, username: "a.client" }, "hello", { name: "A Client" });
    await g.sayAs({ ...who, username: "a.client" }, "again", { name: "A Client" });
    const { deliveries } = (await g.inbox(box)).body;
    expect(deliveries[0]).toMatchObject({ profile_name: "A Client", username: "a.client" });
    expect(await db.prepare("SELECT profile_name, username FROM phones").first()).toEqual({ profile_name: null, username: null });
  });

  it("a person Meta shows without a number is taken by the user id", async () => {
    const { g, box } = await openLine();
    const who = { wa: null, user: bsuid() };
    await g.sayAs(who, "hello");
    expect((await g.inbox(box)).body.deliveries).toMatchObject([{ conversation_id: who.user, wa_id: null }]);
    expect((await g.send(box, text(who.user))).status).toBe(200);
  });

  it.each(["closed", "held"])("%s: counted, and no word of it is kept anywhere", async (state) => {
    const { g, box } = await newLine();
    await door(g, box, { state: "open" });
    await db.prepare("UPDATE door SET state = ?").bind(state).run();
    g.clock.now += 60;
    const who = person();
    const said = `secret-${uniq()}`;
    await g.sayAs(who, said, { name: `name-${said}` });
    await g.webhook(imageAs(who, `media-${said}`, { wamid: `wamid.IN${uniq()}`, ts: g.clock.now }));
    expect((await door(g, box)).body).toMatchObject({ state, dropped: 2 });
    expect((await g.inbox(box)).body.deliveries).toEqual([]);
    for (const t of [...TABLES, "door"]) {
      expect(JSON.stringify((await db.prepare(`SELECT * FROM ${t}`).all()).results)).not.toContain(said);
    }
    expect(await count("phones") + await count("deliveries") + await count("media")).toBe(0);
    expect(await g.stat("unrouted_messages")).toBe(0);
    expect(g.graph.calls).toEqual([]);
  });

  it("the count starts anew with each close", async () => {
    const { g, box } = await newLine();
    await g.sayAs(person(), "one");
    await door(g, box, { state: "open" });
    expect((await door(g, box)).body.dropped).toBe(1);
    g.clock.now += 1;
    await door(g, box, { state: "closed" });
    expect((await door(g, box)).body.dropped).toBe(0);
    await g.sayAs(person(), "two");
    await door(g, box, { state: "closed" });
    expect((await door(g, box)).body.dropped).toBe(1);
  });

  it("a line written at or before the opening is not taken, however late it comes", async () => {
    const { g, box } = await openLine();
    await g.sayAs(person(), "before", { ts: T0 - 1 });
    await g.sayAs(person(), "in that very second", { ts: T0 });
    await g.sayAs(person(), "after", { ts: T0 + 1 });
    expect((await g.inbox(box)).body.deliveries.map((d: any) => d.message.text.body)).toEqual(["after"]);
    expect((await door(g, box)).body.dropped).toBe(2);
    expect(await count("phones")).toBe(1);
  });

  it("a line with no time of Meta's is not taken: nobody can say it was written after the opening", async () => {
    const { g, box } = await openLine();
    const p = textAs(person(), "when?", { wamid: `wamid.IN${uniq()}`, ts: T0 });
    delete p.entry[0].changes[0].value.messages[0].timestamp;
    await g.webhook(p);
    expect((await g.inbox(box)).body.deliveries).toEqual([]);
    expect((await door(g, box)).body.dropped).toBe(1);
  });

  it("somebody known who writes while the door is shut is not taken either", async () => {
    const { g, box, who } = await talking();
    await door(g, box, { state: "closed" });
    g.clock.now += 10;
    await g.sayAs(who, "are you there?");
    expect((await g.inbox(box)).body.deliveries).toHaveLength(1);
    expect(await lastLine(who)).toBe(T0 + 60);
  });

  it("Meta's second copy is one row, and a copy that comes after the close is not counted", async () => {
    const { g, box } = await openLine();
    const who = person();
    const { wamid } = await g.sayAs(who, "hello");
    const ts = g.clock.now;
    await g.sayAs(who, "hello", { wamid, ts });
    await door(g, box, { state: "closed" });
    await g.sayAs(who, "hello", { wamid, ts });
    expect((await g.inbox(box)).body.deliveries).toHaveLength(1);
    expect((await door(g, box)).body.dropped).toBe(0);
  });

  const NOT_A_LINE: Array<[string, Record<string, unknown>]> = [
    ["reaction", { reaction: { message_id: "wamid.X", emoji: "👍" } }],
    ["edit", { edit: { original_message_id: "wamid.X", message: { type: "text", text: { body: "changed" } } } }],
    ["revoke", { revoke: { original_message_id: "wamid.X" } }],
    ["unsupported", { errors: [{ code: 131051 }] }],
    ["a_type_of_next_year", {}],
  ];
  it.each(NOT_A_LINE)("a stranger's %s takes nobody in and is counted", async (type, extra) => {
    const { g, box } = await openLine();
    const who = person();
    await g.webhook(typed(who, type, extra, g.clock.now));
    expect(await count("phones")).toBe(0);
    expect(await g.stat("unrouted_messages")).toBe(1);
    expect((await g.inbox(box)).body.deliveries).toEqual([]);
    expect((await door(g, box)).body.dropped).toBe(0);
  });
  it.each(NOT_A_LINE)("a known person's %s goes to the box and moves no clock", async (type, extra) => {
    const { g, box, who } = await talking();
    g.clock.now += 100;
    await g.webhook(typed(who, type, extra, g.clock.now));
    expect((await g.inbox(box)).body.deliveries).toMatchObject([{}, { kind: "message", message: { type } }]);
    expect(await lastLine(who)).toBe(T0 + 60);
  });

  it.each(["image", "audio", "video", "document", "sticker", "location", "contacts", "interactive", "button", "order"])(
    "a stranger's first line can be a %s", async (type) => {
      const { g, box } = await openLine();
      const who = person();
      await g.webhook(typed(who, type, {}, g.clock.now));
      expect((await g.inbox(box)).body.deliveries).toMatchObject([{ kind: "message", message: { type } }]);
      expect(await lastLine(who)).toBe(T0 + 60);
    });

  describe("a message Meta passes on without its text (error 131060)", () => {
    const LOST = { errors: [{ code: 131060, title: "This message is unavailable" }] };

    it("a stranger's is their first line: they are known, the box gets it as it is, and it can be answered three times", async () => {
      const { g, box } = await openLine();
      const who = person();
      await g.webhook(typed(who, "unsupported", LOST, g.clock.now));
      expect((await g.inbox(box)).body.deliveries).toMatchObject([{ kind: "message", conversation_id: who.user, message: { type: "unsupported", errors: [{ code: 131060 }] } }]);
      expect((await g.window(box)).body.windows).toMatchObject([{ user_id: who.user, last_inbound_at: T0 + 60, refused: null }]);
      expect(await g.stat("unrouted_messages")).toBe(0);
      for (const code of [200, 200, 200, 422]) expect((await g.send(box, text(who.user))).status).toBe(code);
    });

    it("Meta's refusal of an answer to it is passed on, and the next line can be answered", async () => {
      const { g, box } = await openLine();
      const who = person();
      await g.webhook(typed(who, "unsupported", LOST, g.clock.now));
      g.graph.failNext({ status: 400, body: { error: { code: 131047 } } });
      expect(await g.send(box, text(who.user))).toMatchObject({ status: 422, body: { error: "window_closed" } });
      await g.sayAs(who, "Do you have a table?");
      expect((await g.send(box, text(who.user))).status).toBe(200);
    });

    // Meta sends the same notice when a device it does not support RECEIVES a message of the business.
    it("a known person's gives no new answers and no new hours: it may come of our own answer", async () => {
      const { g, box, who } = await talking();
      for (let i = 0; i < 3; i++) await g.send(box, text(who.user));
      g.clock.now += 5;
      await g.webhook(typed(who, "unsupported", LOST, g.clock.now));
      expect((await g.send(box, text(who.user))).body.error).toBe("lines_spent");
      expect(await lastLine(who)).toBe(T0 + 60);
      expect((await g.inbox(box)).body.deliveries).toHaveLength(2);
    });

    it("a second one of the same person moves nothing either", async () => {
      const { g, box } = await openLine();
      const who = person();
      await g.webhook(typed(who, "unsupported", LOST, g.clock.now));
      g.clock.now += 5;
      await g.webhook(typed(who, "unsupported", LOST, g.clock.now));
      expect(await lastLine(who)).toBe(T0 + 60);
      expect((await g.inbox(box)).body.deliveries).toHaveLength(2);
    });

    // Meta does not say whether the full message comes later under the same id.
    it.each(["a stranger's", "a known person's"])("the full message under the same id still reaches the box and is a line: %s", async (whose) => {
      const { g, box } = await openLine();
      const who = person();
      if (whose === "a known person's") await g.sayAs(who, "hello");
      const wamid = `wamid.IN${uniq()}`;
      const notice = typed(who, "unsupported", LOST, g.clock.now);
      notice.entry[0].changes[0].value.messages[0].id = wamid;
      await g.webhook(notice);
      await g.webhook(notice);
      const before = (await g.inbox(box)).body.deliveries;
      expect(before.filter((d: any) => d.message.id === wamid)).toHaveLength(1);
      await g.ack(box, before.map((d: any) => d.id));
      g.clock.now += 5;
      await g.sayAs(who, "Do you have a table?", { wamid });
      await g.sayAs(who, "Do you have a table?", { wamid });
      expect((await g.inbox(box)).body.deliveries.map((d: any) => [d.kind, d.message.text?.body])).toEqual([["message", "Do you have a table?"]]);
      expect(await lastLine(who)).toBe(T0 + 65);
      const r = await g.send(box, text(who.user, { context: { message_id: wamid } }));
      expect([r.status, r.headers.get("x-gc-quoted")]).toEqual([200, "true"]);
    });

    it("a stranger's to a shut door is counted and takes nobody in", async () => {
      const { g, box } = await newLine();
      await g.webhook(typed(person(), "unsupported", LOST, g.clock.now));
      expect((await door(g, box)).body.dropped).toBe(1);
      expect(await count("phones") + await count("deliveries")).toBe(0);
    });

    it("in a chat the office has it changes nothing", async () => {
      const { g, box } = await openLine();
      const who = person();
      await chat(g, box, { to: who.user, whose: "office" });
      await g.webhook(typed(who, "unsupported", LOST, g.clock.now));
      expect((await g.send(box, text(who.user))).body.error).toBe("office_chat");
    });
  });

  it("a box with 5,000 waiting makes Meta try again later, for a stranger's line too", async () => {
    const { g, box } = await openLine();
    await db.prepare(`WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < 5000)
      INSERT INTO deliveries (city_id, received_at, kind, wamid, body) SELECT ?1, ?2, 'message', 'wamid.FULL' || i, '{}' FROM n`).bind(box.id, T0).run();
    expect((await g.sayAs(person(), "hello")).res).toMatchObject({ status: 503, body: { error: "pending_cap" } });
  });

  it("somebody who changes the number stays the same person", async () => {
    const { g, box, who } = await talking();
    const next = person();
    await g.webhook(changeAs("user_changed_number", { from: who.wa, previousUser: who.user, newUser: next.user, newWa: next.wa },
      { wamid: `wamid.IN${uniq()}`, ts: g.clock.now }));
    g.clock.now += 1;
    await g.sayAs(next, "me again");
    expect(await count("phones")).toBe(1);
    expect((await g.inbox(box)).body.deliveries.map((d: any) => d.conversation_id)).toEqual([who.user, who.user, who.user]);
    expect((await g.send(box, text(who.user))).status).toBe(200);
    expect(g.graph.sends()[0]!.body).toMatchObject({ recipient: next.user });
  });

  it("a number change that Meta told before the first line is followed when that line comes", async () => {
    const { g, box } = await openLine();
    const [who, next] = [person(), person()];
    await g.webhook(changeAs("user_changed_number", { from: who.wa, previousUser: who.user, newUser: next.user, newWa: next.wa },
      { wamid: `wamid.IN${uniq()}`, ts: g.clock.now }));
    await g.sayAs(who, "written before I changed it", { ts: g.clock.now - 5 });
    expect((await g.inbox(box)).body.deliveries).toMatchObject([{ kind: "message", conversation_id: who.user }]);
    expect((await g.send(box, text(who.user))).status).toBe(200);
    expect(g.graph.sends()[0]!.body).toMatchObject({ recipient: next.user });
  });

  it("somebody we unbound is taken again by what they write after it, and not by a late copy from before it", async () => {
    const { g, box, who } = await talking();
    await g.unbind(who.user);
    await g.sayAs(who, "written before", { ts: g.clock.now });
    expect(await count("phones")).toBe(0);
    g.clock.now += 1;
    await g.sayAs(who, "hello again");
    expect((await g.inbox(box)).body.deliveries.map((d: any) => d.message.text.body)).toEqual(["Good morning, are you open today?", "hello again"]);
  });

  it("the daily cleaning leaves the door, the people and the marks", async () => {
    const { g, box, who } = await talking();
    await chat(g, box, { to: who.user, whose: "office" });
    await door(g, box, { day: 7 });
    g.clock.now += 60 * DAY;
    await g.gateway.maintain();
    expect((await door(g, box)).body).toMatchObject({ state: "open", opened_at: T0, figures: { lines: 3, day: 7 } });
    expect([await count("phones"), await count("chats WHERE whose = 'office'")]).toEqual([1, 1]);
  });
});

describe("a send", () => {
  it("goes to a person who wrote after the opening, and its status comes back", async () => {
    const { g, box, who } = await talking();
    const r = await g.send(box, text(who.user));
    expect(r.status).toBe(200);
    expect(g.graph.sends()).toHaveLength(1);
    expect(g.graph.sends()[0]!.body).toMatchObject({ recipient: who.user, type: "text", text: { body: "Yes, until six." } });
    await g.webhook(statusAs(r.body.message_id, "delivered", who, g.clock.now));
    expect((await g.inbox(box)).body.deliveries).toMatchObject([{ kind: "message" }, { kind: "status", conversation_id: who.user }]);
    expect((await door(g, box)).body.answers_last_day).toBe(1);
  });

  /**
   * Each refusal as a row: what stands in the way, the status, the code, what the words must say, and
   * what takes it away. The same send under the same key goes out after that: nothing else stood in
   * the way, and a refused send spent no key and no place.
   */
  type Talk = Awaited<ReturnType<typeof talking>>;
  const ROWS: Array<[string, (t: Talk) => Promise<unknown>, number, string, RegExp, Record<string, unknown>, ((t: Talk) => Promise<unknown>) | null]> = [
    ["the door was closed", ({ g, box }) => door(g, box, { state: "closed" }), 422, "door_closed", /door is closed/, { state: "closed" }, null],
    ["the door is held", () => db.prepare("UPDATE door SET state = 'held'").run(), 422, "door_closed", /door is closed/, { state: "held" },
      () => db.prepare("UPDATE door SET state = 'open'").run()],
    ["the door was opened anew after their line", async ({ g, box }) => {
      await door(g, box, { state: "closed" });
      await door(g, box, { state: "open" });
      g.clock.now += 5;
    }, 422, "no_line", /not written since the door was opened/, {}, ({ g, who }) => g.sayAs(who, "hello again")],
    ["the office has the chat", ({ g, box, who }) => chat(g, box, { to: who.user, whose: "office" }), 422, "office_chat", /^The office answered here; nothing sent\./, {},
      ({ g, box, who }) => { g.clock.now += 1; return chat(g, box, { to: who.user, whose: "assistant" }); }],
    ["a day less two minutes went by", async ({ g }) => { g.clock.now = T0 + 60 + DAY - 120; }, 422, "window_closed", /more than 24 hours old/, {},
      ({ g, who }) => g.sayAs(who, "hello again")],
    ["three lines of ours stand after theirs", async ({ g, box, who }) => { for (let i = 0; i < 3; i++) await g.send(box, text(who.user)); },
      422, "lines_spent", /^3 of your lines stand/, { figure: 3 }, ({ g, who }) => { g.clock.now += 1; return g.sayAs(who, "thank you"); }],
    ["the day's answers are gone", async ({ g, box, who }) => { await door(g, box, { day: 1 }); await g.send(box, text(who.user)); },
      422, "day_spent", /its 1 answers of the last 24 hours/, { figure: 1, free_at: T0 + 61 + DAY }, ({ g, box }) => door(g, box, { day: 2 })],
  ];
  it.each(ROWS)("is refused when %s", async (_name, arrange, status, code, words, extra, lift) => {
    const t = await talking();
    await arrange(t);
    const calls = t.g.graph.calls.length;
    const rows = await count("sends");
    const body = text(t.who.user);
    const r = await t.g.send(t.box, body);
    expect(r).toMatchObject({ status, body: { error: code, ...extra } });
    expect(r.body.words).toMatch(words);
    expect(r.body.words).toMatch(/nothing sent|Nothing was sent/);
    expect(t.g.graph.calls).toHaveLength(calls);
    expect(await count("sends")).toBe(rows);
    if (!lift) return;
    await lift(t);
    expect((await t.g.send(t.box, body)).status).toBe(200);
  });

  it("is refused to somebody who never wrote, wrote before the opening, or wrote to a shut door", async () => {
    const { g, box } = await newLine();
    const [shut, early, never] = [person(), person(), person()];
    await g.sayAs(shut, "hello");
    await door(g, box, { state: "open" });
    g.clock.now += 60;
    await g.sayAs(early, "hello", { ts: T0 - 5 });
    for (const to of [shut.user, shut.wa!, early.user, early.wa!, never.user, never.wa!]) {
      const r = await g.send(box, text(to));
      expect(r).toMatchObject({ status: 403, body: { error: "not_bound" } });
      expect(r.body.words).toMatch(/Nobody by that name has written/);
    }
    expect(g.graph.calls).toEqual([]);
  });

  it("no template goes out, inside the 24 hours or after them", async () => {
    const { g, box, who } = await talking();
    for (const later of [0, 2 * DAY]) {
      g.clock.now += later;
      const r = await g.send(box, { to: who.user, idempotency_key: uniq(), type: "template", template: { name: "city_update", language: "en", params: ["x"] } });
      expect(r).toMatchObject({ status: 422, body: { error: "no_template", words: expect.stringMatching(/No template/) } });
    }
    expect(g.graph.calls).toEqual([]);
  });

  it("the last second of the 24 hours still sends", async () => {
    const { g, box, who } = await talking();
    g.clock.now = T0 + 60 + DAY - 121;
    expect((await g.send(box, text(who.user))).status).toBe(200);
  });

  it("a reaction of ours counts as a line, one Meta refused does not, one of unknown end does", async () => {
    const { g, box, who } = await talking();
    const { wamid } = await g.sayAs(who, "and tomorrow?");
    g.clock.now += 1;
    expect((await g.send(box, { to: who.user, idempotency_key: uniq(), type: "reaction", reaction: { message_id: wamid, emoji: "👍" } })).status).toBe(200);
    g.graph.failNext({ status: 400, body: { error: { code: 100 } } });
    expect((await g.send(box, text(who.user))).body.error).toBe("meta_error");
    g.graph.failNext("network");
    expect((await g.send(box, text(who.user))).body.error).toBe("outcome_unknown");
    expect((await g.send(box, text(who.user))).status).toBe(200);
    expect((await g.send(box, text(who.user))).body.error).toBe("lines_spent");
    expect((await door(g, box)).body.answers_last_day).toBe(3);
  });

  it("a person's reaction gives neither new lines nor new hours", async () => {
    const { g, box, who } = await talking();
    for (let i = 0; i < 3; i++) await g.send(box, text(who.user));
    g.clock.now += 5;
    await g.webhook(typed(who, "reaction", { reaction: { message_id: "wamid.X", emoji: "👍" } }, g.clock.now));
    expect((await g.send(box, text(who.user))).body.error).toBe("lines_spent");
    g.clock.now += DAY - 200;
    await g.webhook(typed(who, "reaction", { reaction: { message_id: "wamid.X", emoji: "👍" } }, g.clock.now));
    g.clock.now += 200;
    expect((await g.send(box, text(who.user))).body.error).toBe("window_closed");
  });

  it("the lines of one person are not the lines of another, and the owner's figure holds", async () => {
    const { g, box, who } = await talking();
    const next = person();
    await g.sayAs(next, "hello");
    await door(g, box, { lines: 1 });
    expect((await g.send(box, text(who.user))).status).toBe(200);
    expect((await g.send(box, text(who.user))).body).toMatchObject({ error: "lines_spent", figure: 1 });
    expect((await g.send(box, text(next.user))).status).toBe(200);
  });

  it("the day's answers are the last 24 hours over all people, and null is no limit", async () => {
    const { g, box, who } = await talking();
    await door(g, box, { day: 2, lines: 99 });
    const next = person();
    await g.sayAs(next, "hello");
    expect((await g.send(box, text(who.user))).status).toBe(200);
    g.clock.now += HOUR;
    expect((await g.send(box, text(next.user))).status).toBe(200);
    expect((await g.send(box, text(next.user))).body).toMatchObject({ error: "day_spent", figure: 2, free_at: T0 + 61 + DAY });
    g.clock.now = T0 + 61 + DAY - 1;
    await g.sayAs(who, "hello again");
    expect((await g.send(box, text(who.user))).body.error).toBe("day_spent");
    g.clock.now += 1;
    expect((await g.send(box, text(who.user))).status).toBe(200);
    expect((await g.send(box, text(who.user))).body.error).toBe("day_spent");
    await door(g, box, { day: null });
    expect((await g.send(box, text(who.user))).status).toBe(200);
    expect((await door(g, box, { day: 0 })).status).toBe(200);
    expect((await g.send(box, text(who.user))).body).toMatchObject({ error: "day_spent", figure: 0, free_at: null });
  });

  it("what happens between the check and the claim still holds it back", async () => {
    for (const [between, code] of [
      [() => db.prepare("UPDATE door SET state = 'closed'").run(), "door_closed"],
      [() => db.prepare("INSERT INTO chats (id, whose, since) SELECT user_id, 'office', ?1 FROM phones").bind(T0 + 61).run(), "office_chat"],
      [() => db.prepare("UPDATE door SET day = 0").run(), "day_spent"],
    ] as const) {
      await db.batch([db.prepare("DELETE FROM door"), db.prepare("INSERT INTO door (one) VALUES (1)"), db.prepare("DELETE FROM chats")]);
      const { g, box, who } = await talking(beforeClaim(between));
      expect((await g.send(box, text(who.user))).body.error).toBe(code);
      expect(g.graph.calls).toEqual([]);
    }
    expect(await count("sends")).toBe(0);
  });

  it("a send that their next line overtakes counts after that line", async () => {
    let overtaken = async () => {};
    const { g, box, who } = await talking(beforeClaim(() => overtaken()));
    overtaken = async () => {
      g.clock.now += 1;
      await g.sayAs(who, "and one thing more");
    };
    const codes = [];
    for (let i = 0; i < 4; i++) codes.push((await g.send(box, text(who.user))).status);
    expect(codes).toEqual([200, 200, 200, 422]);
  });

  it("a send that their next line overtakes and Meta refuses leaves its key free", async () => {
    let overtaken = async () => {};
    const { g, box, who } = await talking(beforeClaim(() => overtaken()));
    overtaken = async () => {
      g.clock.now += 1;
      await g.sayAs(who, "and one thing more");
    };
    g.graph.failNext({ status: 400, body: { error: { code: 100 } } });
    const body = text(who.user);
    expect((await g.send(box, body)).body.error).toBe("meta_error");
    expect(await count("sends")).toBe(0);
    expect((await g.send(box, body)).status).toBe(200);
  });

  it("a quote Meta refuses is not sent again plain when the office took the chat meanwhile", async () => {
    const { g, box, who } = await talking();
    const { wamid } = await g.sayAs(who, "and tomorrow?");
    const real = g.deps.fetch;
    g.deps.fetch = async (...a) => {
      await chat(g, box, { to: who.user, whose: "office" });
      return real(...a);
    };
    g.graph.failNext({ status: 400, body: { error: { code: 100 } } });
    const body = text(who.user, { context: { message_id: wamid } });
    expect((await g.send(box, body)).body.error).toBe("meta_error");
    expect(g.graph.sends()).toHaveLength(1);
    expect((await g.send(box, body)).body.error).toBe("office_chat");
    expect(await count("sends")).toBe(0);
  });

  it("a quote Meta refuses still goes out plain when nothing changed, the last place taken by it alone", async () => {
    const { g, box, who } = await talking();
    const { wamid } = await g.sayAs(who, "and tomorrow?");
    await door(g, box, { lines: 1, day: 1 });
    g.graph.failNext({ status: 400, body: { error: { code: 100 } } });
    expect((await g.send(box, text(who.user, { context: { message_id: wamid } }))).status).toBe(200);
    expect(g.graph.sends()).toHaveLength(2);
  });

  it("sends in the very second of their line count after it", async () => {
    const { g, box, who } = await talking();
    g.clock.now = T0 + 60;
    for (let i = 0; i < 3; i++) expect((await g.send(box, text(who.user))).status).toBe(200);
    expect((await g.send(box, text(who.user))).body.error).toBe("lines_spent");
  });

  it("an open door with no time of its opening lets nobody in and nothing out", async () => {
    const { g, box, who } = await talking();
    await db.prepare("UPDATE door SET opened_at = NULL").run();
    expect((await g.send(box, text(who.user))).body.error).toBe("no_line");
    await g.sayAs(person(), "hello");
    expect(await count("phones")).toBe(1);
  });

  it("two at the same moment do not both take the last place", async () => {
    const { g, box, who } = await talking();
    await door(g, box, { day: 1 });
    const both = await Promise.all([g.send(box, text(who.user)), g.send(box, text(who.user))]);
    expect(both.map((r) => r.status).sort()).toEqual([200, 422]);
    expect(g.graph.sends()).toHaveLength(1);
  });

  it("a repeated key gets its first answer when the door is shut, with no second call", async () => {
    const { g, box, who } = await talking();
    const body = text(who.user);
    const first = await g.send(box, body);
    await door(g, box, { state: "closed" });
    expect(await g.send(box, body)).toMatchObject({ status: 200, body: first.body });
    expect(g.graph.sends()).toHaveLength(1);
  });
});

describe("whose chat it is", () => {
  it("the office's by user id, by number, and by a number that has not written yet", async () => {
    const { g, box, who } = await talking();
    expect(await chat(g, box, { to: who.wa, whose: "office" })).toMatchObject({ status: 200, body: { whose: "office", since: g.clock.now } });
    expect((await g.send(box, text(who.user))).body.error).toBe("office_chat");
    const later = person();
    expect((await chat(g, box, { to: `+${later.wa}`, whose: "office" })).status).toBe(200);
    g.clock.now += 5;
    await g.sayAs(later, "hello");
    expect((await g.send(box, text(later.user))).body.error).toBe("office_chat");
    g.clock.now += 5;
    expect((await chat(g, box, { to: later.user, whose: "assistant" })).body).toEqual({ whose: "assistant", since: g.clock.now });
    expect((await g.send(box, text(later.user))).status).toBe(200);
  });

  it.each([
    ["office, then given back", [["office", 10], ["assistant", 20]], "assistant"],
    ["given back, and the older line of the office comes after it", [["assistant", 20], ["office", 10]], "assistant"],
    ["given back as of a minute before the office's last line", [["office", 20], ["assistant", 10]], "office"],
    ["both in the same second", [["office", 20], ["assistant", 20]], "office"],
    ["both in the same second, the other way round", [["assistant", 20], ["office", 20]], "office"],
  ] as Array<[string, Array<[string, number]>, string]>)("the newest mark wins: %s", async (_name, marks, stands) => {
    const { g, box, who } = await talking();
    g.clock.now += 100;
    let last;
    // One mark names the person by number, the next by user id: they are one chat.
    for (const [i, [whose, at]] of marks.entries()) {
      last = await chat(g, box, { to: i ? who.user : who.wa, whose, since: T0 + 60 + at });
      expect(last.status).toBe(200);
    }
    expect(last!.body).toEqual({ whose: stands, since: T0 + 80 });
    expect((await g.send(box, text(who.user))).status).toBe(stands === "office" ? 422 : 200);
  });

  it("a mark made under a number before the person wrote and one under the user id are weighed together", async () => {
    const { g, box } = await openLine();
    const who = person();
    await chat(g, box, { to: who.wa, whose: "office", since: T0 + 50 });
    await chat(g, box, { to: who.user, whose: "assistant", since: T0 + 40 });
    await g.sayAs(who, "hello");
    expect((await g.send(box, text(who.user))).body.error).toBe("office_chat");
    expect((await chat(g, box, { to: who.user, whose: "assistant", since: T0 + 50 })).body).toEqual({ whose: "office", since: T0 + 50 });
    expect((await g.send(box, text(who.user))).body.error).toBe("office_chat");
    await chat(g, box, { to: who.user, whose: "assistant", since: T0 + 51 });
    expect((await g.send(box, text(who.user))).status).toBe(200);
  });

  it.each(["their user id", "their old number", "their new user id, before Meta told of the change"])(
    "stays the office's when the person changes the number, marked under %s", async (under) => {
      const { g, box, who } = await talking();
      const next = person();
      await chat(g, box, { to: under === "their user id" ? who.user : under === "their old number" ? who.wa : next.user, whose: "office" });
      await g.webhook(changeAs("user_changed_number", { from: who.wa, previousUser: who.user, newUser: next.user, newWa: next.wa },
        { wamid: "wamid.IN" + uniq(), ts: g.clock.now }));
      g.clock.now += 1;
      await g.sayAs(next, "me again");
      expect(await count("phones")).toBe(1);
      expect((await g.send(box, text(next.user))).body.error).toBe("office_chat");
    });

  /** Meta's notice that `who` goes by the ids of `next` from now on. */
  const moves = (g: Gateway, who: Person, next: Person, ts = g.clock.now) =>
    g.webhook(changeAs("user_changed_number", { from: who.wa, previousUser: who.user, newUser: next.user, newWa: next.wa }, { wamid: `wamid.IN${uniq()}`, ts }));

  describe.each(["number", "user id"])("marked under a %s that nobody was known by yet", (under) => {
    const mark = (g: Gateway, box: City, who: Person) => chat(g, box, { to: under === "number" ? who.wa : who.user, whose: "office" });

    it("stays the office's when they write and then change the number", async () => {
      const { g, box } = await openLine();
      const [who, next] = [person(), person()];
      await mark(g, box, who);
      await g.sayAs(who, "hello");
      g.clock.now += 1;
      await moves(g, who, next);
      expect((await g.send(box, text(who.user))).body.error).toBe("office_chat");
      await g.sayAs(next, "me again");
      expect((await g.send(box, text(next.user))).body.error).toBe("office_chat");
    });

    it.each([0, 9 * DAY])("stays the office's when they change the number first and write %i seconds later", async (later) => {
      const { g, box } = await openLine();
      const [who, next] = [person(), person()];
      await mark(g, box, who);
      await moves(g, who, next);
      g.clock.now += later + 1;
      await g.gateway.maintain();
      await g.sayAs(next, "hello");
      expect((await g.send(box, text(next.user))).body.error).toBe("office_chat");
    });
  });

  it("stays the office's when the first line under the new id comes before Meta's notice", async () => {
    const { g, box, who } = await talking();
    const next = person();
    await chat(g, box, { to: who.user, whose: "office" });
    await g.sayAs(next, "me again");
    await moves(g, who, next, g.clock.now - 1);
    expect((await g.send(box, text(next.user))).body.error).toBe("office_chat");
  });

  /** The same notice as Meta sends it when the old user id is unavailable: it names the old number alone. */
  const movesUnnamed = (g: Gateway, who: Person, next: Person, ts = g.clock.now) => {
    const p = changeAs("user_changed_number", { from: who.wa, previousUser: who.user, newUser: next.user, newWa: next.wa }, { wamid: `wamid.IN${uniq()}`, ts });
    delete p.entry[0].changes[0].value.messages[0].system.previous_user_id;
    return g.webhook(p);
  };

  it.each(["who is known", "who wrote only while the door was shut", "who has never written"])("stays the office's when the notice names no old user id: somebody %s", async (kind) => {
    const { g, box } = await newLine();
    const [who, next] = [person(), person()];
    if (kind === "who wrote only while the door was shut") await g.sayAs(who, "hello");
    await door(g, box, { state: "open" });
    g.clock.now += 1;
    if (kind === "who is known") await g.sayAs(who, "hello");
    await chat(g, box, { to: kind === "who has never written" ? who.wa : who.user, whose: "office" });
    await movesUnnamed(g, who, next);
    g.clock.now += 1;
    await g.sayAs(next, "me again");
    expect((await g.send(box, text(next.user))).body.error).toBe("office_chat");
  });

  it.each([["553187654321", "5531987654321"], ["5531987654321", "553187654321"]])(
    "stays the office's when the notice names no old user id and spells the old number the other way: %s, then %s", async (wa, spelled) => {
      const { g, box } = await openLine();
      const [who, next] = [{ wa, user: bsuid() }, person()];
      await g.sayAs(who, "hello");
      await chat(g, box, { to: who.user, whose: "office" });
      await movesUnnamed(g, { ...who, wa: spelled }, next);
      g.clock.now += 1;
      await g.sayAs(next, "me again");
      expect((await g.send(box, text(next.user))).body.error).toBe("office_chat");
    });

  it.each([["553187654321", "5531987654321"], ["5531987654321", "553187654321"]])(
    "their stop goes along with such a notice too, and the old number is its next holder's in both spellings: %s, then %s", async (wa, spelled) => {
      const { g, box } = await openLine();
      const [who, next, heir] = [{ wa, user: bsuid() }, person(), { wa: spelled, user: bsuid() }];
      await g.sayAs(who, "stop");
      g.clock.now += 1;
      await movesUnnamed(g, { ...who, wa: spelled }, next);
      g.clock.now += 1;
      await g.sayAs(next, "me again");
      expect((await g.send(box, text(next.user))).body.error).toBe("stopped");
      await g.sayAs(heir, "hello");
      await chat(g, box, { to: wa, whose: "office" });
      const { windows } = (await g.window(box)).body;
      expect(windows.find((w: any) => w.user_id === heir.user).whose).toBe("office");
    });

  it.each(["known", "seen at the shut door alone", "known, whose line under the new id came first"])("a word on a number is not for who had it before Meta replaced their id: somebody %s", async (kind) => {
    const { g, box } = await newLine();
    const [who, next] = [person(), { wa: null, user: bsuid() }];
    const heir = { wa: who.wa, user: bsuid() };
    if (kind.startsWith("known")) await door(g, box, { state: "open" });
    g.clock.now += 1;
    await g.sayAs(who, "hello");
    if (kind.endsWith("first")) await g.sayAs(next, "me again");
    await g.webhook(changeAs("user_changed_user_id", { previousUser: who.user, newUser: next.user }, { wamid: `wamid.IN${uniq()}`, ts: g.clock.now }));
    await door(g, box, { state: "open" });
    g.clock.now += 1;
    await chat(g, box, { to: who.wa, whose: "office" });
    for (const p of [next, heir]) await g.sayAs(p, "hello");
    const answers = async () => [(await g.send(box, text(next.user))).body.error ?? "sent", (await g.send(box, text(heir.user))).body.error ?? "sent"];
    expect(await answers()).toEqual(["sent", "office_chat"]);
    // Nor does the word that gives the number's chat back end a keep of theirs.
    await chat(g, box, { to: next.user, whose: "office", keep: true });
    g.clock.now += 1;
    await chat(g, box, { to: who.wa, whose: "assistant" });
    expect(await answers()).toEqual(["office_chat", "sent"]);
  });

  it.each([["553187654321", "5531987654321"], ["5531987654321", "553187654321"]])(
    "nor does somebody who had the number before them, in its other spelling, keep their stop from going along: %s, then %s", async (first, wa) => {
      const { g, box } = await openLine();
      const [who, next] = [{ wa, user: bsuid() }, person()];
      await g.sayAs({ wa: first, user: bsuid() }, "hello");
      g.clock.now += 1;
      await g.sayAs(who, "stop");
      g.clock.now += 1;
      await movesUnnamed(g, who, next);
      g.clock.now += 1;
      await g.sayAs(next, "me again");
      expect((await g.send(box, text(next.user))).body.error).toBe("stopped");
    });

  it("a line from before Meta replaced their id, delivered after that notice, does not make the number theirs again", async () => {
    const { g, box } = await openLine();
    const [who, next] = [person(), { wa: null, user: bsuid() }];
    const heir = { wa: who.wa, user: bsuid() };
    const wrote = g.clock.now;
    g.clock.now += 10;
    await g.webhook(changeAs("user_changed_user_id", { previousUser: who.user, newUser: next.user }, { wamid: `wamid.IN${uniq()}`, ts: g.clock.now }));
    await g.webhook(textAs(who, "hello", { wamid: `wamid.IN${uniq()}`, ts: wrote }));
    g.clock.now += 1;
    await g.sayAs(next, "me again");
    await chat(g, box, { to: who.wa, whose: "office" });
    await g.sayAs(heir, "hello, this number is mine now");
    expect([(await g.send(box, text(next.user))).status, (await g.send(box, text(heir.user))).body.error]).toEqual([200, "office_chat"]);
  });

  it("a notice that names the id they have already takes no number from them", async () => {
    const { g, box, who } = await talking();
    await g.webhook(changeAs("user_changed_user_id", { previousUser: who.user, newUser: who.user }, { wamid: `wamid.IN${uniq()}`, ts: g.clock.now }));
    await chat(g, box, { to: who.wa, whose: "office" });
    expect((await g.send(box, text(who.user))).body.error).toBe("office_chat");
  });

  it("a late notice without the old user id takes no mark from the number's next holder", async () => {
    const { g, box, who } = await talking();
    const next = person();
    const changed = g.clock.now;
    const heir = { wa: who.wa, user: bsuid() };
    g.clock.now += 1;
    await g.sayAs(heir, "hello");
    await chat(g, box, { to: heir.wa, whose: "office" });
    await movesUnnamed(g, who, next, changed);
    await g.sayAs(next, "me again");
    expect((await g.send(box, text(heir.user))).body.error).toBe("office_chat");
    expect((await g.send(box, text(next.user))).status).toBe(200);
  });

  it("made under a number, stays with who wrote from it when somebody else writes from that number and no notice came", async () => {
    const { g, box } = await openLine();
    const who = person();
    await chat(g, box, { to: who.wa, whose: "office" });
    await g.sayAs(who, "hello");
    g.clock.now += 1;
    await g.sayAs({ wa: who.wa, user: bsuid() }, "I have this number now");
    expect((await g.send(box, text(who.user))).body.error).toBe("office_chat");
  });

  it("goes along at a second change of number too, the first line under the third id before its notice", async () => {
    const { g, box, who } = await talking();
    const [second, third] = [person(), person()];
    await moves(g, who, second);
    await chat(g, box, { to: who.user, whose: "office" });
    g.clock.now += 1;
    await g.sayAs(third, "me again");
    await moves(g, second, third, g.clock.now - 1);
    expect((await g.send(box, text(third.user))).body.error).toBe("office_chat");
  });

  it("made under the number of somebody who wrote only while the door was shut, goes along with a notice that names no number", async () => {
    const { g, box } = await newLine();
    const [who, next] = [person(), person()];
    await g.sayAs(who, "hello");
    await door(g, box, { state: "open" });
    g.clock.now += 1;
    await chat(g, box, { to: who.wa, whose: "office" });
    await g.webhook(changeAs("user_changed_user_id", { previousUser: who.user, newUser: next.user }, { wamid: `wamid.IN${uniq()}`, ts: g.clock.now }));
    g.clock.now += 1;
    await g.sayAs({ wa: null, user: next.user }, "me again");
    expect((await g.send(box, text(next.user))).body.error).toBe("office_chat");
  });

  it("a late notice does not give the chat back by a mark meant for the number's next holder", async () => {
    const { g, box } = await newLine();
    const [who, next] = [person(), person()];
    const changed = g.clock.now;
    g.clock.now += 1;
    await g.sayAs({ wa: who.wa, user: bsuid() }, "I have this number now");
    await door(g, box, { state: "open" });
    g.clock.now += 1;
    await chat(g, box, { to: who.user, whose: "office" });
    g.clock.now += 1;
    await chat(g, box, { to: who.wa, whose: "assistant" });
    await moves(g, who, next, changed);
    await g.sayAs(next, "hello");
    expect((await g.send(box, text(next.user))).body.error).toBe("office_chat");
  });

  it.each([["5531987654321", "553187654321"], ["553187654321", "5531987654321"]])("the office's stands at the same second, marked as %s, and the assistant's as %s", async (office, assistant) => {
    const { g, box } = await openLine();
    const who = { wa: "5531987654321", user: bsuid() };
    await chat(g, box, { to: office, whose: "office" });
    expect((await chat(g, box, { to: assistant, whose: "assistant" })).body.whose).toBe("office");
    await g.sayAs(who, "hello");
    expect((await g.send(box, text(who.user))).body.error).toBe("office_chat");
  });

  it("answers the mark that stands, for an old id and for a number's other spelling too", async () => {
    const { g, box } = await openLine();
    const [who, next] = [person(), person()];
    await moves(g, who, next);
    expect((await chat(g, box, { to: who.user, whose: "office" })).body).toEqual({ whose: "office", since: g.clock.now });
    g.clock.now += 1;
    expect((await chat(g, box, { to: who.user, whose: "assistant" })).body).toEqual({ whose: "assistant", since: g.clock.now });
    await chat(g, box, { to: "5531987654321", whose: "office" });
    expect((await chat(g, box, { to: "553187654321", whose: "assistant", since: g.clock.now - 1 })).body).toEqual({ whose: "office", since: g.clock.now });
  });

  it("where two people hold the two spellings of one number, a mark goes to the one it names", async () => {
    const { g, box } = await openLine();
    const [a, b] = [{ wa: "553187654321", user: bsuid() }, { wa: "5531987654321", user: bsuid() }];
    for (const p of [a, b]) await g.sayAs(p, "hello");
    for (const p of [a, b]) {
      expect((await chat(g, box, { to: p.wa, whose: "office" })).status).toBe(200);
      expect(await db.prepare("SELECT id FROM chats WHERE whose = 'office'").first("id")).toBe(p.user);
      await db.prepare("DELETE FROM chats").run();
    }
  });

  it("follows the changes of number to the last one, whatever order Meta tells them in", async () => {
    const { g, box } = await openLine();
    const [a, b, c] = [person(), person(), person()];
    await chat(g, box, { to: a.user, whose: "office" });
    await moves(g, b, c);
    await moves(g, a, b, g.clock.now - 1);
    const [d, e] = [person(), person()];
    await moves(g, d, e);
    await chat(g, box, { to: d.user, whose: "office" }); // told of the old id after the change
    for (const p of [c, e]) {
      await g.sayAs(p, "hello");
      expect((await g.send(box, text(p.user))).body.error).toBe("office_chat");
    }
  });

  it("a number that passed to somebody else takes its mark to them, and not to who had it before", async () => {
    const { g, box, who } = await talking();
    const next = person();
    const changed = g.clock.now;
    await moves(g, who, next, changed);
    const heir = { wa: who.wa, user: bsuid() };
    g.clock.now += 1;
    await g.sayAs(heir, "hello");
    await chat(g, box, { to: heir.wa, whose: "office" });
    await moves(g, who, next, changed); // Meta's second copy
    expect((await g.send(box, text(heir.user))).body.error).toBe("office_chat");
    expect((await g.send(box, text(next.user))).status).toBe(200);
  });

  it.each([["5531987654321", "553187654321"], ["553187654321", "5531987654321"]])(
    "a Brazilian mobile number is the same with and without its ninth digit: marked as %s, written as %s", async (marked, wa) => {
      const { g, box } = await openLine();
      const who = { wa, user: bsuid() };
      await chat(g, box, { to: marked, whose: "office" });
      await g.sayAs(who, "hello");
      expect((await g.send(box, text(who.user))).body.error).toBe("office_chat");
      g.clock.now += 1;
      expect((await chat(g, box, { to: marked, whose: "assistant" })).body.whose).toBe("assistant");
      expect((await g.send(box, text(who.user))).status).toBe(200);
    });

  it.each([["551135554321", "5511935554321"], ["5511935554321", "551135554321"], ["491798765432", "4917998765432"], ["4917998765432", "491798765432"], ["5531987654321", "5532987654321"]])("%s and %s are two numbers", async (marked, wa) => {
    const { g, box } = await openLine();
    const who = { wa, user: bsuid() };
    await chat(g, box, { to: marked, whose: "office" });
    await g.sayAs(who, "hello");
    expect((await g.send(box, text(who.user))).status).toBe(200);
  });

  it.each([[{}], [{ whose: "office" }], [{ to: "abc", whose: "office" }], [{ to: "5511000000000" }], [{ to: "5511000000000", whose: "mine" }],
    [{ to: "5511000000000", whose: "assistant", since: T0 + 999 }], [{ to: "5511000000000", whose: "office", since: "now" }],
    [{ to: "5511000000000", whose: "office", since: -1 }]])("refuses %j", async (body) => {
    const { g, box } = await openLine();
    expect(await chat(g, box, body)).toMatchObject({ status: 400, body: { error: "bad_request" } });
    expect(await count("chats")).toBe(0);
  });
});

describe("read and typing", () => {
  const read = (g: Gateway, box: City, body: unknown) => g.call("POST", "/v1/read", { token: box.token, body });

  it("goes to Meta where the assistant may act, the lines spent or not", async () => {
    const { g, box, who } = await talking();
    const { wamid } = await g.sayAs(who, "hello?");
    expect((await read(g, box, { to: who.user, message_id: wamid })).status).toBe(200);
    for (let i = 0; i < 3; i++) await g.send(box, text(who.user));
    expect((await read(g, box, { to: who.user, message_id: wamid })).status).toBe(200);
    expect(g.graph.reads()).toHaveLength(2);
  });

  it("does not for a message of somebody else's than the one it names", async () => {
    const { g, box, who } = await talking();
    const theirs = person();
    const { wamid } = await g.sayAs(theirs, "hello");
    await chat(g, box, { to: theirs.user, whose: "office" });
    expect((await read(g, box, { to: who.user, message_id: wamid })).status).toBe(404);
    expect(g.graph.calls).toEqual([]);
  });

  it("does not in a chat of the office's, with the door shut, for a stranger, or without saying whose", async () => {
    const { g, box, who } = await talking();
    const { wamid } = await g.sayAs(who, "hello?");
    expect((await read(g, box, { message_id: wamid })).status).toBe(400);
    expect((await read(g, box, { to: bsuid(), message_id: wamid })).body.error).toBe("not_bound");
    await chat(g, box, { to: who.user, whose: "office" });
    expect(await read(g, box, { to: who.user, message_id: wamid })).toMatchObject({ status: 422, body: { error: "office_chat" } });
    await door(g, box, { state: "closed" });
    expect(await read(g, box, { to: who.user, message_id: wamid })).toMatchObject({ status: 422, body: { error: "door_closed" } });
    expect(g.graph.calls).toEqual([]);
  });
});

describe("what the box can ask", () => {
  it("/v1/window lists who wrote in the last 24 hours, whose chat it is, and what a send would get", async () => {
    const { g, box, who: old } = await talking();
    g.clock.now = T0 + 60 + DAY;
    const [free, office, spent] = [person(), person(), person()];
    for (const p of [free, office, spent]) await g.sayAs(p, "hello");
    g.clock.now += 1;
    await chat(g, box, { to: office.user, whose: "office" });
    for (let i = 0; i < 3; i++) await g.send(box, text(spent.user));
    const rows = async () => Object.fromEntries((await g.window(box)).body.windows.map((w: any) => [w.conversation_id, [w.whose, w.refused]]));
    expect(await rows()).toEqual({ [free.user]: ["assistant", null], [office.user]: ["office", "office_chat"], [spent.user]: ["assistant", "lines_spent"] });
    expect(old.user).not.toBe(free.user);
    expect((await g.window(box)).body.windows[0]).toMatchObject({ user_id: expect.any(String), last_inbound_at: T0 + 60 + DAY, window_closes_at: T0 + 60 + 2 * DAY - 120 });
    await door(g, box, { state: "closed" });
    expect(await rows()).toEqual({ [free.user]: ["assistant", "door_closed"], [office.user]: ["office", "door_closed"], [spent.user]: ["assistant", "door_closed"] });
  });
});
