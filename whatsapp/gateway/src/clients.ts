/**
 * The clients' mode (LINE_MODE = "clients"): the gateway of ONE customer's own number, where people
 * nobody invited write first and that customer's assistant answers. This file holds the mode's
 * rules; gateway.ts asks it, and in the Dynasty number's mode it is never built (README.md, "The
 * clients' mode").
 *
 * Every rule that holds back a send is one CASE, `verdict`. It is asked before a send, again inside
 * the statement that claims the send (so nothing that changes in between, and no second send at the
 * same moment, slips past it), and for each person GET /v1/window lists. A send goes out on 'go'
 * and on nothing else: a row that is not there, or a value that is missing, is no 'go'.
 */
import { counts, officeLines, type TypedLine } from "./echoes.js";
import { stopList, stopped } from "./stops.js";
import { movesWindow, WINDOW_MARGIN_SECONDS, WINDOW_SECONDS } from "./window.js";

const DAY = 86_400;

/** Why a send is refused, and what the box may print as it stands. */
const WORDS = {
  no_template: () => "No template goes out on this number: a person is answered only in the 24 hours after their own line. Nothing was sent.",
  not_bound: () => "Nobody by that name has written to this number while the door was open. Nothing was sent.",
  door_closed: () => "The door is closed: nobody is answered on this number until it is opened again. Nothing was sent.",
  no_line: () => "They have not written since the door was opened. Nothing was sent.",
  stopped: () => "They said stop, and that holds until your owner allows them again. Nothing was sent.",
  office_chat: () => "The office answered here; nothing sent. The chat is theirs until your owner gives it back.",
  window_closed: () => "Their last line is more than 24 hours old, and nobody is written to so late. Nothing was sent.",
  lines_spent: (n?: number) => `${n} of your lines stand after their last one: nothing more until they write again. Nothing was sent.`,
  day_spent: (n?: number) => `This number has sent its ${n} answers of the last 24 hours, your owner's figure. Nothing was sent.`,
};
export type Refusal = keyof typeof WORDS;
/** The rules on how much and how late. The others say that the assistant has no part in this chat now. */
const ABOUT_THE_SEND = new Set<string>(["window_closed", "lines_spent", "day_spent"]);

export type Whose = "office" | "assistant";

export interface DoorChange {
  state: "open" | "closed" | null;
  lines: number | null;
  /** undefined: not named. null: no limit. */
  day: number | null | undefined;
  /** As day. null: a chat of the office's never comes back by itself. */
  quietDays: number | null | undefined;
}

const whole = (v: unknown, min: number, max: number): v is number =>
  typeof v === "number" && Number.isSafeInteger(v) && v >= min && v <= max;

/** The body of POST /v1/door, or null when it names nothing, or anything that is not one of its values. */
export function doorChange(body: Record<string, unknown>): DoorChange | null {
  const names = Object.keys(body);
  if (!names.length || !names.every((n) => ["state", "lines", "day", "quiet_days"].includes(n))) return null;
  const { state, lines, day, quiet_days: quietDays } = body;
  if (state !== undefined && state !== "open" && state !== "closed") return null;
  if (lines !== undefined && !whole(lines, 1, 99)) return null;
  if (day !== undefined && day !== null && !whole(day, 0, 99_999)) return null;
  if (quietDays !== undefined && quietDays !== null && !whole(quietDays, 1, 365)) return null;
  return { state: state ?? null, lines: lines ?? null, day, quietDays };
}

/**
 * Whether a message is a line of the person's: something they wrote or sent. A reaction, an edit, a
 * deletion, a type Meta marks unsupported and one this code does not know are not. (A reaction moves
 * the Dynasty number's window by a judgment call; here it gives neither new hours nor new lines.)
 */
export const isLine = (type: string): boolean => movesWindow(type) && type !== "reaction";

/**
 * Meta's notice of a message it does not pass on (error 131060), on a number that is also in the
 * app: often a person's very first one. A STRANGER'S is taken as their line, with no text in it.
 * From somebody known it is no line: Meta sends it too when their device receives a message of the
 * business, so our own answer could bring it, and each would allow the next.
 */
export const isWithheld = (raw: Record<string, unknown>): boolean =>
  raw.type === "unsupported" && Array.isArray(raw.errors) && raw.errors.some((e: { code?: unknown } | null) => e?.code === 131060);

/** The door takes a line Meta stamped at `stamp`: it is open, and was opened before that second. */
const taken = (stamp: string) => `EXISTS (SELECT 1 FROM door WHERE state = 'open' AND ${stamp} > opened_at)`;

/**
 * A number's other spelling: a Brazilian mobile number with or without the ninth digit. WhatsApp
 * still names many of them without it, and an owner reads them with it. Only what follows with 6 to
 * 9 existed before the ninth digit did; a landline has no other spelling, nor has any other number.
 */
export const twin = (n: string) =>
  `(CASE WHEN substr(${n}, 1, 2) <> '55' THEN ${n}
         WHEN length(${n}) = 13 AND substr(${n}, 5, 1) = '9' AND substr(${n}, 6, 1) >= '6' THEN substr(${n}, 1, 4) || substr(${n}, 6)
         WHEN length(${n}) = 12 AND substr(${n}, 5, 1) >= '6' THEN substr(${n}, 1, 4) || '9' || substr(${n}, 5)
         ELSE ${n} END)`;
/** The numbers Meta pairs with a user id now, in both spellings. */
const numbersOf = (user: string) =>
  `(SELECT k.number FROM marks k WHERE k.user_id = ${user} UNION ALL SELECT ${twin("k.number")} FROM marks k WHERE k.user_id = ${user})`;
/** The pair `k` names somebody by the id they have now. (A line from before a change of id can bring the old pair after it.) */
const today = (k: string) =>
  `(EXISTS (SELECT 1 FROM phones q WHERE q.user_id = ${k}.user_id) OR (${k}.user_id IS NOT NULL AND NOT EXISTS (SELECT 1 FROM links l WHERE l.old_id = ${k}.user_id)))`;
/** A mark `c` is on the chat of the binding `row`, under any id it goes by now. */
const markOf = (row: string) => `(c.id IN (${row}.conversation_id, ${row}.user_id) OR c.id IN ${numbersOf(`${row}.user_id`)})`;
/** The mark that stands is the newest; at the same second the office's (or the owner's keep, which is one). */
const NEWEST_MARK = "ORDER BY c.since DESC, c.whose IN ('assistant', 'quiet') LIMIT 1";
/** Behind an INSERT INTO chats: each kind has its own newest hour, so an older mark never undoes a newer one, whatever order they come in. */
const UNLESS_NEWER = "ON CONFLICT (id, whose, wamid) DO UPDATE SET since = MAX(chats.since, excluded.since)";
/** The owner keeps the chat from the assistant by name: no word of the owner's gave it back since. */
const kept = (row: string) => `COALESCE((SELECT c.whose = 'kept' FROM chats c WHERE ${markOf(row)} AND c.whose IN ('kept', 'assistant') ${NEWEST_MARK}), 0)`;
/** The marks `c` that have a say in whose the chat of `row` is. The quiet days have none in a chat the owner keeps. */
const say = (row: string, now: string) => `${markOf(row)} AND ${counts(row, now)} AND (c.whose <> 'quiet' OR NOT ${kept(row)})`;
const SIDE = "IIF(c.whose IN ('assistant', 'quiet'), 'assistant', 'office')";
const whose = (row: string, now: string) => `(SELECT ${SIDE} FROM chats c WHERE ${say(row, now)} ${NEWEST_MARK})`;

/** What a send to the binding `who` would get at `now`: 'go', the code of its refusal, or NULL for no such binding. */
const verdict = (who: string, now: string) =>
  `(SELECT CASE
      WHEN d.state <> 'open' THEN 'door_closed'
      WHEN NOT COALESCE(p.last_inbound_at > d.opened_at, 0) THEN 'no_line'
      WHEN ${stopped("p")} THEN 'stopped'
      WHEN ${whose("p", now)} = 'office' THEN 'office_chat'
      WHEN ${now} >= p.last_inbound_at + ${WINDOW_SECONDS - WINDOW_MARGIN_SECONDS} THEN 'window_closed'
      WHEN (SELECT COUNT(*) FROM sends s WHERE s.conversation_id = p.conversation_id AND s.created_at >= p.last_inbound_at) >= d.lines THEN 'lines_spent'
      WHEN (SELECT COUNT(*) FROM sends s WHERE s.created_at > ${now} - ${DAY}) >= d.day THEN 'day_spent'
      ELSE 'go' END
    FROM door d JOIN phones p ON p.conversation_id = ${who})`;

/**
 * gateway.ts's own SQL on who a user id is: the binding it answers to, the last id its changes of
 * number lead to, and whether it is a stranger's at a stamp.
 */
export interface Identity {
  holder(id: string): string;
  newestId(id: string): string;
  stranger(id: string, stamp: string): string;
}

export function clientsMode(db: D1Database, { holder, newestId, stranger }: Identity) {
  /** The answer to a refused send: the code, and beside it the words and the figure they name. */
  function refusal(code: Refusal, more: { figure?: number; [k: string]: unknown } = {}) {
    return { code, extra: { words: WORDS[code](more.figure), ...more } };
  }

  /**
   * What a mark on `id` is kept under: the conversation_id of the person that id names (a user id, a
   * number, or that id itself); for somebody not known yet, the newest of their user ids, or the
   * number in its long spelling. A number is theirs whom Meta pairs with it today, and nobody's once
   * Meta has replaced that id: the next to write from it can be somebody else.
   */
  const chatId = (id: string) =>
    `COALESCE(${holder(id)}, (SELECT COALESCE(${holder("k.user_id")}, k.user_id) FROM marks k
         WHERE k.number IN (${id}, ${twin(id)}) AND ${today("k")} ORDER BY k.number = ${id} DESC LIMIT 1),
       ${newestId(`IIF(length(${id}) = 12, ${twin(id)}, ${id})`)}, ${id})`;
  /** The people behind `ids`, a SELECT of such ids as `id`: the conversation_id and the user id their marks go by. */
  const people = (ids: string) =>
    `(SELECT n.id AS conversation_id, COALESCE((SELECT q.user_id FROM phones q WHERE q.conversation_id = n.id), n.id) AS user_id FROM (${ids}) n)`;
  const person = (id: string) => people(`SELECT ${chatId(id)} AS id`);

  /**
   * One mark from `since` on, or ("client") the hour of the client's own line. `line` is the typed
   * line a mark comes from, if any: one this gateway sent itself makes none.
   */
  const markChat = (id: string, to: Whose | "kept" | "client", since: number, line: TypedLine = { wamid: "", heard: 0 }) =>
    db
      .prepare(
        `INSERT INTO chats (id, whose, since, wamid, heard) SELECT ${chatId("?1")}, ?2, ?3, ?4, ?5
         WHERE NOT EXISTS (SELECT 1 FROM sends WHERE wamid = ?4) ${UNLESS_NEWER}`,
      )
      .bind(id, to, since, line.wamid, line.heard);

  /**
   * The rows of the ids `from` (a SELECT) go to the id that the chat of `to` is kept under, each kind
   * by itself; a row that lies there already is not written again. A chat of another binding keeps its
   * own beside them: a send can still name it.
   */
  const gather = (from: string, to: string, ...ids: Array<string | number | null>) => [
    db
      .prepare(
        `INSERT INTO chats (id, whose, since, wamid, heard) SELECT ${chatId(to)}, c.whose, c.since, c.wamid, c.heard
         FROM chats c WHERE c.id IN (${from}) AND c.id <> ${chatId(to)} ${UNLESS_NEWER}`,
      )
      .bind(...ids),
    db
      .prepare(`DELETE FROM chats WHERE id IN (${from}) AND id <> ${chatId(to)} AND id NOT IN (SELECT conversation_id FROM phones)`)
      .bind(...ids),
  ];
  /**
   * With each message of a person, each line typed to them and each word of the owner's on them: what
   * is known of their chat goes under one id. A mark made under their number or user id before they
   * were known would be lost with that id otherwise, and a keep could not be ended by another.
   */
  const bringMarks = (id: string) => gather(`SELECT c.id FROM ${person("?1")} p JOIN chats c ON c.id = ?1 OR ${markOf("p")}`, "?1", id);
  const office = officeLines(db, { markChat, bringMarks, markOf, person, whose, kept });

  return {
    stops: stopList(db, holder),
    refusal,
    ...office,
    /** Put behind a statement on a message of Meta's stamp `stamp`: only what the door takes. */
    onlyTaken: (stamp: string) => ` AND ${taken(stamp)}`,
    /**
     * The claim of a send, in place of its VALUES and of the same six (?4 the time, ?5 the binding),
     * made only while the verdict is 'go'. It is dated by the person's last line when that came in
     * after the time was read: the send stands after that line, and counts so.
     */
    claim: `SELECT ?1, ?2, NULL, 'claimed', ?3, MAX(?4, COALESCE((SELECT p.last_inbound_at FROM phones p WHERE p.conversation_id = ?5), 0)), ?5, ?6
         WHERE ${verdict("?5", "?4")} = 'go'`,

    /**
     * A stranger's line, as the door stands inside the webhook's own transaction: taken, it makes
     * them known to the one box; not taken, it is counted and nothing of it is kept. The binding
     * answers from the opening on and not from this line (bound_stamp), because Meta may bring a
     * person's second line before their first. It keeps no name: the name goes with the delivery.
     */
    takeIn: (user: string, wamid: string, stamp: number, at: number, now: number) =>
      db
        .prepare(
          `INSERT INTO phones (conversation_id, user_id, city_id, bound_at, bound_wamid, last_inbound_at, bound_stamp)
           SELECT ?1, ?1, d.city_id, ?2, ?3, ?4, d.opened_at FROM door d
           WHERE d.city_id IS NOT NULL AND ${taken("?5")} AND ${stranger("?1", "?5")}
           ON CONFLICT DO NOTHING`,
        )
        .bind(user, now, wamid, at, stamp),
    /** A line the door did not take. A second copy of one it took before is not counted. */
    countDropped: (wamid: string, stamp: number) =>
      db
        .prepare(`UPDATE door SET dropped = dropped + 1 WHERE NOT ${taken("?2")} AND NOT EXISTS (SELECT 1 FROM deliveries WHERE wamid = ?1)`)
        .bind(wamid, stamp),

    /**
     * The box's word on whose chat it is from `since` on. `id` is a user id, a conversation_id or a
     * number, also of somebody who has not written yet; a known person's mark is kept under the
     * conversation_id, which no change of number touches.
     */
    markedByBox: (id: string, to: Whose | "kept", since: number) => [...bringMarks(id), markChat(id, to, since), office.endedKeeps()],
    bringMarks,
    /**
     * With Meta's notice of `stamp` that the user id `was` is `now`, before the old number stops
     * naming them: what stands under the old ids goes to the new one, known or not, also where the
     * notice links nothing because a first line under the new id came before it. A notice may leave
     * out `was`: then it is the id Meta paired the old number with up to that second. The old number
     * itself counts unless Meta pairs it with somebody else. From then on no number names the old id,
     * and the old number nobody, in either spelling: who writes from it next can be somebody else.
     */
    moveMarks(was: string | null, now: string, number: string | null, stamp: number) {
      const old = `COALESCE(?1, (SELECT f.user_id FROM marks f WHERE f.number IN (?3, ${twin("?3")}) AND f.stamp <= ?4 ORDER BY f.number = ?3 DESC LIMIT 1))`;
      const moved = gather(
        `SELECT ${old} UNION ALL SELECT ${holder(old)} UNION ALL SELECT * FROM ${numbersOf(old)}
         UNION ALL SELECT n.id FROM (SELECT ?3 AS id UNION ALL SELECT ${twin("?3")}) n
           WHERE NOT EXISTS (SELECT 1 FROM marks k WHERE k.number = ?3 AND k.user_id IS NOT NULL AND k.user_id IS NOT ${old})`,
        "?2",
        was,
        now,
        number,
        stamp,
      );
      const left = `UPDATE marks SET user_id = NULL, stamp = ?4 WHERE (number = ${twin("?3")} OR (user_id = ${old} AND user_id <> ?2)) AND stamp <= ?4`;
      return [...moved, db.prepare(left).bind(was, now, number, stamp)];
    },

    /** Every chat that is the office's now, the oldest mark first; `ends` is the number's last four digits, or Meta's id's when it shows no number. */
    async officeChats(now: number) {
      const { results } = await db
        .prepare(
          `SELECT t.conversation_id AS "to", ${kept("t")} AS kept,
             substr(COALESCE((SELECT k.number FROM marks k WHERE k.user_id = t.user_id ORDER BY k.stamp DESC, k.number LIMIT 1), t.conversation_id), -4) AS ends,
             (SELECT c.since FROM chats c WHERE ${say("t", "?1")} ${NEWEST_MARK}) AS since
           FROM ${people(`SELECT DISTINCT ${chatId("c.id")} AS id FROM chats c WHERE c.whose IN ('office', 'kept')`)} t
           WHERE ${whose("t", "?1")} = 'office' ORDER BY since, t.conversation_id`,
        )
        .bind(now)
        .all<{ to: string; ends: string; kept: number; since: number }>();
      return results.map((c) => ({ to: c.to, ends: c.ends, kept: c.kept === 1, since: c.since }));
    },

    /** The mark that stands on the chat `id` names, and whether the owner keeps it; null when there is none. */
    async chatOf(id: string, now: number) {
      const row = await db
        .prepare(
          `SELECT ${SIDE} AS whose, c.since, ${kept("p")} AS kept FROM ${person("?1")} p JOIN chats c ON ${say("p", "?2")} ${NEWEST_MARK}`,
        )
        .bind(id, now)
        .first<{ whose: Whose; since: number; kept: number }>();
      return row && { whose: row.whose, since: row.since, ...(row.kept ? { kept: true } : {}) };
    },

    /** Why a send to the binding `who` is refused now; null when it may go. */
    async refused(who: string, now: number): Promise<ReturnType<typeof refusal> | null> {
      const row = await db
        .prepare(`SELECT ${verdict("?1", "?2")} AS verdict, state, lines, day FROM door`)
        .bind(who, now)
        .first<{ verdict: Refusal | "go" | null; state: string; lines: number; day: number | null }>();
      const code = row?.verdict ?? "not_bound";
      if (code === "go") return null;
      if (code === "door_closed") return refusal(code, { state: row?.state });
      if (code === "lines_spent") return refusal(code, { figure: row?.lines });
      if (code === "day_spent") {
        // A place is free when the oldest of the figure's newest sends is a day old; with a figure of 0, never.
        const day = row?.day ?? 0;
        const oldest = day && (await db.prepare("SELECT created_at FROM sends ORDER BY created_at DESC LIMIT 1 OFFSET ?1").bind(day - 1).first<number>("created_at"));
        return refusal(code, { figure: day, free_at: oldest ? oldest + DAY : null });
      }
      return refusal(code);
    },
    /** A refusal that says the assistant has no part in this chat now, not only that no line may go. */
    outOfTheChat: (code: Refusal) => !ABOUT_THE_SEND.has(code),

    /** The people whose last line is less than 24 hours old: nobody else can be answered. */
    async windows(cityId: string, now: number) {
      const { results } = await db
        .prepare(
          `SELECT w.conversation_id, w.user_id, w.last_inbound_at, COALESCE(${whose("w", "?2")}, 'assistant') AS whose, ${office.officeSeen("w", "?2")}, ${verdict("w.conversation_id", "?2")} AS verdict
           FROM phones w WHERE w.city_id = ?1 AND w.last_inbound_at > ?2 - ${DAY} ORDER BY w.last_inbound_at, w.conversation_id`,
        )
        .bind(cityId, now)
        .all<{ conversation_id: string; user_id: string | null; last_inbound_at: number; whose: Whose; office_lines: number; office_last: number | null; verdict: string | null }>();
      return results.map(({ verdict: v, ...r }) => ({ ...r, refused: v === "go" ? null : v }));
    },

    /** The one box of this gateway: the first that opened the door. null before that. */
    box: async () => (await db.prepare("SELECT city_id FROM door").first<{ city_id: string | null }>())?.city_id ?? null,

    async door(now: number) {
      const row = await db
        .prepare(
          `SELECT state, opened_at, changed_at, why, dropped, lines, day, quiet_days,
             (SELECT COUNT(*) FROM sends WHERE created_at > ?1 - ${DAY}) AS answers_last_day FROM door`,
        )
        .bind(now)
        .first<Record<string, unknown>>();
      const { lines, day, quiet_days, ...rest } = row ?? {};
      return { ...rest, figures: { lines, day, quiet_days } };
    },
    /**
     * One change of the door by its box. Opening an open door, or closing a closed one, changes
     * nothing; a held door stays held and is not opened (false). Another box's changes nothing (false).
     * A door held for want of an answer (health.ts) opens by itself, so the owner's close counts there.
     */
    async setDoor(cityId: string, c: DoorChange, now: number): Promise<boolean> {
      const turns = "(?1 <> state AND (state <> 'held' OR (why = 'no_answer' AND ?1 = 'closed')))";
      const r = await db
        .prepare(
          `UPDATE door SET
             state = CASE WHEN ${turns} THEN ?1 ELSE state END,
             opened_at = CASE WHEN ${turns} AND ?1 = 'open' THEN ?2 ELSE opened_at END,
             changed_at = CASE WHEN ${turns} THEN ?2 ELSE changed_at END,
             why = CASE WHEN ${turns} THEN 'owner' ELSE why END,
             dropped = CASE WHEN ${turns} AND ?1 = 'closed' THEN 0 ELSE dropped END,
             city_id = CASE WHEN ?1 = 'open' THEN ?3 ELSE city_id END,
             lines = COALESCE(?4, lines),
             day = CASE WHEN ?5 THEN ?6 ELSE day END,
             quiet_days = CASE WHEN ?7 THEN ?8 ELSE quiet_days END
           WHERE COALESCE(city_id, ?3) = ?3 AND NOT (?1 IS 'open' AND state = 'held')`,
        )
        .bind(c.state, now, cityId, c.lines, c.day === undefined ? 0 : 1, c.day ?? null, c.quietDays === undefined ? 0 : 1, c.quietDays ?? null)
        .run();
      return r.meta.changes === 1;
    },
  };
}
