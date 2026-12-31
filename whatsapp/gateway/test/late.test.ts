import { describe, expect, it } from "vitest";
import { DAY, HOUR, phone, setup, statusPayload, T0, textPayload, uniq, userOf } from "./harness.js";

// Each case owns a different receipt window even when the local database is shared.
async function connected(day: number) {
  const t = setup();
  t.clock.now = T0 + day * DAY;
  const city = await t.enrollCity();
  const wa = await t.join(city);
  t.clock.now += 2 * HOUR;
  const health = async () => (await t.call("GET", "/healthz")).body;
  const unstamped = async (invalid?: string) => {
    const payload = textPayload(wa, "hello", { wamid: uniq(), ts: t.clock.now });
    const msg = payload.entry[0].changes[0].value.messages[0];
    if (invalid === undefined) delete msg.timestamp;
    else msg.timestamp = invalid;
    expect((await t.webhook(payload)).status).toBe(200);
  };
  return { t, city, wa, health, unstamped };
}

const zero = { late_count: 0, worst_lag_seconds: 0, last_late_at: 0, missing_or_future_count: 0 };

describe("inbound lag", () => {
  it("reports only numbers and the original health fields for the last receipt hour", async () => {
    const { t, wa, health, unstamped } = await connected(101);
    const before = await health();
    await t.say(wa, "expired", { ts: t.clock.now - 5000 });
    t.clock.now += HOUR;
    await t.say(wa, "late", { ts: t.clock.now - 900 });
    await t.say(wa, "on time", { ts: t.clock.now - 300 });
    await unstamped();
    const body = await health();
    expect(body).toEqual({
      ok: true, pending_total: before.pending_total + 4, last_webhook_at: t.clock.now,
      late_count: 1, worst_lag_seconds: 900, last_late_at: t.clock.now, missing_or_future_count: 1,
      own_lines_refused: 0, last_refused_code: null, last_refused_at: null,
    });
    JSON.stringify(body, (key, value) => {
      expect(typeof value, key).not.toBe("string");
      return value;
    });
    t.clock.now += HOUR;
    expect(await health()).toMatchObject(zero);
  });

  it("keeps the original send and receipt seconds for both inbound insert sites", async () => {
    const { t, city, wa } = await connected(102);
    const now = t.clock.now;
    await t.joinAs(city, { user: userOf(phone()) }, { ts: now - 420 });
    await t.say(wa, "hello", { ts: now - 25 });
    const rows = await t.deps.db.prepare(
      "SELECT kind, sent_at, received_at FROM deliveries WHERE city_id = ? AND received_at = ? ORDER BY id",
    ).bind(city.id, now).all();
    expect(rows.results).toEqual([
      { kind: "joined", sent_at: now - 420, received_at: now },
      { kind: "message", sent_at: now - 25, received_at: now },
    ]);
  });

  it("ack clears the body and identity while preserving both clocks", async () => {
    const { t, city, wa } = await connected(103);
    const now = t.clock.now;
    const { wamid } = await t.sayAs({ wa, user: userOf(wa), username: "owner" }, "hello", { ts: now - 321 });
    const delivery = (await t.inbox(city)).body.deliveries.find((d: any) => d.message.id === wamid);
    expect(delivery).not.toHaveProperty("sent_at");
    t.clock.now++;
    expect((await t.ack(city, [delivery.id])).status).toBe(200);
    expect(await t.deps.db.prepare(
      "SELECT sent_at, received_at, acked_at, body, wa_id, user_id, username, conversation_id, profile_name FROM deliveries WHERE id = ?",
    ).bind(delivery.id).first()).toEqual({
      sent_at: now - 321, received_at: now, acked_at: now + 1, body: null,
      wa_id: null, user_id: null, username: null, conversation_id: null, profile_name: null,
    });
  });

  it("counts the first receipt once across retries before and after ack", async () => {
    const { t, city, wa, health } = await connected(104);
    const now = t.clock.now;
    const { wamid } = await t.say(wa, "hello", { ts: now - 700 });
    const row = (await t.held(city)).find((d) => d.wamid === wamid)!;
    for (const acked of [false, true]) {
      t.clock.now += 60;
      if (acked) expect((await t.ack(city, [row.id])).status).toBe(200);
      expect((await t.say(wa, "retry", { wamid, ts: t.clock.now })).res.status).toBe(200);
    }
    expect((await t.deps.db.prepare("SELECT sent_at, received_at FROM deliveries WHERE wamid = ?")
      .bind(wamid).all()).results).toEqual([{ sent_at: now - 700, received_at: now }]);
    expect(await health()).toMatchObject({ ...zero, late_count: 1, last_late_at: now, worst_lag_seconds: 700 });
  });

  it("separates missing and future stamps from skew and late arrivals", async () => {
    const { t, city, wa, health, unstamped } = await connected(105);
    const now = t.clock.now;
    await unstamped();
    await t.say(wa, "future", { ts: now + 6 });
    await t.say(wa, "skew", { ts: now + 5 });
    await t.say(wa, "late", { ts: now - 301 });
    expect(await health()).toMatchObject({
      late_count: 1, worst_lag_seconds: 301, last_late_at: now, missing_or_future_count: 2,
    });
    await unstamped("invalid");
    expect((await health()).missing_or_future_count).toBe(3);
    expect((await t.deps.db.prepare(
      "SELECT sent_at FROM deliveries WHERE received_at = ? AND city_id = ? ORDER BY id",
    ).bind(now, city.id).all()).results.map((r) => r.sent_at)).toEqual([null, now + 6, now + 5, now - 301, null]);
  });

  it("restricts per-city counts to admins and distinguishes newest from worst", async () => {
    const { t, city, wa, health } = await connected(107);
    const other = await t.enrollCity();
    await t.join(other);
    await t.joinAs(city, { user: userOf(phone()) }, { ts: t.clock.now - 1200 });
    t.clock.now += 20;
    await t.say(wa, "late", { ts: t.clock.now - 480 });
    const expected = { ...zero, late_count: 2, worst_lag_seconds: 1200, last_late_at: t.clock.now };
    expect((await t.call("GET", "/v1/admin/cities")).status).toBe(401);
    expect((await t.call("GET", "/v1/admin/cities", { token: city.token })).status).toBe(401);
    const answer = await t.admin("GET", "/v1/admin/cities");
    expect(answer.status).toBe(200);
    const byId = (id: string) => answer.body.cities.find((c: any) => c.id === id);
    expect(byId(city.id)).toMatchObject(expected);
    expect(byId(other.id)).toMatchObject(zero);
    expect(await health()).toMatchObject(expected);
  });

  it("ignores status receipts even when their timestamps are old", async () => {
    const { t, city, wa, health } = await connected(108);
    const send = await t.send(city, { to: wa, idempotency_key: uniq(), type: "text", text: "hello" });
    expect(send.status).toBe(200);
    expect((await t.webhook(statusPayload(send.body.message_id, "sent", wa, t.clock.now - HOUR))).status).toBe(200);
    expect((await t.held(city)).some((r) => r.kind === "status")).toBe(true);
    expect(await health()).toMatchObject(zero);
  });
});
