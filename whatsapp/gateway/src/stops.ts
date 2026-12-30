/**
 * Who said stop, on a customer's own number (LINE_MODE = "clients"): the words, and the list. A
 * person on it is not answered again until the owner allows them (README.md, "Who said stop").
 *
 * The list is one with the box's own, which its other WhatsApp program (door.py, in a repository of
 * its own) keeps: a file for each number, named by a hash. The same hash is the key here, so the box
 * can hold the two together without a number. Meta may leave a number out, so a person has one row
 * for each name they go by: the number's hash and Meta's user ids. All of them name one row, `person`.
 *
 * A row says when the person said stop (`since`; 0: never) and when the owner last allowed them
 * (`off`). Both only grow, so the words may arrive in any order; the stop holds while since >= off.
 */
import words from "../../stop-words.json";
import { BSUID, sha256Hex, type InboundMessage } from "./meta.js";

type Obj = Record<string, unknown>;
const isObj = (v: unknown): v is Obj => typeof v === "object" && v !== null && !Array.isArray(v);

// ---- The words, read as door.py's says_stop reads them. Both sides run the lines in stop-words.json.

const STOPS = new RegExp(`^(?:${words.patterns.join("|")})$`);
/** These mean something else too, "please" beside them or not: a stop as the whole message, but as its last line only below a line that is a stop itself, and never as a question. */
const ALONE = new Set(words.alone);
const POLITE = /^(?:(?:please|pls|por favor) )+|(?: (?:please|pls|por favor))+$/g;
/** Signs that show nothing. */
const UNSEEN = /[\u00ad\u200b-\u200f\u202a-\u202e\u2060-\u2069\ufeff]/g;

/** Small letters without accents, punctuation and symbols, one space between two words. */
const plain = (s: string): string =>
  (s.replace(UNSEEN, "").replace(/['\u2019]/g, "").normalize("NFKD").replace(/\p{Mn}/gu, "").toLowerCase().match(/[\p{L}\p{N}]+/gu) ?? []).join(" ");

/** What the person wrote or tapped in one of Meta's messages: a text, the words under a file, a button's; of an edit, the new ones. */
function wordsOf(message: Obj): string[] {
  const m = message.type === "edit" && isObj(message.edit) ? message.edit.message : message;
  const part = isObj(m) && typeof m.type === "string" ? m[m.type] : null;
  if (!isObj(part)) return [];
  const tapped = part.button_reply ?? part.list_reply;
  return [part.body, part.caption, part.text, isObj(tapped) ? tapped.title : null].filter((v) => typeof v === "string");
}

/** Whether a message of Meta's is only a stop word, as a whole or in its last line. */
export function saysStop(message: Obj): boolean {
  return wordsOf(message).some((said) => {
    const lines = said.split("\n").filter((line) => plain(line) !== "");
    const isStop = (line: string) => STOPS.test(plain(line).replace(POLITE, ""));
    const last = lines.pop() ?? "";
    return isStop(said) || (isStop(last) && (!ALONE.has(plain(last).replace(POLITE, "")) || (!last.normalize("NFKD").includes("?") && lines.some(isStop))));
  });
}

// ---- The list

/** The name of a number's file in the box's stop folder. A Brazilian mobile counts without its ninth digit (wa.py's account_key). */
export async function numberKey(number: string): Promise<string> {
  const account = number.replace(/^(55\d{2})9([6-9]\d{7})$/, "$1$2");
  return (await sha256Hex(`wwk-stopped:${account}`)).slice(0, 32);
}

/** A person: the key of their number and Meta's user id, as far as they are known, and the four signs the owner knows them by. */
interface Named {
  key: string | null;
  user: string | null;
  ends: string | null;
}
interface Row {
  key: string;
  ends: string;
  since: number;
  off: number;
  said_by: "person" | "box";
}
export interface StopChange {
  who: { to: string } | { key: string; ends: string | null };
  stop: boolean;
  since: number;
}

const shown = ({ said_by, since, off, ...r }: Row) => ({ ...r, stopped: since >= off, since, off, by: said_by });

/** The body of POST /v1/stops with its `to` already read, or null when it is no change of one person. */
export function stopChange(body: Obj, to: string | null, now: number): StopChange | null {
  const { key, ends, stop, since = stop === true ? now : null } = body;
  if (typeof stop !== "boolean" || typeof since !== "number" || !Number.isSafeInteger(since) || since < 1 || since > now) return null;
  if (to !== null) return key === undefined ? { who: { to }, stop, since } : null;
  if (typeof key !== "string" || !/^[0-9a-f]{32}$/.test(key)) return null;
  if (ends === undefined) return stop ? null : { who: { key, ends: null }, stop, since };
  return typeof ends === "string" && /^\d{4}$/.test(ends) ? { who: { key, ends }, stop, since } : null;
}

/** For the verdict on a send: the person of the binding `row` said stop, under any name they go by. */
export const stopped = (row: string) =>
  `EXISTS (SELECT 1 FROM stops s WHERE s.key IN (${row}.conversation_id, ${row}.user_id) AND s.since >= s.off)`;

/** A word on a person: a stop of theirs or the box's, or the owner's "allow". */
interface Word {
  since: number;
  off: number;
  by: Row["said_by"];
}

/** `holder` is gateway.ts's own SQL for the binding a user id answers to. */
export function stopList(db: D1Database, holder: (id: string) => string) {
  /** The binding `p` of the person with the number's key ?1 and the user id ?2. */
  const them = `(p.user_id = ?2 OR p.conversation_id IN (?2, ${holder("?2")}) OR p.user_id IN (SELECT k.user_id FROM marks k WHERE k.stop_key = ?1))`;
  /**
   * EVERY NAME OF A PERSON SAYS THE SAME. `names` are all they go by here; at a word (?4 to ?6) also
   * what the list itself holds under their number. `said` is what the rows of these names say, and at
   * a change of number those of the id (?7) and of the number (?8) they had before: what was said up
   * to the change (?9), unless the owner allowed the new names since; the number's only while Meta
   * pairs it with nobody else. Where names meet, a stop that holds under one of them holds
   * under all, whomever the others' "allow" was meant for: it counts then as said no earlier than
   * that. (A stop of the same second as one that was lifted is that very stop, and does not hold.)
   * The word comes after. Nobody said anything: nothing is written.
   */
  const TOGETHER = `WITH names(id) AS (
      SELECT id FROM (SELECT ?1 AS id UNION SELECT ?2 UNION SELECT k.user_id FROM marks k WHERE k.stop_key = ?1
        UNION SELECT p.conversation_id FROM phones p WHERE ${them} UNION SELECT p.user_id FROM phones p WHERE ${them})
      UNION SELECT s.key FROM stops s WHERE s.person = ?2 OR (s.person = ?1 AND ?6 IS NOT NULL)),
    said AS (
      SELECT * FROM stops s WHERE s.key IN (SELECT id FROM names)
        OR ((s.key = ?7 OR (s.key = ?8 AND NOT EXISTS (SELECT 1 FROM marks k WHERE k.stop_key = ?8 AND k.user_id IS NOT NULL AND k.user_id IS NOT ?7)))
          AND s.since <= ?9 AND NOT EXISTS (SELECT 1 FROM stops a WHERE a.key IN (SELECT id FROM names) AND a.off > ?9))),
    met AS (
      SELECT COALESCE(CASE WHEN MAX(since >= off AND since NOT IN (SELECT since FROM said WHERE since < off)) THEN MAX(MAX(since), MAX(off)) ELSE MAX(since) END, 0) AS since, COALESCE(MAX(off), 0) AS off,
        (SELECT said_by FROM said ORDER BY since DESC, said_by = 'person' DESC LIMIT 1) AS said_by FROM said)
    INSERT INTO stops (key, person, ends, since, off, said_by)
    SELECT n.id, COALESCE(?1, ?2), COALESCE(?3, (SELECT s.ends FROM stops s WHERE s.key = ?1), ''),
      MAX(m.since, COALESCE(?4, 0)), MAX(m.off, COALESCE(?5, 0)), CASE WHEN ?4 > m.since OR (?4 = m.since AND ?6 = 'person') THEN ?6 ELSE COALESCE(m.said_by, ?6) END
    FROM names n, met m WHERE n.id IS NOT NULL AND (?6 IS NOT NULL OR m.said_by IS NOT NULL)
    ON CONFLICT (key) DO UPDATE SET person = excluded.person, ends = excluded.ends, since = excluded.since, off = excluded.off, said_by = excluded.said_by`;
  const together = (who: Named, word: Word | null, before: { id: string | null; key: string | null; at: number } | null = null) =>
    db.prepare(TOGETHER).bind(who.key, who.user, who.ends, word?.since ?? null, word?.off ?? null, word?.by ?? null, before?.id ?? null, before?.key ?? null, before?.at ?? null);

  /** The person with this number, or, where it is not known, with this user id or conversation_id and the number that Meta last showed, or the list has, for it. */
  async function named(number: string | null, user: string | null): Promise<Named> {
    const last = number ?? (await db
      .prepare(
        `SELECT k.number FROM marks k
         WHERE k.user_id IN (SELECT ?1 UNION SELECT p.user_id FROM phones p WHERE p.conversation_id IN (?1, ${holder("?1")}))
         ORDER BY k.stamp DESC, k.number LIMIT 1`,
      )
      .bind(user)
      .first<string>("number"));
    if (last !== null) return { key: await numberKey(last), user, ends: last.slice(-4) };
    const listed = await db.prepare("SELECT person, ends FROM stops WHERE key = ?1 AND person <> key").bind(user).first<{ person: string; ends: string }>();
    return { key: listed?.person ?? null, user, ends: listed?.ends ?? user?.slice(-4) ?? null };
  }

  /** A number that Meta names gets its key beside it, so that a stop by key finds the person. */
  const keyed = async (number: string | null) =>
    number === null ? [] : [db.prepare("UPDATE marks SET stop_key = ?2 WHERE number = ?1 AND stop_key IS NULL").bind(number, await numberKey(number))];

  return {
    /**
     * What a message changes in the list, whatever the door does with it: statements to run after
     * all others of that message. A stop word puts the person on it. Any other line ties the user id
     * to the number it shows, or to the one Meta last showed for them, and a change of number takes a
     * stop to the new ones.
     */
    async heard(m: InboundMessage, at: number): Promise<D1PreparedStatement[]> {
      if (m.change) {
        const { previousUserId, userId, waId } = m.change;
        const numbers = await keyed(waId);
        if (userId === null) return numbers;
        return [...numbers, together(await named(waId, userId), null, { id: previousUserId, key: m.from && (await numberKey(m.from)), at })];
      }
      const stop = saysStop(m.raw);
      if (!stop && m.fromUserId === null) return [];
      return [...(await keyed(m.from)), together(await named(m.from, m.fromUserId), stop ? { since: at, off: 0, by: "person" } : null)];
    },

    /** The list for the box: one row a person, the oldest first; who was allowed again stays in it. */
    async all() {
      const { results } = await db.prepare("SELECT key, ends, since, off, said_by FROM stops WHERE key = person AND since > 0 ORDER BY since, key").all<Row>();
      return results.map(shown);
    },

    /** One change by the box, and the row that stands for that person after it. */
    async change({ who, stop, since }: StopChange) {
      const one: Named = "key" in who ? { ...who, user: null } : BSUID.test(who.to) ? await named(null, who.to) : await named(who.to, null);
      await together(one, stop ? { since, off: 0, by: "box" } : { since: 0, off: since, by: "box" }).run();
      const row = await db.prepare("SELECT key, ends, since, off, said_by FROM stops WHERE key = ?1").bind(one.key ?? one.user).first<Row>();
      return row && shown(row);
    },
  };
}
