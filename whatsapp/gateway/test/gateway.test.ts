/**
 * The gateway's contract v1 (README.md, "The contract"), route by route, on a real D1 in workerd
 * with a fake Graph API. Every case of the bead's test list is here, with the 11/4 additions (the
 * hold until the ack by id, the no-op ack of a deleted id, the no-op repeated ack).
 */
import { createScheduledController, env, SELF } from "cloudflare:test";
import { describe, expect, it, vi } from "vitest";
import { HOLD_SECONDS, MAX_BODY_BYTES, MAX_PENDING } from "../src/gateway.js";
import { signatureHeader } from "../src/meta.js";
import worker from "../src/index.js";
import {
  bsuid,
  changeAs,
  DAY,
  flakyDb,
  HOUR,
  mediaPayload,
  PNID,
  phone,
  reactionPayload,
  SECRETS,
  setup,
  statusPayload,
  T0,
  textAs,
  textPayload,
  uniq,
  userOf,
} from "./harness.js";

const CLOSE = DAY - 120; // the window's length after the margin

/** The gateway's own lines, as the person reads them. */
const CANNED = "This is Dynasty Computer. To connect, send the six-digit code from your page: press Get my code there.";
const WRONG_CODE =
  "That code didn't work. Press Get my code on your page once more and send the six digits it shows. A new code replaces the old one, and each lasts a day.";
const TOO_MANY_CODES =
  "That was too many tries from this phone. Codes work again 24 hours after your first try. Until then, please ask the person who set this up for you.";
const welcomeTo = (name: string) => `You're connected to ${name}'s AI super employee. Say hi.`;

/** Every text the gateway sent this phone's user id, oldest first. */
const heard = (t: ReturnType<typeof setup>, wa: string) =>
  t.graph.sends().filter((c) => c.body?.recipient === userOf(wa)).map((c) => c.body?.text.body);
/** The code attempts counted for this phone's user id (null: no row). */
const attemptsOf = async (wa: string) =>
  (await env.DB.prepare("SELECT code_attempts FROM unknown_senders WHERE sender_key = ?").bind(userOf(wa)).first<{ code_attempts: number }>())
    ?.code_attempts ?? null;
/** The i-th six-digit code no city ever made: the tests share one D1, so a neighbour of a code can be another's. */
const deadCode = async (i = 0) => {
  const { results } = await env.DB.prepare("SELECT code FROM invite_codes").all<{ code: string }>();
  const made = new Set(results.map((r) => r.code));
  for (let n = 100_000; ; n++) if (!made.has(String(n)) && i-- === 0) return String(n);
};

describe("Meta side: the verify handshake", () => {
  it("echoes hub.challenge only for the verify token", async () => {
    const t = setup();
    const ok = await t.call("GET", `/meta/webhook?hub.mode=subscribe&hub.verify_token=${SECRETS.verify}&hub.challenge=1158201444`);
    expect(ok.status).toBe(200);
    expect(ok.body).toBe("1158201444");
    const bad = await t.call("GET", "/meta/webhook?hub.mode=subscribe&hub.verify_token=wrong&hub.challenge=1158201444");
    expect(bad.status).toBe(403);
    const mode = await t.call("GET", `/meta/webhook?hub.mode=unsubscribe&hub.verify_token=${SECRETS.verify}&hub.challenge=1`);
    expect(mode.status).toBe(403);
  });

  it("refuses the handshake while no verify token is configured", async () => {
    const t = setup({ config: { metaVerifyToken: "" } });
    const r = await t.call("GET", "/meta/webhook?hub.mode=subscribe&hub.verify_token=&hub.challenge=1");
    expect(r.status).toBe(403);
  });
});

describe("Meta side: the signature", () => {
  it("a tampered byte answers 401 and stores nothing", async () => {
    const t = setup();
    const city = await t.enrollCity();
    const wa = await t.join(city);
    const before = (await t.held(city)).length;
    const payload = textPayload(wa, "hello", { wamid: `wamid.${uniq()}`, ts: t.clock.now });
    const raw = new TextEncoder().encode(JSON.stringify(payload));
    const good = await signatureHeader(raw, SECRETS.app);
    // Tamper inside the message text, so the payload stays one the gateway would store: only the
    // signature check stands between it and the inbox.
    const at = new TextDecoder().decode(raw).indexOf('"hello"') + 1;
    expect(at).toBeGreaterThan(0);
    raw[at] = "j".charCodeAt(0);
    const r = await t.call("POST", "/meta/webhook", { raw, headers: { "x-hub-signature-256": good } });
    expect(r.status).toBe(401);
    expect((await t.held(city)).length).toBe(before);
    // The same tampered bytes signed properly would have been stored (the check is what refused it).
    const resigned = await t.call("POST", "/meta/webhook", { raw, headers: { "x-hub-signature-256": await signatureHeader(raw, SECRETS.app) } });
    expect(resigned.status).toBe(200);
    expect((await t.held(city)).length).toBe(before + 1);
  });

  it("a missing header answers 401 and stores nothing", async () => {
    const t = setup();
    const city = await t.enrollCity();
    const wa = await t.join(city);
    const before = (await t.held(city)).length;
    const r = await t.webhook(textPayload(wa, "hello", { wamid: `wamid.${uniq()}`, ts: t.clock.now }), null);
    expect(r.status).toBe(401);
    expect((await t.held(city)).length).toBe(before);
  });

  it("a body over 1.9 MB answers 413", async () => {
    const t = setup();
    const big = new Uint8Array(MAX_BODY_BYTES + 1).fill(0x20);
    const r = await t.call("POST", "/meta/webhook", { raw: big, headers: { "x-hub-signature-256": "sha256=00" } });
    expect(r.status).toBe(413);
  });
});

describe("Meta side: routing by phone", () => {
  it("a payload for another phone number id is dropped and counted", async () => {
    const t = setup();
    const city = await t.enrollCity();
    const wa = await t.join(city);
    const before = (await t.held(city)).length;
    const counted = async () =>
      (await env.DB.prepare("SELECT value FROM stats WHERE name = 'dropped_wrong_number'").first<{ value: number }>())?.value ?? 0;
    const was = await counted();
    const r = await t.webhook(textPayload(wa, "hi", { wamid: `wamid.${uniq()}`, ts: t.clock.now, pnid: "999999999999999" }));
    expect(r.status).toBe(200);
    expect((await t.held(city)).length).toBe(before);
    expect(await counted()).toBe(was + 1);
  });

  it("a bound sender's text lands in exactly its city's inbox and in no other", async () => {
    const t = setup();
    const a = await t.enrollCity();
    const b = await t.enrollCity();
    const waA = await t.join(a);
    await t.join(b);
    const { res, wamid } = await t.say(waA, "only for A", { name: "Ana" });
    expect(res.status).toBe(200);
    const inA = (await t.inbox(a)).body.deliveries.filter((d: any) => d.kind === "message");
    expect(inA).toHaveLength(1);
    expect(inA[0]).toMatchObject({ kind: "message", wa_id: waA, profile_name: "Ana" });
    expect(inA[0].message).toMatchObject({ id: wamid, type: "text", text: { body: "only for A" } });
    const inB = (await t.inbox(b)).body.deliveries;
    expect(inB.some((d: any) => d.message?.id === wamid)).toBe(false);
  });

  it("a live invite code binds the phone, marks the code used, appends the joined entry and sends the welcome once", async () => {
    const t = setup();
    const city = await t.enrollCity("Example Works");
    const code = await t.invite(city);
    const wa = phone();
    const { res, wamid } = await t.say(wa, ` ${code} `, { name: "Example Owner" });
    expect(res.status).toBe(200);
    const deliveries = (await t.inbox(city)).body.deliveries;
    expect(deliveries).toHaveLength(1);
    expect(deliveries[0]).toMatchObject({ kind: "joined", wa_id: wa, profile_name: "Example Owner" });
    expect(deliveries[0].message.id).toBe(wamid);
    const used = await env.DB.prepare("SELECT used_at FROM invite_codes WHERE code = ?").bind(code).first<{ used_at: number }>();
    expect(used?.used_at).toBe(t.clock.now);
    const welcome = t.graph.sends();
    expect(welcome).toHaveLength(1);
    expect(welcome[0]!.body).toMatchObject({ recipient: userOf(wa), type: "text", text: { body: welcomeTo("Example Works") } });
    // The code is spent: a second phone texting it hears that it did not work (gp-s0eb8), never a
    // welcome.
    const other = phone();
    await t.say(other, code);
    expect((await t.inbox(city)).body.deliveries).toHaveLength(1);
    expect(t.graph.sends().filter((c) => c.body?.recipient === userOf(other)).map((c) => c.body?.text.body)).toEqual([WRONG_CODE]);
  });

  it("a payload carrying the invite text twice binds once and welcomes once", async () => {
    const t = setup();
    const city = await t.enrollCity();
    const code = await t.invite(city);
    const wa = phone();
    const wamid = `wamid.${uniq()}`;
    const payload = textPayload(wa, code, { wamid, ts: t.clock.now });
    const value = payload.entry[0].changes[0].value;
    value.messages.push(JSON.parse(JSON.stringify(value.messages[0])));
    expect((await t.webhook(payload)).status).toBe(200);
    expect((await t.inbox(city)).body.deliveries).toHaveLength(1);
    expect(t.graph.sends().filter((c) => c.body?.recipient === userOf(wa))).toHaveLength(1);
  });

  it("an unknown sender gets the canned line once and silence on the next message within 7 days", async () => {
    const t = setup();
    const stranger = phone();
    await t.say(stranger, "hello?");
    await t.say(stranger, "anyone?");
    t.clock.now += 6 * DAY;
    await t.say(stranger, "still there?");
    const lines = t.graph.sends().filter((c) => c.body?.recipient === userOf(stranger));
    expect(lines).toHaveLength(1);
    expect(lines[0]!.body?.text.body).toBe(CANNED);
    t.clock.now += DAY + 1;
    await t.say(stranger, "a week later");
    expect(t.graph.sends().filter((c) => c.body?.recipient === userOf(stranger))).toHaveLength(2);
  });

  it("a Meta redelivery of the same wamid yields one delivery", async () => {
    const t = setup();
    const city = await t.enrollCity();
    const wa = await t.join(city);
    const { wamid } = await t.say(wa, "once");
    const again = await t.say(wa, "once", { wamid });
    expect(again.res.status).toBe(200);
    const rows = (await t.inbox(city)).body.deliveries.filter((d: any) => d.message?.id === wamid);
    expect(rows).toHaveLength(1);
  });

  it("a message Meta stamped longer ago than any dedup row lives (8 days) is dropped and counted; 7.5 days old still lands", async () => {
    const t = setup();
    const city = await t.enrollCity();
    const wa = await t.join(city);
    t.clock.now = T0 + 9 * DAY;
    const old = await t.say(wa, "from long ago", { ts: T0 + DAY - 1 });
    expect(old.res.status).toBe(200);
    const late = await t.say(wa, "a late first delivery", { ts: T0 + 9 * DAY - Math.floor(7.5 * DAY) });
    const ids = (await t.inbox(city)).body.deliveries.map((d: any) => d.message?.id);
    expect(ids).not.toContain(old.wamid);
    expect(ids).toContain(late.wamid);
    const stale = await env.DB.prepare("SELECT value FROM stats WHERE name = 'stale_messages'").first<{ value: number }>();
    expect(stale?.value ?? 0).toBeGreaterThanOrEqual(1);
  });

  it("a payload too big for one D1 batch lands whole, every message once", async () => {
    const t = setup();
    const city = await t.enrollCity();
    const wa = await t.join(city);
    const payload = textPayload(wa, "m0", { wamid: `wamid.${uniq()}`, ts: t.clock.now });
    const value = payload.entry[0].changes[0].value;
    const first = value.messages[0];
    for (let i = 1; i < 250; i++) value.messages.push({ ...first, id: `wamid.${uniq()}`, text: { body: `m${i}` } });
    expect((await t.webhook(payload)).status).toBe(200);
    expect((await t.webhook(payload)).status).toBe(200);
    const got = [
      ...(await t.inbox(city, "?limit=200")).body.deliveries,
      ...(await t.inbox(city, "?limit=200&after=" + (await t.inbox(city, "?limit=200")).body.cursor)).body.deliveries,
    ].filter((d: any) => d.kind === "message");
    expect(got.map((d: any) => d.message.text.body)).toEqual(Array.from({ length: 250 }, (_, i) => `m${i}`));
  });

  it("a split payload whose second batch fails: one message's bind is never cut in two, and the redelivery binds once and welcomes once", async () => {
    const flaky = flakyDb();
    const t = setup({ db: flaky.db });
    const city = await t.enrollCity();
    const owner = await t.join(city);
    const code = await t.invite(city);
    const stranger = phone();
    // 99 messages of a bound owner (4 statements each since gp-0g2s = 396; gp-lv49: the mark, the
    // delivery, the count, the window), then a stranger's invite text whose 11 statements (gp-lv49:
    // the re-key after the bind) would straddle a cut at 400. Re-cut these counts whenever a
    // message's statements change: the mutation check's "naive batch slicing" survives otherwise.
    const payload = textPayload(owner, "b0", { wamid: `wamid.${uniq()}`, ts: t.clock.now });
    const value = payload.entry[0].changes[0].value;
    const first = value.messages[0];
    for (let i = 1; i < 99; i++) value.messages.push({ ...first, id: `wamid.${uniq()}`, text: { body: `b${i}` } });
    const inviteWamid = `wamid.${uniq()}`;
    value.messages.push({ ...first, from: stranger, from_user_id: userOf(stranger), id: inviteWamid, text: { body: code } });
    value.contacts.push({ profile: { name: "New Owner" }, wa_id: stranger, user_id: userOf(stranger) });
    const welcomesBefore = t.graph.sends().filter((c) => c.body?.recipient === userOf(stranger)).length;
    flaky.arm(1); // the first batch commits, the second fails
    expect((await t.webhook(payload)).status).toBe(500);
    const boundAfterFailure = await env.DB.prepare("SELECT city_id FROM phones WHERE user_id = ?").bind(userOf(stranger)).first();
    expect(boundAfterFailure).toBeNull();
    const codeAfterFailure = await env.DB.prepare("SELECT used_at FROM invite_codes WHERE code = ?").bind(code).first<{ used_at: number | null }>();
    expect(codeAfterFailure?.used_at).toBeNull();
    expect(t.graph.sends().filter((c) => c.body?.recipient === userOf(stranger))).toHaveLength(welcomesBefore);

    expect((await t.webhook(payload)).status).toBe(200);
    const all = (await t.inbox(city, "?limit=200")).body.deliveries.concat(
      (await t.inbox(city, `?limit=200&after=${(await t.inbox(city, "?limit=200")).body.cursor}`)).body.deliveries,
    );
    const joined = all.filter((d: any) => d.kind === "joined" && d.wa_id === stranger);
    expect(joined).toHaveLength(1);
    expect(joined[0].message.id).toBe(inviteWamid);
    expect(all.filter((d: any) => d.message?.id === inviteWamid)).toHaveLength(1);
    expect(all.filter((d: any) => d.kind === "message" && d.wa_id === owner).map((d: any) => d.message.text.body)).toEqual(
      Array.from({ length: 99 }, (_, i) => `b${i}`),
    );
    const usedNow = await env.DB.prepare("SELECT used_at FROM invite_codes WHERE code = ?").bind(code).first<{ used_at: number | null }>();
    expect(usedNow?.used_at).toBe(t.clock.now);
    expect(t.graph.sends().filter((c) => c.body?.recipient === userOf(stranger))).toHaveLength(welcomesBefore + 1);
  });

  it("a webhook whose D1 write fails answers 500 with nothing stored, and its redelivery yields one row", async () => {
    const ok = setup();
    const city = await ok.enrollCity();
    const wa = await ok.join(city);
    const failing: D1Database = {
      prepare: (q: string) => env.DB.prepare(q),
      batch: async () => {
        throw new Error("D1_ERROR: storage unavailable");
      },
      exec: (q: string) => env.DB.exec(q),
      dump: () => env.DB.dump(),
      withSession: (c?: string) => env.DB.withSession(c as never),
    } as unknown as D1Database;
    const broken = setup({ db: failing });
    const wamid = `wamid.${uniq()}`;
    const before = (await ok.held(city)).length;
    const r = await broken.say(wa, "durable", { wamid });
    expect(r.res.status).toBe(500);
    expect((await ok.held(city)).length).toBe(before);
    const again = await ok.say(wa, "durable", { wamid });
    expect(again.res.status).toBe(200);
    expect((await ok.inbox(city)).body.deliveries.filter((d: any) => d.message?.id === wamid)).toHaveLength(1);
  });

  it("an invite text whose welcome send fails still binds and answers 200; its redelivery is one row and no second bind", async () => {
    const t = setup();
    const city = await t.enrollCity();
    const code = await t.invite(city);
    const wa = phone();
    t.graph.failNext({ status: 500, body: { error: { code: 1, message: "An unknown error occurred" } } });
    const first = await t.say(wa, code);
    expect(first.res.status).toBe(200);
    const bound = await env.DB.prepare("SELECT city_id FROM phones WHERE user_id = ?").bind(userOf(wa)).first<{ city_id: string }>();
    expect(bound?.city_id).toBe(city.id);
    const again = await t.say(wa, code, { wamid: first.wamid });
    expect(again.res.status).toBe(200);
    const rows = (await t.inbox(city)).body.deliveries;
    expect(rows).toHaveLength(1);
    expect(rows[0].kind).toBe("joined");
    expect(t.graph.sends()).toHaveLength(1); // the failed welcome; no second welcome
    const failed = await env.DB.prepare("SELECT value FROM stats WHERE name = 'welcome_failed'").first<{ value: number }>();
    expect(failed?.value ?? 0).toBeGreaterThanOrEqual(1);
  });

  it("a phone bound to one city texting another city's code stays put; the code stays live", async () => {
    const t = setup();
    const a = await t.enrollCity();
    const b = await t.enrollCity();
    const wa = await t.join(a);
    const codeB = await t.invite(b);
    await t.say(wa, codeB);
    const bound = await env.DB.prepare("SELECT city_id FROM phones WHERE user_id = ?").bind(userOf(wa)).first<{ city_id: string }>();
    expect(bound?.city_id).toBe(a.id);
    expect((await t.inbox(b)).body.deliveries).toHaveLength(0);
    const live = await env.DB.prepare("SELECT used_at FROM invite_codes WHERE code = ?").bind(codeB).first<{ used_at: number | null }>();
    expect(live?.used_at).toBeNull();
  });

  it("minting a new invite code retires the city's previous live one", async () => {
    const t = setup();
    const city = await t.enrollCity();
    const first = await t.invite(city);
    const second = await t.invite(city);
    expect(second).not.toBe(first);
    const wa = phone();
    await t.say(wa, first);
    expect((await t.inbox(city)).body.deliveries).toHaveLength(0);
    await t.say(wa, second);
    expect((await t.inbox(city)).body.deliveries).toHaveLength(1);
  });

  it("an invite code expires after 24 hours", async () => {
    const t = setup();
    const city = await t.enrollCity();
    const r = await t.call("POST", "/v1/invites", { token: city.token });
    expect(r.body.code).toMatch(/^\d{6}$/);
    expect(r.body.expires_at).toBe(t.clock.now + DAY);
    t.clock.now += DAY;
    await t.say(phone(), r.body.code);
    expect((await t.inbox(city)).body.deliveries).toHaveLength(0);
  });

  it("five wrong codes in a day stop a phone's code attempts, the right one included", async () => {
    const t = setup();
    const city = await t.enrollCity();
    const code = await t.invite(city);
    const wa = phone();
    for (let i = 0; i < 5; i++) {
      const wrong = String((Number(code) + 1 + i) % 1_000_000).padStart(6, "0");
      await t.say(wa, wrong);
    }
    await t.say(wa, code);
    expect((await t.inbox(city)).body.deliveries).toHaveLength(0);
    t.clock.now += DAY + 1;
    const fresh = await t.invite(city);
    await t.say(wa, fresh);
    expect((await t.inbox(city)).body.deliveries).toHaveLength(1);
  });
});

describe("Meta side: invite-code edges", () => {
  it("a wrong-code text Meta redelivers is one attempt, not two", async () => {
    const t = setup();
    const city = await t.enrollCity();
    const code = await t.invite(city);
    const wa = phone();
    for (let i = 0; i < 4; i++) {
      const wrong = String((Number(code) + 1 + i) % 1_000_000).padStart(6, "0");
      const { wamid } = await t.say(wa, wrong);
      await t.say(wa, wrong, { wamid });
    }
    await t.say(wa, code); // the fifth attempt, within the limit
    expect((await t.inbox(city)).body.deliveries.map((d: any) => d.kind)).toEqual(["joined"]);
  });

  it("an invite text Meta stamped before the code expired binds on a redelivery after the expiry", async () => {
    const flaky = flakyDb();
    const t = setup({ db: flaky.db });
    const city = await t.enrollCity();
    const code = await t.invite(city); // expires T0 + 24 h
    const wa = phone();
    const sentAt = T0 + DAY - 10;
    t.clock.now = sentAt;
    flaky.arm(0);
    const first = await t.say(wa, code, { ts: sentAt });
    expect(first.res.status).toBe(500);
    t.clock.now = T0 + DAY + HOUR;
    const again = await t.say(wa, code, { ts: sentAt, wamid: first.wamid });
    expect(again.res.status).toBe(200);
    expect((await t.inbox(city)).body.deliveries.map((d: any) => d.kind)).toEqual(["joined"]);
  });

  it("redeliveries of two wrong-code texts interleaved (A, B, A, B, A) are two attempts, and the owner's right code then binds (gp-0g2s)", async () => {
    const t = setup();
    const city = await t.enrollCity();
    const code = await t.invite(city);
    const wa = phone();
    const wrong = (i: number) => String((Number(code) + 1 + i) % 1_000_000).padStart(6, "0");
    const a = `wamid.${uniq()}`;
    const b = `wamid.${uniq()}`;
    for (const [wamid, text] of [
      [a, wrong(0)],
      [b, wrong(1)],
      [a, wrong(0)],
      [b, wrong(1)],
      [a, wrong(0)],
    ] as const) {
      expect((await t.say(wa, text, { wamid })).res.status).toBe(200);
    }
    expect(await env.DB.prepare("SELECT code_attempts FROM unknown_senders WHERE sender_key = ?").bind(userOf(wa)).first()).toEqual({ code_attempts: 2 });
    await t.say(wa, code);
    expect((await t.inbox(city)).body.deliveries.map((d: any) => d.kind)).toEqual(["joined"]);
  });

  it("the limit and the day are unchanged by the dedup: three more wrong codes after A, B, A, B, A make five, and the right code is then the sixth (gp-0g2s)", async () => {
    const t = setup();
    const city = await t.enrollCity();
    const code = await t.invite(city);
    const wa = phone();
    const wrong = (i: number) => String((Number(code) + 1 + i) % 1_000_000).padStart(6, "0");
    const a = `wamid.${uniq()}`;
    const b = `wamid.${uniq()}`;
    for (const [wamid, text] of [
      [a, wrong(0)],
      [b, wrong(1)],
      [a, wrong(0)],
      [b, wrong(1)],
      [a, wrong(0)],
    ] as const) {
      await t.say(wa, text, { wamid });
    }
    for (let i = 2; i < 5; i++) await t.say(wa, wrong(i));
    await t.say(wa, code);
    expect((await t.inbox(city)).body.deliveries).toHaveLength(0);
    t.clock.now += DAY + 1;
    await t.say(wa, await t.invite(city));
    expect((await t.inbox(city)).body.deliveries.map((d: any) => d.kind)).toEqual(["joined"]);
  });

  it("the cron deletes a counted wrong code's wamid once Meta can no longer redeliver it: 8 days (TOMBSTONE_SECONDS) after it was counted (gp-0g2s)", async () => {
    const t = setup();
    const city = await t.enrollCity();
    const code = await t.invite(city);
    const wrong = String((Number(code) + 1) % 1_000_000).padStart(6, "0");
    const { wamid } = await t.say(phone(), wrong);
    const kept = async () => (await env.DB.prepare("SELECT wamid FROM code_attempt_wamids WHERE wamid = ?").bind(wamid).all()).results.length;
    expect(await kept()).toBe(1);
    t.clock.now = T0 + 8 * DAY - 1;
    await t.gateway.maintain();
    expect(await kept()).toBe(1);
    t.clock.now = T0 + 8 * DAY;
    expect((await t.gateway.maintain()).code_wamids_deleted).toBeGreaterThanOrEqual(1);
    expect(await kept()).toBe(0);
  });
});

describe("Meta side: the invite code as people send it (gp-s0eb8)", () => {
  const halves = (code: string) => [code.slice(0, 3), code.slice(3)] as const;

  it.each<[string, (a: string, b: string) => string]>([
    ["a space", (a, b) => `${a} ${b}`],
    ["a no-break space", (a, b) => `${a}\u00a0${b}`],
    ["a narrow no-break space", (a, b) => `${a}\u202f${b}`],
    ["a dash", (a, b) => `${a}-${b}`],
    ["a no-break hyphen", (a, b) => `${a}\u2011${b}`],
    ["an en dash", (a, b) => `${a}\u2013${b}`],
    ["an em dash", (a, b) => `${a}\u2014${b}`],
    ["nothing, with white space around it", (a, b) => `\n ${a}${b}\u00a0\n`],
    ["nothing, inside a left-to-right mark and its pop", (a, b) => `\u202a${a}${b}\u202c`],
    ["a space, with direction marks and white space around it", (a, b) => ` \u200e\u2066${a} ${b}\u2069\u200f \n`],
  ])("a live code with %s between its halves joins the person", async (_name, as) => {
    const t = setup();
    const city = await t.enrollCity("Example Works");
    const wa = phone();
    const code = await t.invite(city);
    const [a, b] = halves(code);
    const { res, wamid } = await t.say(wa, as(a, b));
    expect(res.status).toBe(200);
    const deliveries = (await t.inbox(city)).body.deliveries;
    expect(deliveries).toHaveLength(1);
    // The box finds the invite's own settings (consent, hours, zone) by the code in this text, so it
    // is handed the bare six digits however they were written.
    expect(deliveries[0]).toMatchObject({ kind: "joined", message: { id: wamid, type: "text", text: { body: code } } });
    expect(heard(t, wa)).toEqual([welcomeTo("Example Works")]);
  });

  it.each<[string, (code: string, other: string) => string]>([
    ["seven digits", (code) => `${code}7`],
    ["seven digits with a space", (code) => `${code.slice(0, 3)} ${code.slice(3)}7`],
    ["seven digits with a dash", (code) => `7${code.slice(0, 3)}-${code.slice(3)}`],
    ["two codes", (code, other) => `${code} ${other}`],
    ["two codes on two lines", (code, other) => `${code}\n${other}`],
    ["a code inside a sentence", (code) => `my code is ${code}`],
    ["a code with a full stop", (code) => `${code}.`],
    ["a space in another place", (code) => `${code.slice(0, 2)} ${code.slice(2)}`],
    ["two spaces between the halves", (code) => `${code.slice(0, 3)}  ${code.slice(3)}`],
    ["a dash with spaces beside it", (code) => `${code.slice(0, 3)} - ${code.slice(3)}`],
    ["the halves on two lines", (code) => `${code.slice(0, 3)}\n${code.slice(3)}`],
  ])("%s is an ordinary text: no attempt, no join, the canned line alone", async (_name, as) => {
    const t = setup();
    const city = await t.enrollCity();
    const other = await t.enrollCity();
    const wa = phone();
    await t.say(wa, as(await t.invite(city), await t.invite(other)));
    expect((await t.inbox(city)).body.deliveries).toEqual([]);
    expect((await t.inbox(other)).body.deliveries).toEqual([]);
    expect(await attemptsOf(wa)).toBe(0);
    expect(heard(t, wa)).toEqual([CANNED]);
  });

  it.each<[string, (code: string) => string]>([
    ["six digits", (code) => code],
    ["six digits with a space", (code) => `${code.slice(0, 3)} ${code.slice(3)}`],
    ["six digits with a dash", (code) => `${code.slice(0, 3)}-${code.slice(3)}`],
    ["a sentence with six digits in it", (code) => `the order number is ${code}, please check it`],
  ])("an owner's own text of %s reaches their city as before, and hears nothing from the gateway", async (_name, as) => {
    const t = setup();
    const city = await t.enrollCity();
    const other = await t.enrollCity();
    const wa = await t.join(city);
    const before = heard(t, wa);
    // A live code of another city, and digits that are no code at all.
    for (const code of [await t.invite(other), "000000"]) {
      const { res, wamid } = await t.say(wa, as(code));
      expect(res.status).toBe(200);
      expect((await t.inbox(city)).body.deliveries.find((d: any) => d.message?.id === wamid)).toMatchObject({ kind: "message", message: { text: { body: as(code) } } });
    }
    expect((await t.inbox(other)).body.deliveries).toEqual([]);
    expect(heard(t, wa)).toEqual(before);
  });
});

describe("Meta side: a code that did not join is answered (gp-s0eb8)", () => {
  it("a code nobody made, an expired one, a replaced one and a used one each hear that it did not work, at the user id, and no canned line with it", async () => {
    const t = setup();
    const city = await t.enrollCity();
    const expired = await t.invite(await t.enrollCity()); // a city of its own: a city's next code deletes this row
    t.clock.now += DAY;
    const replaced = await t.invite(city);
    const used = await t.invite(city);
    await t.say(phone(), used);
    const joined = (await t.held(city)).length;
    for (const code of [await deadCode(), expired, replaced, used]) {
      const wa = phone();
      expect((await t.say(wa, `${code.slice(0, 3)} ${code.slice(3)}`)).res.status).toBe(200);
      expect(heard(t, wa)).toEqual([WRONG_CODE]);
      expect(await attemptsOf(wa)).toBe(1);
    }
    expect((await t.held(city)).length).toBe(joined);
    expect(t.graph.sends().at(-1)!.body).not.toHaveProperty("to");
  });

  it("the canned line of minutes ago does not silence it, and a wrong code does not spend the canned line", async () => {
    const t = setup();
    const wrong = await deadCode();
    const wa = phone();
    await t.say(wa, "example text 1");
    t.clock.now += 8 * 60;
    await t.say(wa, wrong);
    expect(heard(t, wa)).toEqual([CANNED, WRONG_CODE]);
    const other = phone();
    await t.say(other, wrong);
    await t.say(other, "example text 1");
    await t.say(other, "example text 2");
    expect(heard(t, other)).toEqual([WRONG_CODE, CANNED]);
    // Nor do four tries of a day; the fifth ends it, since the canned line would ask for a sixth.
    const [fourth, fifth] = [phone(), phone()];
    for (let i = 0; i < 4; i++) for (const wa of [fourth, fifth]) await t.say(wa, await deadCode(i));
    await t.say(fifth, await deadCode(4));
    for (const wa of [fourth, fifth]) await t.say(wa, "example text 1");
    expect(heard(t, fourth)).toEqual([...Array(4).fill(WRONG_CODE), CANNED]);
    expect(heard(t, fifth)).toEqual([...Array(4).fill(WRONG_CODE), TOO_MANY_CODES]);
  });

  /** The five wrong tries that lock a phone, all at the clock's present moment. */
  const lock = async (t: ReturnType<typeof setup>, wa: string) => {
    for (let i = 0; i < 5; i++) await t.say(wa, await deadCode(i));
  };
  const LOCKED = [...Array(4).fill(WRONG_CODE), TOO_MANY_CODES];

  it("the first four tries that do not join hear how to get a new code, the fifth that codes are locked, since a sixth is refused even when right; a right fifth joins", async () => {
    const t = setup();
    const city = await t.enrollCity();
    const code = await t.invite(city);
    const wa = phone();
    await lock(t, wa);
    expect(heard(t, wa)).toEqual(LOCKED);
    await t.say(wa, code);
    expect((await t.inbox(city)).body.deliveries).toEqual([]);
    const other = phone();
    for (let i = 0; i < 4; i++) await t.say(other, await deadCode(i));
    await t.say(other, code);
    expect(heard(t, other)).toEqual([...Array(4).fill(WRONG_CODE), welcomeTo(city.name)]);
  });

  it("locked in the evening, a good code the next morning, 13 hours after the first try, is told so and does not join; 24 hours after the first try one joins", async () => {
    const t = setup();
    const city = await t.enrollCity();
    const wa = phone();
    const evening = T0 + 12 * HOUR; // 20:00 UTC
    for (let i = 0; i < 5; i++) {
      t.clock.now = evening + i * 120;
      await t.say(wa, await deadCode(i));
    }
    expect(heard(t, wa)).toEqual(LOCKED);
    t.clock.now = evening + 13 * HOUR; // 09:00 the next morning
    await t.say(wa, await t.invite(city));
    expect(heard(t, wa)).toEqual([...LOCKED, TOO_MANY_CODES]);
    expect((await t.inbox(city)).body.deliveries).toEqual([]);
    t.clock.now = evening + DAY - 1;
    await t.say(wa, await t.invite(city));
    expect(heard(t, wa)).toEqual([...LOCKED, TOO_MANY_CODES, TOO_MANY_CODES]);
    t.clock.now = evening + DAY; // from the first try, not from the fifth or the last
    await t.say(wa, await t.invite(city));
    expect(heard(t, wa)).toEqual([...LOCKED, TOO_MANY_CODES, TOO_MANY_CODES, welcomeTo(city.name)]);
  });

  it("while a phone is locked its codes hear the line at most once an hour, counted from the last time it was told and not from the last code; its other texts hear nothing", async () => {
    const t = setup();
    const wa = phone();
    await lock(t, wa);
    const told = () => heard(t, wa).length - LOCKED.length;
    const sent: Array<[number, number]> = []; // minutes after the fifth try, times told since
    for (const minute of [0, 40, 59, 60, 100, 119, 120, 121]) {
      t.clock.now = T0 + minute * 60;
      await t.say(wa, await deadCode());
      await t.say(wa, `example text ${minute}`);
      sent.push([minute, told()]);
    }
    expect(sent).toEqual([[0, 0], [40, 0], [59, 0], [60, 1], [100, 1], [119, 1], [120, 2], [121, 2]]);
    expect(heard(t, wa).slice(LOCKED.length)).toEqual([TOO_MANY_CODES, TOO_MANY_CODES]);
  });

  it("a locked code Meta delivers again an hour later is not told a second time", async () => {
    const t = setup();
    const wa = phone();
    for (let i = 0; i < 4; i++) await t.say(wa, await deadCode(i));
    const wrong = await deadCode();
    const { wamid } = await t.say(wa, wrong);
    t.clock.now += HOUR;
    await t.say(wa, wrong, { wamid, ts: T0 });
    expect(heard(t, wa)).toEqual(LOCKED);
  });

  it("a phone the gateway before this one left locked hears the line on its next code", async () => {
    const t = setup();
    const wa = phone();
    await env.DB.prepare("INSERT INTO unknown_senders (sender_key, last_replied_at, code_attempts, attempts_since) VALUES (?, ?, 6, ?)")
      .bind(userOf(wa), T0 - HOUR, T0 - HOUR)
      .run();
    await t.say(wa, await deadCode());
    await t.say(wa, await deadCode());
    expect(heard(t, wa)).toEqual([TOO_MANY_CODES]);
  });

  it("the day over, a locked phone starts anew: an ordinary text hears the canned line, a wrong code how to get a new one, a live one joins", async () => {
    const t = setup();
    const city = await t.enrollCity();
    const wa = phone();
    await lock(t, wa);
    t.clock.now += DAY - 1;
    await t.say(wa, "example text 1");
    expect(heard(t, wa)).toEqual(LOCKED);
    t.clock.now += 1;
    await t.say(wa, "example text 2");
    await t.say(wa, await deadCode());
    await t.say(wa, await t.invite(city));
    expect(heard(t, wa)).toEqual([...LOCKED, CANNED, WRONG_CODE, welcomeTo(city.name)]);
  });

  it("a wrong code Meta delivers again, in the same payload or later, is answered once", async () => {
    const t = setup();
    const wa = phone();
    const wamid = `wamid.${uniq()}`;
    const payload = textPayload(wa, await deadCode(), { wamid, ts: t.clock.now });
    const { messages } = payload.entry[0].changes[0].value;
    messages.push(JSON.parse(JSON.stringify(messages[0])));
    expect((await t.webhook(payload)).status).toBe(200);
    expect((await t.webhook(payload)).status).toBe(200);
    t.clock.now += 7 * DAY;
    expect((await t.webhook(payload)).status).toBe(200);
    expect(heard(t, wa)).toEqual([WRONG_CODE]);
    expect(await attemptsOf(wa)).toBe(1);
  });

  it("a code that did join, delivered again by Meta, never hears that it did not work: not while its owner is bound, not after the operator's unbind", async () => {
    const t = setup();
    const city = await t.enrollCity();
    const code = await t.invite(city);
    const wa = phone();
    const text = `${code.slice(0, 3)} ${code.slice(3)}`;
    const { wamid } = await t.say(wa, text);
    expect((await t.say(wa, text, { wamid, ts: T0 })).res.status).toBe(200);
    t.clock.now += HOUR;
    expect((await t.say(wa, text, { wamid, ts: T0 })).res.status).toBe(200);
    await t.unbind(userOf(wa));
    expect((await t.say(wa, text, { wamid, ts: T0 })).res.status).toBe(200);
    expect(heard(t, wa)).toEqual([welcomeTo(city.name)]);
    expect((await t.held(city)).map((d) => d.kind)).toEqual(["joined"]);
  });

  it("a wrong code and then the right one in one payload are answered in that order; an earlier wrong code Meta delivers only after the join hears nothing", async () => {
    const t = setup();
    const city = await t.enrollCity();
    const code = await t.invite(city);
    const wa = phone();
    t.clock.now += 60;
    const payload = textPayload(wa, await deadCode(), { wamid: `wamid.${uniq()}`, ts: t.clock.now });
    const { messages } = payload.entry[0].changes[0].value;
    messages.push({ ...messages[0], id: `wamid.${uniq()}`, text: { body: code } });
    expect((await t.webhook(payload)).status).toBe(200);
    const answers = [WRONG_CODE, welcomeTo(city.name)];
    expect(heard(t, wa)).toEqual(answers);
    await t.say(wa, await deadCode(1), { ts: T0 });
    expect(heard(t, wa)).toEqual(answers);
    expect((await t.held(city)).map((d) => d.kind)).toEqual(["joined"]);
  });

  it("an answer Meta refuses is counted and logged by name alone, never a 5xx to Meta, and is not tried again on a redelivery", async () => {
    const t = setup();
    const wa = phone();
    const was = await t.stat("code_answer_failed");
    t.graph.failNext({ status: 500, body: { error: { code: 1, message: `An unknown error occurred for ${wa}` } } });
    const wrong = await deadCode();
    const first = await t.say(wa, wrong);
    expect(first.res.status).toBe(200);
    expect((await t.say(wa, wrong, { wamid: first.wamid })).res.status).toBe(200);
    expect(heard(t, wa)).toEqual([WRONG_CODE]); // the one refused call
    expect(await t.stat("code_answer_failed")).toBe(was + 1);
    expect(t.logs).toContainEqual({ event: "code_answer_failed", meta_status: 500, meta_code: 1 });
    await t.say(wa, await deadCode(1));
    expect(t.logs.filter((e) => e.event === "webhook").map((e) => e.code_answers)).toEqual([0, 0, 1]);
    for (const line of t.logs.map((e) => JSON.stringify(e))) for (const needle of [wa, userOf(wa), wrong]) expect(line).not.toContain(needle);
  });

  it.each<[string, () => Promise<null>]>([
    ["finds no row", async () => null],
    ["fails", async () => { throw new Error("D1_ERROR: storage unavailable"); }],
  ])("a welcome whose read after the join %s still goes, naming neither a city nor a mayor, and the payload's other texts are still answered", async (_name, first) => {
    const db = {
      prepare: (q: string) => (q.startsWith("SELECT c.name, p.user_id") ? { bind: () => ({ first }) } : env.DB.prepare(q)),
      batch: (s: D1PreparedStatement[]) => env.DB.batch(s),
      exec: (q: string) => env.DB.exec(q),
    } as unknown as D1Database;
    const t = setup({ db });
    const [wa, other] = [phone(), phone()];
    const payload = textPayload(wa, await t.invite(await t.enrollCity()), { wamid: `wamid.${uniq()}`, ts: t.clock.now });
    const { messages } = payload.entry[0].changes[0].value;
    messages.push({ ...messages[0], from: other, from_user_id: userOf(other), id: `wamid.${uniq()}`, text: { body: await deadCode() } });
    expect((await t.webhook(payload)).status).toBe(200);
    expect(heard(t, wa)).toEqual(["You're connected to your AI super employee. Say hi."]);
    expect(heard(t, other)).toEqual([WRONG_CODE]);
  });

  it("a refused sixth try stays refused: Meta's redelivery of it, once a new day has begun, neither joins nor is answered", async () => {
    const t = setup();
    const city = await t.enrollCity();
    const code = await t.invite(city);
    const wa = phone();
    await lock(t, wa);
    const sixth = await t.say(wa, code);
    t.clock.now += DAY;
    await t.say(wa, await deadCode());
    const answers = [...LOCKED, WRONG_CODE];
    expect(heard(t, wa)).toEqual(answers);
    expect((await t.say(wa, code, { wamid: sixth.wamid, ts: T0 })).res.status).toBe(200); // live when Meta stamped it
    expect(heard(t, wa)).toEqual(answers);
    expect((await t.inbox(city)).body.deliveries).toEqual([]);
    expect(await attemptsOf(wa)).toBe(1);
  });

  it("a wrong code delivered again after the cron let its sender's row go costs no try of the new day", async () => {
    const t = setup();
    const wa = phone();
    const wrong = await deadCode();
    const { wamid } = await t.say(wa, wrong);
    t.clock.now += DAY;
    await t.gateway.maintain();
    expect(await attemptsOf(wa)).toBeNull();
    expect((await t.say(wa, wrong, { wamid, ts: T0 })).res.status).toBe(200);
    expect(await attemptsOf(wa)).toBeNull();
    expect(heard(t, wa)).toEqual([WRONG_CODE]);
  });

  it("a wrong code whose write failed is not answered then; Meta's redelivery is, once", async () => {
    const flaky = flakyDb();
    const t = setup({ db: flaky.db });
    const wrong = await deadCode();
    const wa = phone();
    flaky.arm(0);
    const first = await t.say(wa, wrong);
    expect(first.res.status).toBe(500);
    expect(heard(t, wa)).toEqual([]);
    expect((await t.say(wa, wrong, { wamid: first.wamid })).res.status).toBe(200);
    expect(heard(t, wa)).toEqual([WRONG_CODE]);
  });

  it("six digits an owner sent under the user id a number change replaced are the owner's text: delivered, no answer", async () => {
    const t = setup();
    const city = await t.enrollCity();
    const wa = phone();
    const [user, next] = [bsuid(), bsuid()];
    await t.joinAs(city, { wa, user });
    const calls = t.graph.sends().length;
    t.clock.now += HOUR;
    const change = changeAs("user_changed_number", { from: wa, previousUser: user, newUser: next, newWa: phone() }, { wamid: `wamid.${uniq()}`, ts: t.clock.now });
    expect((await t.webhook(change)).status).toBe(200);
    const late = await t.sayAs({ wa, user }, "000 000", { ts: t.clock.now - 60 });
    expect((await t.inbox(city)).body.deliveries.find((d: any) => d.message?.id === late.wamid)).toMatchObject({ kind: "message", conversation_id: user });
    expect(t.graph.sends()).toHaveLength(calls);
  });
});

describe("Meta side: a wamid belongs to the city that first received it (gp-0g2s)", () => {
  it("after the phone is unbound and joins another city, Meta's retry of an acknowledged image reaches no city again and grants the new city no media; the joining text likewise; Meta gets 200", async () => {
    const t = setup();
    const a = await t.enrollCity();
    const b = await t.enrollCity();
    const wa = phone();
    const codeA = await t.invite(a);
    const joining = await t.say(wa, codeA);
    const joinPayload = textPayload(wa, codeA, { wamid: joining.wamid, ts: t.clock.now });
    const mediaId = `7${Date.now()}${Math.floor(Math.random() * 1000)}`;
    t.graph.media.set(mediaId, { mime: "image/jpeg", bytes: new Uint8Array([255, 216, 255]) });
    const wamid = `wamid.${uniq()}`;
    const image = mediaPayload("image", wa, mediaId, { wamid, ts: t.clock.now });
    expect((await t.webhook(image)).status).toBe(200);
    const held = (await t.inbox(a)).body.deliveries;
    expect(held.map((d: any) => d.kind)).toEqual(["joined", "message"]);
    expect((await t.ack(a, held.map((d: any) => d.id))).status).toBe(200);
    // README, "Unbind an owner" (by its conversation_id: its user id, gp-g02t); then the phone
    // joins city B by B's invite code.
    await t.unbind(userOf(wa));
    t.clock.now += HOUR;
    await t.join(b, wa);
    t.clock.now += HOUR;
    expect((await t.webhook(image)).status).toBe(200);
    expect((await t.webhook(joinPayload)).status).toBe(200);
    expect((await t.inbox(b)).body.deliveries.map((d: any) => d.kind)).toEqual(["joined"]);
    expect((await env.DB.prepare("SELECT city_id FROM media WHERE media_id = ?").bind(mediaId).all()).results).toEqual([{ city_id: a.id }]);
    expect((await t.call("GET", `/v1/media/${mediaId}`, { token: b.token })).status).toBe(404);
    expect((await t.call("POST", "/v1/read", { token: b.token, body: { message_id: wamid } })).status).toBe(404);
    // City A still holds only its acknowledged rows: the retries are no new delivery anywhere.
    expect((await t.inbox(a)).body.deliveries).toHaveLength(0);
  });

  it("a message whose first delivery failed, retried after the owner moved to another city, reaches neither city and grants no media: the new binding holds only what Meta stamped after it (self-review r1 S1a)", async () => {
    const flaky = flakyDb();
    const t = setup({ db: flaky.db });
    const first = await t.enrollCity();
    const second = await t.enrollCity();
    // Known by phone and BSUID: the text names both (Meta's shape), the image the phone's user id.
    const wa = phone();
    const user = userOf(wa);
    await t.joinAs(first, { wa, user });
    t.clock.now = T0 + HOUR;
    const text = textAs({ wa, user }, "for the first city's mayor", { wamid: `wamid.${uniq()}`, ts: T0 + HOUR });
    flaky.arm(0);
    expect((await t.webhook(text)).status).toBe(500);
    const mediaId = `6${Date.now()}${Math.floor(Math.random() * 1000)}`;
    t.graph.media.set(mediaId, { mime: "image/jpeg", bytes: new Uint8Array([255, 216, 255]) });
    const image = mediaPayload("image", wa, mediaId, { wamid: `wamid.${uniq()}`, ts: T0 + HOUR });
    flaky.arm(0);
    expect((await t.webhook(image)).status).toBe(500);
    // README, "Unbind an owner": it records the owner's user id, so what the owner wrote before
    // the unbind is the unbound binding's, never the next one's.
    await t.unbind(user);
    t.clock.now = T0 + 2 * HOUR;
    await t.joinAs(second, { wa, user });
    t.clock.now = T0 + 3 * HOUR;
    const calls = t.graph.sends().length;
    expect((await t.webhook(text)).status).toBe(200);
    expect((await t.webhook(image)).status).toBe(200);
    expect((await t.inbox(second)).body.deliveries.map((d: any) => d.kind)).toEqual(["joined"]);
    expect((await t.inbox(first)).body.deliveries.map((d: any) => d.kind)).toEqual(["joined"]); // its own join, nothing more
    expect((await t.call("GET", `/v1/media/${mediaId}`, { token: second.token })).status).toBe(404);
    expect(t.graph.sends()).toHaveLength(calls); // no canned line: the number is an owner's
    const unrouted = await env.DB.prepare("SELECT value FROM stats WHERE name = 'unrouted_messages'").first<{ value: number }>();
    expect(unrouted?.value ?? 0).toBeGreaterThanOrEqual(2);
    // The owner's own messages in the new city, stamped after its join, are delivered as ever.
    const now = await t.say(wa, "for the second city");
    expect((await t.inbox(second)).body.deliveries.some((d: any) => d.message?.id === now.wamid)).toBe(true);
  });

  it("the same for another person who binds the number next (under their own user id), and for a stranger's text sent before it joined (self-review r1 S1b)", async () => {
    const flaky = flakyDb();
    const t = setup({ db: flaky.db });
    const first = await t.enrollCity();
    const second = await t.enrollCity();
    const wa = await t.join(first);
    t.clock.now = T0 + HOUR;
    const before = textPayload(wa, "A's words for city one", { wamid: `wamid.${uniq()}`, ts: T0 + HOUR, name: "A" });
    flaky.arm(0);
    expect((await t.webhook(before)).status).toBe(500);
    await t.unbind(wa);
    // Someone else, on the recycled number under their own user id, still a stranger, writes; the
    // write fails; then they join the second city.
    const b = bsuid();
    t.clock.now = T0 + 2 * HOUR;
    const hello = textAs({ wa, user: b }, "hello, who is this?", { wamid: `wamid.${uniq()}`, ts: T0 + 2 * HOUR, name: "B" });
    flaky.arm(0);
    expect((await t.webhook(hello)).status).toBe(500);
    t.clock.now = T0 + 3 * HOUR;
    await t.joinAs(second, { wa, user: b });
    t.clock.now = T0 + 4 * HOUR;
    const calls = t.graph.sends().length;
    expect((await t.webhook(before)).status).toBe(200);
    expect((await t.webhook(hello)).status).toBe(200);
    expect((await t.inbox(second)).body.deliveries.map((d: any) => d.kind)).toEqual(["joined"]);
    expect(t.graph.sends()).toHaveLength(calls);
  });

  it("the same holds for a retry of a message A never acknowledged: it stays A's, held for A alone", async () => {
    const t = setup();
    const a = await t.enrollCity();
    const b = await t.enrollCity();
    const wa = await t.join(a);
    const said = await t.say(wa, "still held for A");
    const payload = textPayload(wa, "still held for A", { wamid: said.wamid, ts: t.clock.now });
    await t.unbind(userOf(wa)); // its conversation_id: its user id (gp-g02t)
    t.clock.now += HOUR;
    await t.join(b, wa);
    expect((await t.webhook(payload)).status).toBe(200);
    expect((await t.inbox(a)).body.deliveries.filter((d: any) => d.message?.id === said.wamid)).toHaveLength(1);
    expect((await t.inbox(b)).body.deliveries.map((d: any) => d.kind)).toEqual(["joined"]);
  });
});

describe("City side: the inbox, the hold and the ack by id", () => {
  it("a poll with no after returns every unacknowledged delivery again, oldest first", async () => {
    const t = setup();
    const city = await t.enrollCity();
    const wa = await t.join(city);
    await t.say(wa, "one");
    await t.say(wa, "two");
    const first = (await t.inbox(city)).body;
    const second = (await t.inbox(city)).body;
    expect(first.deliveries.map((d: any) => d.id)).toEqual(second.deliveries.map((d: any) => d.id));
    const ids = first.deliveries.map((d: any) => d.id);
    expect(ids).toEqual([...ids].sort((x: number, y: number) => x - y));
    expect(first.deliveries.map((d: any) => d.kind)).toEqual(["joined", "message", "message"]);
    expect(first.cursor).toBe(ids[ids.length - 1]);
    expect(typeof first.deliveries[0].received_at).toBe("number");
  });

  it("after and limit page the held deliveries; an empty page keeps the cursor", async () => {
    const t = setup();
    const city = await t.enrollCity();
    const wa = await t.join(city);
    for (const s of ["a", "b", "c"]) await t.say(wa, s);
    const page1 = (await t.inbox(city, "?limit=2")).body;
    expect(page1.deliveries).toHaveLength(2);
    const page2 = (await t.inbox(city, `?after=${page1.cursor}&limit=2`)).body;
    expect(page2.deliveries).toHaveLength(2);
    const page3 = (await t.inbox(city, `?after=${page2.cursor}`)).body;
    expect(page3).toEqual({ deliveries: [], cursor: page2.cursor });
    for (const q of ["?limit=0", "?limit=201", "?after=-1", "?after=x", "?limit=1.5"]) {
      expect((await t.inbox(city, q)).status).toBe(400);
    }
  });

  it("ack deletes exactly the listed ids and leaves an unlisted earlier id in the inbox", async () => {
    const t = setup();
    const city = await t.enrollCity();
    const wa = await t.join(city);
    await t.say(wa, "earlier");
    await t.say(wa, "later");
    const [joined, earlier, later] = (await t.inbox(city)).body.deliveries.map((d: any) => d.id);
    const r = await t.ack(city, [joined, later]);
    expect(r.status).toBe(200);
    expect(r.body).toEqual({ ok: true });
    expect((await t.inbox(city)).body.deliveries.map((d: any) => d.id)).toEqual([earlier]);
  });

  it("HOLD: a delivery is held, body and all, and returned by every poll until the ack names its id", async () => {
    const t = setup();
    const city = await t.enrollCity();
    const wa = await t.join(city);
    const { wamid } = await t.say(wa, "held until acked");
    let id = 0;
    for (let i = 0; i < 5; i++) {
      t.clock.now += HOUR;
      const d = (await t.inbox(city)).body.deliveries.find((x: any) => x.message?.id === wamid);
      expect(d?.message.text.body).toBe("held until acked");
      id = d.id;
    }
    await t.ack(city, [id]);
    expect((await t.inbox(city)).body.deliveries.some((x: any) => x.id === id)).toBe(false);
  });

  it("ACK OF A DELETED ID: an ack for an id the cron already deleted is a no-op 200", async () => {
    const t = setup();
    const city = await t.enrollCity();
    const wa = await t.join(city);
    await t.say(wa, "will expire");
    const ids = (await t.inbox(city)).body.deliveries.map((d: any) => d.id);
    t.clock.now += HOLD_SECONDS + 1;
    await t.gateway.maintain();
    expect((await t.inbox(city)).body.deliveries).toEqual([]);
    t.clock.now += 2 * DAY; // past the body-less row's last day too: the id is gone from D1
    await t.gateway.maintain();
    const left = await env.DB.prepare("SELECT COUNT(*) AS n FROM deliveries WHERE city_id = ?").bind(city.id).first<{ n: number }>();
    expect(left?.n).toBe(0);
    const r = await t.ack(city, ids);
    expect(r.status).toBe(200);
    expect(r.body).toEqual({ ok: true });
  });

  it("REPEATED ACK: acking an id an earlier ack already deleted is the same no-op, and touches nothing else", async () => {
    const t = setup();
    const city = await t.enrollCity();
    const wa = await t.join(city);
    await t.say(wa, "first");
    await t.say(wa, "second");
    const [joined, first, second] = (await t.inbox(city)).body.deliveries.map((d: any) => d.id);
    expect((await t.ack(city, [first])).status).toBe(200);
    const again = await t.ack(city, [first]);
    expect(again.status).toBe(200);
    expect(again.body).toEqual({ ok: true });
    expect((await t.inbox(city)).body.deliveries.map((d: any) => d.id)).toEqual([joined, second]);
  });

  it("an ack naming another city's id is a no-op for it: the other city still holds it", async () => {
    const t = setup();
    const a = await t.enrollCity();
    const b = await t.enrollCity();
    await t.join(a);
    await t.join(b);
    const idB = (await t.inbox(b)).body.deliveries[0].id;
    expect((await t.ack(a, [idB])).status).toBe(200);
    expect((await t.inbox(b)).body.deliveries.map((d: any) => d.id)).toEqual([idB]);
  });

  it("a malformed ack answers 400 and deletes nothing", async () => {
    const t = setup();
    const city = await t.enrollCity();
    await t.join(city);
    for (const ids of [undefined, [], "1", [0], [-1], [1.5], ["1"], Array.from({ length: 501 }, (_, i) => i + 1)]) {
      expect((await t.ack(city, ids)).status).toBe(400);
    }
    expect((await t.inbox(city)).body.deliveries).toHaveLength(1);
  });

  it("a delivery never acknowledged survives the ack of other ids until the cron deletes it at 7 days", async () => {
    const t = setup();
    const city = await t.enrollCity();
    const wa = await t.join(city);
    const { wamid } = await t.say(wa, "never acked");
    const keep = (await t.inbox(city)).body.deliveries.find((d: any) => d.message?.id === wamid).id;
    for (let day = 1; day <= 6; day++) {
      t.clock.now = T0 + day * DAY;
      const { wamid: other } = await t.say(wa, `day ${day}`);
      const otherId = (await t.inbox(city)).body.deliveries.find((d: any) => d.message?.id === other).id;
      await t.ack(city, [otherId]);
      await t.gateway.maintain();
      expect((await t.inbox(city)).body.deliveries.some((d: any) => d.id === keep)).toBe(true);
    }
    t.clock.now = T0 + HOLD_SECONDS;
    await t.gateway.maintain();
    expect((await t.inbox(city)).body.deliveries.some((d: any) => d.id === keep)).toBe(false);
  });

  it("an acknowledged wamid redelivered by Meta is still one row: no second delivery", async () => {
    const t = setup();
    const city = await t.enrollCity();
    const wa = await t.join(city);
    const { wamid } = await t.say(wa, "acked then redelivered");
    const id = (await t.inbox(city)).body.deliveries.find((d: any) => d.message?.id === wamid).id;
    await t.ack(city, [id]);
    t.clock.now += 6 * DAY;
    await t.say(wa, "acked then redelivered", { wamid });
    expect((await t.inbox(city)).body.deliveries.some((d: any) => d.message?.id === wamid)).toBe(false);
  });

  it("over 5,000 held for one city Meta gets 503 and nothing is stored; below it again, 200", async () => {
    const t = setup();
    const city = await t.enrollCity();
    const wa = await t.join(city);
    await env.DB.prepare(
      `WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < ?)
       INSERT INTO deliveries (city_id, received_at, kind, wamid, status, body)
       SELECT ?, ?, 'message', 'wamid.fill' || i, '', '{}' FROM n`,
    )
      .bind(MAX_PENDING - 1, city.id, t.clock.now)
      .run();
    const wamid = `wamid.${uniq()}`;
    const r = await t.say(wa, "over the cap", { wamid });
    expect(r.res.status).toBe(503);
    const stored = await env.DB.prepare("SELECT COUNT(*) AS n FROM deliveries WHERE wamid = ?").bind(wamid).first<{ n: number }>();
    expect(stored?.n).toBe(0);
    const first = (await t.inbox(city, "?limit=1")).body.deliveries[0].id;
    await t.ack(city, [first]);
    expect((await t.say(wa, "over the cap", { wamid })).res.status).toBe(200);
  });

  it("the cron deletes bodies older than 7 days and keeps phones", async () => {
    const t = setup();
    const city = await t.enrollCity();
    const wa = await t.join(city);
    await t.say(wa, "old");
    t.clock.now += HOLD_SECONDS + 1;
    const report = await t.gateway.maintain();
    expect(report.bodies_expired).toBeGreaterThanOrEqual(2);
    expect((await t.inbox(city)).body.deliveries).toEqual([]);
    const kept = await env.DB.prepare("SELECT city_id FROM phones WHERE user_id = ?").bind(userOf(wa)).first<{ city_id: string }>();
    expect(kept?.city_id).toBe(city.id);
    const bodies = await env.DB.prepare("SELECT COUNT(*) AS n FROM deliveries WHERE city_id = ? AND body IS NOT NULL").bind(city.id).first<{ n: number }>();
    expect(bodies?.n).toBe(0);
  });
});

describe("City side: statuses of the city's sends", () => {
  it("sent, delivered and read for one wamid land as three status rows; a redelivery of one makes no fourth", async () => {
    const t = setup();
    const city = await t.enrollCity();
    const wa = await t.join(city);
    await t.say(wa, "hi mayor");
    const sent = await t.send(city, { to: wa, idempotency_key: uniq(), type: "text", text: "hello owner" });
    const out = sent.body.message_id as string;
    for (const s of ["sent", "delivered", "read"]) {
      expect((await t.webhook(statusPayload(out, s, wa, t.clock.now))).status).toBe(200);
    }
    await t.webhook(statusPayload(out, "delivered", wa, t.clock.now));
    const statuses = (await t.inbox(city)).body.deliveries.filter((d: any) => d.kind === "status");
    expect(statuses.map((d: any) => d.message.status)).toEqual(["sent", "delivered", "read"]);
    expect(statuses.every((d: any) => d.message.id === out && d.wa_id === wa && d.profile_name === null)).toBe(true);
  });

  it("a status for a wamid no city sent reaches no city", async () => {
    const t = setup();
    const city = await t.enrollCity();
    const wa = await t.join(city);
    const before = (await t.inbox(city)).body.deliveries.length;
    await t.webhook(statusPayload(`wamid.${uniq()}`, "sent", wa, t.clock.now));
    expect((await t.inbox(city)).body.deliveries).toHaveLength(before);
  });
});

describe("quoted replies", () => {
  for (const [type, mime] of [["text", ""], ["image", "image/jpeg"], ["audio", "audio/mpeg"], ["video", "video/mp4"], ["document", "text/plain"]]) {
    it(`accepts context on ${type} and preserves the message-id-only body`, async () => {
      const t = setup(), city = await t.enrollCity(), owner = await t.join(city);
      const inbound = await t.say(owner, "fixture input");
      let content: Record<string, unknown> = { text: "fixture reply" };
      if (type !== "text") {
        const uploaded = await t.call("POST", "/v1/uploads", { token: city.token, raw: "fixture", headers: {
          "content-type": mime!, "content-length": "7", "x-filename": "fixture.bin",
          "x-content-sha256": "a".repeat(64), "idempotency-key": uniq(),
        } });
        expect(uploaded.status).toBe(200);
        content = { media: { id: uploaded.body.media_id } };
      }
      const response = await t.send(city, { to: owner, idempotency_key: uniq(), type, ...content, context: { message_id: inbound.wamid } });
      expect(response.status).toBe(200);
      expect(Object.keys(response.body)).toEqual(["message_id"]);
      expect(response.headers.get("x-gc-quoted")).toBe("true");
      expect(t.graph.sends().at(-1)!.body!.context).toEqual({ message_id: inbound.wamid });
    });
  }

  for (const context of [null, [], "id", {}, { message_id: "" }, { message_id: 1 }, { message_id: "x".repeat(257) }, { message_id: "id", extra: true }]) {
    it(`refuses malformed context ${JSON.stringify(context).slice(0, 45)} before sending`, async () => {
      const t = setup(), city = await t.enrollCity(), owner = await t.join(city);
      const before = t.graph.sends().length;
      const response = await t.send(city, { to: owner, idempotency_key: uniq(), type: "text", text: "reply", context });
      expect(response).toMatchObject({ status: 400, body: { error: "bad_request" } });
      expect(t.graph.sends()).toHaveLength(before);
    });
  }

  it("ignores context on templates and reactions", async () => {
    const t = setup(), city = await t.enrollCity(), owner = await t.join(city);
    const inbound = await t.say(owner, "fixture input");
    for (const content of [{ type: "template", template: { name: "dynasty_update", language: "en_US", params: ["reply"] } },
      { type: "reaction", reaction: { message_id: inbound.wamid, emoji: "" } }]) {
      const response = await t.send(city, { to: owner, idempotency_key: uniq(), ...content, context: false });
      expect(response.status).toBe(200);
      expect(response.headers.get("x-gc-quoted")).toBeNull();
      expect(t.graph.sends().at(-1)!.body!.context).toBeUndefined();
    }
  });

  it("recognizes acknowledged inbound, joined and own-send ids", async () => {
    const t = setup(), city = await t.enrollCity(), owner = await t.join(city);
    const inbound = await t.say(owner, "fixture input");
    const joined = (await t.inbox(city)).body.deliveries.find((d: any) => d.kind === "joined").message.id;
    const sent = await t.send(city, { to: owner, idempotency_key: uniq(), type: "text", text: "fixture first" });
    await t.ack(city, (await t.held(city)).map((d) => d.id));
    for (const message_id of [inbound.wamid, joined, sent.body.message_id]) {
      const response = await t.send(city, { to: owner, idempotency_key: uniq(), type: "text", text: "fixture reply", context: { message_id } });
      expect(response.headers.get("x-gc-quoted")).toBe("true");
      const reaction = await t.send(city, { to: owner, idempotency_key: uniq(), type: "reaction", reaction: { message_id, emoji: "👀" } });
      expect(reaction.status).toBe(200);
    }
  });

  it("unknown, foreign, synthetic and expired targets send plain; reactions refuse without spending a key", async () => {
    const t = setup(), a = await t.enrollCity(), owner = await t.join(a);
    const b = await t.enrollCity(), other = await t.join(b);
    const foreign = await t.say(other, "fixture foreign input");
    const expired = await t.say(owner, "fixture old input");
    t.clock.now += 8 * DAY + 1;
    await t.gateway.maintain();
    const current = await t.say(owner, "fixture new input");
    for (const message_id of [foreign.wamid, expired.wamid, "wamid.made-up", "keeper:fixture:1", "wamid.failed:status:failed"]) {
      const plain = await t.send(a, { to: owner, idempotency_key: uniq(), type: "text", text: "reply", context: { message_id } });
      expect(plain.status).toBe(200);
      expect(plain.headers.get("x-gc-quoted")).toBe("false");
      expect(plain.headers.get("x-gc-quote-reason")).toBe("unknown_message");
      expect(t.graph.sends().at(-1)!.body!.context).toBeUndefined();
      const key = uniq(), before = t.graph.sends().length;
      const refused = await t.send(a, { to: owner, idempotency_key: key, type: "reaction", reaction: { message_id, emoji: "👀" } });
      expect(refused).toMatchObject({ status: 422, body: { error: "unknown_message" } });
      expect(t.graph.sends()).toHaveLength(before);
      expect((await t.send(a, { to: owner, idempotency_key: key, type: "reaction", reaction: { message_id: current.wamid, emoji: "👀" } })).status).toBe(200);
    }
    // The foreign message above has aged out; a fresh foreign message must also be refused.
    const freshForeign = await t.say(other, "fixture current foreign input");
    const plain = await t.send(a, { to: owner, idempotency_key: uniq(), type: "text", text: "reply", context: { message_id: freshForeign.wamid } });
    expect(plain.headers.get("x-gc-quote-reason")).toBe("unknown_message");
    expect((await t.send(a, { to: owner, idempotency_key: uniq(), type: "reaction", reaction: { message_id: freshForeign.wamid, emoji: "👀" } })).status).toBe(422);
  });

  it("falls back once after a definite refusal and replays without another send", async () => {
    const t = setup(), city = await t.enrollCity(), owner = await t.join(city);
    const inbound = await t.say(owner, "fixture input"), before = t.graph.sends().length;
    const request = { to: owner, idempotency_key: uniq(), type: "text", text: "reply", context: { message_id: inbound.wamid } };
    t.graph.failNext({ status: 400, body: { error: { code: 131009 } } });
    const sent = await t.send(city, request);
    expect(sent.status).toBe(200);
    expect(sent.headers.get("x-gc-quoted")).toBe("false");
    expect(sent.headers.get("x-gc-quote-reason")).toBe("meta_refused");
    expect(t.graph.sends()).toHaveLength(before + 2);
    expect(t.graph.sends().at(-2)!.body!.context).toEqual(request.context);
    expect(t.graph.sends().at(-1)!.body!.context).toBeUndefined();
    const replay = await t.send(city, request);
    expect(replay.body).toEqual(sent.body);
    expect(replay.headers.get("x-gc-quoted")).toBe("unknown");
    expect(t.graph.sends()).toHaveLength(before + 2);
  });

  for (const [failure, status, error] of [
    [{ status: 400, body: { error: { code: 131047 } } }, 422, "window_closed"],
    [{ status: 429, body: { error: { code: 4 } } }, 502, "meta_error"],
    ["network", 502, "outcome_unknown"],
    [{ status: 500, body: {} }, 502, "outcome_unknown"],
    [{ status: 200, body: {} }, 502, "outcome_unknown"],
  ] as const) it(`does not fall back for ${JSON.stringify(failure)}`, async () => {
    const t = setup(), city = await t.enrollCity(), owner = await t.join(city);
    const inbound = await t.say(owner, "fixture input"), before = t.graph.sends().length;
    t.graph.failNext(failure);
    const response = await t.send(city, { to: owner, idempotency_key: uniq(), type: "text", text: "reply", context: { message_id: inbound.wamid } });
    expect(response).toMatchObject({ status, body: { error } });
    expect(t.graph.sends()).toHaveLength(before + 1);
  });

  it("returns the fallback attempt's error when both attempts fail", async () => {
    const t = setup(), city = await t.enrollCity(), owner = await t.join(city);
    const inbound = await t.say(owner, "fixture input"), before = t.graph.sends().length;
    t.graph.failNext({ status: 400, body: { error: { code: 131009 } } }, { status: 400, body: { error: { code: 131047 } } });
    const response = await t.send(city, { to: owner, idempotency_key: uniq(), type: "text", text: "reply", context: { message_id: inbound.wamid } });
    expect(response).toMatchObject({ status: 422, body: { error: "window_closed" } });
    expect(t.graph.sends()).toHaveLength(before + 2);
  });

  it("pin: requests without context keep the original body and omit quote headers", async () => {
    const t = setup(), city = await t.enrollCity(), owner = await t.join(city);
    const request = { to: owner, idempotency_key: uniq(), type: "text", text: "reply" };
    const sent = await t.send(city, request), replay = await t.send(city, request);
    expect(sent.status).toBe(200);
    expect(Object.keys(sent.body)).toEqual(["message_id"]);
    expect(replay.body).toEqual(sent.body);
    for (const answer of [sent, replay]) {
      expect(answer.headers.get("x-gc-quoted")).toBeNull();
      expect(answer.headers.get("x-gc-quote-reason")).toBeNull();
    }
  });
});

describe("City side: send", () => {
  it("a send to an unbound phone, or to another city's phone, answers 403 without a Graph call", async () => {
    const t = setup();
    const a = await t.enrollCity();
    const b = await t.enrollCity();
    const waB = await t.join(b);
    const calls = t.graph.sends().length;
    const unbound = await t.send(a, { to: phone(), idempotency_key: uniq(), type: "text", text: "x" });
    expect(unbound.status).toBe(403);
    expect(unbound.body).toEqual({ error: "not_bound" });
    const theirs = await t.send(a, { to: waB, idempotency_key: uniq(), type: "text", text: "x" });
    expect(theirs.status).toBe(403);
    expect(t.graph.sends()).toHaveLength(calls);
  });

  it("a repeated idempotency_key makes one Graph call and answers the same message_id", async () => {
    const t = setup();
    const city = await t.enrollCity();
    const wa = await t.join(city);
    const before = t.graph.sends().length;
    const key = uniq();
    const one = await t.send(city, { to: wa, idempotency_key: key, type: "text", text: "once" });
    const two = await t.send(city, { to: wa, idempotency_key: key, type: "text", text: "once" });
    expect(one.status).toBe(200);
    expect(two.status).toBe(200);
    expect(two.body).toEqual(one.body);
    expect(one.headers.get("x-gc-replayed")).toBe("false");
    expect(two.headers.get("x-gc-replayed")).toBe("true");
    expect(t.graph.sends()).toHaveLength(before + 1);
  });

  it("the replay header follows actual retention cleanup, not the caller's elapsed time", async () => {
    const t = setup();
    const city = await t.enrollCity();
    const wa = await t.join(city);
    const body = { to: wa, idempotency_key: uniq(), type: "text", text: "example reply" };
    const sendAttempt = (id: string) => t.call("POST", "/v1/send", { token: city.token, body, headers: { "x-gc-send-attempt": id } });
    const first = await sendAttempt("example-first-attempt");
    expect(first.status).toBe(200);
    expect(first.headers.get("x-gc-send-attempt")).toBe("example-first-attempt");
    t.clock.now += 31 * DAY;
    const old = await sendAttempt("example-later-attempt");
    expect(old.body).toEqual(first.body);
    expect(old.headers.get("x-gc-replayed")).toBe("true");
    expect(old.headers.get("x-gc-send-attempt")).toBe("example-first-attempt");
    await t.gateway.maintain();
    await t.say(wa, "example new input");
    const fresh = await sendAttempt("example-fresh-attempt");
    expect(fresh.status).toBe(200);
    expect(fresh.body.message_id).not.toBe(first.body.message_id);
    expect(fresh.headers.get("x-gc-replayed")).toBe("false");
    expect(fresh.headers.get("x-gc-send-attempt")).toBe("example-fresh-attempt");
  });

  it("the same idempotency_key in two cities is two sends (the key is per city)", async () => {
    const t = setup();
    const a = await t.enrollCity();
    const b = await t.enrollCity();
    const waA = await t.join(a);
    const waB = await t.join(b);
    const key = uniq();
    const one = await t.send(a, { to: waA, idempotency_key: key, type: "text", text: "a" });
    const two = await t.send(b, { to: waB, idempotency_key: key, type: "text", text: "b" });
    expect(one.body.message_id).not.toBe(two.body.message_id);
  });

  it("Meta's refusal (a 4xx answer) records nothing, so a retry under the same key sends", async () => {
    const t = setup();
    const city = await t.enrollCity();
    const wa = await t.join(city);
    const key = uniq();
    t.graph.failNext({ status: 400, body: { error: { code: 131056, message: "Pair rate limit hit" } } });
    const failed = await t.send(city, { to: wa, idempotency_key: key, type: "text", text: "retry me" });
    expect(failed.status).toBe(502);
    expect(failed.body).toEqual({ error: "meta_error", meta_status: 400, meta_code: 131056 });
    const retried = await t.send(city, { to: wa, idempotency_key: key, type: "text", text: "retry me" });
    expect(retried.status).toBe(200);
    expect(retried.body.message_id).toMatch(/^wamid\./);
  });

  it("an outcome Meta never confirmed (no answer, a 5xx) spends the key: its repeat answers outcome_unknown with no second Graph call", async () => {
    const t = setup();
    const city = await t.enrollCity();
    const wa = await t.join(city);
    for (const failure of ["network", { status: 500, body: { error: { code: 2, message: "Service temporarily unavailable" } } }] as const) {
      const key = uniq();
      t.graph.failNext(failure);
      const first = await t.send(city, { to: wa, idempotency_key: key, type: "text", text: "did it go?" });
      expect(first.status).toBe(502);
      expect(first.body.error).toBe("outcome_unknown");
      const calls = t.graph.sends().length;
      t.clock.now += 120;
      const again = await t.send(city, { to: wa, idempotency_key: key, type: "text", text: "did it go?" });
      expect(again.status).toBe(409);
      expect(again.body).toEqual({ error: "outcome_unknown" });
      expect(t.graph.sends()).toHaveLength(calls);
    }
  });

  it("Meta's own outside-window answer (131047) reads window_closed", async () => {
    const t = setup();
    const city = await t.enrollCity();
    const wa = await t.join(city);
    t.graph.failNext({ status: 400, body: { error: { code: 131047, message: "Re-engagement message" } } });
    const r = await t.send(city, { to: wa, idempotency_key: uniq(), type: "text", text: "late" });
    expect(r.status).toBe(422);
    expect(r.body).toEqual({ error: "window_closed" });
  });

  it("a key whose first request is still at Meta answers 409 in_flight; a claim abandoned past 60 s reads outcome_unknown and is never sent again", async () => {
    const t = setup();
    const city = await t.enrollCity();
    const wa = await t.join(city);
    const key = uniq();
    await env.DB.prepare("INSERT INTO sends (city_id, idempotency_key, wamid, state, type, created_at) VALUES (?, ?, NULL, 'claimed', 'text', ?)")
      .bind(city.id, key, t.clock.now)
      .run();
    const calls = t.graph.sends().length;
    const busy = await t.send(city, { to: wa, idempotency_key: key, type: "text", text: "x" });
    expect(busy.status).toBe(409);
    expect(busy.body).toEqual({ error: "in_flight" });
    t.clock.now += 61;
    const abandoned = await t.send(city, { to: wa, idempotency_key: key, type: "text", text: "x" });
    expect(abandoned.status).toBe(409);
    expect(abandoned.body).toEqual({ error: "outcome_unknown" });
    expect(t.graph.sends()).toHaveLength(calls);
  });

  it("a status Meta delivers before the send has recorded its wamid is held apart, then adopted into the city by that send", async () => {
    const t = setup();
    const city = await t.enrollCity();
    const wa = await t.join(city);
    t.graph.hooks.onSend = async (wamid) => {
      t.graph.hooks.onSend = null;
      expect((await t.webhook(statusPayload(wamid, "sent", wa, t.clock.now))).status).toBe(200);
    };
    const sent = await t.send(city, { to: wa, idempotency_key: uniq(), type: "text", text: "raced" });
    expect(sent.status).toBe(200);
    const statuses = (await t.inbox(city)).body.deliveries.filter((d: any) => d.kind === "status");
    expect(statuses.map((d: any) => [d.message.id, d.message.status])).toEqual([[sent.body.message_id, "sent"]]);
    const left = await env.DB.prepare("SELECT COUNT(*) AS n FROM orphan_statuses WHERE wamid = ?").bind(sent.body.message_id).first<{ n: number }>();
    expect(left?.n).toBe(0);
    // A status for a wamid no city ever sent stays apart and is dropped by the cron after a day.
    const stray = `wamid.${uniq()}`;
    await t.webhook(statusPayload(stray, "sent", wa, t.clock.now));
    t.clock.now += DAY;
    await t.gateway.maintain();
    const gone = await env.DB.prepare("SELECT COUNT(*) AS n FROM orphan_statuses WHERE wamid = ?").bind(stray).first<{ n: number }>();
    expect(gone?.n).toBe(0);
  });

  it("refuses malformed sends with 400 and over-long text with text_too_long", async () => {
    const t = setup();
    const city = await t.enrollCity();
    const wa = await t.join(city);
    const bad = [
      {},
      { to: wa, type: "text", text: "no key" },
      { to: wa, idempotency_key: uniq(), type: "image", text: "x" },
      { to: wa, idempotency_key: uniq(), type: "text" },
      { to: wa, idempotency_key: uniq(), type: "text", text: "" },
      { to: wa, idempotency_key: uniq(), type: "reaction", reaction: { emoji: "x" } },
      { to: wa, idempotency_key: uniq(), type: "template", template: { name: "Bad Name", language: "en_US", params: [] } },
      { to: "not-a-phone", idempotency_key: uniq(), type: "text", text: "x" },
    ];
    for (const body of bad) expect((await t.send(city, body)).status).toBe(400);
    const long = await t.send(city, { to: wa, idempotency_key: uniq(), type: "text", text: "x".repeat(4097) });
    expect(long.status).toBe(400);
    expect(long.body).toEqual({ error: "text_too_long" });
    const exact = await t.send(city, { to: wa, idempotency_key: uniq(), type: "text", text: "\u{1F600}".repeat(4096) });
    expect(exact.status).toBe(200);
  });
});

describe("City side: the 24-hour window", () => {
  it("a text just before the close sends; at the close and at 24h01 it answers window_closed without a Graph call", async () => {
    // The bead's line says 23h59, but the frozen 120 s margin closes the window at 23h58m, so the
    // last allowed second is the close minus 1 (README, "The window").
    const t = setup();
    const city = await t.enrollCity();
    const wa = await t.join(city);
    const t0 = T0 + HOUR;
    t.clock.now = t0;
    await t.say(wa, "the owner writes", { ts: t0 });
    t.clock.now = t0 + CLOSE - 1;
    expect((await t.send(city, { to: wa, idempotency_key: uniq(), type: "text", text: "in time" })).status).toBe(200);
    const calls = t.graph.sends().length;
    t.clock.now = t0 + CLOSE;
    const atClose = await t.send(city, { to: wa, idempotency_key: uniq(), type: "text", text: "late" });
    expect(atClose.status).toBe(422);
    expect(atClose.body).toEqual({ error: "window_closed" });
    t.clock.now = t0 + DAY + 60;
    const lateText = await t.send(city, { to: wa, idempotency_key: uniq(), type: "text", text: "a day late" });
    expect(lateText.status).toBe(422);
    expect(lateText.body).toEqual({ error: "window_closed" });
    const late = await t.send(city, { to: wa, idempotency_key: uniq(), type: "reaction", reaction: { message_id: "wamid.X", emoji: "\u{1F44D}" } });
    expect(late.status).toBe(422);
    expect(t.graph.sends()).toHaveLength(calls);
  });

  it("a template at 24h01 sends and leaves the window closed; the owner's next message reopens it", async () => {
    const t = setup();
    const city = await t.enrollCity();
    const wa = await t.join(city);
    t.clock.now = T0 + DAY + 60;
    const tpl = await t.send(city, {
      to: wa,
      idempotency_key: uniq(),
      type: "template",
      template: { name: "dynasty_update", language: "en_US", params: ["The shipment cleared."] },
    });
    expect(tpl.status).toBe(200);
    const last = t.graph.sends().at(-1)!;
    expect(last.body).toMatchObject({ type: "template", template: { name: "dynasty_update" } });
    const calls = t.graph.sends().length;
    const after = await t.send(city, { to: wa, idempotency_key: uniq(), type: "text", text: "and another thing" });
    expect(after.status).toBe(422);
    expect(t.graph.sends()).toHaveLength(calls);
    await t.say(wa, "ok", { ts: t.clock.now });
    expect((await t.send(city, { to: wa, idempotency_key: uniq(), type: "text", text: "thanks" })).status).toBe(200);
  });

  it("GET /v1/window: close = last inbound + 24 h - 120 s, moves on the owner's message, not on any send; null for a phone that never wrote; no other city's phone", async () => {
    const t = setup();
    const a = await t.enrollCity();
    const b = await t.enrollCity();
    const wa = await t.join(a); // the invite text is the owner's first message
    const waB = await t.join(b);
    const silent = phone();
    await env.DB.prepare(
      "INSERT INTO phones (conversation_id, wa_id, city_id, profile_name, bound_at, bound_wamid, last_inbound_at) VALUES (?1, ?1, ?2, NULL, ?3, ?4, NULL)",
    )
      .bind(silent, a.id, t.clock.now, `wamid.${uniq()}`)
      .run();
    const read = async () =>
      (await t.window(a)).body.windows as Array<{ conversation_id: string; user_id: string | null; last_inbound_at: number | null; window_closes_at: number | null }>;
    let w = await read();
    expect(w.map((x) => x.conversation_id).sort()).toEqual([silent, userOf(wa)].sort());
    expect(w.some((x) => x.conversation_id === waB)).toBe(false);
    expect(w.find((x) => x.conversation_id === silent)).toEqual({ conversation_id: silent, user_id: null, last_inbound_at: null, window_closes_at: null });
    expect(w.find((x) => x.conversation_id === userOf(wa))).toEqual({ conversation_id: userOf(wa), user_id: userOf(wa), last_inbound_at: T0, window_closes_at: T0 + CLOSE });

    t.clock.now = T0 + 2 * HOUR;
    const target = (await t.held(a)).find((d) => d.kind === "joined")!.wamid;
    const sends = [
      await t.send(a, { to: wa, idempotency_key: uniq(), type: "text", text: "a text" }),
      await t.send(a, { to: wa, idempotency_key: uniq(), type: "reaction", reaction: { message_id: target, emoji: "\u{1F44D}" } }),
      await t.send(a, { to: wa, idempotency_key: uniq(), type: "template", template: { name: "dynasty_update", language: "en_US", params: ["x"] } }),
    ];
    expect(sends.map((s) => s.status)).toEqual([200, 200, 200]);
    w = await read();
    expect(w.find((x) => x.conversation_id === userOf(wa))?.last_inbound_at).toBe(T0);

    t.clock.now = T0 + 3 * HOUR;
    await t.say(wa, "the owner again", { ts: T0 + 3 * HOUR });
    w = await read();
    expect(w.find((x) => x.conversation_id === userOf(wa))).toEqual({ conversation_id: userOf(wa), user_id: userOf(wa), last_inbound_at: T0 + 3 * HOUR, window_closes_at: T0 + 3 * HOUR + CLOSE });
  });

  it("an owner's reaction is delivered and moves the window (the keeper's thumbs-up acknowledgement)", async () => {
    const t = setup();
    const city = await t.enrollCity();
    const wa = await t.join(city);
    t.clock.now = T0 + 5 * HOUR;
    const wamid = `wamid.${uniq()}`;
    await t.webhook(reactionPayload(wa, "wamid.OUT1", { wamid, ts: t.clock.now }));
    expect((await t.inbox(city)).body.deliveries.some((d: any) => d.message?.id === wamid && d.message.type === "reaction")).toBe(true);
    const w = (await t.window(city)).body.windows[0];
    expect(w.last_inbound_at).toBe(T0 + 5 * HOUR);
  });

  it("a system notice is delivered but does not move the window", async () => {
    const t = setup();
    const city = await t.enrollCity();
    const wa = await t.join(city);
    t.clock.now = T0 + 5 * HOUR;
    const payload = textPayload(wa, "ignored", { wamid: `wamid.${uniq()}`, ts: t.clock.now });
    const m = payload.entry[0].changes[0].value.messages[0];
    delete m.text;
    m.type = "system";
    // A notice routes by its previous user id alone (gp-lv49): this one names the owner's.
    delete m.from_user_id;
    m.system = { body: "User changed number", type: "user_changed_number", previous_user_id: userOf(wa), user_id: bsuid() };
    await t.webhook(payload);
    expect((await t.inbox(city)).body.deliveries.some((d: any) => d.message?.type === "system")).toBe(true);
    expect((await t.window(city)).body.windows[0].last_inbound_at).toBe(T0);
  });

  it("Meta's timestamp drives the clock: a redelivery hours late does not stretch the window, a timestamp ahead of the gateway's clock is clamped", async () => {
    const t = setup();
    const city = await t.enrollCity();
    const wa = await t.join(city);
    t.clock.now = T0 + 6 * HOUR;
    await t.say(wa, "sent at T0+1h, delivered late", { ts: T0 + HOUR });
    expect((await t.window(city)).body.windows[0].last_inbound_at).toBe(T0 + HOUR);
    await t.say(wa, "from the future", { ts: T0 + 100 * HOUR });
    expect((await t.window(city)).body.windows[0].last_inbound_at).toBe(T0 + 6 * HOUR);
  });
});

describe("City side: read, media", () => {
  it("read marks a delivered message read with the typing indicator; another city's message is 404", async () => {
    const t = setup();
    const a = await t.enrollCity();
    const b = await t.enrollCity();
    const waA = await t.join(a);
    const { wamid } = await t.say(waA, "read me");
    const ok = await t.call("POST", "/v1/read", { token: a.token, body: { message_id: wamid } });
    expect(ok.status).toBe(200);
    expect(ok.body).toEqual({ ok: true });
    expect(t.graph.reads().at(-1)!.body).toEqual({ messaging_product: "whatsapp", status: "read", message_id: wamid, typing_indicator: { type: "text" } });
    const other = await t.call("POST", "/v1/read", { token: b.token, body: { message_id: wamid } });
    expect(other.status).toBe(404);
  });

  it("media streams the bytes with Meta's mime type to its city; another city's media id is 404", async () => {
    const t = setup();
    const a = await t.enrollCity();
    const b = await t.enrollCity();
    const waA = await t.join(a);
    const mediaId = String(Date.now()) + String(Math.floor(Math.random() * 1000));
    t.graph.media.set(mediaId, { mime: "audio/ogg; codecs=opus", bytes: new Uint8Array([79, 103, 103, 83]) });
    await t.webhook(mediaPayload("audio", waA, mediaId, { wamid: `wamid.${uniq()}`, ts: t.clock.now }));
    const res = await t.gateway.handle(new Request(`https://whatsapp.test/v1/media/${mediaId}`, { headers: { authorization: `Bearer ${a.token}` } }));
    expect(res.status).toBe(200);
    expect(res.headers.get("content-type")).toBe("audio/ogg; codecs=opus");
    expect(new Uint8Array(await res.arrayBuffer())).toEqual(new Uint8Array([79, 103, 103, 83]));
    const theirs = await t.call("GET", `/v1/media/${mediaId}`, { token: b.token });
    expect(theirs.status).toBe(404);
    const unknown = await t.call("GET", "/v1/media/123456", { token: a.token });
    expect(unknown.status).toBe(404);
    t.clock.now += 7 * DAY;
    expect((await t.call("GET", `/v1/media/${mediaId}`, { token: a.token })).status).toBe(404);
  });
});

describe("Credentials and enrollment", () => {
  it("enroll mints a city and one credential for a live code, once; a used code is 403", async () => {
    const t = setup();
    const code = await t.enrollCode("Example Enrollment City One");
    const first = await t.call("POST", "/v1/enroll", { body: { code, name: "example-enrollment-one-box" } });
    expect(first.status).toBe(200);
    expect(Object.keys(first.body).sort()).toEqual(["city_id", "credential"]);
    const again = await t.call("POST", "/v1/enroll", { body: { code, name: "example-enrollment-one-box" } });
    expect(again.status).toBe(403);
    const stored = await env.DB.prepare("SELECT token_sha256 FROM credentials WHERE city_id = ?").bind(first.body.city_id).all<{ token_sha256: string }>();
    expect(stored.results).toHaveLength(1);
    expect(stored.results[0]!.token_sha256).not.toContain(first.body.credential);
  });

  it("an unknown or expired enrollment code is 403; a malformed enroll is 400", async () => {
    const t = setup();
    expect((await t.call("POST", "/v1/enroll", { body: { code: "AAAA-BBBB-CCCC-DDDD", name: "x" } })).status).toBe(403);
    const code = await t.enrollCode("Late City");
    t.clock.now += 3 * DAY;
    expect((await t.call("POST", "/v1/enroll", { body: { code, name: "x" } })).status).toBe(403);
    expect((await t.call("POST", "/v1/enroll", { body: { code } })).status).toBe(400);
    expect((await t.call("POST", "/v1/enroll", { raw: "not json" })).status).toBe(400);
  });

  it("a revoked credential is 401; so are an unknown one and none", async () => {
    const t = setup();
    const city = await t.enrollCity();
    expect((await t.inbox(city)).status).toBe(200);
    await env.DB.prepare("UPDATE credentials SET revoked_at = ? WHERE city_id = ?").bind(t.clock.now, city.id).run();
    const revoked = await t.inbox(city);
    expect(revoked.status).toBe(401);
    expect(revoked.body).toEqual({ error: "unauthorized" });
    expect((await t.call("GET", "/v1/inbox", { token: "wgc_not-a-real-credential-0000000000" })).status).toBe(401);
    for (const path of ["/v1/inbox", "/v1/window"]) expect((await t.call("GET", path)).status).toBe(401);
    for (const path of ["/v1/invites", "/v1/inbox/ack", "/v1/send", "/v1/read"]) expect((await t.call("POST", path, { body: {} })).status).toBe(401);
  });

  it("admin routes need ADMIN_TOKEN; an unset admin token opens nothing", async () => {
    const t = setup();
    expect((await t.call("POST", "/v1/admin/enroll-codes", { body: { city_name: "x" } })).status).toBe(401);
    expect((await t.call("POST", "/v1/admin/enroll-codes", { token: "wrong", body: { city_name: "x" } })).status).toBe(401);
    expect((await t.call("POST", "/v1/admin/unbind", { body: { id: "x" } })).status).toBe(401);
    expect((await t.call("POST", "/v1/admin/unbind", { token: "wrong", body: { id: "x" } })).status).toBe(401);
    const unset = setup({ config: { adminToken: "" } });
    expect((await unset.call("GET", "/v1/admin/cities", { token: "" })).status).toBe(401);
    expect((await unset.call("GET", "/v1/admin/cities", { headers: { authorization: "Bearer " } })).status).toBe(401);
    expect((await unset.call("POST", "/v1/admin/unbind", { headers: { authorization: "Bearer " }, body: { id: "x" } })).status).toBe(401);
    const minted = await t.admin("POST", "/v1/admin/enroll-codes", { city_name: "Example Enrollment City Two" });
    expect(minted.status).toBe(200);
    expect(minted.body.code).toMatch(/^[0-9A-HJKMNP-TV-Z]{4}(-[0-9A-HJKMNP-TV-Z]{4}){3}$/);
    expect(minted.body.expires_at).toBe(t.clock.now + 3 * DAY);
  });

  it("admin cities lists counts and the last four digits of each phone, never a number in clear", async () => {
    const t = setup();
    const city = await t.enrollCity();
    const wa = await t.join(city);
    const r = await t.admin("GET", "/v1/admin/cities");
    expect(r.status).toBe(200);
    const row = r.body.cities.find((c: any) => c.id === city.id);
    expect(row).toMatchObject({ name: city.name, phones: 1, phones_last4: [wa.slice(-4)], held: 1, credentials: 1 });
    expect(JSON.stringify(r.body)).not.toContain(wa);
  });
});

describe("Health, logs, the entry point", () => {
  it("healthz answers ok, the held total and the last webhook time, with no phone and no body", async () => {
    const t = setup();
    const city = await t.enrollCity();
    const wa = await t.join(city);
    await t.say(wa, "secret plans");
    const r = await t.call("GET", "/healthz");
    expect(r.status).toBe(200);
    expect(Object.keys(r.body).sort()).toEqual([
      "last_late_at", "last_refused_at", "last_refused_code", "last_webhook_at", "late_count", "missing_or_future_count", "ok",
      "own_lines_refused", "pending_total", "worst_lag_seconds",
    ]);
    expect(r.body.ok).toBe(true);
    expect(r.body.pending_total).toBeGreaterThanOrEqual(2);
    expect(r.body.last_webhook_at).toBe(t.clock.now);
    expect(JSON.stringify(r.body)).not.toContain(wa);
  });

  it("no log line carries a phone number, a message body, a token or a secret", async () => {
    const t = setup();
    const city = await t.enrollCity("Example City");
    t.deps.wake = { open: async () => new Response(null, { status: 503 }),
      notify: async () => { throw new Error(`sensitive ${city.token} ${city.id}`); } };
    const code = await t.invite(city);
    const wa = phone();
    const stranger = phone();
    await t.say(wa, code, { name: "Taylor Owner" });
    await t.say(wa, "the vault code is 4242");
    await t.say(stranger, "who is this");
    const wrong = await deadCode();
    await t.say(stranger, wrong);
    t.graph.failNext({ status: 400, body: { error: { code: 131026, message: `Undeliverable to ${stranger}: ${wrong}` } } });
    await t.say(stranger, wrong);
    t.graph.failNext({ status: 400, body: { error: { code: 131047, message: `Re-engagement message to ${wa}` } } });
    await t.send(city, { to: wa, idempotency_key: uniq(), type: "text", text: "a private reply" });
    await t.send(city, { to: wa, idempotency_key: uniq(), type: "text", text: "a private reply 2" });
    t.graph.failNext("network");
    await t.send(city, { to: wa, idempotency_key: uniq(), type: "text", text: "a private reply 3" });
    await t.send(city, { to: stranger, idempotency_key: uniq(), type: "text", text: "a private reply to a stranger" });
    t.clock.now += 2 * DAY;
    await t.send(city, { to: wa, idempotency_key: uniq(), type: "text", text: "a private reply, too late" });
    await t.webhook(textPayload(wa, "bad sig", { wamid: `wamid.${uniq()}`, ts: t.clock.now }), "sha256=00");
    const broken = setup({ db: { prepare: (q: string) => env.DB.prepare(q), batch: async () => { throw new Error(`D1 down ${wa}`); } } as unknown as D1Database });
    await broken.say(wa, "the vault code is 4242");
    await t.gateway.maintain();
    const lines = [...t.logs, ...broken.logs].map((e) => JSON.stringify(e));
    const events = new Set([...t.logs, ...broken.logs].map((e) => e.event));
    for (const e of ["webhook", "send", "send_failed", "send_refused", "webhook_refused", "webhook_store_failed", "invite_minted", "city_enrolled", "wake_failed", "code_answer_failed"]) {
      expect(events).toContain(e);
    }
    expect(lines.length).toBeGreaterThan(0);
    for (const needle of [wa, wa.slice(2), stranger, "4242", "vault", "private reply", "Taylor", code, wrong, city.token, city.id, SECRETS.app, SECRETS.access, SECRETS.verify, SECRETS.admin]) {
      for (const line of lines) expect(line).not.toContain(needle);
    }
  });

  it("the Worker entry's own console lines (a webhook, a refused handshake, the cron) carry no phone, body, token or secret; the bound owner's message reaches its city and the entry calls no network", async () => {
    const spy = vi.spyOn(console, "log").mockImplementation(() => {});
    // The entry's Graph client is the global fetch (src/index.ts). Mocked, so the suite never
    // reaches graph.facebook.com, and asserted untouched below: a bound owner's message sends
    // nothing (no canned line, no welcome). (gp-g02t; the gate r4 MINOR 2, the Opus read r1
    // finding 1: with the seed this test had, a row with no user id, the payload's user id
    // made the message a stranger's and the canned line went out through the real fetch.)
    const net = vi.spyOn(globalThis, "fetch").mockImplementation(async () => new Response('{"error":{"message":"no network in this test"}}', { status: 500 }));
    try {
      // A bound owner, as this branch's bind writes one (gateway.ts bind: keyed by its user id,
      // wa_id NULL): the payload carries the same user id (textPayload: userOf), so the message
      // routes to the city.
      const wa = phone();
      const cityId = `city_entry_${uniq()}`;
      await env.DB.batch([
        env.DB.prepare("INSERT INTO cities (id, name, box_name, created_at) VALUES (?, 'Entry City', 'entry-box', 0)").bind(cityId),
        env.DB.prepare(
          `INSERT INTO phones (conversation_id, wa_id, user_id, city_id, profile_name, bound_at, bound_wamid, last_inbound_at, bound_stamp)
           VALUES (?1, NULL, ?1, ?2, NULL, 0, ?3, NULL, 0)`,
        ).bind(userOf(wa), cityId, `wamid.${uniq()}`),
      ]);
      const payload = textPayload(wa, "entry body text 9876", { wamid: `wamid.${uniq()}`, ts: Math.floor(Date.now() / 1000) });
      const raw = new TextEncoder().encode(JSON.stringify(payload));
      const res = await worker.fetch(
        new Request("https://whatsapp.dynasty.computer/meta/webhook", {
          method: "POST",
          body: raw,
          headers: { "x-hub-signature-256": await signatureHeader(raw, env.META_APP_SECRET) },
        }),
        env,
      );
      expect(res.status).toBe(200);
      const delivered = await env.DB.prepare("SELECT kind, wa_id, user_id, conversation_id FROM deliveries WHERE city_id = ?").bind(cityId).all();
      expect(delivered.results).toEqual([{ kind: "message", wa_id: wa, user_id: userOf(wa), conversation_id: userOf(wa) }]);
      await worker.fetch(new Request(`https://whatsapp.dynasty.computer/meta/webhook?hub.mode=subscribe&hub.verify_token=nope-${wa}&hub.challenge=1`), env);
      await worker.scheduled(createScheduledController({ scheduledTime: Date.now(), cron: "17 4 * * *" }), env);
      expect(net.mock.calls.map((c) => String(c[0] instanceof Request ? c[0].url : c[0]))).toEqual([]);
      const lines = spy.mock.calls.map((c) => c.map(String).join(" "));
      expect(lines.some((l) => l.includes('"event":"maintenance"'))).toBe(true);
      expect(lines.some((l) => l.includes('"event":"webhook"'))).toBe(true);
      for (const needle of [wa, "9876", "entry body", "nope-", env.META_APP_SECRET, env.META_ACCESS_TOKEN, env.META_VERIFY_TOKEN, env.ADMIN_TOKEN]) {
        for (const line of lines) expect(line).not.toContain(needle);
      }
    } finally {
      net.mockRestore();
      spy.mockRestore();
    }
  });

  it("the Worker entry answers healthz, the handshake with its configured secret, and 404 on an unknown route", async () => {
    const health = await SELF.fetch("https://whatsapp.dynasty.computer/healthz");
    expect(health.status).toBe(200);
    expect(((await health.json()) as { ok: boolean }).ok).toBe(true);
    const hs = await SELF.fetch(`https://whatsapp.dynasty.computer/meta/webhook?hub.mode=subscribe&hub.verify_token=${env.META_VERIFY_TOKEN}&hub.challenge=42`);
    expect(await hs.text()).toBe("42");
    const nope = await SELF.fetch("https://whatsapp.dynasty.computer/v2/anything");
    expect(nope.status).toBe(404);
    const method = await SELF.fetch("https://whatsapp.dynasty.computer/v1/inbox", { method: "DELETE" });
    expect(method.status).toBe(405);
    expect(PNID).toBe(env.META_PHONE_NUMBER_ID);
  });
});
