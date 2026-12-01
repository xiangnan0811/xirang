import { defineConfig, devices } from "@playwright/test";

// Composed backup sources browser flow with controlled HTTP. The suite file
// avoids the *.spec.ts wildcard so neither the default config nor the
// walkthrough collects it; only this explicit testMatch selects it.
export default defineConfig({
  testDir: "./e2e/composed-sources",
  testMatch: ["composed-sources.browser.ts"],
  outputDir: "test-results/composed-sources",
  fullyParallel: true,
  workers: 2,
  forbidOnly: Boolean(process.env.CI),
  retries: 0,
  reporter: [[process.env.CI ? "github" : "list"]],
  expect: { timeout: 20_000 },
  use: {
    baseURL: "http://127.0.0.1:4179",
    trace: "retain-on-failure",
    reducedMotion: "reduce",
  },
  webServer: {
    command: "npx vite --host 127.0.0.1 --port 4179 --strictPort",
    env: { VITE_ENABLE_DEMO_MODE: "false" },
    url: "http://127.0.0.1:4179/login",
    reuseExistingServer: false,
    timeout: 120_000,
  },
  projects: [
    { name: "chromium", use: { ...devices["Desktop Chrome"] } },
  ],
});
