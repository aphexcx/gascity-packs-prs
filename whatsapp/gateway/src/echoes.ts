/**
 * The office's own lines on a customer's number, and the owner's quiet days (the clients' mode;
 * README.md, "The office's own lines"). The number also lives in the WhatsApp Business app, and Meta
 * reports each line somebody types there (smb_message_echoes). Such a line makes the chat the
 * office's, whatever its type and however the door stands. Contacts and old chats that Meta sends
 * from the app are counted and dropped. No text is kept of any of it.
 *
 * A line of OURS is never the office's. Meta says it reports the app's lines alone; should it report
 * one of ours, its id tells: `sends` has it. Meta may be faster than our own send's answer, which is
 * what brings that id, so as long as a send that had begun when the line was reported is under way,
 * the line decides nothing (`counts`). When the send has its id, the line either goes
 * (`notTheOffices`) or counts.
 */
import { type AppNotice, arr, epochSeconds, isObj, str } from "./meta.js";

const DAY = 86_400;
/** How long a send counts as under way: gateway.ts's SEND_CLAIM_STALE_SECONDS (a test holds the two equal). */
const UNDER_WAY_SECONDS = 60;
/** The send and the report of a line run in two Workers, whose clocks need not agree to the second. */
const CLOCKS_APART = 5;

/** The row `c` of chats says whose the chat of `row` is, at `now`: a client's own hour does not, nor a line that may yet be ours. */
export const counts = (row: string, now: string) =>
  `(c.whose <> 'client' AND (c.wamid = '' OR NOT EXISTS (SELECT 1 FROM sends s
     WHERE s.conversation_id = ${row}.conversation_id AND s.state = 'claimed' AND s.created_at > ${now} - ${UNDER_WAY_SECONDS} AND s.created_at <= c.heard + ${CLOCKS_APART})))`;

/** A line somebody typed: Meta's id of it, and when we heard of it. */
export interface TypedLine {
  wamid: string;
  heard: number;
}

/** What clients.ts knows of a chat. The strings are SQL; `row` has a conversation_id and a user_id. */
interface Chats {
  markChat(id: string, to: "office" | "client", since: number, line?: TypedLine): D1PreparedStatement;
  bringMarks(id: string): D1PreparedStatement[];
  markOf(row: string): string;
  person(id: string): string;
  whose(row: string, now: string): string;
  kept(row: string): string;
}

export function officeLines(db: D1Database, { markChat, bringMarks, markOf, person, whose, kept }: Chats) {
  /** A keep from before the owner's give back is over: no later clearing of old marks may bring it back to life. */
  const endedKeeps = () =>
    db.prepare(
      `DELETE FROM chats WHERE whose = 'kept' AND EXISTS (SELECT 1 FROM chats n WHERE n.id = chats.id AND n.whose = 'assistant' AND n.since > chats.since)`,
    );

  /** One reported line: the pair of ids it names, as every message of a client's leaves it, and the office's mark. */
  function typed(m: unknown, now: number): D1PreparedStatement[] {
    if (!isObj(m)) return [];
    const wamid = str(m.id);
    const user = str(m.to_user_id);
    const number = str(m.to)?.replace(/^\+/, "") ?? null;
    const to = user ?? number;
    if (!wamid || !to) return [];
    const stamp = epochSeconds(m.timestamp);
    return [
      ...(user && number
        ? [
            db
              .prepare(
                `INSERT INTO marks (number, user_id, stamp) VALUES (?1, ?2, ?3)
                 ON CONFLICT (number) DO UPDATE SET user_id = excluded.user_id, stamp = excluded.stamp WHERE excluded.stamp >= marks.stamp`,
              )
              .bind(number, user, stamp ?? 0),
            ...bringMarks(user),
          ]
        : []),
      // At Meta's hour of the line, never ahead of now: a word of the owner's after it holds.
      markChat(to, "office", Math.min(stamp ?? now, now), { wamid, heard: now }),
    ];
  }

  return {
    endedKeeps,
    /** Two columns for the box, which gets no word of the office's: how many lines they typed to `row` in the last 24 hours, and when the chat last became theirs. */
    officeSeen: (row: string, now: string) =>
      `(SELECT COUNT(*) FROM chats c WHERE ${markOf(row)} AND c.wamid <> '' AND c.since > ${now} - ${DAY} AND ${counts(row, now)}) AS office_lines,
       (SELECT MAX(c.since) FROM chats c WHERE ${markOf(row)} AND c.whose IN ('office', 'kept') AND ${counts(row, now)}) AS office_last`,

    /** What Meta sends only for a number that lives in the app too. */
    appFields: ["smb_message_echoes", "smb_app_state_sync", "history"] as const,
    /** Meta's own limit for a notice, 3 MB: one of old chats can be that large, and one we refuse comes again for days. */
    maxNotice: 3 * 1024 * 1024,

    /**
     * What one payload brings from the app. The field says what a notice is: Meta puts the files of
     * OLD chats under message_echoes too, in the field history.
     */
    fromTheApp(notices: AppNotice[], now: number) {
      const of = (field: string) => notices.filter((n) => n.field === field);
      const reported = of("smb_message_echoes").flatMap((n) => arr(n.value.message_echoes));
      const lines = reported.map((m) => typed(m, now)).filter((s) => s.length > 0);
      const counters = [
        ["office_lines", lines.length],
        ["unreadable_office_lines", reported.length - lines.length],
        ["dropped_contacts", of("smb_app_state_sync").length],
        ["dropped_history", of("history").length],
      ] as const;
      return { statements: lines.flat(), lines: lines.length, counters };
    },

    /**
     * A client's own line of the hour `at`, the door open or shut. When neither side had written for
     * the owner's quiet days before it, the chat is the assistant's again from the end of those days
     * on (not from this line on: a line of the office's that led to it may be reported after it). A
     * chat the owner keeps stays, also when the keep is known only later: the return is a kind of its
     * own, 'quiet', and no word of the owner's. Then the hour is noted, and the count starts anew.
     */
    clientWrote: (user: string, at: number, now: number) => [
      db
        .prepare(
          `INSERT INTO chats (id, whose, since)
           SELECT t.conversation_id, 'quiet', t.newest + t.quiet
           FROM (SELECT p.conversation_id, p.user_id, d.quiet_days * ${DAY} AS quiet,
                   (SELECT MAX(c.since) FROM chats c WHERE ${markOf("p")} AND c.whose IN ('office', 'client')) AS newest
                 FROM ${person("?1")} p JOIN door d) t
           WHERE t.newest + t.quiet <= ?2 AND ${whose("t", "?3")} = 'office' AND NOT ${kept("t")}
           ON CONFLICT (id, whose, wamid) DO UPDATE SET since = MAX(chats.since, excluded.since)`,
        )
        .bind(user, at, now),
      markChat(user, "client", at),
    ],

    /** Goes with the record of a send's id: a line Meta reported under it was ours. */
    notTheOffices: (wamid: string) => db.prepare("DELETE FROM chats WHERE wamid = ?1 AND wamid <> ''").bind(wamid),

    /** Meta refused a send that is not over yet: nothing of ours went out, so what was reported to this person until now was typed. */
    nothingSent: (conversation: string) => db.prepare("UPDATE chats SET heard = 0 WHERE id = ?1 AND wamid <> ''").bind(conversation),

    /** Behind the daily cleaning of `marks`: the number of somebody whose chat is the office's, and was not given back since, stays, so that the owner can name them by it. */
    andNotMarked: ` AND NOT EXISTS (SELECT 1 FROM chats c WHERE c.id = marks.user_id AND c.whose IN ('office', 'kept')
               AND NOT EXISTS (SELECT 1 FROM chats a WHERE a.id = c.id AND a.whose = 'assistant' AND a.since > c.since))`,

    /** The daily cleaning: a typed line we heard of a day ago is the office's for good. Its hour stays, and Meta's id of it goes, for it has the person's number in it. */
    clean: (now: number) => [
      db
        .prepare(
          `INSERT INTO chats (id, whose, since) SELECT c.id, 'office', MAX(c.since) FROM chats c WHERE c.wamid <> '' AND c.heard <= ?1 GROUP BY c.id
           ON CONFLICT (id, whose, wamid) DO UPDATE SET since = MAX(chats.since, excluded.since)`,
        )
        .bind(now - DAY),
      db.prepare("DELETE FROM chats WHERE wamid <> '' AND heard <= ?1").bind(now - DAY),
      endedKeeps(),
    ],
  };
}
