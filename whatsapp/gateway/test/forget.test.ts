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
/** The ids a mark of the office stands under. */
const marked = async () => (await db.prepare("SELECT id FROM chats WHERE whose = 'office' ORDER BY id").all<{ id: string }>()).results.map((c) => c.id);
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
    expect(await marked()).toEqual([young.user]);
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
    expect(await marked()).toEqual([byUser.user, byNumber.wa].sort());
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
    const [first, now, number, spelled] = [bsuid(), bsuid(), "553187654321", "5531987654321"];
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
    expect(await marked()).toEqual([regular.user, first, now, number, spelled].sort());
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
      db.prepare(`CREATE TABLE chats (id TEXT NOT NULL, whose TEXT NOT NULL CHECK (whose IN ('office', 'kept', 'assistant', 'quiet', 'client')),
        since INTEGER NOT NULL, wamid TEXT NOT NULL DEFAULT '', heard INTEGER NOT NULL DEFAULT 0, PRIMARY KEY (id, whose, wamid))`),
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
  const pair = (number: string, user: string, stamp: number) => db.prepare("INSERT INTO marks (number, user_id, stamp) VALUES (?, ?, ?)").bind(number, user, stamp).run();
  const marks = async () => (await db.prepare("SELECT id, whose FROM chats ORDER BY id, whose").all<{ id: string; whose: string }>()).results;
  const numbers = async () => (await db.prepare("SELECT number, user_id FROM marks ORDER BY number").all<{ number: string; user_id: string }>()).results;
  const [SHORT, LONG] = ["553187654321", "5531987654321"]; // the two spellings of one Brazilian number

  it("whom the owner keeps from the assistant stays kept, under the id they write with, and can be named by the number on every later day", async () => {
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
    expect(await g.gateway.maintain()).toMatchObject({ people_forgotten: 3 });
    expect(await known()).toEqual([]);
    for (const later of [0, DAY, 300 * DAY]) {
      g.clock.now += later;
      if (later) await g.gateway.maintain();
      expect((await numbers()).map((n) => [n.number, n.user_id]).sort(), `${later}`).toEqual([byId, byNumber, moved].map((p) => [p.wa, p.user]).sort());
      expect(await marks(), `${later}`).toEqual([byId.user, byNumber.user, moved.user, stranger].sort().map((id) => ({ id, whose: "kept" })));
    }
  });

  it.each<[string, (p: { wa: string; user: string }) => string]>([["their id", (p) => p.user], ["their number", (p) => p.wa]])(
    "the number of somebody kept by %s stays, also when they only ever wrote at a shut door", async (_what, by) => {
      const { g } = await openLine();
      const [kept, other] = [person(), person()];
      for (const p of [kept, other]) {
        await pair(p.wa, p.user, g.clock.now);
        await mark(p.user, "client", g.clock.now);
      }
      await mark(by(kept), "kept", g.clock.now);
      g.clock.now += 9 * DAY;
      await g.gateway.maintain();
      expect(await numbers()).toEqual([{ number: kept.wa, user_id: kept.user }]);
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
    expect(await numbers()).toEqual([{ number: again.wa, user_id: again.user }]);
  });

  it.each<[string, (p: { wa: string; user: string }) => [string, string]]>([
    ["the same id", (p) => [p.user, p.user]],
    ["the number, and ended by the id", (p) => [p.wa, p.user]],
    ["a Brazilian number, and ended by its other spelling", () => [SHORT, LONG]],
    ["the same number in the other order", () => [LONG, SHORT]],
  ])("nor does the ended keep of somebody never known here, made under %s", async (_what, ids) => {
    const { g } = await openLine();
    const who = person();
    const [kept, ended] = ids(who);
    await pair(who.wa, who.user, g.clock.now);
    await mark(kept, "kept", g.clock.now);
    await mark(ended, "assistant", g.clock.now + 1);
    const start = g.clock.now;
    for (const day of [1, 9, 90, 91]) {
      g.clock.now = start + day * DAY;
      await g.gateway.maintain();
      const left = (await marks()).map((m) => m.whose);
      if (!left.includes("assistant")) expect(left, `day ${day}`).toEqual([]);
    }
    expect(await marks()).toEqual([]);
  });

  it.each<[string, (p: { wa: string; user: string }, first: string) => string]>([
    ["their number", (p) => p.wa], ["the id they had before", (_p, first) => first], ["their id", (p) => p.user],
  ])("kept, given back, and kept again by %s: the newest word holds", async (_what, by) => {
    const line = await openLine();
    const { g } = line;
    const [who, first] = [person(), bsuid()];
    await wrote(line, who, first);
    await mark(who.user, "kept", g.clock.now);
    await mark(who.user, "assistant", g.clock.now + 1);
    const again = g.clock.now + 2;
    await db.prepare("INSERT INTO chats (id, whose, since) VALUES (?, 'kept', ?) ON CONFLICT DO UPDATE SET since = excluded.since").bind(by(who, first), again).run();
    g.clock.now += DAYS_90 + 2;
    for (let i = 0; i < 2; i += 1) {
      await g.gateway.maintain();
      expect((await db.prepare("SELECT id, whose, since FROM chats").all()).results).toEqual([{ id: who.user, whose: "kept", since: again }]);
      expect(await numbers()).toEqual([{ number: who.wa, user_id: who.user }]);
      g.clock.now += 10 * DAY;
    }
  });

  it("of two keeps that stand the newer hour is kept", async () => {
    const line = await openLine();
    const { g } = line;
    const who = person();
    await wrote(line, who);
    await mark(who.user, "kept", g.clock.now);
    await mark(who.wa, "kept", g.clock.now + 5);
    const newer = g.clock.now + 5;
    g.clock.now += DAYS_90;
    await g.gateway.maintain();
    expect((await db.prepare("SELECT id, since FROM chats").all()).results).toEqual([{ id: who.user, since: newer }]);
  });

  it("a keep that was given back goes with the next daily run, and then the number as anybody's", async () => {
    const { g } = await openLine();
    const who = person();
    await pair(who.wa, who.user, g.clock.now);
    await mark(who.wa, "kept", g.clock.now);
    await mark(who.user, "assistant", g.clock.now + 1);
    g.clock.now += DAY;
    await g.gateway.maintain();
    expect(await marks()).toEqual([{ id: who.user, whose: "assistant" }]);
    g.clock.now += 8 * DAY;
    await g.gateway.maintain();
    expect(await numbers()).toEqual([]);
  });

  it("a keep of the same second as the word that would end it stands", async () => {
    const { g } = await openLine();
    const who = bsuid();
    for (const whose of ["assistant", "kept"]) await mark(who, whose, g.clock.now);
    g.clock.now += DAYS_90;
    await g.gateway.maintain();
    expect(await marks()).toEqual([{ id: who, whose: "kept" }]);
  });

  it("many old keeps do not hold up the people behind them", async () => {
    const line = await openLine();
    const { g } = line;
    await db.batch(Array.from({ length: 150 }, () => db.prepare("INSERT INTO chats (id, whose, since) VALUES (?, 'kept', ?)").bind(bsuid(), g.clock.now)));
    g.clock.now += DAY;
    await wrote(line, person());
    g.clock.now += DAYS_90;
    expect(await g.gateway.maintain()).toMatchObject({ people_forgotten: 1 });
    expect(await marks()).toHaveLength(150);
  });

  it("who writes, or is given back, just before the deletion is taken as they stand then", async () => {
    const line = await openLine();
    const { g } = line;
    const [writer, back] = [person(), person()];
    for (const p of [writer, back]) await wrote(line, p);
    await mark(writer.user, "office", g.clock.now);
    await mark(back.wa, "kept", g.clock.now);
    const now = g.clock.now + DAYS_90;
    let waiting = true;
    const late = new Proxy(db, {
      get(target, name) {
        if (name !== "batch") return Reflect.get(target, name).bind(target);
        return async (statements: D1PreparedStatement[]) => {
          if (waiting) {
            waiting = false;
            await db.prepare("UPDATE phones SET last_inbound_at = ? WHERE user_id = ?").bind(now, writer.user).run();
            await mark(back.user, "assistant", now);
          }
          return target.batch(statements);
        };
      },
    });
    expect(await forgetPeople(late, now)).toMatchObject({ people_forgotten: 1 });
    expect([await known(), await marks(), await numbers()]).toEqual(
      [[writer.user], [{ id: writer.user, whose: "office" }], [{ number: writer.wa, user_id: writer.user }]]);
  });

  it("no chat is forgotten whose client or whose office wrote less than 90 days ago, whatever was marked since", async () => {
    const line = await openLine();
    const { g } = line;
    const [client, office] = [person(), person()];
    for (const p of [client, office]) {
      await wrote(line, p);
      await mark(p.user, "office", g.clock.now);
    }
    g.clock.now += 60 * DAY;
    await mark(office.wa, "office", g.clock.now); // and given back a day later
    await mark(office.user, "assistant", g.clock.now + DAY);
    g.clock.now += 29 * DAY;
    await mark(client.user, "client", g.clock.now); // the door was shut
    g.clock.now += DAY;
    expect(await g.gateway.maintain()).toMatchObject({ people_forgotten: 0 });
    expect(await known()).toEqual([client.user, office.user].sort());
    expect(await marks()).toHaveLength(5);
  });

  it("the days of quiet that gave a chat back go with the rest", async () => {
    const line = await openLine();
    const { g } = line;
    const [who, never] = [person(), person()];
    await wrote(line, who);
    for (const p of [who, never]) for (const whose of ["office", "client", "quiet", "assistant"]) await mark(p.user, whose, g.clock.now);
    g.clock.now += DAYS_90;
    await g.gateway.maintain();
    expect([await known(), await marks()]).toEqual([[], []]);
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

  it.each([["one id", "US.1", "US.1"], ["the two spellings of a number", SHORT, LONG], ["the same in the other order", LONG, SHORT]])(
    "a client's line at a shut door keeps the office's mark on somebody not known here, under %s", async (_what, marked, wrote) => {
      const { g } = await openLine();
      await mark(marked, "office", g.clock.now);
      g.clock.now += 60 * DAY;
      await mark(wrote, "client", g.clock.now);
      g.clock.now += 40 * DAY;
      expect(await g.gateway.maintain()).toMatchObject({ chat_marks_deleted: 0 });
      g.clock.now += 50 * DAY;
      expect(await g.gateway.maintain()).toMatchObject({ chat_marks_deleted: 2 });
    });
});

it("reads each person and each mark a few times, however many there are", async () => {
  const { g, box } = await openLine();
  const PEOPLE = 1500;
  const at = (i: number) => g.clock.now + i * 60;
  for (let from = 0; from < PEOPLE; from += 50) {
    await db.batch(Array.from({ length: 50 }, (_, k) => from + k).flatMap((i) => {
      const [id, number] = [bsuid(), phone()];
      return [
        db.prepare(`INSERT INTO phones (conversation_id, user_id, city_id, bound_at, bound_wamid, last_inbound_at, bound_stamp)
          VALUES (?1, ?1, ?2, ?3, ?1, ?3, ?3)`).bind(id, box.id, at(i)),
        db.prepare("INSERT INTO marks (number, user_id, stamp) VALUES (?, ?, ?)").bind(number, id, at(i)),
        db.prepare("INSERT INTO chats (id, whose, since) VALUES (?, 'office', ?)").bind(i % 2 ? id : number, at(i)),
        db.prepare("INSERT INTO chats (id, whose, since) VALUES (?, 'assistant', ?)").bind(bsuid(), at(i)), // somebody not known here
      ];
    }));
  }
  let read = 0;
  const count = <T extends { meta: { rows_read?: number } }>(r: T) => {
    read += r.meta.rows_read ?? 0;
    return r;
  };
  const real = new Map<unknown, D1PreparedStatement>();
  const counted = (statement: D1PreparedStatement): D1PreparedStatement => {
    const own = {
      bind: (...v: unknown[]) => counted(statement.bind(...v)),
      run: async () => count(await statement.run()),
      all: async () => count(await statement.all()),
    } as unknown as D1PreparedStatement;
    real.set(own, statement);
    return own;
  };
  const counting = {
    prepare: (q: string) => counted(db.prepare(q)),
    batch: async (s: D1PreparedStatement[]) => (await db.batch(s.map((one) => real.get(one)!))).map(count),
  } as unknown as D1Database;
  expect(await forgetPeople(counting, at(39) + DAYS_90)).toEqual({ people_forgotten: 40, chat_marks_deleted: 80 });
  const rows = 4 * PEOPLE;
  expect(read).toBeGreaterThan(rows);
  expect(read).toBeLessThan(20 * rows);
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

it("the Dynasty number's run asks nothing of the tables of a clients' line", async () => {
  const asked: string[] = [];
  const listening = new Proxy(db, {
    get(target, name) {
      if (name !== "prepare") return Reflect.get(target, name).bind(target);
      return (q: string) => {
        asked.push(q);
        return target.prepare(q);
      };
    },
  });
  await setup({ db: listening }).gateway.maintain();
  expect(asked.length).toBeGreaterThan(10);
  expect(asked.filter((q) => /\b(chats|door|signup)\b/.test(q))).toEqual([]);
});
