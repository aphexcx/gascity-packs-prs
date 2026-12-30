/**
 * The 90 days on the real road: Meta's notices, the box's own calls and the daily run, on the real
 * table. Beside forget.test.ts, which puts its rows in by hand.
 */
import { applyD1Migrations, env } from "cloudflare:test";
import { beforeAll, beforeEach, describe, expect, it } from "vitest";
import { bsuid, changeAs, type City, DAY, emptyLine, type Ids, joinLine, LINE_CONFIG, phone, PNID, setup, uniq } from "./harness.js";
import echoFixture from "./fixtures/echo-text.json";

const db = env.CLIENTS_DB;
type Gateway = ReturnType<typeof setup>;
type Person = { wa: string; user: string };
const person = (): Person => ({ wa: phone(), user: bsuid() });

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
  const door = async (state: string) => {
    const r = await g.call("POST", "/v1/door", { token: box.token, body: { state } });
    if (r.status !== 200) throw new Error(`the door answered ${r.status}`);
    g.clock.now += 1;
  };
  await door("open");
  const word = async (body: unknown) => {
    const r = await g.call("POST", "/v1/chats", { token: box.token, body });
    if (r.status !== 200) throw new Error(`the word answered ${r.status}`);
    g.clock.now += 1;
  };
  return { g, box, door, word };
}
/** The office types to them in the app now, as Meta reports it. */
async function officeTypes(g: Gateway, to: Ids) {
  const p = JSON.parse(JSON.stringify(echoFixture)) as any;
  const value = p.entry[0].changes[0].value;
  value.metadata.phone_number_id = PNID;
  Object.assign(value.message_echoes[0], { id: `wamid.APP${uniq()}`, timestamp: String(g.clock.now), to: to.wa, to_user_id: to.user });
  if (value.contacts?.[0]) Object.assign(value.contacts[0], { wa_id: to.wa, user_id: to.user });
  expect((await g.webhook(p)).status).toBe(200);
  g.clock.now += 1;
}
const writes = async (g: Gateway, who: Person) => {
  expect((await g.sayAs(who, "Good morning")).res.status).toBe(200);
  g.clock.now += 1;
};
const answered = async (g: Gateway, box: City, who: Person) => {
  const r = await g.send(box, { to: who.user, idempotency_key: `k-${uniq()}`, type: "text", text: "Yes." });
  return r.status === 200 ? "sent" : r.body.error;
};
const officeHas = async (g: Gateway, box: City) => (await g.call("GET", "/v1/chats", { token: box.token })).body.chats;
/** So many days go by. The daily run is made on the first two of them, on every tenth and on the last. */
async function days(g: Gateway, n: number) {
  for (let day = 1; day <= n; day += 1) {
    g.clock.now += DAY;
    if (day < 3 || day % 10 === 0 || day === n) await g.gateway.maintain();
  }
}
const store = async () => JSON.stringify(await Promise.all(["phones", "marks", "chats"].map(async (t) => (await db.prepare(`SELECT * FROM ${t}`).all()).results)));

describe("the office's chat", () => {
  it.each([["closed"], ["held"]])("whose client wrote at a %s door on day 60 is the office's on day 100, and forgotten on day 151", async (state) => {
    const { g, box, door } = await openLine();
    const [known, never] = [person(), person()];
    await writes(g, known);
    if (state === "closed") await door("closed");
    else await db.prepare("UPDATE door SET state = 'held' WHERE one = 1").run();
    await officeTypes(g, known);
    await officeTypes(g, never);
    await days(g, 60);
    for (const who of [known, never]) await writes(g, who);
    await days(g, 40);
    await db.prepare("UPDATE door SET state = 'closed' WHERE one = 1").run();
    await door("open");
    for (const who of [known, never]) {
      await writes(g, who);
      expect(await answered(g, box, who)).toBe("office_chat");
    }
    await days(g, 91);
    expect(await store()).toBe("[[],[],[]]");
  });

  it("stays the office's while they still type there, given back or not", async () => {
    const { g, box, word } = await openLine();
    const who = person();
    await writes(g, who);
    await days(g, 50);
    await officeTypes(g, who);
    await word({ to: who.user, whose: "assistant" });
    await days(g, 50);
    expect(await store()).toContain(who.user);
    await officeTypes(g, who);
    await days(g, 60);
    await writes(g, who);
    expect(await answered(g, box, who)).toBe("office_chat");
  });
});

describe("whom the owner keeps", () => {
  it.each<[string, (p: Person) => string]>([["the number", (p) => p.wa], ["the id", (p) => p.user]])(
    "by %s stays kept after 200 days, is listed by the number's end, and can be given back by the number", async (_what, by) => {
      const { g, box, word } = await openLine();
      const [wrote, silent] = [person(), person()];
      await writes(g, wrote);
      for (const who of [wrote, silent]) await word({ to: by(who), whose: "office", keep: true });
      await days(g, 200);
      expect((await officeHas(g, box)).map((c: any) => [c.kept, c.ends]).sort()).toEqual([[true, wrote.wa.slice(-4)], [true, by(silent).slice(-4)]].sort());
      await writes(g, wrote);
      expect(await answered(g, box, wrote)).toBe("office_chat");
      await days(g, 100);
      await word({ to: wrote.wa, whose: "assistant" });
      await word({ to: by(silent), whose: "assistant" });
      expect(await officeHas(g, box)).toEqual([]);
      await days(g, 100);
      await writes(g, wrote);
      await writes(g, silent);
      for (const who of [wrote, silent]) expect(await answered(g, box, who)).toBe("sent");
      await days(g, 91);
      expect(await store()).toBe("[[],[],[]]");
    });

  it("kept, given back and kept again holds; and a keep that was given back never returns", async () => {
    const { g, box, word } = await openLine();
    const [again, over] = [person(), person()];
    for (const who of [again, over]) {
      await word({ to: who.wa, whose: "office", keep: true });
      await writes(g, who);
      await word({ to: who.user, whose: "assistant" });
    }
    await word({ to: again.wa, whose: "office", keep: true });
    await days(g, 95);
    for (const who of [again, over]) await writes(g, who);
    expect([await answered(g, box, again), await answered(g, box, over)]).toEqual(["office_chat", "sent"]);
  });

  it("a keep on a number holds for its next holder, also when Meta had replaced the id of who had it before", async () => {
    const { g, box, word } = await openLine();
    const [who, next] = [person(), bsuid()];
    const heir = { wa: who.wa, user: bsuid() };
    await writes(g, who);
    await g.webhook(changeAs("user_changed_user_id", { previousUser: who.user, newUser: next }, { wamid: `wamid.IN${uniq()}`, ts: g.clock.now }));
    g.clock.now += 1;
    await word({ to: who.wa, whose: "office" });
    await word({ to: who.wa, whose: "office", keep: true });
    await days(g, 100);
    await writes(g, heir);
    expect(await answered(g, box, heir)).toBe("office_chat");
  });

  it("who got another number before they were forgotten stands in the owner's list once, and can be given back", async () => {
    const { g, box, word } = await openLine();
    const [before, now] = [person(), person()];
    await writes(g, before);
    await word({ to: before.wa, whose: "office", keep: true });
    await g.webhook(changeAs("user_changed_number", { from: before.wa, previousUser: before.user, newUser: now.user, newWa: now.wa },
      { wamid: `wamid.IN${uniq()}`, ts: g.clock.now }));
    await writes(g, now);
    await days(g, 95);
    expect(await officeHas(g, box)).toMatchObject([{ to: now.user, kept: true, ends: now.wa.slice(-4) }]);
    await writes(g, now);
    expect(await answered(g, box, now)).toBe("office_chat");
    await word({ to: now.wa, whose: "assistant" });
    expect(await officeHas(g, box)).toEqual([]);
    expect(await answered(g, box, now)).toBe("sent");
    await days(g, 95);
    expect(await store()).toBe("[[],[],[]]");
  });
});
