/**
 * The office's own lines on a customer's number, and the owner's quiet days (the clients' mode;
 * README.md, "The office's own lines"). The number also lives in the WhatsApp Business app, and Meta
 * reports each line somebody types there (smb_message_echoes). Such a line makes the chat the
 * office's, whatever its type and however the door stands. Contacts and old chats that Meta sends
 * from the app are counted and dropped. No text is kept of any of it.
 *
 * A line of OURS is never the office's. Meta says it reports the app's lines alone; should it report
 * one of ours, its id tells: `sends` has it. Meta may be faster than our own send's answer, which is
 * what brings that id, so as long as a send to a person is under way, a line typed to them decides
 * nothing (`counts`). When the send has its id, the line either goes (`notTheOffices`) or counts.
 */
import { type AppNotice, arr, epochSeconds, isObj, str } from "./meta.js";

const DAY = 86_400;
/** How long a send counts as under way: gateway.ts's SEND_CLAIM_STALE_SECONDS. */
const UNDER_WAY_SECONDS = 60;

/** The row `c` of chats says whose the chat of `row` is, at `now`: a client's own hour does not, nor a line that may yet be ours. */
export const counts = (row: string, now: string) =>
  `(c.whose <> 'client' AND (c.wamid = '' OR NOT EXISTS (SELECT 1 FROM sends s
     WHERE s.conversation_id = ${row}.conversation_id AND s.state = 'claimed' AND s.created_at > ${now} - ${UNDER_WAY_SECONDS})))`;

/** What clients.ts knows of a chat. The strings are SQL; `row` has a conversation_id and a user_id. */
interface Chats {
  markChat(id: string, to: "office" | "client", since: number, wamid?: string): D1PreparedStatement;
  markOf(row: string): string;
  person(id: string): string;
  whose(row: string, now: string): string;
  kept(row: string): string;
}

export function officeLines(db: D1Database, { markChat, markOf, person, whose, kept }: Chats) {
  return {
    /** What Meta sends only for a number that lives in the app too. */
    appFields: ["smb_message_echoes", "smb_app_state_sync", "history"] as const,

    /**
     * The office's marks and the counters of one payload. The field says what a notice is: Meta puts
     * the files of OLD chats under message_echoes too, in the field history. A line stands at Meta's
     * hour of it, never ahead of now, so that a word of the owner's after it holds. Meta names the
     * person by to_user_id, and by the number when it knows one.
     */
    fromTheApp(notices: AppNotice[], now: number) {
      const of = (field: string) => notices.filter((n) => n.field === field);
      const lines = of("smb_message_echoes").flatMap((n) => arr(n.value.message_echoes));
      const marks = lines.flatMap((m) => {
        if (!isObj(m)) return [];
        const wamid = str(m.id);
        const to = str(m.to_user_id) ?? str(m.to)?.replace(/^\+/, "");
        return wamid && to ? [markChat(to, "office", Math.min(epochSeconds(m.timestamp) ?? now, now), wamid)] : [];
      });
      const counters = [
        ["office_lines", marks.length],
        ["unreadable_office_lines", lines.length - marks.length],
        ["dropped_contacts", of("smb_app_state_sync").length],
        ["dropped_history", of("history").length],
      ] as const;
      return { marks, counters };
    },

    /**
     * A client's own line of the hour `at`, the door open or shut. When neither side had written for
     * the owner's quiet days before it, the chat is the assistant's again from the end of those days
     * on (not from this line on: a line of the office's that led to it may be reported after it). A
     * chat the owner keeps stays. Then the hour is noted, and the count of the days starts anew.
     */
    clientWrote: (user: string, at: number, now: number) => [
      db
        .prepare(
          `INSERT INTO chats (id, whose, since)
           SELECT t.conversation_id, 'assistant', t.newest + t.quiet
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

    /** The daily cleaning: of the lines typed to one person, those before a newer one that is a day old. */
    forgetOldLines: (now: number) =>
      db
        .prepare(
          `DELETE FROM chats WHERE wamid <> '' AND EXISTS (SELECT 1 FROM chats n
             WHERE n.id = chats.id AND n.whose = 'office' AND n.since <= ?1 AND (n.since, n.wamid) > (chats.since, chats.wamid))`,
        )
        .bind(now - DAY),
  };
}
