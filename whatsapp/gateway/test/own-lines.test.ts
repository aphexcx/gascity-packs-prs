/**
 * A line of the gateway's own that Meta refused (gp-8ks0n): the person is not left in silence for
 * seven days, and the health page says that it happened.
 * Real D1 in workerd, a fake Graph API: nothing here reaches Meta.
 */
import { describe, expect, it } from "vitest";
import { bsuid, DAY, HOUR, phone, setup, statusAs, T0, textPayload, uniq, userOf } from "./harness.js";

const CANNED = "This is Dynasty Computer. To connect, send the six-digit code from your page: press Get my code there.";
const WEEK = 7 * DAY;
type Test = ReturnType<typeof setup>;

const refusal = (code: number) => ({ status: 400, body: { error: { code, message: "Message undeliverable" } } });

/** Every line the gateway tried to send this person, refused ones included. */
const tried = (t: Test, wa: string) => t.graph.sends().filter((c) => c.body?.recipient === userOf(wa)).map((c) => c.body?.text?.body);

/** Meta's report on a line, as it comes for a send to a user id: no number, and for "failed" the reason. */
function report(wamid: string, status: string, wa: string, ts: number, code: unknown = 131026) {
  const p = statusAs(wamid, status, { user: userOf(wa) }, ts);
  const s = p.entry[0].changes[0].value.statuses[0];
  if (status === "failed") s.errors = [{ code, title: `Undeliverable to ${wa}`, message: `Undeliverable to ${wa}` }];
  return p;
}

/** One webhook that carries all of these, in this order. */
const together = (payloads: any[]) => ({ ...payloads[0], entry: payloads.flatMap((p) => p.entry) });

/** Each test has days of its own: the store is one for the whole file, and the figures count everybody's lines. */
let days = 0;
function gateway() {
  const t = setup();
  days += 100;
  t.clock.now = T0 + days * DAY;
  const wamids: string[] = [];
  t.graph.hooks.onSend = async (wamid) => void wamids.push(wamid);
  const figures = async () => {
    const { own_lines_refused, last_refused_code, last_refused_at } = (await t.call("GET", "/healthz")).body;
    return [own_lines_refused, last_refused_code, last_refused_at];
  };
  return { t, start: t.clock.now, wamids, figures };
}

describe("the fixed line to a stranger, when it did not go out", () => {
  it("Meta refuses it: the person's next text is answered, from an hour after the try; once heard, seven days of silence as before", async () => {
    const { t, start } = gateway();
    const wa = phone();
    t.graph.failNext(refusal(131026));
    await t.say(wa, "Hello");
    expect(tried(t, wa)).toEqual([CANNED]); // tried and refused: the person has heard nothing
    t.clock.now = start + HOUR - 1;
    await t.say(wa, "Hello?");
    expect(tried(t, wa)).toHaveLength(1);
    t.clock.now = start + HOUR;
    await t.say(wa, "Is anybody there?");
    expect(tried(t, wa)).toEqual([CANNED, CANNED]);
    t.clock.now += WEEK - 1;
    await t.say(wa, "thanks");
    expect(tried(t, wa)).toHaveLength(2);
    t.clock.now += 1;
    await t.say(wa, "me again");
    expect(tried(t, wa)).toHaveLength(3);
  });

  it("a refusal that lasts costs one call an hour for one person, however much they write, and nothing for anybody else", async () => {
    const { t, start } = gateway();
    const wa = phone();
    for (let minute = 0; minute < 180; minute += 20) {
      t.clock.now = start + minute * 60;
      t.graph.failNext(refusal(130497));
      const before = t.graph.sends().length;
      await t.say(wa, `text of minute ${minute}`);
      if (t.graph.sends().length === before) await t.sayAs({ user: bsuid() }, "a stranger who takes the refusal left over");
    }
    expect(tried(t, wa)).toEqual([CANNED, CANNED, CANNED]);
  });

  it.each([
    ["no answer at all", "network"],
    ["a fault of Meta's own", { status: 500, body: { error: { code: 1, message: "An unknown error occurred" } } }],
    ["a yes without the message's id", { status: 200, body: {} }],
  ] as const)("%s may mean that it went out: no second line for seven days, and no refusal counted", async (_name, answer) => {
    const { t, start, figures } = gateway();
    const was = await figures();
    const wa = phone();
    t.graph.failNext(answer);
    await t.say(wa, "Hello");
    t.clock.now = start + WEEK - 1;
    await t.say(wa, "Hello?");
    expect(tried(t, wa)).toEqual([CANNED]);
    t.clock.now = start;
    expect(await figures()).toEqual(was);
  });

  it("Meta takes it and reports it failed a moment later: the same, and a report that comes twice or late takes no newer line's note", async () => {
    const { t, start, wamids, figures } = gateway();
    const wa = phone();
    await t.say(wa, "Hello");
    const failed = report(wamids[0]!, "failed", wa, start + 3, 131049);
    t.clock.now = start + 3;
    expect((await t.webhook(failed)).status).toBe(200);
    expect(await figures()).toEqual([1, 131049, start + 3]);
    t.clock.now = start + HOUR - 1;
    await t.say(wa, "Hello?");
    expect(tried(t, wa)).toHaveLength(1);
    t.clock.now = start + HOUR;
    await t.say(wa, "Is anybody there?");
    expect(tried(t, wa)).toHaveLength(2);
    t.clock.now = start + 2 * HOUR;
    expect((await t.webhook(failed)).status).toBe(200);
    t.clock.now = start + 4 * HOUR;
    await t.say(wa, "thanks");
    expect(tried(t, wa)).toHaveLength(2);
    expect(await figures()).toEqual([1, 131049, start + 3]);
    // Meta repeats a report for days, and the first copy is gone after one: the refusal keeps its hour.
    t.clock.now = start + 3 * DAY;
    await t.gateway.maintain();
    expect((await t.webhook(failed)).status).toBe(200);
    expect(await figures()).toEqual([0, 131049, start + 3]);
  });

  it.each(["the report first", "the text first"])("one webhook brings the report and the person's next text, %s: that text is answered", async (order) => {
    const { t, start, wamids } = gateway();
    const wa = phone();
    await t.say(wa, "Hello");
    const both = async (text: string) => {
      const payloads = [report(wamids[0]!, "failed", wa, start + 3), textPayload(wa, text, { wamid: `wamid.IN${uniq()}`, ts: t.clock.now })];
      expect((await t.webhook(together(order === "the text first" ? payloads.reverse() : payloads))).status).toBe(200);
    };
    t.clock.now = start + 2 * HOUR;
    await both("Hello?");
    expect(tried(t, wa)).toEqual([CANNED, CANNED]);
    // Meta took the second line: the first one's report, come again, gives nothing back for it.
    t.clock.now = start + 4 * HOUR;
    await both("thanks");
    expect(tried(t, wa)).toHaveLength(2);
  });

  it("an old report that comes again does not shorten the wait after a newer refusal, also 167 hours later", async () => {
    const { t, start, wamids } = gateway();
    const wa = phone();
    await t.say(wa, "Hello");
    const failed = report(wamids[0]!, "failed", wa, start);
    await t.webhook(failed);
    const again = start + WEEK - HOUR;
    t.clock.now = again;
    t.graph.failNext(refusal(130497));
    await t.say(wa, "Hello?");
    expect(tried(t, wa)).toHaveLength(2);
    await t.webhook(failed);
    t.clock.now = again + HOUR - 1;
    await t.say(wa, "Is anybody there?");
    expect(tried(t, wa)).toHaveLength(2);
    t.clock.now = again + HOUR;
    await t.say(wa, "Is anybody there?");
    expect(tried(t, wa)).toHaveLength(3);
  });

  it("the note of a refused line keeps the hour of the try, and is pruned seven days after it like any other", async () => {
    const { t, start } = gateway();
    const wa = phone();
    t.graph.failNext(refusal(131026));
    await t.say(wa, "Hello");
    const note = async () => (await t.deps.db.prepare("SELECT last_replied_at AS at FROM unknown_senders WHERE sender_key = ?").bind(userOf(wa)).first<{ at: number }>())?.at;
    for (const later of [2 * HOUR, WEEK - 1]) {
      t.clock.now = start + later;
      await t.gateway.maintain();
      expect(await note()).toBe(start);
    }
    t.clock.now = start + WEEK;
    await t.gateway.maintain();
    expect(await note()).toBeUndefined();
  });

  it("the report overtakes the send's own answer: the same", async () => {
    const { t, start, figures } = gateway();
    const wa = phone();
    t.graph.hooks.onSend = async (wamid) => {
      t.graph.hooks.onSend = null;
      expect((await t.webhook(report(wamid, "failed", wa, start))).status).toBe(200);
    };
    await t.say(wa, "Hello");
    expect(await figures()).toEqual([1, 131026, start]);
    t.clock.now = start + HOUR;
    await t.say(wa, "Hello?");
    expect(tried(t, wa)).toHaveLength(2);
  });

  it("a report that it was sent overtakes the send's own answer: no refusal, and never a second line", async () => {
    const { t, start, figures } = gateway();
    const wa = phone();
    const was = await figures();
    t.graph.hooks.onSend = async (wamid) => {
      t.graph.hooks.onSend = null;
      expect((await t.webhook(report(wamid, "sent", wa, start))).status).toBe(200);
    };
    await t.say(wa, "Hello");
    expect(await figures()).toEqual(was);
    t.clock.now = start + HOUR;
    await t.say(wa, "Hello?");
    expect(tried(t, wa)).toHaveLength(1);
  });

  it("the answer to a code is refused in the second in which the fixed line went out: the fixed line was heard, so its note stays", async () => {
    const { t, start } = gateway();
    const wa = phone();
    await t.say(wa, "Hello");
    t.graph.failNext(refusal(131026));
    await t.say(wa, "000000");
    expect(tried(t, wa)).toHaveLength(2);
    t.clock.now = start + HOUR;
    await t.say(wa, "Hello?");
    expect(tried(t, wa)).toHaveLength(2);
  });

  it("a report that it was sent, delivered or read gives nothing back", async () => {
    const { t, start, wamids, figures } = gateway();
    const wa = phone();
    const was = await figures();
    await t.say(wa, "Hello");
    for (const status of ["sent", "delivered", "read"]) await t.webhook(report(wamids[0]!, status, wa, start));
    t.clock.now = start + WEEK - 1;
    await t.say(wa, "Hello?");
    expect(tried(t, wa)).toHaveLength(1);
    t.clock.now = start;
    expect(await figures()).toEqual(was);
  });
});

describe("the health page on the gateway's own lines", () => {
  it("counts the refused ones of the last 24 hours, whichever line it was, and names Meta's last code and its hour", async () => {
    const { t, start, wamids, figures } = gateway();
    const city = await t.enrollCity();
    // The fixed line, refused at once.
    t.graph.failNext(refusal(130497));
    await t.say(phone(), "Hello");
    expect(await figures()).toEqual([1, 130497, start]);
    // The answer to a code that joins nobody, refused at once.
    t.clock.now += 60;
    t.graph.failNext(refusal(131026));
    await t.sayAs({ user: bsuid() }, "000000");
    expect(await figures()).toEqual([2, 131026, start + 60]);
    // The welcome, taken and then reported failed.
    t.clock.now += 60;
    const owner = await t.join(city);
    await t.webhook(report(wamids.at(-1)!, "failed", owner, t.clock.now, 131049));
    expect(await figures()).toEqual([3, 131049, start + 120]);
    // A city's own send is no line of the gateway's, refused or reported failed.
    t.clock.now += 60;
    t.graph.failNext(refusal(131000));
    await t.send(city, { to: owner, idempotency_key: uniq(), type: "text", text: "hi" });
    const sent = await t.send(city, { to: owner, idempotency_key: uniq(), type: "text", text: "hi" });
    await t.webhook(report(sent.body.message_id, "failed", owner, t.clock.now));
    expect(await figures()).toEqual([3, 131049, start + 120]);
    // A day later they no longer count; the last code and its hour stay.
    t.clock.now = start + DAY;
    expect((await figures())[0]).toBe(2);
    t.clock.now = start + 2 * DAY;
    expect(await figures()).toEqual([0, 131049, start + 120]);
  });

  it("names the time at which the refusal came in, not the time of the text it answers; the hour's wait runs from the try", async () => {
    const { t, start, figures } = gateway();
    const wa = phone();
    // Meta takes nine seconds to say no: the clock moves while its answer is on the way.
    t.graph.failNext({ status: 400, get body() {
      t.clock.now = start + 9;
      return refusal(130497).body;
    } });
    await t.say(wa, "Hello");
    expect(await figures()).toEqual([1, 130497, start + 9]);
    t.clock.now = start + HOUR;
    await t.say(wa, "Hello?");
    expect(tried(t, wa)).toHaveLength(2);
  });

  it("shows numbers alone: no number of a phone, no country, no text of Meta's, also where Meta's code is no number", async () => {
    const { t, start, wamids } = gateway();
    const [a, b, c] = [phone(), phone(), phone()];
    t.graph.failNext({ status: 403, body: { error: { code: `refused for ${a}`, message: `refused for ${a}` } } });
    await t.say(a, "Hello");
    await t.say(b, "Hello");
    await t.webhook(report(wamids.at(-1)!, "failed", b, start, `refused for ${b}`));
    const body = (await t.call("GET", "/healthz")).body;
    expect(body).toMatchObject({ own_lines_refused: 2, last_refused_code: null, last_refused_at: start });
    t.graph.failNext(refusal(130497));
    await t.say(c, "Hello");
    const said = JSON.stringify([(await t.call("GET", "/healthz")).body, t.logs]);
    for (const wa of [a, b, c]) for (const needle of [wa, userOf(wa), "refused for", "Undeliverable", "undeliverable"]) expect(said).not.toContain(needle);
  });

  it("the daily job forgets each line, and whom it was for, 8 days after it, refused or taken", async () => {
    const { t, start, figures } = gateway();
    const [refused, taken] = [phone(), phone()];
    t.graph.failNext(refusal(130497));
    await t.say(refused, "Hello");
    await t.say(taken, "Hello");
    const kept = async () => (await t.deps.db.prepare("SELECT refused_at FROM own_lines WHERE canned_for IN (?, ?) ORDER BY refused_at").bind(userOf(refused), userOf(taken)).all<{ refused_at: number | null }>()).results.map((r) => r.refused_at);
    t.clock.now = start + 8 * DAY - 1;
    await t.gateway.maintain();
    expect(await kept()).toEqual([null, start]);
    t.clock.now = start + 8 * DAY;
    expect((await t.gateway.maintain()).own_lines_deleted).toBeGreaterThanOrEqual(2);
    expect(await kept()).toEqual([]);
    expect(await figures()).toEqual([0, null, null]);
  });
});

it("a box sees one webhook in the order it always did: the person's line, then the report on the box's own send", async () => {
  const { t, start } = gateway();
  const city = await t.enrollCity();
  const owner = await t.join(city);
  const sent = await t.send(city, { to: owner, idempotency_key: uniq(), type: "text", text: "hi" });
  const line = textPayload(owner, "Hello?", { wamid: `wamid.IN${uniq()}`, ts: start });
  await t.webhook(together([report(sent.body.message_id, "failed", owner, start), line]));
  const seen = (await t.inbox(city)).body.deliveries.slice(-2).map((d: any) => [d.kind, d.message.id]);
  expect(seen).toEqual([["message", line.entry[0].changes[0].value.messages[0].id], ["status", sent.body.message_id]]);
});

it("a store that fails after the send costs no answer to Meta: the note stands, as before", async () => {
  const { t, start } = gateway();
  const real = t.deps.db;
  let batches = 0;
  const db = { prepare: (q: string) => real.prepare(q), batch: async (s: D1PreparedStatement[]) => {
    batches += 1;
    if (batches === 2) throw new Error(`D1_ERROR for ${wa}`);
    return real.batch(s);
  } } as unknown as D1Database;
  const wa = phone();
  const g = setup({ db });
  g.clock.now = start;
  g.graph.failNext(refusal(131026));
  expect((await g.say(wa, "Hello")).res.status).toBe(200);
  expect(g.logs).toContainEqual({ event: "own_line_record_failed", error: "Error" });
  g.clock.now = start + HOUR;
  await g.say(wa, "Hello?");
  expect(tried(g, wa)).toHaveLength(1);
});
