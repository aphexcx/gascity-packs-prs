/**
 * Who said stop (src/stops.ts): the words, what they do at the gateway, and the list that is one
 * with the box's own. On a clients' store of its own, as clients.test.ts.
 */
import { applyD1Migrations, env } from "cloudflare:test";
import { beforeAll, beforeEach, describe, expect, it } from "vitest";
import words from "../../stop-words.json";
import { numberKey, saysStop } from "../src/stops.js";
import { bsuid, changeAs, type City, DAY, emptyLine, HOUR, joinLine, LINE_CONFIG, numberOnly, phone, PNID, reactionPayload, setup, T0, textAs, uniq } from "./harness.js";
import echoFixture from "./fixtures/echo-text.json";

const db = env.CLIENTS_DB;

beforeAll(async () => {
  await applyD1Migrations(db, env.TEST_MIGRATIONS);
});
beforeEach(async () => {
  await emptyLine(db);
  await joinLine(db);
});

type Gateway = ReturnType<typeof setup>;
interface Person {
  wa: string | null;
  user: string;
}
interface Line {
  g: Gateway;
  box: City;
}
const person = (): Person => ({ wa: phone(), user: bsuid() });
const later = (l: Line, seconds = 1) => (l.g.clock.now += seconds);

async function newLine(store: D1Database = db): Promise<Line> {
  const g = setup({ db: store, config: { ...LINE_CONFIG } });
  return { g, box: await g.enrollCity() };
}
const door = (l: Line, state: "open" | "closed") => l.g.call("POST", "/v1/door", { token: l.box.token, body: { state } });
async function openLine(store: D1Database = db): Promise<Line> {
  const l = await newLine(store);
  await door(l, "open");
  later(l, 60);
  return l;
}
/** The door open, and one person who wrote just now. */
async function talking(store: D1Database = db) {
  const l = await openLine(store);
  const who = person();
  await l.g.sayAs(who, "Good morning, are you open today?");
  later(l);
  return { l, who };
}
const text = (to: string, more: Record<string, unknown> = {}) => ({ to, idempotency_key: `k-${uniq()}`, type: "text", text: "Yes, until six.", ...more });
/** What a send to this person gets now: "sent", or the code of its refusal. */
async function answer(l: Line, who: Person): Promise<string> {
  const r = await l.g.send(l.box, text(who.user));
  return r.status === 200 ? "sent" : r.body.error;
}
const change = (l: Line, body: unknown) => l.g.call("POST", "/v1/stops", { token: l.box.token, body });
const list = async (l: Line) => (await l.g.call("GET", "/v1/stops", { token: l.box.token })).body.stops;
const kept = async () => (await db.prepare("SELECT * FROM stops").all()).results;
/** A message of another type from this person. */
function typed(who: Person, type: string, extra: Record<string, unknown>, ts: number) {
  const p = textAs(who, "x", { wamid: `wamid.IN${uniq()}`, ts });
  const m = p.entry[0].changes[0].value.messages[0];
  delete m.text;
  Object.assign(m, { type, ...extra });
  return p;
}
const moved = (l: Line, was: Person, is: Person, ts = l.g.clock.now) =>
  l.g.webhook(changeAs(is.wa ? "user_changed_number" : "user_changed_user_id", { from: was.wa, previousUser: was.user, newUser: is.user, newWa: is.wa },
    { wamid: `wamid.IN${uniq()}`, ts }));
/** What is left of everybody 90 days after their last line (gp-2drmu): the stops alone. */
const forgetAll = () => db.batch(["phones", "marks", "chats", "links"].map((t) => db.prepare(`DELETE FROM ${t}`)));

describe("the words", () => {
  it("every line of the shared file is read as the box's own list reads it", () => {
    expect(words.stop.filter((x) => !saysStop({ type: "text", text: { body: x } }))).toEqual([]);
    expect(words.go_on.filter((x) => saysStop({ type: "text", text: { body: x } }))).toEqual([]);
  });

  it("a number has the name of its file in the box's stop folder", async () => {
    for (const [number, file] of Object.entries(words.files)) expect(await numberKey(number)).toBe(file);
  });

  it.each([
    ["the words under a picture", "image", { image: { id: "1", caption: "STOP" } }],
    ["the words under a file", "document", { document: { id: "1", filename: "a.pdf", caption: "Pare!" } }],
    ["a tapped button", "button", { button: { text: "Stop", payload: "x" } }],
    ["a tapped answer", "interactive", { interactive: { type: "button_reply", button_reply: { id: "x", title: "Parar" } } }],
    ["an answer from a list", "interactive", { interactive: { type: "list_reply", list_reply: { id: "x", title: "Unsubscribe" } } }],
    ["a line that was edited into one", "edit", { edit: { original_message_id: "wamid.X", message: { type: "text", text: { body: "stop" } } } }],
    ["words under a picture, edited", "edit", { edit: { original_message_id: "wamid.X", message: { type: "image", image: { id: "1", caption: "stop" } } } }],
  ])("%s", async (_name, type, extra) => {
    const { l, who } = await talking();
    await l.g.webhook(typed(who, type, extra, l.g.clock.now));
    expect(await answer(l, who)).toBe("stopped");
  });

  it("nothing else ends it: a file's name, a reaction, a place, a shape we do not know", async () => {
    const { l, who } = await talking();
    const p = reactionPayload(who.wa!, "wamid.X", { wamid: `wamid.IN${uniq()}`, ts: l.g.clock.now }) as any;
    p.entry[0].changes[0].value.messages[0].from_user_id = who.user;
    p.entry[0].changes[0].value.contacts[0].user_id = who.user;
    await l.g.webhook(p);
    for (const [type, extra] of [["document", { document: { id: "1", filename: "stop" } }], ["location", { location: { name: "Stop", latitude: 1, longitude: 1 } }],
      ["edit", { edit: null }], ["edit", { edit: { message: "stop" } }], ["interactive", { interactive: { button_reply: "stop" } }], ["image", { image: ["stop"] }], ["stop", {}]] as const) {
      expect((await l.g.webhook(typed(who, type, extra, l.g.clock.now))).status).toBe(200);
    }
    expect(await kept()).toEqual([]);
    expect(await answer(l, who)).toBe("sent");
  });
});

describe("after a stop word", () => {
  it("nothing goes out to them any more, whatever they write next", async () => {
    const { l, who } = await talking();
    const { wamid } = await l.g.sayAs(who, "STOP");
    for (const said of [null, "Hello again, are you there?"]) {
      later(l, HOUR);
      if (said) await l.g.sayAs(who, said);
      for (const body of [text(who.user), text(who.wa!), text(who.user, { type: "reaction", reaction: { message_id: wamid, emoji: "\u{1F44D}" } }),
        text(who.user, { type: "image", media: { id: "m1" } })]) {
        expect(await l.g.send(l.box, body)).toMatchObject({ status: 422, body: {
          error: "stopped", words: "They said stop, and that holds until your owner allows them again. Nothing was sent." } });
      }
      expect(await l.g.call("POST", "/v1/read", { token: l.box.token, body: { to: who.user, message_id: wamid } })).toMatchObject({ status: 422, body: { error: "stopped" } });
      expect((await l.g.window(l.box)).body.windows).toMatchObject([{ conversation_id: who.user, refused: "stopped" }]);
    }
    expect(l.g.graph.calls).toEqual([]);
  });

  it("nobody else is touched", async () => {
    const { l, who } = await talking();
    const other = person();
    await l.g.sayAs(other, "Hello");
    await l.g.sayAs(who, "stop");
    expect([await answer(l, who), await answer(l, other)]).toEqual(["stopped", "sent"]);
  });

  it("it comes between the door's own rules and the office's", async () => {
    const { l, who } = await talking();
    await l.g.call("POST", "/v1/chats", { token: l.box.token, body: { to: who.user, whose: "office" } });
    await l.g.sayAs(who, "stop");
    expect(await answer(l, who)).toBe("stopped");
    later(l);
    await door(l, "closed");
    expect(await answer(l, who)).toBe("door_closed");
    later(l);
    await door(l, "open");
    expect(await answer(l, who)).toBe("no_line");
  });

  it("one that lands while a send is under way holds it back", async () => {
    let armed = false;
    const store = {
      prepare: (q: string) => {
        const real = db.prepare(q);
        if (!q.trimStart().startsWith("INSERT INTO sends")) return real;
        return { bind: (...v: unknown[]) => ({ run: async () => {
          if (armed) await l.g.sayAs(who, "stop");
          return real.bind(...v).run();
        } }) };
      },
      batch: (s: D1PreparedStatement[]) => db.batch(s),
    } as unknown as D1Database;
    const { l, who } = await talking(store);
    armed = true;
    expect(await answer(l, who)).toBe("stopped");
    expect(l.g.graph.calls).toEqual([]);
  });

  it.each(["never opened", "closed", "held"])("the door %s: the line is dropped and the stop stays", async (state) => {
    const l = await newLine();
    if (state !== "never opened") {
      await door(l, "open");
      await db.prepare("UPDATE door SET state = ? WHERE one = 1").bind(state).run();
    }
    later(l, 60);
    const who = person();
    await l.g.sayAs(who, "I never asked for this\nstop", { name: "A Client" });
    expect(await db.prepare("SELECT dropped FROM door").first()).toEqual({ dropped: 1 });
    expect((await l.g.inbox(l.box)).body.deliveries).toEqual([]);
    later(l, 60);
    await db.prepare("UPDATE door SET state = 'closed' WHERE one = 1").run();
    await door(l, "open");
    later(l, 60);
    await l.g.sayAs(who, "Hello, are you open?");
    expect(await answer(l, who)).toBe("stopped");
    expect(JSON.stringify(await kept())).not.toMatch(/never asked|Client/);
  });

  it("the Dynasty number's gateway keeps no stops", async () => {
    const g = setup({ db });
    const city = await g.enrollCity();
    const wa = await g.join(city);
    g.clock.now += 1;
    await g.say(wa, "STOP");
    await g.say(phone(), "STOP");
    expect(await kept()).toEqual([]);
    expect(await db.prepare("SELECT COUNT(*) AS n FROM marks WHERE stop_key IS NOT NULL").first()).toEqual({ n: 0 });
    expect((await g.send(city, text(wa))).status).toBe(200);
    expect((await g.call("GET", "/v1/stops", { token: city.token })).status).toBe(404);
    expect((await g.call("POST", "/v1/stops", { token: city.token, body: { to: wa, stop: true } })).status).toBe(404);
  });
});

describe("who it is", () => {
  it("what is kept: the hash of the number, its last four digits, Meta's id, times; no name, no text, no whole number", async () => {
    const { l, who } = await talking();
    await l.g.sayAs(who, "Please, unsubscribe", { name: "A Client" });
    const key = await numberKey(who.wa!);
    const row = { person: key, ends: who.wa!.slice(-4), since: l.g.clock.now, off: 0, said_by: "person" };
    expect((await kept()).sort((a, b) => Number(b.key === key) - Number(a.key === key))).toEqual([{ key, ...row }, { key: who.user, ...row }]);
  });

  it.each([
    ["with the same number and id", (p: Person) => p],
    ["with the number hidden", (p: Person) => ({ ...p, wa: null })],
    ["with the same number under a new id", (p: Person) => ({ wa: p.wa, user: bsuid() })],
  ])("holds when they come back %s, long after all else about them is forgotten", async (_name, back) => {
    const { l, who } = await talking();
    await l.g.sayAs(who, "stop");
    await forgetAll();
    later(l, 200 * DAY);
    const again = back(who);
    await l.g.sayAs(again, "Hello");
    expect(await answer(l, again)).toBe("stopped");
  });

  it("holds for a number written with and without its ninth digit", async () => {
    const l = await openLine();
    await l.g.sayAs({ wa: "5511987654321", user: bsuid() }, "stop");
    const again = { wa: "551187654321", user: bsuid() };
    await l.g.sayAs(again, "Hello");
    expect(await answer(l, again)).toBe("stopped");
  });

  it("somebody whose number Meta hides", async () => {
    const l = await openLine();
    const who = { wa: null, user: bsuid() };
    await l.g.sayAs(who, "stop");
    expect(await answer(l, who)).toBe("stopped");
    expect(await list(l)).toMatchObject([{ key: who.user, ends: who.user.slice(-4), stopped: true }]);
  });

  it("somebody who hides the number only now is on the list by the number they showed before", async () => {
    const { l, who } = await talking();
    await l.g.sayAs({ ...who, wa: null }, "stop");
    expect(await answer(l, who)).toBe("stopped");
    expect(await list(l)).toMatchObject([{ key: await numberKey(who.wa!), ends: who.wa!.slice(-4) }]);
  });

  it("a stop word that names no user id counts for the number", async () => {
    const { l, who } = await talking();
    await l.g.webhook(numberOnly(textAs(who, "stop", { wamid: `wamid.IN${uniq()}`, ts: l.g.clock.now })));
    expect(await answer(l, who)).toBe("stopped");
  });

  it("a stop set for a number holds under the id they write with, also when the number is hidden after", async () => {
    const l = await openLine();
    const who = person();
    await change(l, { to: who.wa, stop: true });
    await l.g.sayAs(who, "Hello");
    expect(await answer(l, who)).toBe("stopped");
    await forgetAll();
    later(l, 100 * DAY);
    await l.g.sayAs({ ...who, wa: null }, "Hello");
    expect(await answer(l, who)).toBe("stopped");
  });

  it("the same for a number that was seen while the door was shut", async () => {
    const l = await newLine();
    const who = person();
    await l.g.sayAs(who, "Hello");
    await change(l, { to: who.wa, stop: true });
    await door(l, "open");
    later(l);
    await l.g.sayAs({ ...who, wa: null }, "Hello");
    expect(await answer(l, who)).toBe("stopped");
  });

  it("a stop set under their new id holds, before and after Meta tells of the change", async () => {
    const { l, who } = await talking();
    const next = person();
    await change(l, { to: next.user, stop: true });
    await moved(l, who, next);
    later(l);
    await l.g.sayAs(next, "me again");
    expect(await answer(l, next)).toBe("stopped");
  });

  it("a stop set under the id from before a change holds under the new one, the number hidden and all else forgotten", async () => {
    const { l, who } = await talking();
    const next = { wa: null, user: bsuid() };
    await moved(l, who, next);
    await db.prepare("DELETE FROM links").run(); // the cron drops them after 8 days
    await change(l, { to: who.user, stop: true });
    await forgetAll();
    later(l, 100 * DAY);
    await l.g.sayAs(next, "me again");
    expect(await answer(l, next)).toBe("stopped");
  });

  it("somebody new with a number that was allowed again is answered", async () => {
    const l = await openLine();
    const who = person();
    await change(l, { to: who.wa, stop: true });
    later(l);
    await change(l, { to: who.wa, stop: false, since: l.g.clock.now });
    await l.g.sayAs(who, "Hello");
    expect(await answer(l, who)).toBe("sent");
  });

  describe.each(["the door open", "somebody nobody knew, the door shut", "forgotten since the stop"])("a new number (%s)", (how) => {
    /** A person who said stop and then changed the number; `next` is who they are now. */
    async function changed(next: Person, old: "number and id" | "id alone" = "number and id") {
      const l = how === "somebody nobody knew, the door shut" ? await newLine() : await openLine();
      const who = person();
      await l.g.sayAs(who, "stop");
      if (how === "forgotten since the stop") await forgetAll();
      later(l, HOUR);
      await moved(l, old === "id alone" ? { ...who, wa: null } : who, next);
      later(l);
      await door(l, "open");
      later(l);
      return { l, who };
    }

    it.each(["told by Meta", "hidden", "told by Meta, the old one hidden"])("the stop goes along, the new number %s", async (shown) => {
      const next = shown === "hidden" ? { wa: null, user: bsuid() } : person();
      const { l } = await changed(next, shown === "told by Meta, the old one hidden" ? "id alone" : "number and id");
      await l.g.sayAs(next, "Hello, it is me");
      expect(await answer(l, next)).toBe("stopped");
      await forgetAll();
      later(l, 100 * DAY);
      await l.g.sayAs(next, "Hello, it is me");
      expect(await answer(l, next)).toBe("stopped");
    });

    it("the owner's word for that person does not free the old number's next holder, who said stop too", async () => {
      const next = person();
      const { l, who } = await changed(next);
      const holder = { wa: who.wa, user: bsuid() };
      await l.g.sayAs(next, "Hello, it is me");
      await l.g.sayAs(holder, "stop");
      expect([await answer(l, next), await answer(l, holder)]).toEqual(["stopped", "stopped"]);
      later(l, 60);
      expect((await change(l, { to: next.user, stop: false, since: l.g.clock.now })).body.stopped).toBe(false);
      expect([await answer(l, next), await answer(l, holder)]).toEqual(["sent", "stopped"]);
    });
  });

  it("a stop that only the old number is known by goes along at a change of number", async () => {
    const l = await openLine();
    const [who, next] = [person(), person()];
    await change(l, { key: await numberKey(who.wa!), ends: who.wa!.slice(-4), stop: true, since: T0 });
    await moved(l, who, next);
    later(l);
    await l.g.sayAs(next, "Hello, it is me");
    expect(await answer(l, next)).toBe("stopped");
  });

  it("but not the stop of the old number's next holder, when the notice comes late", async () => {
    const { l, who } = await talking();
    const [next, holder] = [person(), { wa: who.wa, user: bsuid() }];
    const changed = l.g.clock.now;
    later(l);
    await l.g.sayAs(holder, "stop");
    await moved(l, who, next, changed);
    later(l);
    await l.g.sayAs(next, "Hello, it is me");
    expect([await answer(l, next), await answer(l, holder)]).toEqual(["sent", "stopped"]);
  });

  it.each(["free", "somebody else's by now"])("Meta's notice names no id from before, the old number %s", async (old) => {
    const { l, who } = await talking();
    const next = person();
    await l.g.sayAs(who, "stop");
    later(l);
    const notice = changeAs("user_changed_number", { from: who.wa, previousUser: who.user, newUser: next.user, newWa: next.wa }, { wamid: `wamid.IN${uniq()}`, ts: l.g.clock.now });
    delete notice.entry[0].changes[0].value.messages[0].system.previous_user_id;
    later(l);
    if (old !== "free") await l.g.sayAs({ wa: who.wa, user: bsuid() }, "This number is mine now");
    await l.g.webhook(notice);
    await l.g.sayAs(next, "Hello, it is me");
    expect(await answer(l, next)).toBe(old === "free" ? "stopped" : "sent");
  });

  it("a stop of the box's own list holds for somebody whose number only the office's line showed", async () => {
    const l = await openLine();
    const who = person();
    await change(l, { key: await numberKey(who.wa!), ends: who.wa!.slice(-4), stop: true, since: T0 });
    const p = JSON.parse(JSON.stringify(echoFixture)) as any;
    const value = p.entry[0].changes[0].value;
    value.metadata.phone_number_id = PNID;
    Object.assign(value.message_echoes[0], { id: `wamid.APP${uniq()}`, timestamp: String(l.g.clock.now), to: who.wa, to_user_id: who.user });
    await l.g.webhook(p);
    later(l);
    await l.g.sayAs({ ...who, wa: null }, "Hello");
    await l.g.call("POST", "/v1/chats", { token: l.box.token, body: { to: who.user, whose: "assistant" } });
    expect(await answer(l, who)).toBe("stopped");
  });

  it("a number that Meta shows only after the stop is the one the list has them by", async () => {
    const l = await openLine();
    const who = person();
    await l.g.sayAs({ ...who, wa: null }, "stop");
    const since = l.g.clock.now;
    later(l);
    await l.g.sayAs(who, "Hello?");
    expect(await list(l)).toEqual([{ key: await numberKey(who.wa!), ends: who.wa!.slice(-4), stopped: true, since, off: 0, by: "person" }]);
    const again = { wa: who.wa, user: bsuid() };
    await l.g.sayAs(again, "Hello from my new phone");
    expect(await answer(l, again)).toBe("stopped");
  });

  it.each(["told by Meta", "shown with a line of theirs"])("a number that somebody else had, who was allowed again, does not free them (%s)", async (how) => {
    const { l, who } = await talking();
    const next = person();
    await l.g.sayAs(how === "told by Meta" ? who : { ...next, wa: null }, "stop");
    await change(l, { to: next.wa, stop: true, since: T0 });
    later(l, 60);
    await change(l, { to: next.wa, stop: false, since: l.g.clock.now });
    later(l);
    if (how === "told by Meta") await moved(l, who, next);
    await l.g.sayAs(next, "Hello, it is me");
    expect(await answer(l, next)).toBe("stopped");
    expect(await list(l)).toContainEqual(expect.objectContaining({ key: await numberKey(next.wa!), stopped: true }));
  });

  it.each(["Meta brings the notice again", "the box says the old number's stop again"])("who was allowed after a change of number stays so when %s", async (again) => {
    const { l, who } = await talking();
    const next = again === "Meta brings the notice again" ? person() : { wa: null, user: bsuid() };
    await l.g.sayAs(who, "stop");
    const [old] = await list(l);
    later(l);
    const changed = l.g.clock.now;
    await moved(l, next.wa ? who : { ...who, wa: null }, next, changed);
    later(l, 60);
    await change(l, { to: next.user, stop: false, since: l.g.clock.now });
    await l.g.sayAs(next, "Hello, it is me");
    if (next.wa) await moved(l, who, next, changed);
    else await change(l, { key: old.key, ends: old.ends, stop: true, since: old.since });
    expect(await answer(l, next)).toBe("sent");
  });

  it("a notice that comes again takes along nothing that was said under the old number since the change", async () => {
    const { l, who } = await talking();
    const [next, holder] = [person(), { wa: who.wa, user: bsuid() }];
    const changed = l.g.clock.now;
    await moved(l, who, next, changed);
    later(l);
    await l.g.sayAs(holder, "stop");
    later(l);
    await moved(l, holder, person());
    await moved(l, who, next, changed);
    await l.g.sayAs(next, "Hello, it is me");
    expect(await answer(l, next)).toBe("sent");
  });

  it("nor does it undo an allow from after the change", async () => {
    const { l, who } = await talking();
    const next = person();
    await l.g.sayAs(who, "stop");
    later(l);
    const changed = l.g.clock.now;
    await moved(l, who, next, changed);
    later(l);
    await l.g.sayAs(next, "stop");
    later(l);
    await change(l, { to: next.user, stop: false, since: l.g.clock.now });
    await moved(l, who, next, changed);
    expect(await answer(l, next)).toBe("sent");
  });

  it("the stop goes along when their first line under the new id came before Meta's notice", async () => {
    const { l, who } = await talking();
    const next = person();
    await l.g.sayAs(who, "stop");
    later(l);
    await l.g.sayAs(next, "Hello, it is me");
    await moved(l, who, next);
    expect(await answer(l, next)).toBe("stopped");
  });

  it("somebody who never said stop changes the number: nothing is written", async () => {
    const { l, who } = await talking();
    const next = person();
    await moved(l, who, next);
    later(l);
    await l.g.sayAs(next, "Hello, it is me");
    expect(await kept()).toEqual([]);
    expect(await answer(l, next)).toBe("sent");
  });
});

describe("the newest word wins", () => {
  // Seconds after the door's opening: a stop word as Meta stamped it, and the minute of the owner's "allow".
  it.each([
    ["stop, then allowed", [["stop", 100], ["allow", 120]], "sent"],
    ["allowed, and Meta brings an older stop only now", [["stop", 90], ["allow", 120], ["stop", 100]], "sent"],
    ["allowed, then a new stop", [["stop", 100], ["allow", 120], ["stop", 130]], "stopped"],
    ["a stop in the second of the owner's word", [["stop", 100], ["allow", 120], ["stop", 120]], "stopped"],
    ["an allow from before the stop", [["stop", 100], ["allow", 90]], "stopped"],
    ["an older allow after a newer one", [["stop", 100], ["allow", 120], ["allow", 90]], "sent"],
  ] as Array<[string, Array<[string, number]>, string]>)("%s", async (_name, said, then) => {
    const { l, who } = await talking();
    later(l, 500);
    for (const [word, second] of said) {
      if (word === "stop") await l.g.sayAs(who, "stop", { ts: T0 + second });
      else expect((await change(l, { to: who.user, stop: false, since: T0 + second })).status).toBe(200);
    }
    expect(await answer(l, who)).toBe(then);
    expect((await list(l)).map((s: any) => s.stopped)).toEqual([then === "stopped"]);
  });

  it("a stamp from the future counts as now", async () => {
    const { l, who } = await talking();
    await l.g.sayAs(who, "stop", { ts: l.g.clock.now + DAY });
    expect(await list(l)).toMatchObject([{ since: l.g.clock.now }]);
  });
});

describe("the list for the box", () => {
  it("one row a person, the oldest first, with who said it and since when; an allowed one stays with its minute", async () => {
    const l = await openLine();
    const [a, b, c] = [person(), person(), person()];
    await l.g.sayAs(a, "stop");
    later(l);
    await change(l, { to: b.wa, stop: true });
    later(l);
    await l.g.sayAs(c, "sair");
    await change(l, { to: b.wa, stop: false, since: T0 + 62 });
    const row = async (p: Person) => ({ key: await numberKey(p.wa!), ends: p.wa!.slice(-4) });
    expect(await list(l)).toEqual([
      { ...(await row(a)), stopped: true, since: T0 + 60, off: 0, by: "person" },
      { ...(await row(b)), stopped: false, since: T0 + 61, off: T0 + 62, by: "box" },
      { ...(await row(c)), stopped: true, since: T0 + 62, off: 0, by: "person" },
    ]);
  });

  it("a stop of the box's own list, by its file's name, holds for who is talking now and for who has not written yet", async () => {
    const { l, who } = await talking();
    const next = person();
    for (const p of [who, next]) {
      expect(await change(l, { key: await numberKey(p.wa!), ends: p.wa!.slice(-4), stop: true, since: T0 - 10 * DAY })).toMatchObject({
        status: 200, body: { key: await numberKey(p.wa!), ends: p.wa!.slice(-4), stopped: true, since: T0 - 10 * DAY, off: 0, by: "box" } });
    }
    await l.g.sayAs(next, "Hello");
    expect([await answer(l, who), await answer(l, next)]).toEqual(["stopped", "stopped"]);
    expect(await list(l)).toHaveLength(2);
  });

  it.each(["the file's name", "their user id"])("the owner's allow by %s frees them under every name, also when all else is forgotten", async (by) => {
    const { l, who } = await talking();
    await l.g.sayAs(who, "stop");
    await forgetAll();
    later(l, 100 * DAY);
    const key = await numberKey(who.wa!);
    expect((await change(l, { ...(by === "their user id" ? { to: who.user } : { key }), stop: false, since: l.g.clock.now })).body).toMatchObject({ key, stopped: false, off: l.g.clock.now });
    expect(await list(l)).toMatchObject([{ key, stopped: false }]);
    await l.g.sayAs({ ...who, wa: null }, "Hello");
    expect(await answer(l, who)).toBe("sent");
  });

  it.each(["user id", "number", "number with a plus", "id from before a change of number"])("a person is named by %s", async (by) => {
    const { l, who } = await talking();
    let now = who;
    if (by === "id from before a change of number") {
      now = person();
      await moved(l, who, now);
      await db.prepare("DELETE FROM links").run(); // the cron drops them after 8 days
      later(l);
      await l.g.sayAs(now, "It is me");
    }
    const to = by === "number" ? who.wa : by === "number with a plus" ? `+${who.wa}` : who.user;
    later(l, 60);
    expect((await change(l, { to, stop: true })).body).toEqual({ key: await numberKey(now.wa!), ends: now.wa!.slice(-4), stopped: true, since: l.g.clock.now, off: 0, by: "box" });
    expect(await answer(l, now)).toBe("stopped");
    expect((await change(l, { to, stop: false, since: l.g.clock.now })).body.stopped).toBe(true); // the same second
    later(l);
    expect((await change(l, { to, stop: false, since: l.g.clock.now })).body.stopped).toBe(false);
    expect(await answer(l, now)).toBe("sent");
  });

  it("the same word again changes nothing, and does not take a person's own word for the box's", async () => {
    const { l, who } = await talking();
    await l.g.sayAs(who, "stop");
    const before = await list(l);
    later(l, 60);
    for (const since of [before[0].since, before[0].since - DAY]) {
      expect((await change(l, { key: before[0].key, ends: before[0].ends, stop: true, since })).body).toEqual(before[0]);
    }
    expect(await list(l)).toEqual(before);
  });

  it.each([["the box", "the person"], ["the person", "the box"]])("in the same second the person's own word is named, %s before %s", async (first) => {
    const { l, who } = await talking();
    const words = [() => change(l, { to: who.user, stop: true }), () => l.g.sayAs(who, "stop")];
    for (const say of first === "the box" ? words : words.reverse()) await say();
    expect(await list(l)).toMatchObject([{ since: l.g.clock.now, by: "person" }]);
  });

  it("an old stop said again does not undo the allow for somebody who has written since", async () => {
    const l = await openLine();
    const who = person();
    const stop = { key: await numberKey(who.wa!), ends: who.wa!.slice(-4), stop: true, since: T0 };
    await change(l, stop);
    await change(l, { key: stop.key, stop: false, since: T0 + 60 });
    await l.g.sayAs(who, "Hello");
    expect((await change(l, stop)).body).toMatchObject({ stopped: false, since: T0, off: T0 + 60 });
    expect(await answer(l, who)).toBe("sent");
  });

  it("a new stop of the box's own list holds under every id the list knows them by, all else forgotten and the number hidden", async () => {
    const { l, who } = await talking();
    await l.g.sayAs(who, "stop");
    later(l);
    await change(l, { to: who.user, stop: false, since: l.g.clock.now });
    await forgetAll();
    later(l, 100 * DAY);
    await change(l, { key: await numberKey(who.wa!), ends: who.wa!.slice(-4), stop: true });
    await l.g.sayAs({ ...who, wa: null }, "Hello");
    expect(await answer(l, who)).toBe("stopped");
  });

  it("an allow for somebody who never said stop is not on the list, and counts when an older stop comes after it", async () => {
    const { l, who } = await talking();
    const allowed = l.g.clock.now;
    expect(await change(l, { to: who.user, stop: false, since: allowed })).toMatchObject({ status: 200, body: { stopped: false, since: 0, off: allowed } });
    expect(await list(l)).toEqual([]);
    await l.g.sayAs(who, "stop", { ts: allowed - 1 });
    expect([await answer(l, who), await list(l)]).toMatchObject(["sent", [{ stopped: false, since: allowed - 1, off: allowed }]]);
    await l.g.sayAs(who, "stop", { ts: allowed });
    expect(await answer(l, who)).toBe("stopped");
  });

  const key = "0123456789abcdef0123456789abcdef";
  it.each([[{}], [{ stop: true }], [{ to: "5511000000000" }], [{ to: "5511000000000", stop: "yes" }], [{ to: "abc", stop: true }], [{ to: null, stop: true }],
    [{ to: "5511000000000", key, ends: "0000", stop: true }], [{ key: key.toUpperCase(), ends: "0000", stop: true }], [{ key: `${key}0`, ends: "0000", stop: true }], [{ key, stop: true }],
    [{ key, ends: "000", stop: true }], [{ key, ends: "A Client", stop: true }], [{ to: "5511000000000", stop: false }], [{ to: "5511000000000", stop: true, since: T0 + 999 }],
    [{ to: "5511000000000", stop: false, since: T0 + 999 }], [{ to: "5511000000000", stop: true, since: 0 }], [{ to: "5511000000000", stop: false, since: 0 }], [{ to: "5511000000000", stop: true, since: "now" }],
    [{ to: "5511000000000", stop: true, since: 1.5 }]])("refuses %j", async (body) => {
    const l = await openLine();
    expect(await change(l, body)).toMatchObject({ status: 400, body: { error: "bad_request" } });
    expect(await kept()).toEqual([]);
  });

  it("answers to the one box alone", async () => {
    const { l, who } = await talking();
    await l.g.sayAs(who, "stop");
    const other = { ...l, box: await l.g.enrollCity() };
    later(l);
    for (const r of [await l.g.call("GET", "/v1/stops", { token: other.box.token }), await change(other, { to: who.user, stop: false, since: l.g.clock.now })]) {
      expect([r.status, r.body.error]).toEqual([403, "other_box"]);
    }
    expect((await l.g.call("GET", "/v1/stops")).status).toBe(401);
    expect(await answer(l, who)).toBe("stopped");
  });
});
