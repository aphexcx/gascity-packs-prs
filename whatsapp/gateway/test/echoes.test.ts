/**
 * The office's own lines on a customer's number, and the owner's quiet days (src/echoes.ts). Meta's
 * own example notices (fixtures/SOURCES.md), re-addressed, on a clients' gateway with a store of its
 * own, emptied before each test.
 */
import { applyD1Migrations, env } from "cloudflare:test";
import { beforeAll, beforeEach, describe, expect, it } from "vitest";
import { SEND_CLAIM_STALE_SECONDS } from "../src/gateway.js";
import { bsuid, changeAs, type City, DAY, emptyLine, HOUR, type Ids, joinLine, LINE_CONFIG, phone, PNID, setup, T0, textAs, uniq } from "./harness.js";
import contactsFixture from "./fixtures/app-contacts.json";
import historyFixture from "./fixtures/app-history.json";
import historyMediaFixture from "./fixtures/app-history-media.json";
import editFixture from "./fixtures/echo-edit.json";
import revokeFixture from "./fixtures/echo-revoke.json";
import textFixture from "./fixtures/echo-text.json";
import numberFixture from "./fixtures/echo-text-number.json";

const db = env.CLIENTS_DB;
const TABLES = ["credentials", "enroll_codes", "invite_codes", "phones", "deliveries", "media", "sends", "orphan_statuses",
  "unknown_senders", "stats", "links", "unbinds", "marks", "code_attempt_wamids", "uploads", "chats", "cities"];

const emptied = async () => {
  await emptyLine(db);
  await joinLine(db);
};
beforeAll(async () => {
  await applyD1Migrations(db, env.TEST_MIGRATIONS);
});
beforeEach(emptied);

type Gateway = ReturnType<typeof setup>;
type Person = { wa: string; user: string };
const person = (): Person => ({ wa: phone(), user: bsuid() });
const door = (g: Gateway, box: City, body?: unknown) => g.call(body === undefined ? "GET" : "POST", "/v1/door", { token: box.token, body });
const chat = (g: Gateway, box: City, body: unknown) => g.call("POST", "/v1/chats", { token: box.token, body });
const text = (to: string) => ({ to, idempotency_key: `k-${uniq()}`, type: "text", text: "Yes, until six." });
const setState = (state: string) => db.prepare("UPDATE door SET state = ? WHERE one = 1").bind(state).run();

/** A clients' gateway and its one box, the door still as it was born. */
async function newLine(lineMode: string | undefined = "clients") {
  const g = setup({ db, config: { ...LINE_CONFIG, lineMode } });
  return { g, box: await g.enrollCity() };
}
/** The door open since T0, and one person who wrote a minute later; the clock a second after that. */
async function talking() {
  const l = await newLine();
  expect((await door(l.g, l.box, { state: "open" })).status).toBe(200);
  l.g.clock.now += 60;
  const who = person();
  await l.g.sayAs(who, "Good morning, are you open today?");
  l.g.clock.now += 1;
  return { ...l, who };
}
type Talk = Awaited<ReturnType<typeof talking>>;

interface EchoOpts {
  wamid?: string;
  ts?: number | null;
  pnid?: string;
  type?: string;
  extra?: Record<string, unknown>;
  body?: string;
}
/** Meta's report of a line the office typed, to these ids; one left out is deleted, as Meta omits it. */
function echo(to: Ids, o: EchoOpts = {}, from: unknown = textFixture) {
  const p = JSON.parse(JSON.stringify(from)) as any;
  const value = p.entry[0].changes[0].value;
  value.metadata.phone_number_id = o.pnid ?? PNID;
  const m = value.message_echoes[0];
  const contact = value.contacts?.[0] ?? {};
  for (const [id, field, inContact] of [[to.wa, "to", "wa_id"], [to.user, "to_user_id", "user_id"]] as const) {
    if (id) {
      m[field] = id;
      contact[inContact] = id;
    } else {
      delete m[field];
      delete contact[inContact];
    }
  }
  m.id = o.wamid ?? `wamid.APP${uniq()}`;
  if (o.ts === null) delete m.timestamp;
  else m.timestamp = String(o.ts ?? T0);
  if (o.body !== undefined) m.text.body = o.body;
  if (o.type) {
    delete m[m.type];
    Object.assign(m, { type: o.type, ...o.extra });
  }
  return p;
}
/** The office types to this person now. */
async function officeTypes(g: Gateway, to: Ids, o: EchoOpts = {}) {
  expect((await g.webhook(echo(to, { ts: g.clock.now, ...o }))).status).toBe(200);
}
const whoseIn = async (g: Gateway, box: City, who: Person) =>
  (await g.window(box)).body.windows.find((w: any) => w.user_id === who.user)?.whose;
/** What a send to them gets now: "sent", or the code of its refusal. */
async function answered(g: Gateway, box: City, who: Person): Promise<string> {
  const r = await g.send(box, text(who.user));
  return r.status === 200 ? "sent" : r.body.error;
}
const marks = async (kind: string | null = null) =>
  (await db.prepare("SELECT COUNT(*) AS n FROM chats WHERE ?1 IS NULL OR whose = ?1").bind(kind).first<{ n: number }>())!.n;
const wholeStore = async () =>
  JSON.stringify(await Promise.all([...TABLES, "door"].map(async (t) => (await db.prepare(`SELECT * FROM ${t}`).all()).results)));

describe("a line the office types", () => {
  it("makes the chat the office's: no answer goes out, and nothing of the line is kept or handed on", async () => {
    const { g, box, who } = await talking();
    expect(await whoseIn(g, box, who)).toBe("assistant");
    const said = `secret-${uniq()}`;
    await officeTypes(g, who, { body: said });
    expect(await whoseIn(g, box, who)).toBe("office");
    const calls = g.graph.calls.length;
    expect(await g.send(box, text(who.user))).toMatchObject({ status: 422, body: { error: "office_chat" } });
    expect(g.graph.calls).toHaveLength(calls);
    expect(await wholeStore()).not.toContain(said);
    expect((await g.inbox(box)).body.deliveries).toHaveLength(1);
    expect(await g.stat("office_lines")).toBe(1);
    expect([await g.stat("ignored_changes"), await g.stat("dropped_wrong_number")]).toEqual([0, 0]);
  });

  it.each([
    ["an edit", (to: Ids, ts: number) => echo(to, { ts }, editFixture)],
    ["a deletion", (to: Ids, ts: number) => echo(to, { ts }, revokeFixture)],
    ["a picture", (to: Ids, ts: number) => echo(to, { ts, type: "image", extra: { image: { id: "1", caption: "the menu" } } })],
    ["a type of next year", (to: Ids, ts: number) => echo(to, { ts, type: "hologram" })],
  ])("%s by hand counts as well", async (_name, notice) => {
    const { g, box, who } = await talking();
    expect((await g.webhook(notice(who, g.clock.now))).status).toBe(200);
    expect(await answered(g, box, who)).toBe("office_chat");
  });

  it("GET /v1/window tells how many lines the office typed in the last 24 hours, and when it was last in the chat", async () => {
    const { g, box, who } = await talking();
    const seen = async () => {
      const w = (await g.window(box)).body.windows.find((x: any) => x.user_id === who.user);
      return [w.whose, w.office_lines, w.office_last];
    };
    expect(await seen()).toEqual(["assistant", 0, null]);
    const typed = g.clock.now;
    const wamid = `wamid.APP${uniq()}`;
    await officeTypes(g, who, { wamid });
    await officeTypes(g, who, { wamid, ts: typed }); // Meta's second copy
    await officeTypes(g, who, { ts: typed });
    g.clock.now += 5;
    await chat(g, box, { to: who.user, whose: "assistant" });
    expect(await seen()).toEqual(["assistant", 2, typed]);
    for (let day = 0; day < 2; day++) {
      g.clock.now += DAY;
      await g.gateway.maintain();
    }
    await g.sayAs(who, "hello again");
    expect(await seen()).toEqual(["assistant", 0, typed]);
    await chat(g, box, { to: who.user, whose: "office", keep: true });
    expect(await seen()).toEqual(["office", 0, g.clock.now]);
  });

  it("in Meta's other shape, with the number alone, counts for somebody known and for somebody not yet known", async () => {
    const { g, box, who } = await talking();
    const later = person();
    for (const p of [who, later]) expect((await g.webhook(echo({ wa: p.wa }, { ts: g.clock.now }, numberFixture))).status).toBe(200);
    g.clock.now += 1;
    await g.sayAs(later, "hello");
    expect([await answered(g, box, who), await answered(g, box, later)]).toEqual(["office_chat", "office_chat"]);
  });

  it("names the person by Meta's id when it names another's number beside it", async () => {
    const { g, box, who } = await talking();
    const other = person();
    await g.sayAs(other, "hello");
    g.clock.now += 1;
    await officeTypes(g, { user: who.user, wa: other.wa });
    expect([await answered(g, box, who), await answered(g, box, other)]).toEqual(["office_chat", "sent"]);
  });

  it("counts by the hour of the line, not of the notice", async () => {
    const { g, box, who } = await talking();
    g.clock.now += 100;
    const typed = g.clock.now;
    g.clock.now += 100;
    await chat(g, box, { to: who.user, whose: "assistant" });
    g.clock.now += 100;
    await officeTypes(g, who, { ts: typed });
    expect(await answered(g, box, who)).toBe("sent");
    await officeTypes(g, who, { ts: typed + 101 });
    expect(await answered(g, box, who)).toBe("office_chat");
  });

  it.each([["ahead of our clock", 3 * HOUR], ["without an hour", null]])("one stamped %s counts from now, so the owner's word after it holds", async (_name, ahead) => {
    const { g, box, who } = await talking();
    await officeTypes(g, who, { ts: ahead === null ? null : g.clock.now + ahead });
    expect(await answered(g, box, who)).toBe("office_chat");
    g.clock.now += 5;
    await chat(g, box, { to: who.user, whose: "assistant" });
    expect(await answered(g, box, who)).toBe("sent");
  });

  it.each(["never opened", "closed", "held"])("holds with the door %s, and for somebody who has not written yet", async (state) => {
    const { g, box } = await newLine();
    if (state !== "never opened") {
      await door(g, box, { state: "open" });
      await setState(state);
    }
    const [byUser, byNumber, untouched] = [person(), person(), person()];
    await officeTypes(g, { user: byUser.user });
    await officeTypes(g, { wa: `+${byNumber.wa}` });
    if (state === "held") await setState("closed");
    g.clock.now += 10;
    await door(g, box, { state: "open" });
    g.clock.now += 10;
    for (const who of [byUser, byNumber, untouched]) await g.sayAs(who, "hello");
    expect([await answered(g, box, byUser), await answered(g, box, byNumber), await answered(g, box, untouched)])
      .toEqual(["office_chat", "office_chat", "sent"]);
  });

  it("holds for a person under an id Meta has since replaced", async () => {
    const { g, box, who } = await talking();
    const next = person();
    await g.webhook(changeAs("user_changed_number", { from: who.wa, previousUser: who.user, newUser: next.user, newWa: next.wa },
      { wamid: `wamid.IN${uniq()}`, ts: g.clock.now }));
    await officeTypes(g, next);
    g.clock.now += 1;
    await g.sayAs(next, "me again");
    expect(await answered(g, box, next)).toBe("office_chat");
  });

  it("to a number alone is not for who had it before Meta replaced their id, but for its next holder", async () => {
    const { g, box, who } = await talking();
    const [next, heir] = [bsuid(), { wa: who.wa, user: bsuid() }];
    await g.webhook(changeAs("user_changed_user_id", { previousUser: who.user, newUser: next }, { wamid: `wamid.IN${uniq()}`, ts: g.clock.now }));
    g.clock.now += 1;
    expect((await g.webhook(echo({ wa: who.wa }, { ts: g.clock.now }, numberFixture))).status).toBe(200);
    g.clock.now += 1;
    await g.sayAs({ user: next }, "me again");
    await g.sayAs(heir, "hello, this number is mine now");
    expect([await answered(g, box, { ...who, user: next }), await answered(g, box, heir)]).toEqual(["sent", "office_chat"]);
  });

  it("is written down although the box has 5,000 waiting", async () => {
    const { g, box, who } = await talking();
    await db.prepare(`WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < 5000)
      INSERT INTO deliveries (city_id, received_at, kind, wamid, body) SELECT ?1, ?2, 'message', 'wamid.FULL' || i, '{}' FROM n`).bind(box.id, T0).run();
    await officeTypes(g, who);
    expect(await answered(g, box, who)).toBe("office_chat");
  });

  it("in one notice with the client's answer to it, listed after that answer, still counts", async () => {
    const { g, box, who } = await talking();
    await door(g, box, { quiet_days: 1 });
    await officeTypes(g, who);
    g.clock.now += 2 * DAY;
    const p = textAs(who, "thank you", { wamid: `wamid.IN${uniq()}`, ts: g.clock.now }) as any;
    p.entry[0].changes.push(echo(who, { ts: g.clock.now - 20 }).entry[0].changes[0]);
    expect((await g.webhook(p)).status).toBe(200);
    expect(await answered(g, box, who)).toBe("office_chat");
  });

  it("for another number, or naming nobody, or without an id, marks nothing", async () => {
    const { g, box, who } = await talking();
    await officeTypes(g, who, { pnid: "999999999999999" });
    expect(await g.stat("dropped_wrong_number")).toBe(1);
    await officeTypes(g, {});
    const noId = echo(who, { ts: g.clock.now });
    delete noId.entry[0].changes[0].value.message_echoes[0].id;
    const noList = echo(who, { ts: g.clock.now });
    noList.entry[0].changes[0].value.message_echoes = "x";
    for (const p of [noId, noList]) expect((await g.webhook(p)).status).toBe(200);
    expect(await marks("office")).toBe(0);
    expect(await answered(g, box, who)).toBe("sent");
  });
});

describe("a line of ours that Meta reports as if typed in the app", () => {
  it("is not the office's, before, during or after our send has its answer", async () => {
    const { g, box, who } = await talking();
    let during: unknown[] = [];
    g.graph.hooks.onSend = async (wamid) => {
      g.graph.hooks.onSend = null;
      await officeTypes(g, who, { wamid });
      during = [await whoseIn(g, box, who), await answered(g, box, who)];
    };
    const r = await g.send(box, text(who.user));
    expect(r.status).toBe(200);
    expect(during).toEqual(["assistant", "sent"]);
    expect(await whoseIn(g, box, who)).toBe("assistant");
    await officeTypes(g, who, { wamid: r.body.message_id });
    expect(await answered(g, box, who)).toBe("sent");
    expect(await marks("office")).toBe(0);
  });

  /** Runs `during` while a send is on its way to Meta, whatever Meta then answers. */
  function onTheWay(g: Gateway, during: () => Promise<unknown>) {
    const real = g.deps.fetch;
    g.deps.fetch = (async (...a: Parameters<typeof fetch>) => {
      g.deps.fetch = real;
      await during();
      return real(...a);
    }) as typeof fetch;
  }

  it.each([
    ["goes out", null, "sent"],
    ["is refused by Meta", { status: 400, body: { error: { code: 100 } } }, "meta_error"],
    ["ends without an answer", "network" as const, "outcome_unknown"],
  ])("a line the office types while a send of ours %s is the office's as soon as that send has ended", async (_name, failure, ends) => {
    const { g, box, who } = await talking();
    if (failure) g.graph.failNext(failure as any);
    onTheWay(g, () => officeTypes(g, who));
    expect(await answered(g, box, who)).toBe(ends);
    expect(await whoseIn(g, box, who)).toBe("office");
    expect(await answered(g, box, who)).toBe("office_chat");
  });

  it("a send to somebody else leaves no question about this chat", async () => {
    const { g, box, who } = await talking();
    const other = person();
    await g.sayAs(other, "hello");
    let during: unknown;
    onTheWay(g, async () => {
      await officeTypes(g, who);
      during = await answered(g, box, who);
    });
    expect(await answered(g, box, other)).toBe("sent");
    expect(during).toBe("office_chat");
  });

  it("a send whose Worker died holds the question open for a minute and no longer", async () => {
    const { g, box, who } = await talking();
    await db.prepare(`INSERT INTO sends (city_id, idempotency_key, wamid, state, type, created_at, conversation_id)
      VALUES (?1, 'dead', NULL, 'claimed', 'text', ?2, ?3)`).bind(box.id, g.clock.now, who.user).run();
    await officeTypes(g, who);
    g.clock.now += SEND_CLAIM_STALE_SECONDS - 1;
    expect(await whoseIn(g, box, who)).toBe("assistant");
    g.clock.now += 1;
    expect(await whoseIn(g, box, who)).toBe("office");
    expect(await answered(g, box, who)).toBe("office_chat");
  });

  it("a send that began after the report does not hold the question open", async () => {
    const { g, box, who } = await talking();
    onTheWay(g, async () => {
      await officeTypes(g, who);
      g.clock.now += 6;
      await db.prepare(`INSERT INTO sends (city_id, idempotency_key, wamid, state, type, created_at, conversation_id)
        VALUES (?1, 'later', NULL, 'claimed', 'text', ?2, ?3)`).bind(box.id, g.clock.now, who.user).run();
    });
    expect(await answered(g, box, who)).toBe("sent");
    expect(await answered(g, box, who)).toBe("office_chat");
  });

  it("is not the office's when the clock of the report's Worker is a second behind the send's", async () => {
    const { g, box, who } = await talking();
    let during: unknown;
    g.graph.hooks.onSend = async (wamid) => {
      g.graph.hooks.onSend = null;
      g.clock.now -= 1;
      await officeTypes(g, who, { wamid });
      g.clock.now += 1;
      during = await answered(g, box, who);
    };
    expect([await answered(g, box, who), during, await marks("office")]).toEqual(["sent", "sent", 0]);
  });

  it("a quote Meta refuses is not sent again plain when the office typed meanwhile: nothing of ours was sent, so the line is theirs", async () => {
    const { g, box, who } = await talking();
    const { wamid } = await g.sayAs(who, "and tomorrow?");
    onTheWay(g, () => officeTypes(g, who));
    g.graph.failNext({ status: 400, body: { error: { code: 100 } } });
    expect((await g.send(box, { ...text(who.user), context: { message_id: wamid } })).body.error).toBe("meta_error");
    expect(g.graph.sends()).toHaveLength(1);
    expect(await answered(g, box, who)).toBe("office_chat");
  });

  it("the owner's own mark waits for no send", async () => {
    const { g, box, who } = await talking();
    let during: unknown;
    onTheWay(g, async () => {
      await chat(g, box, { to: who.user, whose: "office" });
      during = await answered(g, box, who);
    });
    expect(await answered(g, box, who)).toBe("sent");
    expect(during).toBe("office_chat");
  });

  it("the office's earlier line stands when a later report turns out to be ours", async () => {
    const { g, box, who } = await talking();
    g.graph.hooks.onSend = async (wamid) => {
      g.graph.hooks.onSend = null;
      await officeTypes(g, who);
      g.clock.now += 1;
      await officeTypes(g, who, { wamid });
    };
    expect((await g.send(box, text(who.user))).status).toBe(200);
    expect(await marks("office")).toBe(1);
    expect(await answered(g, box, who)).toBe("office_chat");
  });
});

describe("what else the app sends", () => {
  it.each([
    ["contacts", contactsFixture, "dropped_contacts"],
    ["history", historyFixture, "dropped_history"],
    ["a file of an old chat, which Meta puts under message_echoes", historyMediaFixture, "dropped_history"],
  ])("%s: counted and dropped, and no chat changes hands", async (_name, fixture, counter) => {
    const { g, box } = await newLine();
    const before = await wholeStore();
    expect((await g.webhook(fixture)).status).toBe(200);
    expect([await g.stat(counter), await g.stat("ignored_changes"), await g.stat("office_lines")]).toEqual([1, 0, 0]);
    await db.prepare("DELETE FROM stats").run();
    expect(await wholeStore()).toBe(before);
    expect((await g.inbox(box)).body.deliveries).toEqual([]);
    const elsewhere = JSON.parse(JSON.stringify(fixture));
    elsewhere.entry[0].changes[0].value.metadata.phone_number_id = "999999999999999";
    await g.webhook(elsewhere);
    expect([await g.stat(counter), await g.stat("dropped_wrong_number")]).toEqual([0, 1]);
  });

  it("a history notice of Meta's full 3 MB is counted and dropped as well, and not refused for Meta to send again", async () => {
    const { g } = await newLine();
    const p = JSON.parse(JSON.stringify(historyFixture));
    p.entry[0].changes[0].value.history[0].threads[0].messages[0].text.body = "x".repeat(3 * 1024 * 1024 - 5000);
    expect((await g.webhook(p)).status).toBe(200);
    expect(await g.stat("dropped_history")).toBe(1);
    expect((await setup({ db }).webhook(p)).status).toBe(413); // the Dynasty number's cap, as before
    p.entry[0].changes[0].value.history[0].threads[0].messages[0].text.body = "x".repeat(3 * 1024 * 1024);
    expect((await g.webhook(p)).status).toBe(413);
  });

  it("the Dynasty number's gateway ignores and counts all of it as before", async () => {
    const g = setup({ db });
    for (const p of [echo(person()), contactsFixture, historyFixture, historyMediaFixture]) expect((await g.webhook(p)).status).toBe(200);
    expect(await g.stat("ignored_changes")).toBe(4);
    for (const s of ["office_lines", "dropped_contacts", "dropped_history"]) expect(await g.stat(s)).toBe(0);
    expect(await marks()).toBe(0);
  });

  it("the log names no person, number or word", async () => {
    const { g, who } = await talking();
    await officeTypes(g, who, { body: "secret" });
    await g.webhook(contactsFixture);
    const logs = JSON.stringify(g.logs);
    expect(logs).toContain("webhook");
    for (const s of [who.wa, who.user, "secret", "A Client", "16505551234"]) expect(logs).not.toContain(s);
  });
});

describe("who wrote while the door was shut", () => {
  it("is noted with the hour of the last line, and without a word or a name", async () => {
    const { g } = await newLine();
    const who = person();
    const said = `secret-${uniq()}`;
    await g.sayAs(who, said, { name: `name-${said}` });
    g.clock.now += 60;
    await g.sayAs(who, said);
    await g.sayAs(who, said, { ts: T0 + 30 });
    expect((await db.prepare("SELECT id, whose, since FROM chats").all()).results).toEqual([{ id: who.user, whose: "client", since: T0 + 60 }]);
    expect(await wholeStore()).not.toContain(said);
  });
});

describe("quiet days", () => {
  it("the figure is off at birth, set and read by the box, each figure changed alone", async () => {
    const { g, box } = await newLine();
    expect((await door(g, box)).body.figures).toEqual({ lines: 3, day: 500, quiet_days: null });
    expect((await door(g, box, { quiet_days: 3 })).body.figures).toEqual({ lines: 3, day: 500, quiet_days: 3 });
    expect((await door(g, box, { day: null })).body.figures).toEqual({ lines: 3, day: null, quiet_days: 3 });
    expect((await door(g, box, { state: "open", quiet_days: 365 })).body).toMatchObject({ state: "open", figures: { quiet_days: 365 } });
    expect((await door(g, box, { quiet_days: null })).body.figures).toEqual({ lines: 3, day: null, quiet_days: null });
  });
  it.each([0, -1, 366, 1.5, "3", true])("refuses %j and changes nothing", async (quiet_days) => {
    const { g, box } = await newLine();
    expect(await door(g, box, { quiet_days })).toMatchObject({ status: 400, body: { error: "bad_request" } });
    expect((await door(g, box)).body.figures.quiet_days).toBeNull();
  });

  /** So many days go by (less a second or so), the client writes, and this is what an answer gets. */
  async function writesAfter(t: Talk, days: number, less = 0) {
    t.g.clock.now += days * DAY - less;
    await t.g.sayAs(t.who, "hello again");
    return answered(t.g, t.box, t.who);
  }

  it("off: a chat of the office's stays theirs, however long nobody writes", async () => {
    const t = await talking();
    await officeTypes(t.g, t.who);
    expect(await writesAfter(t, 300)).toBe("office_chat");
  });

  it.each([["is the assistant's to answer", 0, "sent", "assistant"], ["one second earlier is still the office's", 1, "office_chat", "office"]])(
    "the client's line after so many quiet days %s", async (_name, less, gets, whose) => {
      const t = await talking();
      await door(t.g, t.box, { quiet_days: 3 });
      await officeTypes(t.g, t.who);
      expect(await writesAfter(t, 3, less)).toBe(gets);
      expect(await whoseIn(t.g, t.box, t.who)).toBe(whose);
    });

  it("stays the assistant's with the client's next lines, until the office types again", async () => {
    const t = await talking();
    await door(t.g, t.box, { quiet_days: 3 });
    await officeTypes(t.g, t.who);
    expect(await writesAfter(t, 4)).toBe("sent");
    expect(await writesAfter(t, 1)).toBe("sent");
    t.g.clock.now += 5;
    await officeTypes(t.g, t.who);
    expect(await answered(t.g, t.box, t.who)).toBe("office_chat");
    expect(await writesAfter(t, 1)).toBe("office_chat");
    expect(await writesAfter(t, 3)).toBe("sent");
  });

  it("a client who writes in between starts the count anew, the door open or shut: who waits for the office stays the office's", async () => {
    const t = await talking();
    await door(t.g, t.box, { quiet_days: 3 });
    await officeTypes(t.g, t.who);
    expect(await writesAfter(t, 2)).toBe("office_chat");
    await door(t.g, t.box, { state: "closed" });
    expect(await writesAfter(t, 2)).toBe("door_closed");
    await door(t.g, t.box, { state: "open" });
    expect(await writesAfter(t, 2)).toBe("office_chat");
    expect(await writesAfter(t, 3)).toBe("sent");
  });

  it("the office's line that led to the client's answer wins, also when Meta reports it after that answer", async () => {
    const t = await talking();
    await door(t.g, t.box, { quiet_days: 3 });
    await officeTypes(t.g, t.who);
    t.g.clock.now += 10 * DAY;
    const typed = t.g.clock.now;
    t.g.clock.now += 20;
    await t.g.sayAs(t.who, "yes, I am coming");
    await officeTypes(t.g, t.who, { ts: typed });
    expect(await answered(t.g, t.box, t.who)).toBe("office_chat");
  });

  it("a chat handed over comes back; one the owner keeps never does, whatever the office types, until the owner gives it back", async () => {
    const t = await talking();
    await door(t.g, t.box, { quiet_days: 3 });
    expect((await chat(t.g, t.box, { to: t.who.user, whose: "office" })).body).toEqual({ whose: "office", since: t.g.clock.now });
    expect(await writesAfter(t, 3)).toBe("sent");
    expect((await chat(t.g, t.box, { to: t.who.wa, whose: "office", keep: true })).body).toEqual({ whose: "office", since: t.g.clock.now, kept: true });
    expect(await writesAfter(t, 30)).toBe("office_chat");
    await officeTypes(t.g, t.who);
    expect(await writesAfter(t, 30)).toBe("office_chat");
    expect((await chat(t.g, t.box, { to: t.who.user, whose: "office" })).body).toEqual({ whose: "office", since: t.g.clock.now, kept: true });
    expect(await writesAfter(t, 30)).toBe("office_chat");
    t.g.clock.now += 1;
    expect((await chat(t.g, t.box, { to: t.who.user, whose: "assistant" })).body).toEqual({ whose: "assistant", since: t.g.clock.now });
    expect(await answered(t.g, t.box, t.who)).toBe("sent");
    t.g.clock.now += 1;
    await officeTypes(t.g, t.who);
    expect(await writesAfter(t, 3)).toBe("sent");
  });

  it("a new person's first message that Meta withholds is a line of theirs here too", async () => {
    const { g, box } = await newLine();
    const who = person();
    await door(g, box, { state: "open", quiet_days: 3 });
    await officeTypes(g, who);
    g.clock.now += 3 * DAY;
    const p = textAs(who, "x", { wamid: `wamid.IN${uniq()}`, ts: g.clock.now }) as any;
    const m = p.entry[0].changes[0].value.messages[0];
    delete m.text;
    Object.assign(m, { type: "unsupported", errors: [{ code: 131060 }] });
    expect((await g.webhook(p)).status).toBe(200);
    expect(await answered(g, box, who)).toBe("sent");
  });

  it("a keep whose hour is before the return, and which the box brings after it, holds", async () => {
    const t = await talking();
    await door(t.g, t.box, { quiet_days: 3 });
    await officeTypes(t.g, t.who);
    const word = t.g.clock.now + DAY;
    expect(await writesAfter(t, 4)).toBe("sent");
    expect((await chat(t.g, t.box, { to: t.who.user, whose: "office", keep: true, since: word })).body).toEqual({ whose: "office", since: word, kept: true });
    expect(await answered(t.g, t.box, t.who)).toBe("office_chat");
    expect(await writesAfter(t, 30)).toBe("office_chat");
  });

  it("a keep given in the minute before the office's own line holds", async () => {
    const t = await talking();
    await door(t.g, t.box, { quiet_days: 3 });
    t.g.clock.now += 60;
    await officeTypes(t.g, t.who);
    expect((await chat(t.g, t.box, { to: t.who.user, whose: "office", keep: true, since: t.g.clock.now - 30 })).body).toMatchObject({ kept: true });
    expect(await writesAfter(t, 30)).toBe("office_chat");
  });

  it("a keep for a number that has not written yet holds from their first line on", async () => {
    const { g, box } = await newLine();
    const who = person();
    await door(g, box, { state: "open", quiet_days: 1 });
    expect((await chat(g, box, { to: `+${who.wa}`, whose: "office", keep: true })).status).toBe(200);
    for (let i = 0; i < 2; i++) {
      g.clock.now += 40 * DAY;
      await g.sayAs(who, "hello");
      expect(await answered(g, box, who)).toBe("office_chat");
    }
  });

  it.each([[{ whose: "assistant", keep: true }], [{ whose: "office", keep: "yes" }], [{ whose: "kept" }], [{ whose: "client" }]])("refuses %j", async (body) => {
    const { g, box, who } = await talking();
    expect((await chat(g, box, { to: who.user, ...body })).status).toBe(400);
    expect(await answered(g, box, who)).toBe("sent");
  });
});

const list = async (g: Gateway, box: City) => {
  const r = await g.call("GET", "/v1/chats", { token: box.token });
  expect(r.status).toBe(200);
  return r.body.chats;
};

describe("one person, whichever id a mark was made under", () => {
  const changesNumber = (g: Gateway, from: Person, to: Person) =>
    g.webhook(changeAs("user_changed_number", { from: from.wa, previousUser: from.user, newUser: to.user, newWa: to.wa },
      { wamid: `wamid.IN${uniq()}`, ts: g.clock.now }));

  it("a report names the number too: the list shows its last digits, and a keep under it is no second entry", async () => {
    const { g, box } = await newLine();
    const never = person();
    await officeTypes(g, never);
    expect(await list(g, box)).toEqual([{ to: never.user, ends: never.wa.slice(-4), kept: false, since: T0 }]);
    await chat(g, box, { to: never.wa, whose: "office", keep: true });
    expect(await list(g, box)).toEqual([{ to: never.user, ends: never.wa.slice(-4), kept: true, since: T0 }]);
  });

  it("a keep under the number from before the first report or line is the same person's", async () => {
    const { g, box } = await newLine();
    const [typedTo, wrote] = [person(), person()];
    for (const p of [typedTo, wrote]) await chat(g, box, { to: p.wa, whose: "office", keep: true });
    await officeTypes(g, typedTo);
    await g.sayAs(wrote, "hello");
    expect((await list(g, box)).map((c: any) => [c.to, c.kept])).toEqual([[typedTo.user, true], [wrote.user, true]].sort());
  });

  it("the keep of somebody the door never took ends by the number, given back at once or weeks later", async () => {
    const { g, box } = await newLine();
    const [typedTo, wrote] = [person(), person()];
    await officeTypes(g, typedTo);
    await chat(g, box, { to: typedTo.user, whose: "office", keep: true });
    await g.sayAs(wrote, "hello");
    await chat(g, box, { to: wrote.wa, whose: "office", keep: true });
    g.clock.now += 1;
    await chat(g, box, { to: typedTo.wa, whose: "assistant" });
    expect((await list(g, box)).map((c: any) => c.to)).toEqual([wrote.user]);
    for (let day = 0; day < 20; day++) {
      g.clock.now += DAY;
      await g.gateway.maintain();
    }
    expect(await list(g, box)).toEqual([{ to: wrote.user, ends: wrote.wa.slice(-4), kept: true, since: T0 }]);
    await chat(g, box, { to: wrote.wa, whose: "assistant" });
    expect([await list(g, box), await marks("kept")]).toEqual([[], 0]);
  });

  it("the number of somebody with no such mark is forgotten after 8 days as before", async () => {
    const { g } = await newLine();
    await g.sayAs(person(), "hello");
    g.clock.now += 9 * DAY;
    await g.gateway.maintain();
    expect((await db.prepare("SELECT * FROM marks").all()).results).toEqual([]);
  });

  it("a Brazilian mobile number is one person in either spelling, before Meta names them too", async () => {
    const { g, box } = await newLine();
    const [long, short] = ["5531987654321", "553187654321"];
    await chat(g, box, { to: short, whose: "office" });
    await chat(g, box, { to: long, whose: "office", keep: true });
    expect(await list(g, box)).toEqual([{ to: long, ends: "4321", kept: true, since: T0 }]);
    const who = { wa: short, user: bsuid() };
    await officeTypes(g, who);
    expect(await list(g, box)).toEqual([{ to: who.user, ends: "4321", kept: true, since: T0 }]);
    g.clock.now += 1;
    expect((await chat(g, box, { to: long, whose: "assistant" })).body).toEqual({ whose: "assistant", since: T0 + 1 });
    expect([await list(g, box), await marks("kept")]).toEqual([[], 0]);
  });

  it("a keep made under the number holds when the person changes the number", async () => {
    const { g, box } = await newLine();
    const [who, next] = [person(), person()];
    await chat(g, box, { to: who.wa, whose: "office", keep: true });
    await door(g, box, { state: "open" });
    g.clock.now += 1;
    await g.sayAs(who, "hello");
    expect(await answered(g, box, who)).toBe("office_chat");
    await changesNumber(g, who, next);
    g.clock.now += 1;
    await g.sayAs(next, "me again");
    expect(await answered(g, box, next)).toBe("office_chat");
    expect(await list(g, box)).toEqual([{ to: who.user, ends: next.wa.slice(-4), kept: true, since: T0 }]);
  });

  it("a keep made under the number stays with who had it when they first wrote, also when the number is somebody else's later", async () => {
    const { g, box } = await newLine();
    const who = person();
    await chat(g, box, { to: who.wa, whose: "office", keep: true });
    await door(g, box, { state: "open" });
    g.clock.now += 1;
    await g.sayAs(who, "hello");
    g.clock.now += 1;
    const heir = { wa: who.wa, user: bsuid() };
    for (const p of [heir, { user: who.user }]) await g.sayAs(p, "hello");
    expect([await answered(g, box, heir), await answered(g, box, who)]).toEqual(["sent", "office_chat"]);
  });

  it("a keep under the new number, made before Meta told of the change, ends by the person's id", async () => {
    const { g, box, who } = await talking();
    const next = person();
    await chat(g, box, { to: next.wa, whose: "office", keep: true });
    await changesNumber(g, who, next);
    expect(await answered(g, box, who)).toBe("office_chat");
    g.clock.now += 1;
    await chat(g, box, { to: who.user, whose: "assistant" });
    expect([await answered(g, box, who), await list(g, box), await marks("kept")]).toEqual(["sent", [], 0]);
  });

  it("a keep holds that Meta shows to be theirs only after the quiet days brought the chat back", async () => {
    const { g, box } = await newLine();
    const who = person();
    await chat(g, box, { to: who.wa, whose: "office", keep: true });
    await door(g, box, { state: "open", quiet_days: 3 });
    await officeTypes(g, { user: who.user });
    g.clock.now += 4 * DAY;
    await g.sayAs({ user: who.user }, "hello");
    g.clock.now += 1;
    await g.sayAs(who, "hello?");
    expect(await answered(g, box, who)).toBe("office_chat");
    await g.gateway.maintain();
    expect(await list(g, box)).toEqual([{ to: who.user, ends: who.wa.slice(-4), kept: true, since: T0 }]);
  });

  it("the number of somebody given back is forgotten after 8 days as before", async () => {
    const { g, box } = await newLine();
    const who = person();
    await officeTypes(g, who);
    g.clock.now += 1;
    await chat(g, box, { to: who.user, whose: "assistant" });
    g.clock.now += 9 * DAY;
    await g.gateway.maintain();
    expect((await db.prepare("SELECT * FROM marks").all()).results).toEqual([]);
  });

  it("the office's line to somebody not taken yet holds when they change the number before they write", async () => {
    const { g, box } = await newLine();
    const [who, next] = [person(), person()];
    await officeTypes(g, who);
    await changesNumber(g, who, next);
    await door(g, box, { state: "open" });
    g.clock.now += 1;
    await g.sayAs(next, "hello");
    expect(await answered(g, box, next)).toBe("office_chat");
  });
});

describe("GET /v1/chats", () => {
  it("lists every chat that is the office's now, the oldest first, each person once", async () => {
    const { g, box, who } = await talking();
    const [never, unnumbered, back, mine] = [person(), person(), person(), person()];
    const at = g.clock.now;
    await chat(g, box, { to: never.wa, whose: "office", keep: true, since: at - 40 });
    await officeTypes(g, { user: unnumbered.user }, { ts: at - 30 });
    await officeTypes(g, who, { ts: at - 20 });
    await chat(g, box, { to: who.wa, whose: "office", since: at - 10 });
    await officeTypes(g, back, { ts: at - 5 });
    await chat(g, box, { to: back.user, whose: "assistant" });
    await g.sayAs(mine, "hello");
    expect(await list(g, box)).toEqual([
      { to: never.wa, ends: never.wa.slice(-4), kept: true, since: at - 40 },
      { to: unnumbered.user, ends: unnumbered.user.slice(-4), kept: false, since: at - 30 },
      { to: who.user, ends: who.wa.slice(-4), kept: false, since: at - 10 },
    ]);
    // Once the kept number writes, its entry goes by the person's conversation_id, and stays one.
    await g.sayAs(never, "hello");
    await officeTypes(g, never);
    expect((await list(g, box)).filter((c: any) => c.ends === never.wa.slice(-4)))
      .toEqual([{ to: never.user, ends: never.wa.slice(-4), kept: true, since: at }]);
  });

  it("shows once a person who wrote to a shut door and is marked by number and by user id", async () => {
    const { g, box } = await newLine();
    const who = person();
    await g.sayAs(who, "hello");
    await officeTypes(g, who);
    await chat(g, box, { to: who.wa, whose: "office", keep: true });
    expect(await list(g, box)).toEqual([{ to: who.user, ends: who.wa.slice(-4), kept: true, since: T0 }]);
  });

  it("is the one box's alone, and of the clients' mode alone", async () => {
    const { g, box } = await talking();
    const other = await g.enrollCity();
    expect(await g.call("GET", "/v1/chats", { token: other.token })).toMatchObject({ status: 403, body: { error: "other_box" } });
    expect((await g.call("GET", "/v1/chats")).status).toBe(401);
    expect(await list(g, box)).toEqual([]);
    expect((await setup({ db }).call("GET", "/v1/chats", { token: box.token })).status).toBe(404);
  });
});

describe("the store", () => {
  it("the daily cleaning leaves one line of the office's for each chat, and the chat theirs", async () => {
    const { g, box, who } = await talking();
    const other = person();
    await chat(g, box, { to: other.user, whose: "office", keep: true });
    for (let i = 0; i < 3; i++) {
      await officeTypes(g, who);
      g.clock.now += 60;
    }
    await g.gateway.maintain();
    expect(await marks("office")).toBe(3);
    g.clock.now += 2 * DAY;
    await g.gateway.maintain();
    expect([await marks("office"), await marks("kept"), await marks("client")]).toEqual([1, 1, 1]);
    // Meta's id of a line has the number in it: it goes with the day in which it can still be needed.
    expect(await wholeStore()).not.toContain("wamid.APP");
    for (const w of [who, other]) await g.sayAs(w, "hello");
    expect([await answered(g, box, who), await answered(g, box, other)]).toEqual(["office_chat", "office_chat"]);
  });

  it("a line writes as many rows as the one before it, however many the office typed that day", async () => {
    let written = 0;
    const counting = {
      prepare: (q: string) => db.prepare(q),
      batch: async (s: D1PreparedStatement[]) => {
        const done = await db.batch(s);
        written += done.reduce((n, r) => n + r.meta.changes, 0);
        return done;
      },
    } as unknown as D1Database;
    const g = setup({ db: counting, config: { lineMode: "clients" } });
    await door(g, await g.enrollCity(), { state: "open" });
    const cost = async (act: () => Promise<unknown>) => {
      g.clock.now += 1;
      written = 0;
      await act();
      return written;
    };
    const who = person();
    const typed = () => cost(() => officeTypes(g, who));
    const said = () => cost(() => g.sayAs(who, "and?"));
    await said();
    const before = [await typed(), await said()];
    for (let i = 0; i < 5; i++) await typed();
    expect([await typed(), await said()]).toEqual(before);
  });

  it("migration 0011 keeps every mark and figure from before it", async () => {
    const old = env.MIGRATION_DB;
    const all = env.TEST_MIGRATIONS;
    const at = all.findIndex((m) => m.name.startsWith("0011"));
    expect(at).toBeGreaterThan(0);
    await applyD1Migrations(old, all.slice(0, at));
    await old.batch([
      old.prepare("INSERT INTO chats (id, whose, since) VALUES ('US.1', 'office', 5), ('US.2', 'assistant', 7)"),
      old.prepare("UPDATE door SET lines = 4 WHERE one = 1"),
    ]);
    await applyD1Migrations(old, all);
    expect((await old.prepare("SELECT id, whose, since, wamid FROM chats ORDER BY id").all()).results)
      .toEqual([{ id: "US.1", whose: "office", since: 5, wamid: "" }, { id: "US.2", whose: "assistant", since: 7, wamid: "" }]);
    expect(await old.prepare("SELECT lines, day, quiet_days FROM door").first()).toEqual({ lines: 4, day: 500, quiet_days: null });
  });

  it("a keep that the owner took back is gone, by whichever id it was made; an older word takes nothing back", async () => {
    const { g, box, who } = await talking();
    g.clock.now += 10;
    await chat(g, box, { to: who.wa, whose: "office", keep: true });
    await chat(g, box, { to: who.user, whose: "assistant", since: g.clock.now - 5 });
    expect(await marks("kept")).toBe(1);
    g.clock.now += 1;
    await chat(g, box, { to: who.user, whose: "assistant" });
    expect(await marks("kept")).toBe(0);
    const never = person();
    await chat(g, box, { to: never.wa, whose: "office", keep: true });
    g.clock.now += 1;
    await g.sayAs(never, "hello");
    await chat(g, box, { to: never.user, whose: "assistant" });
    expect(await marks("kept")).toBe(0);
    // An older keep that comes late does not stay behind either.
    await chat(g, box, { to: never.user, whose: "office", keep: true, since: g.clock.now - 1 });
    expect([await marks("kept"), await answered(g, box, never)]).toEqual([0, "sent"]);
  });
});
