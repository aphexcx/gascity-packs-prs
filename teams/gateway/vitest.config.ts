import { cloudflareTest, readD1Migrations } from "@cloudflare/vitest-plugin";
import { defineConfig } from "vitest/config";

// Tests run inside workerd against a real D1 (miniflare's local SQLite), with the migrations of
// record applied by test/setup.ts. Microsoft Graph is never called: a test plays Graph by posting
// Microsoft's own example payloads (test/fixtures/) to the Worker. ADMIN_TOKEN below is a test
// value for the entry-point tests that go through SELF; every other test builds the gateway with
// its own config.
export default defineConfig(async () => {
  const migrations = await readD1Migrations("migrations");
  return {
    plugins: [
      cloudflareTest({
        wrangler: { configPath: "./wrangler.toml" },
        miniflare: {
          bindings: {
            TEST_MIGRATIONS: migrations,
            ADMIN_TOKEN: "test-admin-token-entry",
          },
        },
      }),
    ],
    test: { setupFiles: ["./test/setup.ts"], testTimeout: 120000 },
  };
});
