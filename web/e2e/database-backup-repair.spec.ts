import { expect, test } from "@playwright/test";
import { readFile } from "node:fs/promises";
import { createHash } from "node:crypto";
import zh from "../src/i18n/locales/zh";
import { markEvidenceStage } from "./run-evidence-reporter";
import { installWalkthroughEnvironment } from "./walkthrough/helpers";
import { installWalkthroughMocks } from "./walkthrough/mock-handlers";
import { standardPolicies, standardTasks } from "./walkthrough/mock-fixtures";
import { SCENARIOS } from "./walkthrough/scenarios.mjs";

// Avoid running both screenshot-heavy viewports in parallel in the same
// browser project. Each case still has its own context and retry outcome.
test.describe.configure({ mode: "default" });

for (const width of [390, 1440]) {
  test(`historical database backup after a node address change, explicit confirmation and diagnostic report at ${width}`, async ({ page }, info) => {
    markEvidenceStage(info, "repair-open");
    const scenario = SCENARIOS.find((s) => s.path === "/app/tasks" && s.role === "admin" && s.language === "zh" && s.viewport.width === width && s.theme === (width === 390 ? "dark" : "light"));
    if (!scenario) throw new Error("Missing task scenario");
    await installWalkthroughEnvironment(page, scenario);
    await installWalkthroughMocks(page, scenario);
    await page.route(/\/api\/v1\/policies(?:\?.*)?$/, (route) => route.fulfill({ json: {
      code: 200, data: [{ ...standardPolicies[0], app_profile: "docker-postgres" }],
    } }));
    const task = { ...standardTasks[0], name: "PostgreSQL", status: "failed", rsync_source: "/tmp/xirang-docker-pg-backup.sql", last_error: "legacy_fallback_blocked" };
    const writes: string[] = [];
    let ready = false;
    let enabled = true;
    let submitted = false;
    await page.route(/\/api\/v1\/tasks(?:\/1(?:\/(?:database-repair|runs|resume|trigger))?)?(?:\?.*)?$/, async (route) => {
      const request = route.request();
      const path = new URL(request.url()).pathname;
      if (request.method() === "POST") {
        writes.push(path);
        if (path.endsWith("/resume")) {
          expect(ready && !enabled).toBe(true);
          enabled = true;
          return route.fulfill({ json: { code: 200, data: {} } });
        }
        if (path.endsWith("/trigger")) {
          expect(ready && enabled && !submitted).toBe(true);
          expect(new URL(request.url()).searchParams.get("mode")).toBe("backup");
          submitted = true;
          return route.fulfill({ status: 202, json: { code: 202, data: { run_id: 26 } } });
        }
        expect(request.postDataJSON()).toEqual({ revision: "r1", resume_schedule: false });
        ready = true;
        enabled = false;
      }
      const success = { id: 6, task_id: 1, trigger_type: "manual", status: "success", created_at: "2026-11-30T13:22:33Z" };
      const failure = { id: 24, task_id: 1, trigger_type: "manual", status: "failed", legacy_reason: "rsync_export_requires_directory", created_at: "2026-12-24T12:00:00Z" };
      const runs = new URL(request.url()).searchParams.get("status") === "success" ? [success] : [failure, success];
      const current = { ...task, enabled, has_active_run: submitted, status: submitted ? "running" : "failed",
        last_finished_run_id: 24, last_finished_status: "failed", last_finished_at: failure.created_at,
        rsync_source: ready ? "" : task.rsync_source,
        database_repair: ready ? { state: "ready", ready_at: "2026-12-26T00:27:00Z", last_finished_relation: "before_repair" } : undefined };
      const data = path.endsWith("/database-repair") ? {
        task_id: 1, revision: "r1", state: ready ? "ready" : "available", reason: ready ? "" : "legacy_export_source",
        configuration_changed: !ready,
        current_hosts: { 1: "192.0.2.20" },
        old_copy: { status: "present", run_id: 6, size: 90674951, location: "/backup/old", integrity: "unchecked", configuration_changed: !ready },
        new_location: "/backup/new", app_profile: "docker-postgres", can_repair: !ready, can_resume: !ready,
        affected_task_ids: ready ? [] : [1], resumable_task_ids: ready ? [] : [1],
      } : path.endsWith("/runs") ? runs : path.endsWith("/tasks/1") ? current : [current];
      await route.fulfill({ json: Array.isArray(data)
        ? { code: 200, data, total: data.length, page: 1, page_size: 100 }
        : { code: 200, data } });
    });
    await page.goto("/app/tasks");
    const card = page.getByRole("article", { name: "PostgreSQL" });
    const repair = card.getByRole("button", { name: /修复配置/ });
    await expect(repair).toBeVisible();
    // The task row still carries the pass of run #6, which must not be shown as the result of the failure.
    await expect(card.getByText(zh.tasks.verifyPassed, { exact: true })).toHaveCount(0);
    for (const name of [zh.tasks.trigger, zh.tasks.triggerBackup, zh.tasks.retry, zh.tasks.resume]) {
      await expect(card.getByRole("button", { name, exact: true })).toHaveCount(0);
    }
    await repair.click();
    const dialog = page.getByRole("dialog");
    await expect(dialog).toContainText("192.0.2.20");
    await expect(dialog.getByText("/backup/old", { exact: true })).not.toBeVisible();
    const details = dialog.locator("summary").filter({ hasText: zh.databaseRepair.details });
    await details.click();
    await expect(dialog.getByText("/backup/old", { exact: true })).toBeVisible();
    await expect(dialog.getByText("/backup/new", { exact: true })).toBeVisible();
    await details.click();
    expect(await dialog.evaluate((el) => el.scrollWidth <= el.clientWidth + 1)).toBe(true);
    await page.screenshot({ path: info.outputPath("repair.png") });
    expect(writes).toEqual([]);
    if (width === 1440) {
      markEvidenceStage(info, "repair-old-copy");
      // Match the incident's size and the default gateway byte budget. The
      // browser must save exactly two parts as a single original attachment.
      const size = 90_674_951;
      const ranges: string[] = [];
      const etag = `"${"e".repeat(64)}"`;
      const url = "/api/v1/asset-content/dbc0ffee000000000000000000000006";
      await page.route("**/api/v1/tasks/1/database-repair/verify", (route) => route.fulfill({ json: { code: 200, data: {
        task_id: 1, revision: "r1", state: "available", reason: "legacy_export_source", can_repair: true, can_resume: true,
        affected_task_ids: [1], configuration_changed: true, resumable_task_ids: [1], app_profile: "docker-postgres",
        current_hosts: { 1: "192.0.2.20" }, new_location: "/backup/new",
        old_copy: { status: "present", size, run_id: 6, integrity: "passed", location: "/backup/old", configuration_changed: true },
      } } }));
      await page.route("**/api/v1/tasks/1/database-repair/artifact", (route) => route.fulfill({ json: { code: 200, data: { artifact_id: "a".repeat(32) } } }));
      await page.route("**/api/v1/auth/step-up", (route) => route.fulfill({ json: { code: 200, data: {
        proof: "eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxIn0.c2lnbmF0dXJl", expires_at: new Date(Date.now() + 300_000).toISOString(), proof_ttl_seconds: 300,
      } } }));
      await page.route("**/api/v1/database-backup-artifacts/*/delivery-ticket", (route) => route.fulfill({ json: { code: 200, data: {
        state: "ready", max_request_bytes: 67108864, max_cumulative_bytes: 536870912, max_requests: 256, filename: "database-backup.sql",
        ticket: { schema_version: 1, action: "download", content_url: url, renderer: "attachment", profile: "original_v1",
          content_type: "application/octet-stream", content_length: size, truncated: false, etag, last_modified: null,
          range: "single", classification: "unknown", expires_at: new Date(Date.now() + 120_000).toISOString(),
          idle_expires_at: new Date(Date.now() + 60_000).toISOString(), capability_reason: null, fallback_actions: [] },
      } } }));
      await page.route(`**${url}`, (route) => {
        ranges.push(route.request().headers().range);
        return route.continue();
      });
      await dialog.getByRole("button", { name: zh.databaseRepair.oldCopy.verify }).click();
      await dialog.getByRole("button", { name: zh.databaseRepair.oldCopy.download }).click();
      await page.getByLabel(zh.stepUp.codeLabel).fill("123456");
      const saved = page.waitForEvent("download");
      await page.getByRole("button", { name: zh.stepUp.verify }).click();
      const file = await saved;
      // The download can finish while the verification dialog is still animating out.
      await expect(page.getByRole("dialog", { name: zh.stepUp.title, exact: true })).toHaveCount(0);
      expect(file.suggestedFilename()).toBe("database-backup.sql");
      expect(ranges).toEqual(["bytes=0-67108863", "bytes=67108864-90674950"]);
      // SHA-256 of 67,108,864 bytes of 0x01 followed by 23,566,087 bytes of 0x02.
      expect(createHash("sha256").update(await readFile(await file.path())).digest("hex"))
        .toBe("579b42eb8c128aa0f36f019cdebc8a17936081eddc1c92001e6003fa98ce2470");
    }
    markEvidenceStage(info, "repair-submit");
    const confirm = dialog.getByRole("button", { name: zh.databaseRepair.confirm, exact: true });
    await expect(dialog).toContainText("192.0.2.20");
    await confirm.scrollIntoViewIfNeeded();
    await expect(dialog.getByRole("checkbox", { name: zh.databaseRepair.plan.resume })).toBeInViewport();
    await page.screenshot({ path: info.outputPath("schedule.png") });
    await confirm.click();
    await expect(dialog.getByRole("button", { name: zh.databaseRepair.enableTask })).toBeVisible();
    expect(writes).toEqual(["/api/v1/tasks/1/database-repair"]);
    await page.screenshot({ path: info.outputPath("paused.png") });
    markEvidenceStage(info, "repair-resume");
    await dialog.getByRole("button", { name: zh.databaseRepair.enableTask }).click();
    await expect(dialog.getByRole("button", { name: zh.databaseRepair.backupNow })).toBeVisible();
    expect(writes).toEqual(["/api/v1/tasks/1/database-repair", "/api/v1/tasks/1/resume"]);
    await expect(card.getByRole("button", { name: zh.tasks.retry, exact: true })).toHaveCount(0);
    await dialog.getByRole("button", { name: zh.databaseRepair.backupNow }).click();
    await expect(dialog).toContainText("#26");
    expect(writes).toEqual(["/api/v1/tasks/1/database-repair", "/api/v1/tasks/1/resume", "/api/v1/tasks/1/trigger"]);
    await page.keyboard.press("Escape");
    await page.reload();
    await expect(repair).toHaveCount(0);
    markEvidenceStage(info, "repair-report");
    await page.goto("/app/logs?task=1");
    await page.getByRole("button", { name: "诊断报告" }).click();
    const report = page.getByRole("textbox", { name: "诊断报告预览" });
    await expect(report).toHaveValue(/息壤任务诊断报告/);
    const text = await report.inputValue();
    expect(text).not.toContain("/backup/old");
    await page.screenshot({ path: info.outputPath("report.png") });
    const download = page.waitForEvent("download");
    await page.getByRole("button", { name: "下载 TXT" }).click();
    expect(await readFile(await (await download).path(), "utf8")).toBe(text);
  });
}
