import { defineConfig, devices } from "@playwright/test";

// Runs against a real stack (scripts/e2e.sh starts it): the Go services, a database, and the built
// web app. The default is the system's Chrome, so nothing needs downloading. Set E2E_BROWSERS to a
// comma list of chrome, firefox and webkit to run more (firefox and webkit need
// `npx playwright install firefox webkit`, and webkit needs system libraries on Linux).
const wanted = (process.env.E2E_BROWSERS ?? "chrome").split(",").map((s) => s.trim());

const projects = [
  { name: "chrome", use: { ...devices["Desktop Chrome"], channel: "chrome" } },
  { name: "firefox", use: { ...devices["Desktop Firefox"] } },
  { name: "webkit", use: { ...devices["Desktop Safari"] } },
].filter((p) => wanted.includes(p.name));

export default defineConfig({
  testDir: "e2e",
  workers: 1, // the tests share one log, and the log head a browser remembers is part of what they check
  retries: process.env.CI ? 1 : 0,
  timeout: 120_000,
  expect: { timeout: 60_000 },
  reporter: [["list"]],
  use: { baseURL: process.env.E2E_WEB_URL ?? "http://localhost:3100", headless: true, trace: "retain-on-failure" },
  projects,
});
