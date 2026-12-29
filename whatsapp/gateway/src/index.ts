/**
 * The Worker entry for whatsapp.dynasty.computer: binds the environment to the gateway
 * (src/gateway.ts) and runs the daily maintenance on the cron. Logs carry counts and fixed event
 * names only: never a body, a phone number, a token or a secret.
 */
import { createGateway } from "./gateway.js";
import { createWake } from "./wake-client.js";
import type { CityWake } from "./wake.js";
export { CityWake } from "./wake.js";

export interface Env {
  DB: D1Database;
  CITY_WAKE?: DurableObjectNamespace<CityWake>;
  WAKE?: string;
  LINE_MODE?: string;
  META_APP_ID?: string;
  WRAP_KEY?: string;
  META_ACCESS_TOKEN: string;
  META_APP_SECRET: string;
  META_VERIFY_TOKEN: string;
  META_PHONE_NUMBER_ID: string;
  ADMIN_TOKEN: string;
  GRAPH_VERSION: string;
  DISPLAY_NAME: string;
  PUBLIC_URL: string;
}

function gateway(env: Env, ctx?: ExecutionContext) {
  return createGateway({
    db: env.DB,
    wake: createWake(env.CITY_WAKE, env.WAKE),
    config: {
      metaAccessToken: env.META_ACCESS_TOKEN ?? "",
      metaAppSecret: env.META_APP_SECRET ?? "",
      metaVerifyToken: env.META_VERIFY_TOKEN ?? "",
      metaPhoneNumberId: env.META_PHONE_NUMBER_ID ?? "",
      adminToken: env.ADMIN_TOKEN ?? "",
      graphVersion: env.GRAPH_VERSION,
      displayName: env.DISPLAY_NAME,
      lineMode: env.LINE_MODE,
      metaAppId: env.META_APP_ID,
      wrapKey: env.WRAP_KEY,
      publicUrl: env.PUBLIC_URL,
    },
    now: () => Math.floor(Date.now() / 1000),
    fetch: (input, init) => fetch(input, init),
    log: (event) => console.log(JSON.stringify(event)),
    waitUntil: ctx && ((work) => ctx.waitUntil(work)),
  });
}

export default {
  fetch(request: Request, env: Env, ctx?: ExecutionContext): Promise<Response> {
    return gateway(env, ctx).handle(request);
  },
  async scheduled(_controller: ScheduledController, env: Env): Promise<void> {
    const { line, maintain } = gateway(env);
    // Every run goes on with a sign-up Meta has not let us finish; a fault there never costs the maintenance.
    await line?.settle().catch((e: unknown) => console.log(JSON.stringify({ event: "signup_failed", error: e instanceof Error ? e.name : typeof e })));
    const report = await maintain();
    console.log(JSON.stringify({ event: "maintenance", ...report }));
  },
} satisfies ExportedHandler<Env>;
