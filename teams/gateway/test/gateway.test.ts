import { env } from "cloudflare:test";
import { describe, expect, it } from "vitest";
import { HOLD_SECONDS, MAX_BODY_BYTES } from "../src/gateway.js";
import { sha256Hex } from "../src/secrets.js";
import { DAY, FIXTURE_STATES, HOUR, T0, fixtures, flakyDb, setup, uniq, type Kind } from "./harness.js";

const KINDS: Kind[] = ["notifications", "lifecycle"];
const ROW_KIND = { notifications: "notification", lifecycle: "lifecycle" } as const;
/** Microsoft's example for each address: a chat message notification, and a lifecycle notice. */
const EXAMPLE = { notifications: fixtures.chatMessage, lifecycle: fixtures.lifecycle } as const;

/** An opaque token with every character class a URL must encode. */
const TOKEN = "Validation: opaque token+with/slashes=and&amps?<b>1234.5678</b> %41 end";

describe("Graph's validation request", () => {
  it.each(KINDS)("on the %s address is answered 200 text/plain with the token unchanged, and nothing is stored", async (kind) => {
    const h = setup();
    const city = await h.enrollCity();
    const r = await h.validate(city.hook, kind, TOKEN);
    expect(r.status).toBe(200);
    expect(r.headers.get("content-type")).toBe("text/plain; charset=utf-8");
    expect(r.headers.get("x-content-type-options")).toBe("nosniff");
    expect(r.text).toBe(TOKEN);
    expect(await h.rows(city.id)).toBe(0);
  });

  it.each(KINDS)("on the %s address is answered before the city has registered any clientState", async (kind) => {
    const h = setup();
    const city = await h.enrollCity([]);
    const r = await h.validate(city.hook, kind, "opaque-1234");
    expect(r.status).toBe(200);
    expect(r.text).toBe("opaque-1234");
  });

  it.each(KINDS)("at an unknown %s address is refused 404, with no token in the answer", async (kind) => {
    const h = setup();
    for (const hook of ["A".repeat(43), "not-a-hook", "x"]) {
      const r = await h.validate(hook, kind, TOKEN);
      expect(r.status).toBe(404);
      expect(r.body).toEqual({ error: "not_found" });
    }
  });

  it("is answered for an empty token, and a body sent with it is not stored", async () => {
    const h = setup();
    const city = await h.enrollCity();
    const r = await h.call("POST", `/graph/${city.hook}/notifications?validationToken=`, {
      body: JSON.stringify(fixtures.chatMessage()),
    });
    expect(r.status).toBe(200);
    expect(r.text).toBe("");
    expect(await h.rows(city.id)).toBe(0);
  });
});

describe("a notification", () => {
  it.each(KINDS)("posted to the %s address is stored as received and answered 202 with no body", async (kind) => {
    const h = setup();
    const city = await h.enrollCity();
    const raw = JSON.stringify(EXAMPLE[kind](), null, 1);
    const r = await h.post(city, kind, null, { raw });
    expect(r.status).toBe(202);
    expect(r.text).toBe("");
    const box = await h.inbox(city);
    expect(box.status).toBe(200);
    expect(box.body.notifications).toHaveLength(1);
    const n = box.body.notifications[0];
    expect(n).toEqual({ id: n.id, received_at: T0, kind: ROW_KIND[kind], payload: EXAMPLE[kind]() });
    // The payload is Graph's body exactly as received, byte for byte, not a re-serialized copy.
    expect(box.text).toContain(`"payload":${raw}}`);
    expect(box.body.cursor).toBe(n.id);
  });

  it("is answered without waiting for the wake, which runs after the answer", async () => {
    const h = setup();
    const city = await h.enrollCity();
    let woken = 0;
    h.deps.wake = {
      enabled: true,
      open: async () => new Response(null, { status: 500 }),
      notify: () => {
        woken += 1;
        return new Promise<void>(() => {}); // never settles
      },
    };
    const r = await h.post(city, "notifications", fixtures.chatMessage());
    expect(r.status).toBe(202);
    expect(h.deferred).toHaveLength(1);
    // The deferred hint reads the city's live credentials first, then calls the object.
    await new Promise((resolve) => setTimeout(resolve, 50));
    expect(woken).toBe(1);
  });

  it("at the largest body is answered 202 inside Graph's 3 seconds", async () => {
    const h = setup();
    const city = await h.enrollCity();
    const payload = fixtures.chatMessage();
    const skeleton = JSON.stringify(payload).length;
    payload.value[0].encryptedContent.data = "A".repeat(MAX_BODY_BYTES - skeleton + "<<--EncryptedContent-->".length);
    const raw = JSON.stringify(payload);
    expect(new TextEncoder().encode(raw).byteLength).toBe(MAX_BODY_BYTES);
    const started = Date.now();
    const r = await h.post(city, "notifications", null, { raw });
    const elapsed = Date.now() - started;
    expect(r.status).toBe(202);
    expect(elapsed).toBeLessThan(3000);
    expect(await h.rows(city.id)).toBe(1);
  });

  it("is listed and fetched only with its own city's credential", async () => {
    const h = setup();
    const a = await h.enrollCity();
    const b = await h.enrollCity();
    const fromA = fixtures.chatMessage();
    fromA.value[0].resourceData.id = `a-${uniq()}`;
    const fromB = fixtures.chatMessage();
    fromB.value[0].resourceData.id = `b-${uniq()}`;
    expect((await h.post(a, "notifications", fromA)).status).toBe(202);
    expect((await h.post(b, "notifications", fromB)).status).toBe(202);

    const boxA = await h.inbox(a);
    expect(boxA.body.notifications.map((n: any) => n.payload)).toEqual([fromA]);
    const boxB = await h.inbox(b);
    expect(boxB.body.notifications.map((n: any) => n.payload)).toEqual([fromB]);

    for (const token of [null, "tgc_invented-unknown", "Basic abc"]) {
      const r = await h.call("GET", "/v1/inbox", { token });
      expect(r.status).toBe(401);
      expect(r.body).toEqual({ error: "unauthorized" });
    }
    await h.revoke(a.id);
    expect((await h.inbox(a)).status).toBe(401);
    expect((await h.inbox(b)).body.notifications).toHaveLength(1);
  });

  it("is deleted by its own city's ack, and no other city's ack touches it", async () => {
    const h = setup();
    const a = await h.enrollCity();
    const b = await h.enrollCity();
    await h.post(a, "notifications", fixtures.chatMessage());
    await h.post(a, "lifecycle", fixtures.lifecycle());
    await h.post(b, "notifications", fixtures.chatMessage());
    const [first, second] = (await h.inbox(a)).body.notifications;
    const [ofB] = (await h.inbox(b)).body.notifications;

    // B acks A's id: a no-op 200, and A still holds it.
    expect(await h.ack(b, [first.id])).toMatchObject({ status: 200, body: { ok: true } });
    expect((await h.inbox(a)).body.notifications).toHaveLength(2);

    // A acks its first: exactly that one is gone; a repeated ack is a no-op.
    expect(await h.ack(a, [first.id])).toMatchObject({ status: 200, body: { ok: true } });
    expect((await h.inbox(a)).body.notifications.map((n: any) => n.id)).toEqual([second.id]);
    expect(await h.ack(a, [first.id])).toMatchObject({ status: 200, body: { ok: true } });
    expect(await env.DB.prepare("SELECT COUNT(*) AS n FROM notifications WHERE id = ?").bind(first.id).first("n")).toBe(0);
    expect((await h.inbox(b)).body.notifications.map((n: any) => n.id)).toEqual([ofB.id]);
  });

  it.each([
    ["no ids", []],
    ["501 ids", Array.from({ length: 501 }, (_, i) => i + 1)],
    ["a zero", [0]],
    ["a string", ["1"]],
    ["a fraction", [1.5]],
    ["not a list", 7],
  ])("ack refuses %s with 400", async (_name, ids) => {
    const h = setup();
    const city = await h.enrollCity();
    expect(await h.ack(city, ids)).toMatchObject({ status: 400, body: { error: "bad_request" } });
  });

  it("pages oldest first by after, limit and cursor", async () => {
    const h = setup();
    const city = await h.enrollCity();
    for (let i = 0; i < 5; i++) {
      h.clock.now = T0 + i;
      await h.post(city, "notifications", fixtures.chatMessage());
    }
    const all = (await h.inbox(city)).body.notifications.map((n: any) => n.id);
    expect(all).toHaveLength(5);
    expect([...all].sort((x: number, y: number) => x - y)).toEqual(all);
    const page = await h.inbox(city, "?limit=2");
    expect(page.body.notifications.map((n: any) => n.id)).toEqual(all.slice(0, 2));
    expect(page.body.cursor).toBe(all[1]);
    const next = await h.inbox(city, `?after=${page.body.cursor}&limit=2`);
    expect(next.body.notifications.map((n: any) => n.id)).toEqual(all.slice(2, 4));
    const empty = await h.inbox(city, `?after=${all[4]}`);
    expect(empty.body).toEqual({ notifications: [], cursor: all[4] });
    for (const q of ["?limit=0", "?limit=201", "?after=-1", "?after=x", "?limit=1.5"]) {
      expect((await h.inbox(city, q)).status).toBe(400);
    }
  });

  it("pages stop after the row that passes the page's byte budget, and always hold one row", async () => {
    const h = setup({ limits: { pageBytes: 1500 } });
    const city = await h.enrollCity();
    for (let i = 0; i < 4; i++) await h.post(city, "notifications", fixtures.chatMessage());
    const one = JSON.stringify(fixtures.chatMessage()).length;
    expect(one).toBeGreaterThan(750);
    expect(one).toBeLessThan(1500);
    const page = await h.inbox(city);
    expect(page.body.notifications).toHaveLength(2);
    const tiny = setup({ limits: { pageBytes: 1 } });
    const other = await tiny.enrollCity();
    await tiny.post(other, "notifications", fixtures.chatMessage());
    await tiny.post(other, "notifications", fixtures.chatMessage());
    expect((await tiny.inbox(other)).body.notifications).toHaveLength(1);
  });
});

describe("the bounds", () => {
  it.each(KINDS)("a POST to an unknown %s address is refused 404 and nothing is stored", async (kind) => {
    const h = setup();
    const before = await env.DB.prepare("SELECT COUNT(*) AS n FROM notifications").first<number>("n");
    for (const hook of ["B".repeat(43), "short", "%2e%2e"]) {
      const r = await h.post({ hook }, kind, fixtures.chatMessage());
      expect(r.status).toBe(404);
    }
    expect(await env.DB.prepare("SELECT COUNT(*) AS n FROM notifications").first<number>("n")).toBe(before);
  });

  it("a body over the bound is refused 413, declared or streamed, and nothing is stored", async () => {
    const h = setup({ limits: { maxBodyBytes: 2000 } });
    const city = await h.enrollCity();
    const payload = fixtures.chatMessage();
    payload.value[0].encryptedContent.data = "A".repeat(2000);
    const raw = JSON.stringify(payload);
    const declared = await h.post(city, "notifications", null, { raw });
    expect(declared).toMatchObject({ status: 413, body: { error: "too_large" } });
    const bytes = new TextEncoder().encode(raw);
    const stream = new ReadableStream<Uint8Array>({
      start(c) {
        for (let i = 0; i < bytes.length; i += 500) c.enqueue(bytes.slice(i, i + 500));
        c.close();
      },
    });
    const streamed = await h.call("POST", `/graph/${city.hook}/notifications`, { body: stream });
    expect(streamed).toMatchObject({ status: 413, body: { error: "too_large" } });
    expect(await h.rows(city.id)).toBe(0);
    // At the bound exactly, it is stored.
    payload.value[0].encryptedContent.data = "A".repeat(2000 - (raw.length - 2000));
    expect(new TextEncoder().encode(JSON.stringify(payload)).byteLength).toBe(2000);
    expect((await h.post(city, "notifications", payload)).status).toBe(202);
  });

  it("past the held count a POST is answered 503 and Graph retries; an ack makes room", async () => {
    const h = setup({ limits: { maxHeld: 3 } });
    const city = await h.enrollCity();
    for (let i = 0; i < 3; i++) expect((await h.post(city, "notifications", fixtures.chatMessage())).status).toBe(202);
    const full = await h.post(city, "lifecycle", fixtures.lifecycle());
    expect(full).toMatchObject({ status: 503, body: { error: "held_cap" } });
    expect(await h.rows(city.id)).toBe(3);
    const other = await h.enrollCity();
    expect((await h.post(other, "notifications", fixtures.chatMessage())).status).toBe(202);
    const [first] = (await h.inbox(city)).body.notifications;
    await h.ack(city, [first.id]);
    expect((await h.post(city, "lifecycle", fixtures.lifecycle())).status).toBe(202);
  });

  it("past the held bytes a POST is answered 503", async () => {
    const one = JSON.stringify(fixtures.chatMessage()).length;
    const h = setup({ limits: { maxHeldBytes: one * 2 + 10 } });
    const city = await h.enrollCity();
    expect((await h.post(city, "notifications", fixtures.chatMessage())).status).toBe(202);
    expect((await h.post(city, "notifications", fixtures.chatMessage())).status).toBe(202);
    expect(await h.post(city, "notifications", fixtures.chatMessage())).toMatchObject({ status: 503, body: { error: "held_cap" } });
    expect(await h.rows(city.id)).toBe(2);
  });

  it("the daily cron deletes a notification 72 hours after receipt, and not before", async () => {
    expect(HOLD_SECONDS).toBe(72 * HOUR);
    const h = setup();
    const city = await h.enrollCity();
    await h.post(city, "notifications", fixtures.chatMessage());
    h.clock.now = T0 + HOLD_SECONDS - 1;
    await h.gateway().maintain();
    expect(await h.rows(city.id)).toBe(1);
    h.clock.now = T0 + HOLD_SECONDS;
    const report = await h.gateway().maintain();
    expect(report.notifications_expired).toBeGreaterThanOrEqual(1);
    expect(await h.rows(city.id)).toBe(0);
  });

  it("a failed D1 write is answered 500, so Graph retries", async () => {
    const h = setup();
    const city = await h.enrollCity();
    const broken = setup({ db: flakyDb("INSERT INTO notifications") });
    const r = await broken.post(city, "notifications", fixtures.chatMessage());
    expect(r).toMatchObject({ status: 500, body: { error: "store_failed" } });
    expect(await h.rows(city.id)).toBe(0);
    expect(broken.deferred).toHaveLength(0);
  });
});

describe("rule A: a POST must carry a clientState the box registered", () => {
  it("a POST in which no item carries a registered clientState is answered 202, not stored, and counted", async () => {
    const h = setup();
    const city = await h.enrollCity(["the-box-state"]);
    const r = await h.post(city, "notifications", fixtures.chatMessage());
    expect(r.status).toBe(202);
    expect(r.text).toBe("");
    expect(await h.rows(city.id)).toBe(0);
    expect(h.deferred).toHaveLength(0);
    const s = await h.status(city);
    expect(s.body).toMatchObject({ held: 0, dropped: 1, last_dropped_at: T0, last_received_at: null });
  });

  it("a POST with one registered item among others is stored whole", async () => {
    const h = setup();
    const city = await h.enrollCity(["the-box-state"]);
    const payload = fixtures.chatMessage();
    const ours = structuredClone(payload.value[0]);
    ours.clientState = "the-box-state";
    payload.value.push(ours);
    expect((await h.post(city, "notifications", payload)).status).toBe(202);
    expect((await h.inbox(city)).body.notifications[0].payload).toEqual(payload);
  });

  it.each([
    ["not JSON", "this is not json"],
    ["JSON without value[]", JSON.stringify({ clientState: FIXTURE_STATES.chatMessage })],
    ["a value that is not a list", JSON.stringify({ value: { clientState: FIXTURE_STATES.chatMessage } })],
    ["an item whose clientState is not a string", JSON.stringify({ value: [{ clientState: 7 }] })],
    ["invalid UTF-8", new Uint8Array([0x7b, 0x22, 0xff, 0xfe, 0x22, 0x7d])],
  ])("%s is answered 202 and dropped", async (_name, raw) => {
    const h = setup();
    const city = await h.enrollCity();
    const r = await h.post(city, "notifications", null, { raw: raw as BodyInit });
    expect(r.status).toBe(202);
    expect(await h.rows(city.id)).toBe(0);
    expect((await h.status(city)).body.dropped).toBe(1);
  });

  it("PUT /v1/client-states replaces the set", async () => {
    const h = setup();
    const city = await h.enrollCity(["first-state"]);
    const withState = (state: string) => {
      const p = fixtures.chatMessage();
      p.value[0].clientState = state;
      return p;
    };
    expect((await h.post(city, "notifications", withState("first-state"))).status).toBe(202);
    expect(await h.registerStates(city, ["second-state"])).toMatchObject({ status: 200, body: { ok: true, count: 1 } });
    await h.post(city, "notifications", withState("first-state"));
    await h.post(city, "notifications", withState("second-state"));
    expect((await h.inbox(city)).body.notifications.map((n: any) => n.payload.value[0].clientState)).toEqual(["first-state", "second-state"]);
    expect(await h.registerStates(city, [])).toMatchObject({ status: 200, body: { ok: true, count: 0 } });
    await h.post(city, "notifications", withState("second-state"));
    expect(await h.rows(city.id)).toBe(2);
    expect((await h.status(city)).body).toMatchObject({ dropped: 2, client_states: 0 });
  });

  it("an upper-case hash is the same hash; a malformed set is refused 400", async () => {
    const h = setup();
    const city = await h.enrollCity([]);
    const upper = (await sha256Hex("upper-state")).toUpperCase();
    expect(await h.call("PUT", "/v1/client-states", { token: city.token, json: { sha256: [upper] } })).toMatchObject({ status: 200 });
    const p = fixtures.chatMessage();
    p.value[0].clientState = "upper-state";
    await h.post(city, "notifications", p);
    expect(await h.rows(city.id)).toBe(1);
    const bad = [
      { sha256: ["abc"] },
      { sha256: ["g".repeat(64)] },
      { sha256: Array.from({ length: 9 }, (_, i) => String(i).repeat(64)) },
      { sha256: "a".repeat(64) },
      {},
    ];
    for (const json of bad) {
      expect(await h.call("PUT", "/v1/client-states", { token: city.token, json })).toMatchObject({ status: 400, body: { error: "bad_request" } });
    }
  });

  it("one city's registration never makes another city store", async () => {
    const h = setup();
    const a = await h.enrollCity(["a-state"]);
    const b = await h.enrollCity(["b-state"]);
    const p = fixtures.chatMessage();
    p.value[0].clientState = "b-state";
    expect((await h.post(a, "notifications", p)).status).toBe(202);
    expect(await h.rows(a.id)).toBe(0);
    expect(await h.rows(b.id)).toBe(0);
  });
});

describe("enrollment and the credential", () => {
  it("a code works once", async () => {
    const h = setup();
    const code = await h.mintCode();
    expect(code).toMatch(/^[0-9A-HJKMNP-TV-Z]{4}(-[0-9A-HJKMNP-TV-Z]{4}){3}$/);
    const first = await h.enroll(code);
    expect(first.status).toBe(200);
    expect(first.body).toEqual({ city_id: expect.stringMatching(/^city_[0-9a-f]{24}$/), credential: expect.stringMatching(/^tgc_[A-Za-z0-9_-]{43}$/) });
    const again = await h.enroll(code);
    expect(again).toMatchObject({ status: 403, body: { error: "forbidden" } });
    expect(await h.enroll(code.toLowerCase().replaceAll("-", " "))).toMatchObject({ status: 403 });
  });

  it("an expired, unknown or malformed code is refused 403; a malformed body 400", async () => {
    const h = setup();
    const code = await h.mintCode();
    h.clock.now = T0 + 3 * DAY;
    expect(await h.enroll(code)).toMatchObject({ status: 403, body: { error: "forbidden" } });
    expect(await h.enroll("ZZZZ-ZZZZ-ZZZZ-ZZZZ")).toMatchObject({ status: 403 });
    expect(await h.enroll("not a code")).toMatchObject({ status: 403 });
    expect(await h.call("POST", "/v1/enroll", { json: { code } })).toMatchObject({ status: 400 });
  });

  it("the credential is stored only as its sha256", async () => {
    const h = setup();
    const r = await h.enroll(await h.mintCode());
    const row = await env.DB.prepare("SELECT token_sha256 FROM credentials WHERE city_id = ?").bind(r.body.city_id).first<string>("token_sha256");
    expect(row).toBe(await sha256Hex(r.body.credential));
  });

  it("a revoked credential is 401 on every city route", async () => {
    const h = setup();
    const city = await h.enrollCity();
    await h.revoke(city.id);
    const calls: Array<[string, string, unknown]> = [
      ["GET", "/v1/inbox", undefined],
      ["POST", "/v1/inbox/ack", { ids: [1] }],
      ["GET", "/v1/addresses", undefined],
      ["PUT", "/v1/client-states", { sha256: [] }],
      ["GET", "/v1/status", undefined],
    ];
    for (const [method, path, json] of calls) {
      expect(await h.call(method, path, { token: city.token, json })).toMatchObject({ status: 401, body: { error: "unauthorized" } });
    }
  });

  it("the operator routes need the admin token", async () => {
    const h = setup();
    for (const token of [null, "wrong", ""]) {
      expect((await h.call("POST", "/v1/admin/enroll-codes", { token, json: { city_name: "x" } })).status).toBe(401);
      expect((await h.call("GET", "/v1/admin/cities", { token })).status).toBe(401);
    }
    const unset = setup({ adminToken: "" });
    expect((await unset.call("GET", "/v1/admin/cities", { token: "" })).status).toBe(401);
  });

  it("each city has its own two addresses under the public origin", async () => {
    const h = setup();
    const a = await h.enrollCity();
    const b = await h.enrollCity();
    expect(a.notificationUrl).toMatch(/^https:\/\/teams\.test\/graph\/[A-Za-z0-9_-]{43}\/notifications$/);
    expect(a.lifecycleUrl).toBe(a.notificationUrl.replace(/notifications$/, "lifecycle"));
    expect(a.hook).not.toBe(b.hook);
    const notHttps = setup({ publicUrl: "http://teams.test" });
    expect(await notHttps.call("GET", "/v1/addresses", { token: a.token })).toMatchObject({ status: 503, body: { error: "not_configured" } });
    const slash = setup({ publicUrl: "https://teams.test/" });
    expect((await slash.call("GET", "/v1/addresses", { token: a.token })).body.notification_url).toBe(a.notificationUrl);
  });
});

describe("status, health and the operator's list", () => {
  it("status reports this city's hold and drops; healthz reports the total and the last notification", async () => {
    const h = setup();
    const city = await h.enrollCity();
    expect((await h.status(city)).body).toEqual({
      held: 0,
      held_bytes: 0,
      oldest_received_at: null,
      last_received_at: null,
      dropped: 0,
      last_dropped_at: null,
      client_states: 3,
    });
    const raw = JSON.stringify(fixtures.lifecycle());
    h.clock.now = T0 + 5;
    await h.post(city, "lifecycle", null, { raw });
    expect((await h.status(city)).body).toMatchObject({ held: 1, held_bytes: raw.length, oldest_received_at: T0 + 5, last_received_at: T0 + 5 });
    const health = await h.call("GET", "/healthz");
    expect(health.status).toBe(200);
    expect(health.body).toEqual({ ok: true, held_total: expect.any(Number), last_notification_at: T0 + 5 });
  });

  it("the operator's list carries counts and never a hook or a credential", async () => {
    const h = setup();
    const city = await h.enrollCity();
    await h.post(city, "notifications", fixtures.chatMessage());
    const r = await h.call("GET", "/v1/admin/cities", { token: "test-admin-token-harness" });
    expect(r.status).toBe(200);
    const mine = r.body.cities.find((c: any) => c.id === city.id);
    expect(mine).toMatchObject({ name: "Invented City", box_name: "invented-box", held: 1, dropped: 0, credentials: 1, client_states: 3 });
    expect(r.text).not.toContain(city.hook);
    expect(r.text).not.toContain(city.token);
  });
});

describe("the router", () => {
  it("answers 404 for an unknown path and 405 for a wrong method", async () => {
    const h = setup();
    const city = await h.enrollCity();
    for (const path of ["/", "/nope", "/__proto__", "/constructor", `/graph/${city.hook}`, `/graph/${city.hook}/other`, `/graph/${city.hook}/notifications/x`, "/graph//notifications"]) {
      expect((await h.call("GET", path)).status).toBe(404);
    }
    expect(await h.call("GET", `/graph/${city.hook}/notifications`)).toMatchObject({ status: 405, body: { error: "method_not_allowed" } });
    expect((await h.call("GET", `/graph/${city.hook}/lifecycle`)).status).toBe(405);
    expect((await h.call("POST", "/v1/inbox", { token: city.token })).status).toBe(405);
    expect((await h.call("PATCH", "/v1/inbox", { token: city.token })).status).toBe(405);
    expect((await h.call("DELETE", `/graph/${city.hook}/notifications`)).status).toBe(405);
  });
});

describe("logs", () => {
  it("no log line carries a hook, a token, a credential, a clientState, a tenant, a subscription, a resource or a body", async () => {
    const h = setup({ limits: { maxBodyBytes: 4000, maxHeld: 1 } });
    const city = await h.enrollCity();
    await h.validate(city.hook, "notifications", TOKEN);
    await h.validate(city.hook, "lifecycle", TOKEN);
    await h.validate("C".repeat(43), "notifications", TOKEN);
    const payload = fixtures.chatMessage();
    await h.post(city, "notifications", payload);
    await h.post(city, "lifecycle", fixtures.lifecycle()); // over the held count
    const stranger = fixtures.messageBasic();
    stranger.value[0].clientState = "unregistered-state";
    await h.post(city, "notifications", stranger); // dropped
    const big = fixtures.chatMessage();
    big.value[0].encryptedContent.data = "A".repeat(5000);
    await h.post(city, "notifications", big); // 413
    const box = await h.inbox(city);
    await h.ack(city, box.body.notifications.map((n: any) => n.id));
    await h.status(city);
    await h.call("GET", "/v1/inbox", { token: "tgc_invented-unknown" });
    const broken = setup({ db: flakyDb("INSERT INTO notifications") });
    await broken.post(city, "notifications", payload);
    await h.gateway().maintain();

    const lines = [...h.logs, ...broken.logs].map((l) => JSON.stringify(l));
    expect(lines.length).toBeGreaterThan(5);
    const secrets = [
      city.hook,
      city.token,
      "test-admin-token-harness",
      "opaque token",
      ...Object.values(FIXTURE_STATES),
      "unregistered-state",
      "TenantForWhichNotificationWasSent",
      "example-tenant-id",
      "example-subscription-id",
      "subscription_guid",
      "chats(",
      "1612289765949",
      "EncryptedContent",
      "ValidationTokens",
    ];
    for (const line of lines) {
      for (const s of secrets) expect(line).not.toContain(s);
      for (const v of Object.values(JSON.parse(line))) expect(["string", "number", "boolean"]).toContain(typeof v);
    }
  });
});
