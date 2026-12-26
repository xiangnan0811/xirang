import { expect, test, type Page } from "@playwright/test";

import en from "../src/i18n/locales/en";
import { login } from "./real-backend-session";

const service = en.backupAssets.service;
const READINESS = "/settings/backup-assets/ga/readiness";

type Report = {
  schema_version: number;
  requested: boolean;
  source: string;
  state: string;
  capabilities: Record<string, boolean>;
  optional_disabled: string[];
  issues: { code: string; task_ids: number[]; action: string }[];
  actions: string[];
};

async function api(page: Page, path: string, method = "GET", body?: unknown) {
  return page.evaluate(async ([target, verb, payload]) => {
    const response = await fetch(`/api/v1${target}`, {
      method: verb,
      headers: {
        Authorization: `Bearer ${sessionStorage.getItem("xirang-auth-token")}`,
        ...(payload === undefined ? {} : { "Content-Type": "application/json" }),
      },
      body: payload,
    });
    return { status: response.status, body: (await response.json().catch(() => null)) as { data?: unknown } | null };
  }, [path, method, body === undefined ? undefined : JSON.stringify(body)] as const);
}

async function report(page: Page): Promise<Report> {
  const { status, body } = await api(page, READINESS);
  expect(status).toBe(200);
  return body?.data as Report;
}

// The shared runtime keeps one database for the whole run, so this always leaves the override removed.
test.afterEach(async ({ page }) => {
  await api(page, "/settings/backup_assets.enabled", "DELETE").catch(() => undefined);
});

test("a new installation runs without setup, honours an explicit off across reloads and turns back on", async ({ page }) => {
  await login(page);
  // Nothing configured the feature, so the default asks for it; no acknowledgement exists any more.
  const initial = await report(page);
  expect(initial).toMatchObject({ schema_version: 2, requested: true, source: "default" });
  expect(initial).not.toHaveProperty("acknowledged_digest");
  expect(initial).not.toHaveProperty("can_enable");
  expect((await api(page, "/settings/backup-assets/ga/acknowledge", "POST", { digest: "a".repeat(64) })).status).toBe(404);
  await expect.poll(async () => (await report(page)).state, { timeout: 60_000 }).toBe("running");
  const live = await report(page);
  expect(live.capabilities).toMatchObject({ browse: true, search: true, publication: true });
  // Nothing turns the optional features on by default, so a running service names them as off, not as failing.
  expect([...live.optional_disabled].sort()).toEqual(["export", "recovery"]);

  await page.goto("/app/backups/overview#backup-assets-ga");
  const panel = page.locator("#backup-assets-ga");
  // Whatever the environment allows, the page shows exactly the state the server reports.
  await expect(panel).toHaveAttribute("data-state", (await report(page)).state);
  await expect(panel.getByText(service.turnedOff, { exact: true })).toBeVisible();

  await page.goto("/app/backups/overview#backup-assets-settings");
  const toggle = page.getByRole("switch", { name: service.settings.switchLabel });
  await expect(toggle).toBeChecked();
  await toggle.click();
  await page.getByRole("alertdialog").getByRole("button", { name: service.settings.disable, exact: true }).click();
  await expect(panel).toHaveAttribute("data-state", "disabled", { timeout: 30_000 });
  expect(await report(page)).toMatchObject({ requested: false, source: "db", state: "disabled" });

  await page.reload();
  await expect(panel).toHaveAttribute("data-state", "disabled");
  await page.goto("/app/backups/data");
  await expect(page.getByTestId("backup-assets-status-notice")).toHaveAttribute("data-state", "disabled");

  await page.getByRole("button", { name: service.enable, exact: true }).click();
  await expect.poll(async () => (await report(page)).requested, { timeout: 30_000 }).toBe(true);
  await expect.poll(async () => (await report(page)).state, { timeout: 60_000 }).toBe("running");
  await expect(page.getByTestId("backup-assets-status-notice")).toHaveCount(0);
  expect((await api(page, "/backup-file-sources/nodes")).status).toBe(200);
});
