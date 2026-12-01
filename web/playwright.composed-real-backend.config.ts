import { readFileSync } from "node:fs";
import { defineConfig, devices } from "@playwright/test";
import realBackend from "./playwright.real-backend.config";

const browser = process.env.E2E_CHROMIUM_BIN;
const marker = process.env.E2E_COMPOSED_BACKUP_ROOT_MARKER;
if (!process.argv.includes("--list")) {
  if (!marker || !/^[a-f0-9]{32}$/.test(marker) || readFileSync("/backup/.xirang-e2e", "utf8").trim() !== marker) {
    throw new Error("Mount a dedicated /backup fixture and write the matching E2E_COMPOSED_BACKUP_ROOT_MARKER to /backup/.xirang-e2e");
  }
}
const webServer = Array.isArray(realBackend.webServer) ? realBackend.webServer : [];

export default defineConfig({
  ...realBackend,
  testMatch: /composed-sources\.real\.ts/,
  use: { ...realBackend.use, trace: "retain-on-failure" },
  webServer: webServer.map((server) => server.command === "bash scripts/e2e-ssh.sh" ? {
    ...server,
    env: {
      ...server.env,
      BACKUP_ASSETS_ENABLED: "true",
      BACKUP_ASSETS_CONTENT_ALLOW_INSECURE_LOOPBACK: "true",
      BACKUP_ASSETS_PUBLICATION_RECONCILE_INTERVAL: "30s",
      BACKUP_ASSETS_REPOSITORY_RECONCILE_INTERVAL: "1m",
    },
  } : server),
  projects: [{ name: "chromium", use: {
    ...devices["Desktop Chrome"],
    ...(browser ? { launchOptions: { executablePath: browser } } : {}),
  } }],
});
