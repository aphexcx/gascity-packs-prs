/**
 * The Worker entry for the Teams ingress: binds the environment to the gateway (src/gateway.ts),
 * hands work past the answer to waitUntil, and runs the daily maintenance on the cron. Logs carry
 * fixed event names and counts only: never a body, a hook, a token or a secret.
 */
import { createGateway } from "./gateway.js";
import { createWake } from "./wake-client.js";
import type { CityWake } from "./wake.js";
export { CityWake } from "./wake.js";

export interface Env {
  DB: D1Database;
  CITY_WAKE?: DurableObjectNamespace<CityWake>;
  WAKE?: string;
  ADMIN_TOKEN: string;
  PUBLIC_URL: string;
}

function gateway(env: Env, defer: (work: Promise<unknown>) => void) {
  return createGateway({
    db: env.DB,
    wake: createWake(env.CITY_WAKE, env.WAKE),
    config: {
      adminToken: env.ADMIN_TOKEN ?? "",
      publicUrl: env.PUBLIC_URL ?? "",
    },
    now: () => Math.floor(Date.now() / 1000),
    log: (event) => console.log(JSON.stringify(event)),
    defer,
  });
}

export default {
  fetch(request: Request, env: Env, ctx: ExecutionContext): Promise<Response> {
    return gateway(env, (work) => ctx.waitUntil(work)).handle(request);
  },
  async scheduled(_controller: ScheduledController, env: Env, ctx: ExecutionContext): Promise<void> {
    const report = await gateway(env, (work) => ctx.waitUntil(work)).maintain();
    console.log(JSON.stringify({ event: "maintenance", ...report }));
  },
} satisfies ExportedHandler<Env>;
