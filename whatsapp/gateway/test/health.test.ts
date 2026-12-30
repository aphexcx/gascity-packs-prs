/**
 * The check of a customer's own line (src/health.ts): what holds the door and what does not, the
 * address set again, the silence, and our own switch. Meta is a stand-in here, in the shapes of its
 * pages (GET /<number>?fields=quality_rating,health_status,is_on_biz_app,platform_type), and so is the
 * sign-up, whose look() and mend() the check calls. The store is the clients' own (CLIENTS_DB), emptied before each test.
 */
import { applyD1Migrations, createScheduledController, env } from "cloudflare:test";
import { beforeAll, beforeEach, describe, expect, it, vi } from "vitest";
import type { SignedUp } from "../src/health.js";
import worker, { type Env } from "../src/index.js";
import { GraphError } from "../src/meta.js";
import { bsuid, DAY, emptyLine, HOUR, joinLine, LINE_CONFIG, PNID, SECRETS, setup, T0, uniq } from "./harness.js";

const db = env.CLIENTS_DB;
const QUARTER = HOUR / 4;
const KEY = `customer-key-${uniq()}`;
const WABA = "102290129340398";

/** The table as the migration leaves it, before a test puts a row of its own there. */
let born: unknown[];
beforeAll(async () => {
  await applyD1Migrations(db, env.TEST_MIGRATIONS);
  born = (await db.prepare("SELECT * FROM health").all()).results;
});
beforeEach(async () => {
  await db.batch([
    db.prepare("DELETE FROM door"),
    ...["credentials", "enroll_codes", "phones", "deliveries", "sends", "marks", "stats", "cities", "health"].map((t) => db.prepare(`DELETE FROM ${t}`)),
    db.prepare("INSERT INTO door (one) VALUES (1)"),
    db.prepare("INSERT INTO health (one) VALUES (1)"),
  ]);
});

type Failure = { status: number; body?: unknown } | "network";
const refusal = (code: number, status = 400): Failure => ({ status, body: { error: { message: "x", type: "OAuthException", code } } });
type Entity = "PHONE_NUMBER" | "WABA" | "BUSINESS" | "APP";

/** Meta and the sign-up, as this check meets them. Everything is well until a test says otherwise. */
function standIn() {
  const s = {
    connected: true,
    /** The key opens. When not, the sign-up's own functions throw, and not a GraphError. */
    opens: true,
    look: { subscribed: true, account: true, number: true },
    /** What mend() does: sets the address again, sets it and gets no answer, is refused by Meta, or is taken without any effect. */
    mending: "works" as "works" | "unanswered" | "refused" | "no effect",
    mends: 0,
    asked: 0,
    mark: "GREEN" as string | undefined,
    /** Whether the number lives in the Business app, and on Meta's platform, as Meta says it. */
    onApp: true as boolean | undefined,
    platform: "CLOUD_API" as string | undefined,
    /** The entities that cannot send, each with Meta's error codes for it. */
    blocked: {} as Partial<Record<Entity, number[]>>,
    limited: false,
    callsBlocked: false,
    /** Meta's answer to the look at the addresses, and to the read of the number, when not the usual one. */
    lookFails: null as Failure | null,
    numberFails: null as Failure | null,
    /** Takes a field out of the number's answer. */
    without: null as string | null,
    /** The list in the number's health, when not the usual four with a word on sending each. */
    entities: null as unknown[] | null,
  };
  const thrown = (f: Failure) => (f === "network" ? new GraphError(0, null) : new GraphError(f.status, (f.body as any)?.error?.code ?? null));
  const fetcher = async (input: RequestInfo | URL, init?: RequestInit): Promise<Response> => {
    const req = new Request(input, init);
    const url = new URL(req.url);
    s.asked += 1;
    expect([req.method, url.pathname, req.headers.get("authorization")]).toEqual(["GET", `/v26.0/${PNID}`, `Bearer ${KEY}`]);
    if (s.numberFails === "network") throw new TypeError("fetch failed");
    if (s.numberFails) {
      return s.numberFails.body === undefined
        ? new Response("<html>", { status: s.numberFails.status })
        : Response.json(s.numberFails.body, { status: s.numberFails.status });
    }
    const entity = (type: Entity) => ({
      entity_type: type,
      id: "1",
      can_send_message: s.blocked[type] ? "BLOCKED" : s.limited && type === "PHONE_NUMBER" ? "LIMITED" : "AVAILABLE",
      ...(s.blocked[type]?.length ? { errors: s.blocked[type].map((error_code) => ({ error_code, error_description: "x", possible_solution: "y" })) } : {}),
      ...(s.callsBlocked && type === "PHONE_NUMBER" ? { can_receive_call_sip: "BLOCKED", errors: [{ error_code: 138024 }] } : {}),
    });
    const all: Record<string, unknown> = {
      quality_rating: s.mark,
      is_on_biz_app: s.onApp,
      platform_type: s.platform,
      health_status: {
        can_send_message: Object.keys(s.blocked).length || s.callsBlocked ? "BLOCKED" : s.limited ? "LIMITED" : "AVAILABLE",
        entities: s.entities ?? (["PHONE_NUMBER", "WABA", "BUSINESS", "APP"] as const).map(entity),
      },
    };
    const asked = (url.searchParams.get("fields") ?? "").split(",");
    return Response.json({ ...Object.fromEntries(asked.filter((f) => f !== s.without && all[f] !== undefined).map((f) => [f, all[f]])), id: PNID });
  };
  const line: SignedUp = {
    facts: async () =>
      s.connected
        ? { key: "held", waba_id: WABA, joined_at: T0, overrides: "set", subscribed: true }
        : { key: "none", waba_id: null, joined_at: null, overrides: "none", subscribed: false },
    graph: async () => {
      if (!s.opens) throw new Error(`cannot open ${KEY}`);
      return { base: "https://graph.facebook.com", version: "v26.0", phoneNumberId: PNID, accessToken: KEY, fetch: fetcher as typeof fetch };
    },
    look: async () => {
      if (!s.opens) throw new Error(`cannot open ${KEY}`);
      s.asked += 1;
      if (s.lookFails) throw thrown(s.lookFails);
      return { ...s.look };
    },
    mend: async () => {
      s.mends += 1;
      if (s.mending === "refused") throw new GraphError(400, 100);
      if (s.mending !== "no effect") s.look = { subscribed: true, account: true, number: true };
      if (s.mending === "unanswered") throw new GraphError(0, null);
      return s.mending === "works";
    },
  };
  return Object.assign(s, { line });
}
type Meta = ReturnType<typeof standIn>;

/** A signed-up line with its one box and the door open since T0. */
async function openLine() {
  const meta = standIn();
  await joinLine(db);
  const g = setup({ db, config: { ...LINE_CONFIG }, line: meta.line });
  const box = await g.enrollCity();
  const door = async (body?: unknown) => {
    const r = await g.call(body === undefined ? "GET" : "POST", "/v1/door", { token: box.token, body });
    return { status: r.status, ...r.body } as any;
  };
  const we = async (state: "held" | "closed") => (await g.admin("POST", "/v1/admin/door", { state })).body;
  /** The timed job's check, `after` seconds from the one before; then what the box reads. */
  const check = async (after = QUARTER) => {
    g.clock.now += after;
    await g.gateway.check();
    return door();
  };
  await door({ state: "open" });
  return { g, box, meta, door, we, check };
}

const WORDS = {
  us: "We stopped the assistant on this number ourselves. When we lift the stop, the door stays closed until you open it again.",
  override_lost: "Meta no longer sends this number's messages to the assistant, so it cannot see who writes. They all still arrive on your phone.",
  key_refused:
    "Meta no longer lets the assistant into this number. This happens when the account was disconnected in the WhatsApp Business app. The number has to be connected again.",
  cut_off:
    "Meta has disconnected this number from the assistant. This can happen after a change of phone, or when the WhatsApp Business app was not opened for about two weeks.",
  mark_low: "Meta has given this number its lowest quality rating, so the assistant stopped.",
  account_blocked: "Meta has blocked this WhatsApp account from sending messages. WhatsApp Manager shows the reason and what to do.",
  no_answer: "Meta has not answered our checks for two hours, so we cannot tell whether this number is in order.",
  let_go: "The stop is lifted. The door is closed until you open it again.",
};

it("the migration brings the one row that every check writes to, with nothing found yet", () => {
  expect(born).toEqual([
    { one: 1, checked_at: null, silent_since: null, fault: null, mark: null, red_accepted: 0, card_missing: 0, reset_at: null, no_training: null },
  ]);
});

/** Lists that say nothing on whether the line may send. */
const NO_WORD: Array<[string, unknown[]]> = [
  ["is empty", []],
  ["names no status", [{ entity_type: "PHONE_NUMBER", id: "1" }, { entity_type: "WABA", id: "1" }]],
  ["has one entry without a status", [{ entity_type: "PHONE_NUMBER", id: "1", can_send_message: "AVAILABLE" }, { entity_type: "WABA", id: "1", can_receive_call_sip: "AVAILABLE" }]],
  ["has a status Meta's page does not know", [{ entity_type: "PHONE_NUMBER", id: "1", can_send_message: "UNKNOWN" }]],
  ["has an entry that is none", ["PHONE_NUMBER"]],
];

describe("a fault closes the door and says why", () => {
  const FAULTS: Array<[string, keyof typeof WORDS, (m: Meta) => void]> = [
    ["the number's address is another", "override_lost", (m) => Object.assign(m, { look: { ...m.look, number: false }, mending: "refused" })],
    ["our app is not subscribed", "override_lost", (m) => Object.assign(m, { look: { ...m.look, subscribed: false }, mending: "refused" })],
    ["the look answers 190 (the key is over)", "key_refused", (m) => { m.lookFails = refusal(190, 401); }],
    ["the look answers 401 without a code", "key_refused", (m) => { m.lookFails = { status: 401 }; }],
    ["the number answers 0 (no such user)", "key_refused", (m) => { m.numberFails = refusal(0); }],
    ["the number answers 3 (no capability)", "key_refused", (m) => { m.numberFails = refusal(3); }],
    ["the number answers 10 (permission taken away)", "key_refused", (m) => { m.numberFails = refusal(10, 403); }],
    ["the number answers 200 (no access)", "key_refused", (m) => { m.numberFails = refusal(200, 403); }],
    ["the number answers 299 (no access)", "key_refused", (m) => { m.numberFails = refusal(299, 403); }],
    ["the number answers 803 (not ours to see)", "key_refused", (m) => { m.numberFails = refusal(803, 404); }],
    ["the number answers 33 (the number is deleted)", "key_refused", (m) => { m.numberFails = refusal(33); }],
    ["the number answers 131005 (permission taken away)", "key_refused", (m) => { m.numberFails = refusal(131005, 403); }],
    ["the number answers 133010 (not registered)", "key_refused", (m) => { m.numberFails = refusal(133010); }],
    ["the number is no longer in the Business app", "cut_off", (m) => { m.onApp = false; }],
    ["the number is no longer on the platform", "cut_off", (m) => { m.platform = "NOT_APPLICABLE"; }],
    ["the number is cut off, blocked for it, and its address is lost too", "cut_off", (m) => { m.onApp = false; m.blocked = { PHONE_NUMBER: [133010] }; m.look.number = false; }],
    ["the number is cut off and Meta leaves its health out", "cut_off", (m) => { m.onApp = false; m.without = "health_status"; }],
    ["the number is cut off because the account broke a rule", "account_blocked", (m) => { m.onApp = false; m.blocked = { WABA: [131031] }; }],
    ["the look answers 368 and the number is cut off", "account_blocked", (m) => { m.onApp = false; m.lookFails = refusal(368); }],
    ["the mark is red", "mark_low", (m) => { m.mark = "RED"; }],
    ["the number is blocked", "account_blocked", (m) => { m.blocked = { PHONE_NUMBER: [131031] }; }],
    ["the account is blocked", "account_blocked", (m) => { m.blocked = { WABA: [131031] }; }],
    ["the account is blocked and Meta names no error", "account_blocked", (m) => { m.blocked = { WABA: [] }; }],
    ["the business is blocked", "account_blocked", (m) => { m.blocked = { BUSINESS: [131031] }; }],
    ["the account is blocked, and has no card either", "account_blocked", (m) => { m.blocked = { WABA: [141006, 131031] }; }],
    ["the look answers 368 (the account is restricted)", "account_blocked", (m) => { m.lookFails = refusal(368); }],
    ["the number answers 131031 (the account is locked)", "account_blocked", (m) => { m.numberFails = refusal(131031); }],
    ["the key is over and the address was lost with it", "key_refused", (m) => { m.look.number = false; m.numberFails = refusal(190, 401); }],
    ["the mark is red and Meta leaves the health out", "mark_low", (m) => { m.mark = "RED"; m.without = "health_status"; }],
    ["the mark is red and the health is an empty list", "mark_low", (m) => { m.mark = "RED"; m.entities = []; }],
    ["the account is blocked, beside an entry without a status", "account_blocked", (m) => { m.entities = [{ entity_type: "WABA", id: "1", can_send_message: "BLOCKED", errors: [{ error_code: 131031 }] }, {}]; }],
    ["the mark is red while the look has no answer", "mark_low", (m) => { m.mark = "RED"; m.lookFails = "network"; }],
    ["the address is lost while the number has no answer", "override_lost", (m) => { m.look.number = false; m.mending = "refused"; m.numberFails = "network"; }],
  ];

  it.each(FAULTS)("%s: %s", async (_what, why, plant) => {
    const { g, box, meta, door, check } = await openLine();
    g.clock.now += 1;
    const who = { wa: null, user: bsuid() };
    await g.sayAs(who, "Are you open today?");
    expect(await check()).toMatchObject({ state: "open", why: "owner", words: null, health: { fault: null } });

    plant(meta);
    // A lost address is first set again, and a cut-off is often over within minutes: the next check holds.
    if (why === "override_lost" || why === "cut_off") expect(await check()).toMatchObject({ state: "open", health: { fault: why } });
    expect(await check()).toMatchObject({ state: "held", why, words: WORDS[why], changed_at: g.clock.now, dropped: 0, health: { fault: why } });
    expect(await door({ state: "open" })).toMatchObject({ status: 409, error: "door_held" });
    const sent = await g.send(box, { to: who.user, idempotency_key: uniq(), type: "text", text: "Yes, until six." });
    expect([sent.status, sent.body.error, sent.body.state]).toEqual([422, "door_closed", "held"]);
    expect(g.graph.sends()).toEqual([]);
    expect(g.logs).toContainEqual({ event: "door_held", reason: why });
  });

  it.each(["closed", "never opened"])("a door that is %s is held too, and the owner's yes does not open it", async (state) => {
    const { meta, door, check } = await openLine();
    if (state === "closed") await door({ state: "closed" });
    else await db.prepare("UPDATE door SET state = 'closed', opened_at = NULL, why = 'never_opened'").run();
    meta.numberFails = refusal(190, 401);
    expect(await check()).toMatchObject({ state: "held", why: "key_refused" });
    expect((await door({ state: "open" })).status).toBe(409);
  });

  it("the first reason stands, whatever the next check finds, and the check does not let go", async () => {
    const { g, meta, check } = await openLine();
    meta.numberFails = refusal(190, 401);
    await check();
    const at = g.clock.now;
    Object.assign(meta, { numberFails: null, mark: "RED" });
    expect(await check()).toMatchObject({ state: "held", why: "key_refused", changed_at: at, health: { fault: "mark_low" } });
    meta.mark = "GREEN";
    expect(await check()).toMatchObject({ state: "held", why: "key_refused", changed_at: at, health: { fault: null } });
    expect(await check(DAY)).toMatchObject({ state: "held", why: "key_refused" });
  });
});

describe("what may be over by the next check hides nothing else", () => {
  it("a first cut-off with a red mark: held for the mark at once, and for the cut-off after we let go", async () => {
    const { meta, door, we, check } = await openLine();
    Object.assign(meta, { onApp: false, mark: "RED" });
    expect(await check()).toMatchObject({ state: "held", why: "mark_low", words: WORDS.mark_low, health: { fault: "cut_off", mark: "RED" } });
    expect((await we("closed")).health.fault).toBe("cut_off");
    await door({ state: "open" });
    expect(await check()).toMatchObject({ state: "held", why: "cut_off" });
  });

  it("an address that is being set again with a red mark: held for the mark at once", async () => {
    const { g, meta, door, we, check } = await openLine();
    Object.assign(meta, { look: { ...meta.look, number: false }, mark: "RED" });
    expect(await check()).toMatchObject({ state: "held", why: "mark_low", health: { fault: "override_lost", mark: "RED" } });
    expect(g.logs).toContainEqual({ event: "door_held", reason: "mark_low" });
    expect(meta.mends).toBe(1);
    expect(await check()).toMatchObject({ state: "held", why: "mark_low", health: { fault: "mark_low" } });
    await we("closed");
    await door({ state: "open" });
    expect(await check()).toMatchObject({ state: "open", health: { fault: null } });
  });

  it.each<[string, (m: Meta) => void]>([
    ["a first cut-off", (m) => { m.onApp = false; m.lookFails = "network"; }],
    ["an address that is being set again", (m) => { m.look.number = false; m.numberFails = "network"; }],
  ])("%s after two hours without a full answer: held for want of an answer", async (_what, plant) => {
    const { meta, door, check } = await openLine();
    await door({ state: "closed" });
    meta.numberFails = "network";
    await check();
    await check(2 * HOUR);
    await door({ state: "open" });
    meta.numberFails = null;
    plant(meta);
    expect(await check()).toMatchObject({ state: "held", why: "no_answer" });
  });

  it("a red mark that we accepted holds nothing beside them", async () => {
    const { meta, door, we, check } = await openLine();
    meta.mark = "RED";
    await check();
    await we("closed");
    await door({ state: "open" });
    meta.onApp = false;
    expect(await check()).toMatchObject({ state: "open", health: { fault: "cut_off", mark: "RED" } });
    Object.assign(meta, { onApp: true, look: { ...meta.look, number: false } });
    expect(await check()).toMatchObject({ state: "open", health: { fault: "override_lost", mark: "RED" } });
  });
});

describe("what is no fault", () => {
  it("all is well: the door stays as it is, and the box reads when it was last looked at", async () => {
    const { g, meta, check } = await openLine();
    const before = await db.prepare("SELECT * FROM door").first();
    expect((await check()).health).toEqual({ checked_at: g.clock.now, fault: null, mark: "GREEN", card_missing: false, last_notice_at: null });
    expect(await db.prepare("SELECT * FROM door").first()).toEqual(before);
    expect(meta.mends).toBe(0);
  });

  it.each([["YELLOW", "YELLOW"], ["NA", null], ["UNKNOWN", null], [undefined, null]])("the mark %s: the door stays open, the box is told %s", async (mark, told) => {
    const { meta, check } = await openLine();
    meta.mark = mark;
    expect(await check()).toMatchObject({ state: "open", health: { fault: null, mark: told } });
  });

  it("a cut-off that is over at the next check, as after most changes of phone", async () => {
    const { meta, check } = await openLine();
    meta.onApp = false;
    expect(await check()).toMatchObject({ state: "open", health: { fault: "cut_off" } });
    meta.onApp = true;
    expect(await check()).toMatchObject({ state: "open", health: { fault: null } });
    meta.onApp = false;
    expect(await check()).toMatchObject({ state: "open", health: { fault: "cut_off" } });
  });

  it("Meta says nothing of the app or of the platform", async () => {
    const { meta, check } = await openLine();
    Object.assign(meta, { onApp: undefined, platform: undefined });
    expect(await check()).toMatchObject({ state: "open", health: { fault: null } });
  });

  it("days without any notice: the box reads when the last one came, and the door stays open", async () => {
    const { g, check } = await openLine();
    expect((await check()).health.last_notice_at).toBeNull();
    await g.sayAs({ wa: null, user: bsuid() }, "hello");
    const came = g.clock.now;
    expect(await check(3 * DAY)).toMatchObject({ state: "open", health: { fault: null, last_notice_at: came } });
  });

  it("an account that may send less, and one whose calls are blocked: both are full answers", async () => {
    const { g, meta, check } = await openLine();
    meta.limited = true;
    expect(await check()).toMatchObject({ state: "open", health: { fault: null, checked_at: g.clock.now } });
    Object.assign(meta, { limited: false, callsBlocked: true });
    expect(await check()).toMatchObject({ state: "open", health: { fault: null, card_missing: false, checked_at: g.clock.now } });
  });

  it("blocked only because no card is on file: open, and the box is told until there is one", async () => {
    const { g, meta, check } = await openLine();
    meta.blocked = { WABA: [141006] };
    expect(await check()).toMatchObject({ state: "open", health: { fault: null, card_missing: true, checked_at: g.clock.now } });
    meta.without = "health_status";
    expect((await check()).health.card_missing).toBe(true);
    Object.assign(meta, { blocked: {}, without: null });
    expect((await check()).health.card_missing).toBe(false);
  });
});

describe("Meta does not answer", () => {
  const SILENCE: Array<[string, (m: Meta) => void]> = [
    ["no connection for the number", (m) => { m.numberFails = "network"; }],
    ["no connection for the look", (m) => { m.lookFails = "network"; }],
    ["a 500", (m) => { m.numberFails = refusal(2, 500); }],
    ["a page that is no answer of the platform", (m) => { m.numberFails = { status: 502 }; }],
    ["a 200 that is no JSON", (m) => { m.numberFails = { status: 200 }; }],
    ["too many calls", (m) => { m.lookFails = refusal(4, 429); }],
    ["a field Meta does not know (100)", (m) => { m.numberFails = refusal(100); }],
    ["an answer without the health", (m) => { m.without = "health_status"; }],
    ...NO_WORD.map(([what, entities]): [string, (m: Meta) => void] => [`a health whose list ${what}`, (m) => { m.entities = entities; }]),
    ["no question, because our own key does not open", (m) => { m.opens = false; }],
  ];

  it.each(SILENCE)("%s: nothing for two hours, then the door is held", async (_what, plant) => {
    const { g, meta, check } = await openLine();
    await check();
    const answered = g.clock.now;
    plant(meta);
    for (let i = 0; i < 8; i++) {
      expect(await check()).toMatchObject({ state: "open", health: { checked_at: answered, fault: null } });
    }
    expect(await check()).toMatchObject({ state: "held", why: "no_answer", words: WORDS.no_answer, health: { checked_at: answered, fault: "no_answer" } });
  });

  it("the two hours start at the first question without an answer, not at the last answer, and again after each answer", async () => {
    const { meta, check } = await openLine();
    await check();
    meta.numberFails = "network";
    expect(await check(5 * HOUR)).toMatchObject({ state: "open" });
    meta.numberFails = null;
    await check();
    meta.numberFails = "network";
    expect(await check()).toMatchObject({ state: "open" });
    expect(await check(2 * HOUR - 1)).toMatchObject({ state: "open" });
    expect(await check(1)).toMatchObject({ state: "held", why: "no_answer" });
  });

  /** The door held for silence, after the two hours. */
  async function silenced() {
    const l = await openLine();
    await l.check();
    l.meta.numberFails = "network";
    await l.check();
    expect(await l.check(2 * HOUR)).toMatchObject({ state: "held", why: "no_answer" });
    return l;
  }

  it("Meta answers again and all is well: the door is open as before, and who wrote in between is not taken", async () => {
    const { g, box, meta, door, check } = await silenced();
    expect((await door({ state: "open" })).status).toBe(409);
    await g.sayAs({ wa: null, user: bsuid() }, "anybody there?");
    meta.numberFails = null;
    expect(await check()).toMatchObject({ state: "open", why: "owner", words: null, opened_at: T0, changed_at: g.clock.now, dropped: 1, health: { fault: null } });
    expect(g.logs).toContainEqual({ event: "door_resumed" });
    expect((await g.inbox(box)).body.deliveries).toEqual([]);
    g.clock.now += 1;
    await g.sayAs({ wa: null, user: bsuid() }, "hello");
    expect((await g.inbox(box)).body.deliveries).toHaveLength(1);
  });

  it("held because our own key did not open: the door is open again once it does, and the log says what broke", async () => {
    const { g, meta, check } = await openLine();
    meta.opens = false;
    await check();
    expect(await check(2 * HOUR)).toMatchObject({ state: "held", why: "no_answer" });
    expect(g.logs).toContainEqual({ event: "line_look_broke", error: "Error" });
    expect(JSON.stringify(g.logs)).not.toContain(KEY);
    meta.opens = true;
    expect(await check()).toMatchObject({ state: "open" });
  });

  it.each(NO_WORD)("a health whose list %s does not open it", async (_what, entities) => {
    const { g, meta, check } = await silenced();
    Object.assign(meta, { numberFails: null, entities });
    const { checked_at } = (await check()).health;
    expect(checked_at).toBeLessThan(g.clock.now - 2 * HOUR);
    expect(await check()).toMatchObject({ state: "held", why: "no_answer", health: { fault: "no_answer", checked_at } });
    meta.entities = null;
    expect(await check()).toMatchObject({ state: "open", health: { fault: null, checked_at: g.clock.now } });
  });

  it("half an answer does not open it", async () => {
    const { meta, check } = await silenced();
    Object.assign(meta, { numberFails: null, lookFails: "network" });
    expect(await check()).toMatchObject({ state: "held", why: "no_answer", health: { fault: "no_answer" } });
  });

  it("a fault in the first answer takes its place, and then nothing opens the door by itself", async () => {
    const { meta, check } = await silenced();
    meta.numberFails = refusal(190, 401);
    expect(await check()).toMatchObject({ state: "held", why: "key_refused", words: WORDS.key_refused });
    meta.numberFails = null;
    expect(await check()).toMatchObject({ state: "held", why: "key_refused" });
  });

  it("the address is lost in the first answer: it is set again, and the door opens when it stands", async () => {
    const { meta, check } = await silenced();
    Object.assign(meta, { numberFails: null, look: { ...meta.look, number: false } });
    expect(await check()).toMatchObject({ state: "held", why: "no_answer", health: { fault: "override_lost" } });
    expect(meta.mends).toBe(1);
    meta.lookFails = "network";
    expect(await check()).toMatchObject({ state: "held", why: "no_answer" });
    meta.lookFails = null;
    expect(await check()).toMatchObject({ state: "open", health: { fault: null } });
  });

  it("the owner closes the door meanwhile: it stays closed when Meta answers again", async () => {
    const { meta, door, check } = await silenced();
    expect(await door({ state: "closed" })).toMatchObject({ status: 200, state: "closed", why: "owner" });
    expect(await check()).toMatchObject({ state: "closed", why: "owner", health: { fault: "no_answer" } });
    meta.numberFails = null;
    expect(await check()).toMatchObject({ state: "closed", why: "owner", health: { fault: null } });
  });

  it("we stop the line meanwhile: it stays held when Meta answers again", async () => {
    const { meta, we, check } = await silenced();
    await we("held");
    meta.numberFails = null;
    expect(await check()).toMatchObject({ state: "held", why: "us" });
  });

  it("a closed door is not held for silence, and one the owner opens into it is held at the next check", async () => {
    const { meta, door, check } = await openLine();
    await door({ state: "closed" });
    meta.numberFails = "network";
    await check();
    expect(await check(2 * HOUR)).toMatchObject({ state: "closed", why: "owner", health: { fault: "no_answer" } });
    await door({ state: "open" });
    expect(await check()).toMatchObject({ state: "held", why: "no_answer" });
  });
});

describe("a lost address", () => {
  it("is set again once, and the door stays open", async () => {
    const { g, meta, check } = await openLine();
    meta.look.number = false;
    expect(await check()).toMatchObject({ state: "open", health: { fault: "override_lost" } });
    expect(meta.mends).toBe(1);
    expect(g.logs).toContainEqual({ event: "override_reset", stands: true });
    expect(await check()).toMatchObject({ state: "open", health: { fault: null } });
  });

  it("does not stand after that: the next check holds the door, without setting it again", async () => {
    const { meta, check } = await openLine();
    Object.assign(meta, { look: { ...meta.look, number: false }, mending: "no effect" });
    expect(await check()).toMatchObject({ state: "open" });
    expect(await check()).toMatchObject({ state: "held", why: "override_lost" });
    expect(meta.mends).toBe(1);
  });

  it("Meta takes it and gives no answer: the door is not held, for the address stands", async () => {
    const { meta, check } = await openLine();
    Object.assign(meta, { look: { ...meta.look, number: false }, mending: "unanswered" });
    expect(await check()).toMatchObject({ state: "open" });
    expect(await check()).toMatchObject({ state: "open", health: { fault: null } });
    expect(meta.mends).toBe(1);
  });

  it("of the account alone is set again once a day, and is no fault: Meta asks the number's first, and that stands", async () => {
    const { meta, check } = await openLine();
    Object.assign(meta, { look: { ...meta.look, account: false }, mending: "refused" });
    for (let i = 0; i < 3; i++) expect(await check()).toMatchObject({ state: "open", health: { fault: null } });
    expect(meta.mends).toBe(1);
    meta.mending = "works";
    await check(DAY);
    expect([meta.mends, meta.look.account]).toEqual([2, true]);
  });

  it("a check without an answer in between does not hold the door for it", async () => {
    const { meta, check } = await openLine();
    meta.look.number = false;
    await check();
    meta.lookFails = "network";
    expect(await check()).toMatchObject({ state: "open", health: { fault: "override_lost" } });
  });

  it("is set again after a day, and holds the door when it is lost sooner", async () => {
    const { meta, check } = await openLine();
    meta.look.number = false;
    await check();
    meta.look.number = false;
    expect(await check(DAY)).toMatchObject({ state: "open" });
    expect(meta.mends).toBe(2);
    meta.look.number = false;
    expect(await check(DAY - 1)).toMatchObject({ state: "held", why: "override_lost" });
    expect(meta.mends).toBe(2);
  });

  it.each(["us", "key_refused"])("is never set again on a door held for %s: the addresses may be off on purpose", async (why) => {
    const { meta, we, check } = await openLine();
    if (why === "us") await we("held");
    else {
      meta.numberFails = refusal(190, 401);
      await check();
      meta.numberFails = null;
    }
    meta.look = { subscribed: false, account: false, number: false };
    expect(await check()).toMatchObject({ state: "held", why, health: { fault: "override_lost" } });
    expect(meta.mends).toBe(0);
  });
});

describe("our letting go after a red mark", () => {
  it("accepts that red, until Meta has given a better one", async () => {
    const { meta, door, we, check } = await openLine();
    meta.mark = "RED";
    expect(await check()).toMatchObject({ state: "held", why: "mark_low" });
    expect(await check()).toMatchObject({ state: "held", health: { fault: "mark_low", mark: "RED" } });
    await we("closed");
    await door({ state: "open" });
    expect(await check()).toMatchObject({ state: "open", health: { fault: null, mark: "RED" } });
    meta.numberFails = "network";
    expect(await check()).toMatchObject({ state: "open", health: { mark: "RED" } });
    meta.numberFails = null;
    expect(await check()).toMatchObject({ state: "open", health: { fault: null, mark: "RED" } });
    meta.mark = "YELLOW";
    expect(await check()).toMatchObject({ state: "open", health: { mark: "YELLOW" } });
    meta.mark = "RED";
    expect(await check()).toMatchObject({ state: "held", why: "mark_low" });
  });

  it.each([[undefined], ["NA"], ["UNKNOWN"], ["ORANGE"]])("stands through the mark %s, which is not another one, before and after it", async (mark) => {
    const { meta, door, we, check } = await openLine();
    meta.mark = "RED";
    await check();
    meta.mark = mark;
    expect(await check()).toMatchObject({ state: "held", why: "mark_low", health: { fault: "mark_low", mark: "RED" } });
    await we("closed");
    await door({ state: "open" });
    for (const m of ["RED", mark, "RED"]) {
      meta.mark = m;
      expect(await check()).toMatchObject({ state: "open", health: { fault: null, mark: "RED" } });
    }
  });

  it("ends with a better mark, also one in an answer that is not whole", async () => {
    const { meta, door, we, check } = await openLine();
    meta.mark = "RED";
    await check();
    await we("closed");
    await door({ state: "open" });
    Object.assign(meta, { mark: "GREEN", without: "health_status" });
    expect(await check()).toMatchObject({ state: "open", health: { mark: "GREEN" } });
    meta.mark = "RED";
    expect(await check()).toMatchObject({ state: "held", why: "mark_low", health: { fault: "mark_low" } });
    meta.mark = "GREEN";
    expect(await check()).toMatchObject({ state: "held", why: "mark_low", health: { fault: null, mark: "GREEN" } });
  });

  it("accepts nothing when it lets go of nothing, or when the mark was not red", async () => {
    const { meta, we, check } = await openLine();
    await check();
    await we("closed");
    await we("held");
    await we("closed");
    meta.mark = "RED";
    expect(await check()).toMatchObject({ state: "held", why: "mark_low" });
  });

  it("accepts no red that came while the door was held for something else: it is held for it once", async () => {
    const { meta, door, we, check } = await openLine();
    await we("held");
    meta.mark = "RED";
    expect(await check()).toMatchObject({ state: "held", why: "us", health: { fault: "mark_low" } });
    expect((await we("closed")).health.fault).toBe("mark_low");
    await door({ state: "open" });
    expect(await check()).toMatchObject({ state: "held", why: "mark_low" });
  });

  it("a word on an open door does not accept a red the check has not acted on", async () => {
    const { meta, we, check } = await openLine();
    await db.prepare("UPDATE health SET mark = 'RED'").run();
    await we("closed");
    meta.mark = "RED";
    expect(await check()).toMatchObject({ state: "held", why: "mark_low" });
  });
});

describe("our switch", () => {
  it("holds the door at once, said twice changes nothing, and lets go to a closed door the box may open", async () => {
    const { g, door, we } = await openLine();
    g.clock.now += 60;
    const facts = { key: "held", waba_id: WABA, joined_at: T0, overrides: "set", subscribed: true };
    const health = { checked_at: null, fault: null, mark: null, card_missing: false, last_notice_at: null };
    const at = g.clock.now;
    const held = { door: { state: "held", why: "us", changed_at: at }, health, no_training: null, commit: null, ...facts };
    expect(await we("held")).toEqual(held);
    expect(await door()).toMatchObject({ state: "held", why: "us", words: WORDS.us });
    expect((await door({ state: "open" })).status).toBe(409);
    g.clock.now += 60;
    expect(await we("held")).toEqual(held);
    expect((await g.admin("GET", "/v1/admin/line")).body).toEqual(held);

    expect(await we("closed")).toEqual({ ...held, door: { state: "closed", why: "let_go", changed_at: at + 60 } });
    expect(await door()).toMatchObject({ state: "closed", why: "let_go", words: WORDS.let_go });
    expect(await door({ state: "open" })).toMatchObject({ status: 200, state: "open", why: "owner", words: null });
  });

  it("every answer to us names the commit this gateway runs, from the var LINE_COMMIT", async () => {
    const commit = "0123456789abcdef0123456789abcdef01234567";
    const ask = async (method: string, path: string, body?: unknown, more = {}) => {
      const request = new Request(`https://line.test${path}`, { method, headers: { authorization: `Bearer ${env.ADMIN_TOKEN}` }, body: body ? JSON.stringify(body) : undefined });
      return ((await (await worker.fetch(request, { ...env, DB: db, LINE_MODE: "clients", ...more } as unknown as Env)).json()) as any).commit;
    };
    expect(await ask("GET", "/v1/admin/line", undefined, { LINE_COMMIT: commit })).toBe(commit);
    expect(await ask("POST", "/v1/admin/line", { no_training: "2026-12-29" }, { LINE_COMMIT: commit })).toBe(commit);
    expect(await ask("POST", "/v1/admin/door", { state: "closed" }, { LINE_COMMIT: commit })).toBe(commit);
    expect(await ask("GET", "/v1/admin/line")).toBeNull();
  });

  it("counts the lines not taken from the stop on", async () => {
    const { g, door, we } = await openLine();
    await db.prepare("UPDATE door SET dropped = 7").run();
    await we("held");
    await g.sayAs({ wa: null, user: bsuid() }, "hello");
    expect((await door()).dropped).toBe(1);
    await we("held");
    expect((await door()).dropped).toBe(1);
    await we("closed");
    expect((await door()).dropped).toBe(1);
  });

  it("lets go of nothing on a door that is not held", async () => {
    const { door, we } = await openLine();
    const before = await db.prepare("SELECT * FROM door").first();
    expect((await we("closed")).door.state).toBe("open");
    expect(await db.prepare("SELECT * FROM door").first()).toEqual(before);
    await door({ state: "closed" });
    expect((await we("closed")).door).toMatchObject({ state: "closed", why: "owner" });
  });

  it("takes the place of a check's reason, holds a closed door, and is not undone by the check or by the box", async () => {
    const { meta, door, we, check } = await openLine();
    meta.numberFails = refusal(190, 401);
    await check();
    expect((await we("held")).door.why).toBe("us");
    expect(await check()).toMatchObject({ state: "held", why: "us", health: { fault: "key_refused" } });
    await we("closed");
    expect((await we("held")).door).toMatchObject({ state: "held", why: "us" });
    expect((await door({ state: "closed" })).state).toBe("held");
  });

  it("answers to the admin key alone, in the clients' mode alone, and to its two words alone", async () => {
    const { g, box, door } = await openLine();
    const today = setup({ db });
    for (const [method, path, body] of [["GET", "/v1/admin/line", undefined], ["POST", "/v1/admin/door", { state: "held" }]] as const) {
      expect((await g.call(method, path, { body })).status).toBe(401);
      expect((await g.call(method, path, { token: box.token, body })).status).toBe(401);
      expect((await today.admin(method, path, body)).status).toBe(404);
    }
    for (const body of [{}, { state: "open" }, { state: null }, { state: "held", why: "x" }]) {
      expect(await g.admin("POST", "/v1/admin/door", body)).toMatchObject({ status: 400, body: { error: "bad_request" } });
    }
    expect((await door()).state).toBe("open");
  });
});

describe("a line that is not signed up", () => {
  it("is not looked at after its key is wiped, and keeps nothing of what the checks found", async () => {
    const { meta, door, check } = await openLine();
    meta.look.number = false;
    await check();
    meta.numberFails = "network";
    await check();
    meta.connected = false;
    const asked = meta.asked;
    expect((await check(3 * HOUR)).health).toEqual({ checked_at: null, fault: null, mark: null, card_missing: false, last_notice_at: null });
    expect((await door()).state).toBe("open");
    expect(meta.asked).toBe(asked);
    meta.connected = true;
    meta.look.number = false;
    expect(await check()).toMatchObject({ state: "open" });
    expect(meta.mends).toBe(2);
  });

  it("answers the admin's question before there is a sign-up at all", async () => {
    await emptyLine(db);
    const g = setup({ db, config: { lineMode: "clients" } });
    await g.gateway.check();
    expect((await g.admin("GET", "/v1/admin/line")).body).toEqual({
      door: { state: "closed", why: "never_opened", changed_at: null },
      health: { checked_at: null, fault: null, mark: null, card_missing: false, last_notice_at: null },
      no_training: null,
      commit: null,
      key: "none", waba_id: null, joined_at: null, overrides: "none", subscribed: false,
    });
  });
});

describe("the day of the no-training mark", () => {
  it("is kept from before the sign-up on, whatever the checks find, until a newer word", async () => {
    const { g, meta, door, check } = await openLine();
    const mark = (no_training: unknown) => g.admin("POST", "/v1/admin/line", { no_training });
    expect((await door()).no_training).toBeNull();
    meta.connected = false;
    expect(await mark("2026-12-29")).toMatchObject({ status: 200, body: { no_training: "2026-12-29", key: "none", door: { state: "open" } } });
    expect((await check()).no_training).toBe("2026-12-29");
    meta.connected = true;
    meta.numberFails = refusal(190, 401);
    expect(await check()).toMatchObject({ state: "held", no_training: "2026-12-29" });
    await mark("2027-01-28");
    expect((await door()).no_training).toBe("2027-01-28");
    expect((await g.admin("GET", "/v1/admin/line")).body.no_training).toBe("2027-01-28");
  });

  it.each([[{}], [{ no_training: null }], [{ no_training: 20261229 }], [{ no_training: "" }], [{ no_training: "29.12.2026" }], [{ no_training: "2026-12-29T00:00:00Z" }],
    [{ no_training: "2026-02-30" }], [{ no_training: "2026-13-01" }], [{ no_training: "2026-12-29", by: "x" }]])("refuses %j and keeps the day it has", async (body) => {
    const { g, door } = await openLine();
    await g.admin("POST", "/v1/admin/line", { no_training: "2026-12-01" });
    expect(await g.admin("POST", "/v1/admin/line", body)).toMatchObject({ status: 400, body: { error: "bad_request" } });
    expect((await door()).no_training).toBe("2026-12-01");
  });

  it("comes from us alone: no box can give it to itself, and today's mode has no such route", async () => {
    const { g, box, door } = await openLine();
    const body = { no_training: "2026-12-29" };
    expect((await g.call("POST", "/v1/admin/line", { body })).status).toBe(401);
    expect((await g.call("POST", "/v1/admin/line", { token: box.token, body })).status).toBe(401);
    expect((await door({ no_training: "2026-12-29" })).status).toBe(400);
    expect((await door()).no_training).toBeNull();
    expect((await setup({ db }).admin("POST", "/v1/admin/line", body)).status).toBe(404);
  });
});

describe("the timed job", () => {
  const old = () =>
    db.prepare("INSERT INTO enroll_codes (code, city_name, created_at, expires_at) VALUES (?1, 'x', 0, 0)").bind(uniq()).run();
  const left = async () => (await db.prepare("SELECT COUNT(*) AS n FROM enroll_codes").first<{ n: number }>())!.n;
  /** The Worker's own entry, at this time of the day; the events it wrote to its log. */
  async function run(time: string, mode?: string): Promise<string[]> {
    const said = vi.spyOn(console, "log").mockImplementation(() => {});
    try {
      const at = createScheduledController({ scheduledTime: new Date(`2027-01-15T${time}Z`), cron: "" });
      await worker.scheduled(at, { ...env, DB: db, LINE_MODE: mode } as unknown as Env);
      return said.mock.calls.map(([l]) => JSON.parse(l as string).event);
    } finally {
      said.mockRestore();
    }
  }

  it("on a clients' line: the check at every run, the cleaning at one run of the day", async () => {
    await emptyLine(db);
    await old();
    const cleaned: string[] = [];
    for (let h = 0; h < 24; h++) {
      for (const m of ["02", "17", "32", "47"]) {
        const time = `${String(h).padStart(2, "0")}:${m}:09`;
        const events = await run(time, "clients");
        expect(events[0]).toBe("line_check");
        if (events.includes("maintenance")) cleaned.push(time);
        expect(await left()).toBe(cleaned.length ? 0 : 1);
      }
    }
    expect(cleaned).toEqual(["04:17:09"]);
  });

  it.each([undefined, ""])("on the Dynasty number (LINE_MODE %j): the cleaning at every run, and no check", async (mode) => {
    await old();
    expect(await run("11:17:00", mode)).toEqual(["maintenance"]);
    expect(await left()).toBe(0);
    expect(await setup({ db }).gateway.check()).toBeNull();
  });

  it("a check that breaks says so in its report, and touches nothing", async () => {
    const { g, meta, door } = await openLine();
    meta.line.facts = async () => {
      throw new Error(`cannot read ${KEY}`);
    };
    expect(await g.gateway.check()).toEqual({ failed: "Error" });
    expect((await door()).state).toBe("open");
  });

  it("no key, no id and no address in the log, whatever the check meets", async () => {
    const { g, meta } = await openLine();
    const seen: unknown[] = [];
    const look = async () => {
      g.clock.now += 2 * HOUR;
      seen.push(await g.gateway.check());
    };
    await look();
    meta.look.number = false;
    await look();
    for (const f of [refusal(190, 401), "network", null] as const) {
      meta.numberFails = f;
      await look();
    }
    expect(seen).toHaveLength(5);
    const said = JSON.stringify([g.logs, seen]);
    for (const secret of [KEY, PNID, WABA, SECRETS.admin, "https://"]) expect(said).not.toContain(secret);
  });
});
