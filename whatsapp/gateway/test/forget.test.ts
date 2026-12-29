/**
 * A person is forgotten 90 days after the last line in their chat (src/forget.ts): on a customer's
 * own line, by the maintenance run, and never on the Dynasty number.
 */
import { applyD1Migrations, env } from "cloudflare:test";
import { beforeAll, beforeEach, describe, expect, it } from "vitest";
import { forgetPeople } from "../src/forget.js";
import { bsuid, DAY, emptyLine, joinLine, LINE_CONFIG, phone, setup, uniq } from "./harness.js";

const db = env.CLIENTS_DB;
const DAYS_90 = 90 * DAY;

beforeAll(async () => {
  await applyD1Migrations(db, env.TEST_MIGRATIONS);
});
beforeEach(async () => {
  await emptyLine(db);
  await joinLine(db);
});

async function openLine() {
  const g = setup({ db, config: { ...LINE_CONFIG } });
  const box = await g.enrollCity();
  await g.call("POST", "/v1/door", { token: box.token, body: { state: "open" } });
  g.clock.now += 60;
  const chat = (to: string, whose: string, since = g.clock.now) => g.call("POST", "/v1/chats", { token: box.token, body: { to, whose, since } });
  return { g, box, chat };
}
const person = () => ({ wa: phone(), user: bsuid() });
const count = async (table: string) => (await db.prepare(`SELECT COUNT(*) AS n FROM ${table}`).first<{ n: number }>())!.n;
const known = async () => (await db.prepare("SELECT user_id FROM phones ORDER BY user_id").all<{ user_id: string }>()).results.map((r) => r.user_id);
/** Every table that names a person, as text. */
async function everything(): Promise<string> {
  const tables = ["phones", "marks", "chats", "deliveries", "sends", "links", "unbinds", "media", "orphan_statuses", "unknown_senders"];
  return JSON.stringify(await Promise.all(tables.map(async (t) => (await db.prepare(`SELECT * FROM ${t}`).all()).results)));
}

describe("90 days after the last line in the chat", () => {
  it("nothing of the person is left, and somebody a second younger stays whole", async () => {
    const { g, chat } = await openLine();
    const [old, young] = [person(), person()];
    await g.sayAs(old, "hello");
    await chat(old.user, "assistant");
    await chat(old.wa, "assistant");
    g.clock.now += 1;
    await g.sayAs(young, "hello");
    await chat(young.user, "office");
    g.clock.now += DAYS_90 - 1;
    expect(await g.gateway.maintain()).toMatchObject({ people_forgotten: 1 });
    const left = await everything();
    for (const id of [old.wa, old.user]) expect(left).not.toContain(id);
    for (const id of [young.wa, young.user]) expect(left).toContain(id);
    expect(await count("chats")).toBe(1);
    g.clock.now += 1;
    await g.gateway.maintain();
    expect([await known(), await count("marks"), await count("chats")]).toEqual([[], 0, 0]);
  });

  it("the office's last line counts as well, under whatever id it was marked", async () => {
    const { g, chat } = await openLine();
    const [byUser, byNumber, quiet] = [person(), person(), person()];
    for (const p of [byUser, byNumber, quiet]) await g.sayAs(p, "hello");
    g.clock.now += 80 * DAY;
    await chat(byUser.user, "office");
    // As the office's line to somebody Meta names by the number alone leaves it.
    await db.prepare("INSERT INTO chats (id, whose, since) VALUES (?, 'office', ?)").bind(byNumber.wa, g.clock.now).run();
    g.clock.now += 20 * DAY;
    await g.gateway.maintain();
    expect(await known()).toEqual([byUser.user, byNumber.user].sort());
    expect(await count("chats")).toBe(2);
    g.clock.now += 70 * DAY;
    await g.gateway.maintain();
    expect([await known(), await count("marks"), await count("chats")]).toEqual([[], 0, 0]);
  });

  it("an old mark stays while its person still writes, and goes when nobody is known by it", async () => {
    const { g, box, chat } = await openLine();
    const [regular, never] = [person(), person()];
    await g.sayAs(regular, "hello");
    // Somebody who writes under an id Meta has given them since, marked under that one and under their number.
    // The number is a Brazilian mobile's, marked in its other spelling too.
    const [first, now, number, spelled] = [bsuid(), bsuid(), "554187654321", "5541987654321"];
    await db.batch([
      db.prepare(`INSERT INTO phones (conversation_id, user_id, city_id, bound_at, bound_wamid, last_inbound_at, bound_stamp)
        VALUES (?1, ?2, ?3, ?4, 'wamid.moved', ?4, ?4)`).bind(first, now, box.id, g.clock.now + 110 * DAY),
      db.prepare("INSERT INTO marks (number, user_id, stamp) VALUES (?, ?, ?)").bind(number, now, g.clock.now),
      ...[first, now, number, spelled].map((id) => db.prepare("INSERT INTO chats (id, whose, since) VALUES (?, 'office', ?)").bind(id, g.clock.now)),
    ]);
    await chat(regular.user, "office");
    await chat(never.wa, "office");
    await chat(never.user, "office");
    for (let i = 0; i < 4; i += 1) {
      g.clock.now += 30 * DAY;
      await g.sayAs(regular, "hello again");
    }
    expect(await g.gateway.maintain()).toMatchObject({ people_forgotten: 0, chat_marks_deleted: 2 });
    const left = (await db.prepare("SELECT id FROM chats").all<{ id: string }>()).results.map((c) => c.id);
    expect(left.sort()).toEqual([regular.user, first, now, number, spelled].sort());
  });

  it("who writes again is a new person, taken as any other", async () => {
    const { g, box, chat } = await openLine();
    const who = person();
    await g.sayAs(who, "hello");
    await chat(who.user, "office");
    g.clock.now += DAYS_90;
    await g.gateway.maintain();
    await g.sayAs(who, "are you open?");
    g.clock.now += 1;
    expect((await g.window(box)).body.windows).toMatchObject([{ user_id: who.user, whose: "assistant", refused: null }]);
  });

  it("goes in small portions, oldest first, and one run takes many", async () => {
    const { g, box } = await openLine();
    const people = Array.from({ length: 250 }, (_, i) => ({ id: bsuid(), at: g.clock.now + i }));
    await db.batch(people.map((p) => db.prepare(`INSERT INTO phones (conversation_id, user_id, city_id, bound_at, bound_wamid, last_inbound_at, bound_stamp)
      VALUES (?1, ?1, ?2, ?3, ?4, ?3, ?3)`).bind(p.id, box.id, p.at, `wamid.${uniq()}`)));
    let batches = 0;
    let largest = 0;
    g.deps.db = new Proxy(db, {
      get(target, name) {
        const value = Reflect.get(target, name);
        if (name !== "batch") return value.bind(target);
        return async (s: D1PreparedStatement[]) => {
          const results = await target.batch(s);
          const gone = results.at(-1)!.meta.changes;
          if (gone) {
            batches += 1;
            largest = Math.max(largest, gone);
          }
          return results;
        };
      },
    });
    const counted = setup({ db: g.deps.db, config: { ...LINE_CONFIG } });
    counted.clock.now = g.clock.now + DAYS_90 + 239;
    expect(await counted.gateway.maintain()).toMatchObject({ people_forgotten: 240 });
    expect(await known()).toEqual(people.slice(240).map((p) => p.id).sort());
    expect(largest).toBeLessThanOrEqual(100);
    expect(batches).toBeGreaterThanOrEqual(3);
  });
});

describe("with a row for each kind of mark, as the office's lines bring them (gp-wotjw)", () => {
  beforeAll(async () => {
    await db.batch([
      db.prepare("ALTER TABLE chats RENAME TO chats_of_0007"),
      db.prepare(`CREATE TABLE chats (id TEXT NOT NULL, whose TEXT NOT NULL CHECK (whose IN ('office', 'kept', 'assistant', 'client')),
        since INTEGER NOT NULL, wamid TEXT NOT NULL DEFAULT '', PRIMARY KEY (id, whose, wamid))`),
    ]);
  });
  const mark = (id: string, whose: string, since: number) => db.prepare("INSERT INTO chats (id, whose, since) VALUES (?, ?, ?)").bind(id, whose, since).run();
  /** Somebody who wrote just now. Not by a message: the webhook still writes chats by 0007's key. */
  const wrote = ({ g, box }: Awaited<ReturnType<typeof openLine>>, p: { wa: string; user: string }, conversation = p.user) =>
    db.batch([
      db.prepare(`INSERT INTO phones (conversation_id, user_id, city_id, bound_at, bound_wamid, last_inbound_at, bound_stamp)
        VALUES (?1, ?2, ?3, ?4, ?1, ?4, ?4)`).bind(conversation, p.user, box.id, g.clock.now),
      db.prepare("INSERT INTO marks (number, user_id, stamp) VALUES (?, ?, ?)").bind(p.wa, p.user, g.clock.now),
    ]);
  const marks = async () => (await db.prepare("SELECT id, whose FROM chats ORDER BY id, whose").all<{ id: string; whose: string }>()).results;

  it("whom the owner keeps from the assistant stays kept, under the id they write with, and can still be named by the number", async () => {
    const line = await openLine();
    const { g } = line;
    const [byId, byNumber, moved, stranger] = [person(), person(), person(), phone()];
    const first = bsuid(); // the id of `moved` before Meta gave them a new one
    await wrote(line, byId);
    await wrote(line, byNumber);
    await wrote(line, moved, first);
    await mark(byId.user, "kept", g.clock.now);
    await mark(byNumber.wa, "kept", g.clock.now);
    await mark(first, "kept", g.clock.now);
    await mark(stranger, "kept", g.clock.now);
    for (const p of [byId, byNumber]) await mark(p.user, "client", g.clock.now);
    await mark(byId.user, "office", g.clock.now);
    g.clock.now += DAYS_90;
    expect(await g.gateway.maintain()).toMatchObject({ people_forgotten: 3, chat_marks_deleted: 0 });
    expect(await known()).toEqual([]);
    const numbers = (await db.prepare("SELECT number, user_id FROM marks").all<{ number: string; user_id: string }>()).results;
    expect(numbers.map((n) => [n.number, n.user_id]).sort()).toEqual([byId, byNumber, moved].map((p) => [p.wa, p.user]).sort());
    expect((await marks()).filter((m) => m.whose !== "kept")).toEqual([]);
    const kept = (await marks()).map((m) => m.id);
    for (const id of [byId.user, byNumber.user, moved.user, stranger]) expect(kept).toContain(id);
  });

  it("a keep the owner has ended does not come back, whatever id it was made under", async () => {
    const line = await openLine();
    const { g } = line;
    const [ended, again] = [person(), person()];
    for (const p of [ended, again]) {
      await wrote(line, p);
      await mark(p.wa, "kept", g.clock.now); // before they were known, under their number
      await mark(p.user, "assistant", g.clock.now + 1);
    }
    await mark(again.user, "kept", g.clock.now + 2);
    g.clock.now += DAYS_90 + 2;
    expect(await g.gateway.maintain()).toMatchObject({ people_forgotten: 2 });
    expect(await marks()).toEqual([{ id: again.user, whose: "kept" }]);
    expect((await db.prepare("SELECT number FROM marks").all()).results).toEqual([{ number: again.wa }]);
  });

  it("an owner's word is no line: it does not hold the person here", async () => {
    const line = await openLine();
    const { g } = line;
    const who = person();
    await wrote(line, who);
    g.clock.now += 50 * DAY;
    await mark(who.user, "assistant", g.clock.now);
    g.clock.now += 40 * DAY;
    await g.gateway.maintain();
    expect([await known(), await marks()]).toEqual([[], []]);
  });

  it("a client's line at a shut door keeps the office's mark on somebody not known here", async () => {
    const { g } = await openLine();
    const who = bsuid();
    await mark(who, "office", g.clock.now);
    g.clock.now += 60 * DAY;
    await mark(who, "client", g.clock.now);
    g.clock.now += 40 * DAY;
    expect(await g.gateway.maintain()).toMatchObject({ chat_marks_deleted: 0 });
    g.clock.now += 50 * DAY;
    expect(await g.gateway.maintain()).toMatchObject({ chat_marks_deleted: 2 });
  });
});

it("reads each person and each mark a few times, however many there are", async () => {
  const { g, box } = await openLine();
  const people = Array.from({ length: 1500 }, () => bsuid());
  for (let i = 0; i < people.length; i += 100) {
    await db.batch(people.slice(i, i + 100).flatMap((id, k) => [
      db.prepare(`INSERT INTO phones (conversation_id, user_id, city_id, bound_at, bound_wamid, last_inbound_at, bound_stamp)
        VALUES (?1, ?1, ?2, ?3, ?1, ?3, ?3)`).bind(id, box.id, g.clock.now + (i + k) * 60),
      db.prepare("INSERT INTO chats (id, whose, since) VALUES (?, 'office', ?)").bind(id, g.clock.now + (i + k) * 60),
    ]));
  }
  let read = 0;
  const count = <T extends { meta: { rows_read?: number } }>(r: T) => {
    read += r.meta.rows_read ?? 0;
    return r;
  };
  const counting = new Proxy(db, {
    get(target, name) {
      if (name === "batch") return async (s: D1PreparedStatement[]) => (await target.batch(s)).map(count);
      return Reflect.get(target, name).bind(target);
    },
  });
  expect(await forgetPeople(counting, g.clock.now + DAYS_90 + 59 * 60)).toEqual({ people_forgotten: 60, chat_marks_deleted: 0 });
  expect(read).toBeGreaterThan(1500);
  expect(read).toBeLessThan(40 * 1500);
});

it("an owner on the Dynasty number is never forgotten, and its run reports as before", async () => {
  const g = setup({ db });
  const city = await g.enrollCity();
  const wa = await g.join(city);
  g.clock.now += 400 * DAY;
  const report = await g.gateway.maintain();
  expect(Object.keys(report)).not.toContain("people_forgotten");
  expect((await g.window(city)).body.windows).toHaveLength(1);
  expect(await everything()).toContain(wa);
});
