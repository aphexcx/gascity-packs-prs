/**
 * Notifications without a validation token: the operator's list says how many came since the last
 * one with a token, and when the newest came. The box drops them, and nobody has to look into it.
 */
import { env } from "cloudflare:test";
import { describe, expect, it } from "vitest";
import { ADMIN, type City, fixtures, flakyDb, type Harness, setup, T0 } from "./harness.js";

/** A notification with this value in place of the token list. Undefined leaves the field out. */
function withTokens(list: unknown) {
  const body = fixtures.chatMessage();
  if (list === undefined) delete body.validationTokens;
  else body.validationTokens = list;
  return body;
}

async function send(h: Harness, city: City, list: unknown, at: number): Promise<void> {
  h.clock.now = at;
  expect((await h.post(city, "notifications", withTokens(list))).status).toBe(202);
  await Promise.all(h.deferred);
}

async function listed(h: Harness, city: City) {
  const r = await h.call("GET", "/v1/admin/cities", { token: ADMIN });
  expect(r.status).toBe(200);
  return { row: r.body.cities.find((c: any) => c.id === city.id), stats: r.body.stats };
}

describe("notifications without a validation token", () => {
  it.each([
    ["absent", undefined],
    ["null", null],
    ["empty", []],
    ["a null in it", [null]],
    ["an empty text", [""]],
    ["no list", { a: 1 }],
  ])("%s: counted with the time of the newest, until one comes with a token", async (_, list) => {
    const h = setup();
    const city = await h.enrollCity();
    expect((await listed(h, city)).row).toMatchObject({ tokenless: 0, last_tokenless_at: null });
    await send(h, city, list, T0 + 5);
    await send(h, city, list, T0 + 9);
    // They are stored and served as ever, and an ack does not take the count away.
    const ids = (await h.inbox(city)).body.notifications.map((n: any) => n.id);
    expect(ids).toHaveLength(2);
    await h.ack(city, ids);
    expect((await listed(h, city)).row).toMatchObject({ tokenless: 2, last_tokenless_at: T0 + 9, held: 0 });
    await send(h, city, ["a token"], T0 + 20);
    expect((await listed(h, city)).row).toMatchObject({ tokenless: 0, last_tokenless_at: null, last_received_at: T0 + 20 });
    await send(h, city, list, T0 + 30);
    expect((await listed(h, city)).row).toMatchObject({ tokenless: 1, last_tokenless_at: T0 + 30 });
  });

  it("a lifecycle notice comes without a list by Microsoft's design: it neither counts nor ends the count", async () => {
    const h = setup();
    const city = await h.enrollCity();
    await h.post(city, "lifecycle", fixtures.lifecycle());
    await Promise.all(h.deferred);
    expect((await listed(h, city)).row).toMatchObject({ held: 1, tokenless: 0 });
    await send(h, city, null, T0 + 5);
    const signed = { ...fixtures.lifecycle(), validationTokens: ["a token"] };
    await h.post(city, "lifecycle", signed);
    await Promise.all(h.deferred);
    expect((await listed(h, city)).row).toMatchObject({ held: 3, tokenless: 1, last_tokenless_at: T0 + 5 });
  });

  it("counts for its own city alone, and only what was stored", async () => {
    const h = setup({ limits: { maxHeld: 1 } });
    const [one, other] = [await h.enrollCity(), await h.enrollCity()];
    await send(h, one, null, T0 + 5);
    // Graph sends a notification that was put off again, so it must not count twice.
    expect((await h.post(one, "notifications", withTokens(null))).status).toBe(503);
    // Rule A: nobody who does not know the clientState moves the count.
    const stranger = withTokens(null);
    stranger.value[0].clientState = "a guess";
    expect((await h.post(one, "notifications", stranger)).status).toBe(202);
    await Promise.all(h.deferred);
    expect((await listed(h, one)).row).toMatchObject({ tokenless: 1, dropped: 1 });
    expect((await listed(h, other)).row).toMatchObject({ tokenless: 0, last_tokenless_at: null });
  });

  it("the counters of the cities are not among the list's stats", async () => {
    const h = setup();
    const city = await h.enrollCity();
    await send(h, city, null, T0 + 5);
    expect(Object.keys((await listed(h, city)).stats)).toEqual(["last_notification_at"]);
  });

  it("a count that cannot be written costs no notification, and the log names nobody", async () => {
    const h = setup();
    const city = await h.enrollCity();
    const broken = setup({ db: flakyDb("value + 1", env.DB) });
    // The same city, asked for with a database that fails at the counters alone.
    expect((await broken.post(city, "notifications", withTokens(null))).status).toBe(202);
    await Promise.all(broken.deferred);
    expect((await h.inbox(city)).body.notifications).toHaveLength(1);
    expect(broken.logs).toContainEqual({ event: "stats_write_failed", error: "Error" });
    expect(JSON.stringify(broken.logs)).not.toContain(city.id);
  });

  it("a good notification writes no counter when there is none to end", async () => {
    const h = setup();
    const city = await h.enrollCity();
    const watched: string[] = [];
    const spy = new Proxy(env.DB, {
      get(target, prop) {
        if (prop === "prepare") return (sql: string) => (watched.push(sql), target.prepare(sql));
        const v = Reflect.get(target, prop, target);
        return typeof v === "function" ? v.bind(target) : v;
      },
    });
    const quiet = setup({ db: spy });
    await send(quiet, city, ["a token"], T0 + 5);
    expect(watched.filter((sql) => /^\s*(DELETE|INSERT)/.test(sql) && sql.includes("stats") && !sql.includes("last_notification_at"))).toEqual([]);
  });
});
