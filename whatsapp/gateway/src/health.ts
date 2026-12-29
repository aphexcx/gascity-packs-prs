/**
 * The check of a customer's own line, and our own switch (README.md, "The check and the switch").
 * Every 15 minutes, in the gateway's one timed job, it asks Meta with the customer's key: do both
 * addresses still point here, does the key still work, is the number still both in the Business app and
 * on Meta's platform, what mark does it have, and may the account still send. When Meta says no, the door
 * goes to 'held' with the reason, and the box cannot open it. Only an answer that says so counts, or two
 * hours without any; and each sign counts by itself, whatever else the answer leaves out.
 *
 * Only the clients' mode builds this (clients.ts); the Dynasty number's gateway never does.
 */
import { arr, type GraphClient, GraphError, graphJson, isObj } from "./meta.js";

const DAY = 86_400;
/** How long Meta may stay without an answer. */
const SILENCE_SECONDS = 2 * 3600;
/** Meta's code in health_status for an account without a card. Not on Meta's pages: developers' reports. */
const NO_CARD = 141006;
/** Meta's codes for an account that is restricted or locked for breaking its rules. */
const BANNED = [368, 131031];

/** Why the door is held, and what an owner reads. 'let_go' is the state after it. */
const WORDS = {
  us: "We stopped the assistant on this number ourselves. When we lift the stop, the door stays closed until you open it again.",
  override_lost:
    "Meta no longer sends this number's messages to the assistant, so it cannot see who writes. They all still arrive on your phone.",
  key_refused:
    "Meta no longer lets the assistant into this number. This happens when the account was disconnected in the WhatsApp Business app. The number has to be connected again.",
  cut_off:
    "Meta has disconnected this number from the assistant. This can happen after a change of phone, or when the WhatsApp Business app was not opened for about two weeks.",
  mark_low: "Meta has given this number its lowest quality rating, so the assistant stopped.",
  account_blocked: "Meta has blocked this WhatsApp account from sending messages. WhatsApp Manager shows the reason and what to do.",
  no_answer: "Meta has not answered our checks for two hours, so we cannot tell whether this number is in order.",
  let_go: "The stop is lifted. The door is closed until you open it again.",
};
type Fault = Exclude<keyof typeof WORDS, "us" | "let_go">;

/** What the check asks of the sign-up (src/signup.ts, gp-2drmu). Only a GraphError of look() can be Meta's no; whatever else it or graph() throws is no answer. */
export interface SignedUp {
  /** The sign-up's part of GET /v1/admin/line. key is "held" while there is one; joined_at is set when the sign-up is done. */
  facts(): Promise<{ key: string; joined_at: number | null; [more: string]: unknown }>;
  graph(): Promise<GraphClient>;
  /** Whether Meta still sends here: our app's subscription, the account's address, the number's. */
  look(): Promise<{ subscribed: boolean; account: boolean; number: boolean }>;
  /** Sets again whichever of the three is missing; whether all three stand after it. */
  mend(): Promise<boolean>;
}

const never = async (): Promise<never> => {
  throw new Error("not signed up");
};
/** A gateway without a sign-up: nothing to look at. */
export const NOT_SIGNED_UP: SignedUp = {
  facts: async () => ({ key: "none", waba_id: null, joined_at: null, overrides: "none", subscribed: false }),
  graph: never,
  look: never,
  mend: never,
};

/** Whether the run of a clients' line's 15-minute job at this time (ms) is the one that also cleans, once a day. */
export function cleaningRun(scheduledTime: number): boolean {
  const at = new Date(scheduledTime);
  return at.getUTCHours() === 4 && Math.floor(at.getUTCMinutes() / 15) === 1;
}

/** A day of the calendar as YYYY-MM-DD; null for anything else. */
export function day(v: unknown): string | null {
  if (typeof v !== "string" || !/^\d{4}-\d{2}-\d{2}$/.test(v)) return null;
  const at = new Date(`${v}T00:00:00Z`);
  return !Number.isNaN(at.getTime()) && at.toISOString().startsWith(v) ? v : null;
}

/** What Meta says no with; null for an error that is no answer to the question (its own trouble, or too many calls). */
function refusedBy({ status, code }: GraphError): Fault | null {
  if (code !== null && BANNED.includes(code)) return "account_blocked";
  if (status === 401 || (code !== null && ([0, 3, 10, 33, 190, 803, 131005, 133010].includes(code) || (code >= 200 && code <= 299)))) return "key_refused";
  return null;
}

/**
 * Meta's mark for the number, whether Meta cut it off (it is on the platform or in the Business app no
 * more), and whether it, its account, its business or our app is shut out from sending. `whole`: Meta
 * gave its word on sending for all of them. Without it the rest still counts, but it is no full answer.
 */
async function askNumber(g: GraphClient) {
  const fields = "quality_rating,health_status,is_on_biz_app,platform_type";
  const { quality_rating: mark, health_status: health, ...on } = await graphJson(g, "GET", `${g.phoneNumberId}?fields=${fields}`);
  const cutOff = on.is_on_biz_app === false || (typeof on.platform_type === "string" && on.platform_type !== "CLOUD_API");
  // Each entity's own word on sending. The one word for all of them is also BLOCKED when only calls are.
  const entities = arr(isObj(health) ? health.entities : null).map((e) => (isObj(e) ? e : {}));
  const whole = entities.length > 0 && entities.every((e) => ["AVAILABLE", "LIMITED", "BLOCKED"].includes(String(e.can_send_message)));
  const shut = entities
    .filter((e) => e.can_send_message === "BLOCKED")
    .map((e) => arr(e.errors).map((x) => (isObj(x) ? x.error_code : null)));
  const cardMissing = shut.some((codes) => codes.includes(NO_CARD));
  return {
    whole,
    mark: mark === "GREEN" || mark === "YELLOW" || mark === "RED" ? mark : null,
    cutOff,
    banned: shut.some((codes) => codes.some((c) => BANNED.includes(Number(c)))),
    blocked: shut.some((codes) => !codes.length || codes.some((c) => c !== NO_CARD)),
    // 1, 0, or null: not said.
    cardMissing: cardMissing || whole ? Number(cardMissing) : null,
  };
}

/** What a check says of itself, for the log: no id, no address, no key. */
type Report = Record<string, string | boolean | null>;

interface Deps {
  db: D1Database;
  now(): number;
  log(event: Record<string, string | number | boolean | null>): void;
}

/** The door is not held, or for want of an answer alone: neither by us nor for a fault. */
const FREE = "(state <> 'held' OR why = 'no_answer')";
/** The end of every hold's SET: the lines not taken are counted from the hold on. */
const HELD = "state = 'held', changed_at = ?1, dropped = CASE WHEN state = 'open' THEN 0 ELSE dropped END";

export function healthCheck({ db, now: clock, log }: Deps, line: SignedUp) {
  /**
   * Tries to set a lost address again: once a day, and never on a held door, whose addresses may be off
   * on purpose. False when there was no try. What it was worth, the next check sees.
   */
  async function triedToMend(now: number): Promise<boolean> {
    const may = await db
      .prepare(`UPDATE health SET reset_at = ?1 WHERE COALESCE(reset_at, 0) <= ?1 - ${DAY} AND EXISTS (SELECT 1 FROM door WHERE ${FREE})`)
      .bind(now)
      .run();
    if (may.meta.changes !== 1) return false;
    const stands = await line.mend().catch(() => false);
    log({ event: "override_reset", stands });
    return true;
  }

  async function check(): Promise<Report> {
    const now = clock();
    const { key, joined_at } = await line.facts();
    if (key !== "held" || joined_at === null) {
      // The row afresh: the next sign-up starts without what was found of this one.
      await db.prepare("REPLACE INTO health (one, no_training) SELECT one, no_training FROM health").run();
      return { signed_up: false };
    }
    const [look, number] = await Promise.allSettled([line.look(), line.graph().then(askNumber)]);
    const failures = [look, number].flatMap((r) => (r.status === "rejected" ? [r.reason as unknown] : []));
    const refusals = failures.map((e) => {
      if (e instanceof GraphError) return refusedBy(e);
      // Our own trouble (a key that does not open): Meta said nothing, and the door must not stay open for good.
      log({ event: "line_look_broke", error: e instanceof Error ? e.name : typeof e });
      return null;
    });
    const here = look.status === "fulfilled" ? look.value : null;
    const said = number.status === "fulfilled" ? number.value : null;
    const silent = refusals.includes(null) || said?.whole === false;
    const was = await db
      .prepare("SELECT silent_since, red_accepted, fault FROM health")
      .first<{ silent_since: number | null; red_accepted: number; fault: string | null }>();
    const since = silent ? (was?.silent_since ?? now) : null;
    const unanswered = since !== null && now - since >= SILENCE_SECONDS;
    const red = said?.mark === "RED" && !was?.red_accepted;

    let fault: Fault | null = null;
    if (refusals.includes("key_refused")) fault = "key_refused";
    else if (refusals.includes("account_blocked") || said?.banned) fault = "account_blocked";
    // A number that is cut off may be called blocked as well, and its address lost: this says why.
    else if (said?.cutOff) fault = "cut_off";
    else if (said?.blocked) fault = "account_blocked";
    // Meta asks for the number's address first, and for the account's only when there is none.
    else if (here && !(here.subscribed && here.number)) fault = "override_lost";
    else if (red) fault = "mark_low";
    else if (unanswered) fault = "no_answer";
    const astray = here && !(here.subscribed && here.account && here.number) && (fault === null || fault === "override_lost");
    // After a change of phone Meta itself mostly brings the number back within minutes: held at the second sight.
    const passing = fault === "cut_off" && was?.fault !== "cut_off";
    const tried = astray && (await triedToMend(now));
    // What may be over by the next check does not hold yet, and hides neither a red mark nor the silence.
    const reason: Fault | null = !passing && !tried ? fault : red ? "mark_low" : unanswered ? "no_answer" : null;
    // What Meta did not say this time stays as it said it last: a red mark until it gives another.
    const stays = was?.fault === "mark_low" ? !said?.mark : silent;

    const writes = [
      db
        .prepare(
          `UPDATE health SET silent_since = ?2,
             checked_at = CASE WHEN ?2 IS NULL THEN ?1 ELSE checked_at END,
             fault = CASE WHEN ?4 THEN COALESCE(?3, fault) ELSE ?3 END,
             mark = COALESCE(?5, mark),
             red_accepted = CASE WHEN ?5 <> 'RED' THEN 0 ELSE red_accepted END,
             card_missing = COALESCE(?6, card_missing)`,
        )
        .bind(now, since, fault, Number(stays), said?.mark ?? null, said?.cardMissing ?? null),
    ];
    // For want of an answer only an open door is held, so that the check can open it again: the
    // owner's yes stands, and so does the owner's "close the door" said meanwhile (clients.ts, setDoor).
    if (reason) writes.push(db.prepare(`UPDATE door SET why = ?2, ${HELD} WHERE ${reason === "no_answer" ? "state = 'open'" : FREE}`).bind(now, reason));
    else if (fault === null && !silent) {
      writes.push(db.prepare("UPDATE door SET state = 'open', why = 'owner', changed_at = ?1 WHERE state = 'held' AND why = 'no_answer'").bind(now));
    }
    const turned = (await db.batch(writes))[1]?.meta.changes === 1;
    if (turned) log(reason ? { event: "door_held", reason } : { event: "door_resumed" });
    return { signed_up: true, fault, silent };
  }

  async function told() {
    const row = await db
      .prepare(
        `SELECT checked_at, fault, mark, card_missing, no_training,
           (SELECT value FROM stats WHERE name = 'last_webhook_at') AS last_notice_at FROM health`,
      )
      .first<Record<string, string | number | null>>();
    const { no_training = null, card_missing, ...found } = row ?? {};
    return { health: { ...found, card_missing: card_missing === 1 }, no_training };
  }

  return {
    /** The timed job's check; its report is for the log. One that breaks must not stop the rest of the job. */
    check: (): Promise<Report> => check().catch((e) => ({ failed: e instanceof Error ? e.name : typeof e })),

    /** What GET /v1/door says beside the door itself. */
    forTheBox: async (why: unknown) => ({ words: WORDS[why as keyof typeof WORDS] ?? null, ...(await told()) }),
    /** GET /v1/admin/line. */
    forUs: async () => ({
      door: await db.prepare("SELECT state, why, changed_at FROM door").first(),
      ...(await told()),
      ...(await line.facts()),
    }),
    /** The day we last saw that the AI account of this line's box does not train on what it reads. */
    keepNoTraining: (seen: string) => db.prepare("UPDATE health SET no_training = ?1 WHERE one = 1").bind(seen).run(),

    /** Our stop, over any state and any reason of the check. */
    async hold(): Promise<void> {
      const r = await db.prepare(`UPDATE door SET why = 'us', ${HELD} WHERE NOT (state = 'held' AND why = 'us')`).bind(clock()).run();
      if (r.meta.changes === 1) log({ event: "door_held", reason: "us" });
    },
    /** Lets go of a held door, whatever held it: it is closed, and its box may open it. Held for a RED, this accepts that RED. */
    async letGo(): Promise<void> {
      const [, r] = await db.batch([
        db.prepare(
          `UPDATE health SET red_accepted = 1, fault = CASE WHEN fault = 'mark_low' THEN NULL ELSE fault END
           WHERE mark = 'RED' AND EXISTS (SELECT 1 FROM door WHERE state = 'held' AND why = 'mark_low')`,
        ),
        db.prepare("UPDATE door SET state = 'closed', why = 'let_go', changed_at = ?1 WHERE state = 'held'").bind(clock()),
      ]);
      if (r?.meta.changes === 1) log({ event: "door_let_go" });
    },
  };
}
