/**
 * On a customer's own line a person is forgotten 90 days after the last line in their chat, theirs or
 * the office's (README.md, "Forgotten after 90 days"). The office's line counts because it is what
 * makes the chat the office's: forgotten earlier, the assistant would answer there at the next line.
 *
 * What goes: the person, their numbers, and whose chat it was. Everything else that names them has a
 * shorter clock of its own in maintain(). Two things stay: a stop, which is not this file's to touch,
 * and the owner's word to keep somebody from the assistant (a mark of the kind 'kept', and the number
 * that goes with it).
 *
 * The kinds 'kept' and 'client' (the hour of a client's own line, noted with the door shut too) come
 * with the office's lines (gp-wotjw); until then no row has them.
 */
import { markOf, twin } from "./clients.js";

const KEEP_SECONDS = 90 * 86_400;
/** People, or marks, in one transaction; and how many of those one run may take. */
const PORTION = 100;
const PORTIONS = 20;

/** The mark `c` stands for a line in the chat after ?1. */
const NEWER_LINE = "c.since > ?1 AND c.whose IN ('office', 'client')";

/** The oldest people whose chat has been quiet since ?1. */
const QUIET = `(SELECT p.conversation_id, p.user_id FROM phones p
  WHERE COALESCE(p.last_inbound_at, p.bound_at) <= ?1 AND NOT EXISTS (SELECT 1 FROM chats c WHERE ${NEWER_LINE} AND ${markOf("p")})
  ORDER BY COALESCE(p.last_inbound_at, p.bound_at), p.conversation_id LIMIT ${PORTION})`;

/** Marks as old, on somebody who is not known here: who never wrote while the door was open. */
const NOBODYS = `(SELECT m.rowid FROM chats m WHERE m.since <= ?1 AND m.whose <> 'kept'
  AND NOT EXISTS (SELECT 1 FROM chats c WHERE c.id = m.id AND ${NEWER_LINE})
  AND NOT EXISTS (SELECT 1 FROM phones p WHERE p.conversation_id = m.id) AND NOT EXISTS (SELECT 1 FROM phones p WHERE p.user_id = m.id)
  AND NOT EXISTS (SELECT 1 FROM marks k JOIN phones p ON p.user_id = k.user_id WHERE k.number IN (m.id, ${twin("m.id")}))
  ORDER BY m.since LIMIT ${PORTION})`;

/** The mark `c` of the person `p` is a keep that stands: the owner has not given the chat back since. */
const STANDING_KEEP = `(c.whose = 'kept' AND c.since >= COALESCE((SELECT MAX(c.since) FROM chats c WHERE c.whose = 'assistant' AND ${markOf("p")}), 0))`;

export async function forgetPeople(db: D1Database, now: number): Promise<{ people_forgotten: number; chat_marks_deleted: number }> {
  const cut = now - KEEP_SECONDS;
  /** Runs one portion after another until one is not full. */
  const portions = async (one: () => Promise<number>) => {
    let gone = 0;
    for (let i = 0; i < PORTIONS; i += 1) {
      const n = await one();
      gone += n;
      if (n < PORTION) break;
    }
    return gone;
  };
  // Each statement asks for the same people again, inside one transaction. The people go last, and
  // their numbers after the marks that were made under a number, so that all of them find the same.
  const people = await portions(async () => {
    const results = await db.batch([
      // A keep made under a number, or under an id Meta has replaced since, holds for the id they write with.
      db.prepare(`INSERT OR IGNORE INTO chats (id, whose, since) SELECT p.user_id, c.whose, c.since FROM ${QUIET} p CROSS JOIN chats c ON ${markOf("p")}
        WHERE ${STANDING_KEEP} AND p.user_id IS NOT NULL`).bind(cut),
      // From the people to their marks: the other way round it would look for the people again at each mark.
      db.prepare(`DELETE FROM chats WHERE rowid IN (SELECT c.rowid FROM ${QUIET} p CROSS JOIN chats c ON ${markOf("p")} WHERE NOT ${STANDING_KEEP})`).bind(cut),
      // A kept person's number stays with the keep, or the owner could no longer name them by it.
      db.prepare(`DELETE FROM marks WHERE user_id IN (SELECT user_id FROM ${QUIET}) AND user_id NOT IN (SELECT id FROM chats WHERE whose = 'kept')`).bind(cut),
      db.prepare(`DELETE FROM phones WHERE conversation_id IN (SELECT conversation_id FROM ${QUIET})`).bind(cut),
    ]);
    return results[3]?.meta.changes ?? 0;
  });
  const marks = await portions(async () => (await db.prepare(`DELETE FROM chats WHERE rowid IN ${NOBODYS}`).bind(cut).run()).meta.changes);
  return { people_forgotten: people, chat_marks_deleted: marks };
}
