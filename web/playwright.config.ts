import { defineConfig } from "@playwright/test";

// Runs against a real stack (scripts/e2e.sh starts it): the Go services, a database, and the built
// web app. It drives the system's Chrome, so no browser is downloaded.
export default defineConfig({
  testDir: "e2e",
  workers: 1, // the tests share one log, and the log head a browser remembers is part of what they check
  retries: process.env.CI ? 1 : 0,
  timeout: 120_000,
  expect: { timeout: 60_000 },
  reporter: [["list"]],
  use: {
    baseURL: process.env.E2E_WEB_URL ?? "http://localhost:3100",
    channel: "chrome",
    headless: true,
    trace: "retain-on-failure",
  },
});
