/**
 * On a customer's own line a person is forgotten 90 days after the last line in their chat, theirs or
 * the office's (README.md, "Forgotten after 90 days"). The office's line counts because it is what
 * makes the chat the office's: forgotten earlier, the assistant would answer there at the next line.
 *
 * What goes: the person, their numbers, and whose chat it was. Everything else that names them has a
 * shorter clock of its own in maintain(). Two things stay: a stop, which is not this file's to touch,
 * and the owner's word to keep somebody from the assistant (a mark of the kind 'kept', and the number
 * that goes with it) for as long as the owner has not given the chat back.
 *
 * The kinds 'kept', 'quiet' and 'client' (the hour of a client's own line, noted with the door shut
 * too) come with the office's lines (gp-wotjw); until then no row has them.
 */
import { twin } from "./clients.js";

const KEEP_SECONDS = 90 * 86_400;
/** People in one transaction, and how many of those one run may take. */
const PORTION = 100;
const PORTIONS = 20;

/**
 * Whom an id names, so that two ids of one person give the same answer: the user id Meta knows them
 * by now, from a conversation_id, a number or that id itself. A number that Meta pairs with nobody
 * answers in its long spelling.
 */
const who = (id: string) =>
  `COALESCE((SELECT p.user_id FROM phones p WHERE p.conversation_id = ${id}),
    (SELECT k.user_id FROM marks k WHERE k.number IN (${id}, ${twin(id)}) AND k.user_id IS NOT NULL ORDER BY k.number = ${id} DESC LIMIT 1),
    IIF(length(${id}) = 12, ${twin(id)}, ${id}))`;

/**
 * Everybody of whom there is something to forget, known here or not, and `last`: the last line in
 * their chat. A word of the owner's is no line; only where there never was one does the last word count.
 */
const EVERYBODY = `(SELECT who, COALESCE(MAX(line), MAX(word)) AS last FROM (
    SELECT COALESCE(p.user_id, p.conversation_id) AS who, COALESCE(p.last_inbound_at, p.bound_at) AS line, NULL AS word FROM phones p
    UNION ALL SELECT ${who("c.id")}, IIF(c.whose IN ('office', 'client'), c.since, NULL), c.since FROM chats c WHERE c.whose <> 'kept')
  GROUP BY who)`;
/** Of the people named in ?2 those whose last line is still no newer than ?1. */
const THESE = `(SELECT who FROM ${EVERYBODY} WHERE last <= ?1 AND who IN (SELECT value FROM json_each(?2)))`;

/** The owner's keeps that a newer word of theirs has ended. */
const ENDED_KEEPS = `(SELECT c.rowid FROM chats c JOIN (SELECT ${who("c.id")} AS who, MAX(c.since) AS since FROM chats c WHERE c.whose = 'assistant' GROUP BY 1) a
    ON a.who = ${who("c.id")} AND a.since > c.since WHERE c.whose = 'kept')`;

/**
 * Behind a DELETE FROM marks, here and in maintain()'s own cleaning: the number of somebody the owner
 * keeps from the assistant stays as long as the keep, or the owner could no longer name them by it.
 */
export const NOT_OF_THE_KEPT = ` AND NOT EXISTS (SELECT 1 FROM chats c WHERE c.whose = 'kept' AND c.id IN (marks.user_id, marks.number, ${twin("marks.number")}))`;

export async function forgetPeople(db: D1Database, now: number): Promise<{ people_forgotten: number; chat_marks_deleted: number }> {
  const cut = now - KEEP_SECONDS;
  // First what no longer stands: left here, an ended keep would hold again once the word that ended it has gone.
  const ended = await db.prepare(`DELETE FROM chats WHERE rowid IN ${ENDED_KEEPS}`).run();
  let people = 0;
  let marks = ended.meta.changes;
  for (let i = 0; i < PORTIONS; i += 1) {
    const { results } = await db.prepare(`SELECT who FROM ${EVERYBODY} WHERE last <= ?1 ORDER BY last, who LIMIT ${PORTION}`).bind(cut).all<{ who: string }>();
    if (!results.length) break;
    const these = JSON.stringify(results.map((r) => r.who));
    // One transaction, in which each statement asks again who is still to be forgotten: somebody who
    // has written since stays whole. The people go last, for the others find them by their rows.
    const done = await db.batch([
      db.prepare(`DELETE FROM chats WHERE rowid IN ${ENDED_KEEPS}`),
      // The newest keep goes under the id they write with, whatever it was made under.
      db.prepare(`INSERT INTO chats (id, whose, since) SELECT ${who("c.id")}, 'kept', MAX(c.since) FROM chats c WHERE c.whose = 'kept' AND ${who("c.id")} IN ${THESE}
        GROUP BY 1 ON CONFLICT DO UPDATE SET since = MAX(chats.since, excluded.since)`).bind(cut, these),
      db.prepare(`DELETE FROM chats WHERE rowid IN (SELECT c.rowid FROM chats c WHERE ${who("c.id")} IN ${THESE} AND NOT (c.whose = 'kept' AND c.id = ${who("c.id")}))`)
        .bind(cut, these),
      db.prepare(`DELETE FROM marks WHERE user_id IN ${THESE}${NOT_OF_THE_KEPT}`).bind(cut, these),
      db.prepare(`DELETE FROM phones WHERE COALESCE(user_id, conversation_id) IN ${THESE}`).bind(cut, these),
    ]);
    marks += (done[0]?.meta.changes ?? 0) + (done[2]?.meta.changes ?? 0);
    people += done[4]?.meta.changes ?? 0;
    if (results.length < PORTION) break;
  }
  return { people_forgotten: people, chat_marks_deleted: marks };
}
