// The bindings the tests see: the Worker's own (wrangler.toml and the test secret in
// vitest.config.ts) plus the migrations test/setup.ts applies.
declare namespace Cloudflare {
  interface Env {
    DB: D1Database;
    CITY_WAKE: DurableObjectNamespace<import("../src/wake.js").CityWake>;
    WAKE?: string;
    TEST_MIGRATIONS: import("cloudflare:test").D1Migration[];
    PUBLIC_URL: string;
    ADMIN_TOKEN: string;
  }
}
