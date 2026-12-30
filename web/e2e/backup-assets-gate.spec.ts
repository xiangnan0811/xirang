import { expect, test, type Locator, type Page } from "@playwright/test";

import fixture from "../src/lib/api/__fixtures__/backup-assets.fixture.json" with { type: "json" };
import en from "../src/i18n/locales/en";
import zh from "../src/i18n/locales/zh";
import { markEvidenceStage } from "./run-evidence-reporter";

const fileSourceNodeId = 17;
const fileSourceSetId = "12121212121212121212121212121212";
const liveRoute =
  `/app/backups/data?nodeId=${fileSourceNodeId}&backupSetId=${fileSourceSetId}` +
  `&repositoryId=${fixture.ids.onlineRepository}&taskId=71` +
  `&recoveryPointId=${fixture.ids.onlineRecoveryPoint}`;

async function seedSession(page: Page, language: "zh" | "en" = "zh", role: "admin" | "operator" = "admin") {
  await page.addInitScript(({ selectedLanguage, selectedRole }) => {
    if (window.location.pathname === "/login") return;
    sessionStorage.setItem("xirang-auth-token", `e2e-${selectedRole}-token`);
    sessionStorage.setItem("xirang-username", selectedRole);
    sessionStorage.setItem("xirang-role", selectedRole);
    sessionStorage.setItem("xirang-user-id", "1");
    sessionStorage.setItem("xirang-totp-enabled", "true");
    localStorage.setItem("xirang.language", selectedLanguage);
    localStorage.setItem(
      "xirang.setup-wizard",
      JSON.stringify({ completed: true, dismissed: true, currentStep: 0 })
    );
  }, { selectedLanguage: language, selectedRole: role });
}

function envelope(data: unknown, status = 200) {
  return {
    status,
    contentType: "application/json",
    body: JSON.stringify({ code: status === 200 ? 0 : status, message: status === 200 ? "ok" : "unavailable", data }),
  };
}

/**
 * The admin shell's own guided-restore reads (the bell's unread outcomes and the restore list): nothing unread
 * and nothing listed. Null for any other request.
 */
function ownGuidedRecoveriesReply(url: URL, method: string) {
  if (method !== "GET") return null;
  if (url.pathname === "/api/v1/recovery-jobs/notifications") {
    return envelope({ schema_version: 1, unread_count: 0, items: [] });
  }
  if (url.pathname === "/api/v1/recovery-jobs") return envelope({ schema_version: 1, active_count: 0, items: [] });
  return null;
}

async function expectPreviewFrameToFillViewport(viewport: Locator, label: string) {
  await expect.poll(
    () => viewport.evaluate((node) => {
      const frame = node.querySelector("iframe");
      if (!(frame instanceof HTMLIFrameElement)) return 1_000_000;

      const style = window.getComputedStyle(node);
      const verticalInset =
        (Number.parseFloat(style.paddingTop) || 0) +
        (Number.parseFloat(style.paddingBottom) || 0);
      const availableHeight = node.getBoundingClientRect().height - verticalInset;
      return Math.abs(availableHeight - frame.getBoundingClientRect().height);
    }),
    { message: `${label} preview frame should fill the viewport content box` },
  ).toBeLessThanOrEqual(1);
}

async function mockClosedFeature(page: Page) {
  await page.route("**/api/v1/**", async (route) => {
    const url = route.request().url();
    const own = ownGuidedRecoveriesReply(new URL(url), route.request().method());
    if (own) {
      await route.fulfill(own);
      return;
    }
    if (url.includes("/me/onboarded")) {
      await route.fulfill(envelope({ ok: true }));
      return;
    }
    if (url.includes("/auth/me") || url.includes("/auth/captcha")) {
      await route.fulfill(envelope({ id: 1, username: "admin", role: "admin", totp_enabled: true, onboarded: true }));
      return;
    }
    if (
      url.includes("/backup-file-sources/") ||
      url.includes("/backup-repositories") ||
      url.includes("/asset-search")
    ) {
      await route.fulfill(
        envelope({ reason: { code: "feature_disabled", params: {} } }, 503)
      );
      return;
    }
    await route.fulfill(envelope({}));
  });
}

const guidedRepo = {
  ...fixture.repositories[0], provider_kind: "rsync", version_mode: "full_copy_tree", immutability_level: "xirang_managed",
  capabilities: { ...fixture.repositories[0].capabilities, native_history: false },
};

async function mockLiveFeature(page: Page, mode: "default" | "guided" | "composed" | "unknown-proof" = "default", partialSearch = false) {
  const guided = mode !== "default";
  const composed = mode === "composed" || mode === "unknown-proof";
  const onlinePoints = guided ? fixture.recoveryPoints.online.map((point) => ({
    ...point, semantics: "xirang_manifest", immutability_level: "xirang_managed", capabilities: guidedRepo.capabilities,
    // A legacy response without a proof flag must still handle a refusal from the server.
    composed_source: composed, recovery_enabled: true,
    ...(mode === "unknown-proof" ? {} : { source_proof_stored: true }),
  })) : fixture.recoveryPoints.online;
  await page.route("**/api/v1/**", async (route) => {
    const url = route.request().url();
    const method = route.request().method();
    const parsed = new URL(url);
    const own = ownGuidedRecoveriesReply(parsed, method);
    if (own) {
      await route.fulfill(own);
      return;
    }
    if (url.includes("/me/onboarded")) {
      await route.fulfill(envelope({ ok: true }));
      return;
    }
    if (url.includes("/auth/me") || url.includes("/auth/captcha")) {
      await route.fulfill(envelope({ id: 1, username: "admin", role: "admin", totp_enabled: true, onboarded: true }));
      return;
    }
    if (/\/recovery-plans\/[^/]+\/guided-(job|preflight)$/.test(new URL(url).pathname)) {
      throw new Error(`Unexpected guided lookup: ${method} ${new URL(url).pathname}`);
    }
    if (composed && method === "POST" && url.endsWith(`/recovery-points/${fixture.ids.onlineRecoveryPoint}/composed-sources`)) {
      const point = onlinePoints[0];
      const output = fixture.entries[2];
      const catalog_generation_id = point.catalog.generation.id;
      expect(route.request().postDataJSON()).toEqual({ schema_version: 1, catalog_generation_id });
      await route.fulfill(envelope({
        schema_version: 1, recovery_point_id: point.id, catalog_generation_id,
        sources: [{
          id: "project", kind: "files", output: output.name, output_type: output.entry_type,
          captured_at: point.captured_at, verified: true, parent_ref: null,
          output_ref: { recovery_point_id: point.id, entry_id: output.entry_id },
        }],
      }));
      return;
    }
    if (url.includes(`/backup-file-sources/nodes/${fileSourceNodeId}/sets`)) {
      await route.fulfill(envelope({
        items: [{
          backup_set_id: fileSourceSetId,
          node_id: fileSourceNodeId,
          display_label: "合成夜间备份 · Synthetic nightly archive",
          lineage_kind: "task",
          version_count: 1,
          latest_retained_at: "2026-07-19T00:05:00Z",
          catalog_coverage: "complete",
          browse_state: "browsable",
        }],
        next_cursor: null,
      }));
      return;
    }
    if (url.includes(`/backup-file-sources/sets/${fileSourceSetId}/versions`)) {
      await route.fulfill(envelope({
        items: [{
          recovery_point_id: fixture.ids.onlineRecoveryPoint,
          repository_id: fixture.ids.onlineRepository,
          producing_task_id: 71,
          captured_at: "2026-07-19T00:00:00Z",
          committed_at: "2026-07-19T00:05:00Z",
          created_at: "2026-07-19T00:00:00Z",
          lifecycle_state: "committed",
          catalog_coverage: "complete",
          browse_state: "browsable",
          content_availability: { available: true, reason: null },
          entry_count: 240,
          logical_bytes: 8388608,
          permissions: { list: true, preview: false, download: false },
        }],
        next_cursor: null,
      }));
      return;
    }
    if (url.includes("/backup-file-sources/nodes")) {
      await route.fulfill(envelope({
        items: [{
          node_id: fileSourceNodeId,
          display_name: "合成节点 · Synthetic node",
          backup_set_count: 1,
          retained_version_count: 1,
          latest_retained_at: "2026-07-19T00:05:00Z",
          catalog_coverage: "complete",
          browse_state: "browsable",
        }],
        next_cursor: null,
      }));
      return;
    }
    if (method === "POST" && url.includes("/asset-search")) {
      const partial = partialSearch;
      partialSearch = false;
      await route.fulfill(
        envelope({
          query_generation: "d".repeat(64),
          indexes: [
            {
              recovery_point_id: fixture.ids.onlineRecoveryPoint,
              catalog_generation_id: "10101010101010101010101010101010",
              search_generation_id: "40404040404040404040404040404040",
              projection_revision: 1,
              coverage: partial ? "partial" : "complete",
              staleness: "fresh",
            },
          ],
          items: fixture.entries.slice(0, 2).map((asset) => ({
            ref: { recovery_point_id: asset.recovery_point_id, entry_id: asset.entry_id },
            asset,
            hit_fields: ["name"],
            score: 100,
            snippet: null,
          })),
          next_cursor: null,
          total: partial ? null : 2,
          total_relation: partial ? "unavailable" : "exact",
          authoritative_empty: false,
          coverage: { status: partial ? "partial" : "complete" },
          suggestions: [],
          capabilities: { metadata: true, content: false },
          permissions: { list: true, secret_reveal: false },
        })
      );
      return;
    }
    if (method === "POST" && url.includes("/preview-source")) {
      await route.fulfill(envelope(fixture.recoveryPoints.online[0].catalog));
      return;
    }
    if (method === "POST" && url.includes("/delivery-tickets")) {
      const download = route.request().postDataJSON().action === "download";
      await route.fulfill(
        envelope({
          schema_version: 1,
          content_url: `/api/v1/asset-content/${(download ? "6" : "5").repeat(32)}`,
          action: download ? "download" : "preview",
          renderer: download ? "attachment" : "plain_text",
          profile: download ? "original_v1" : "text_v2",
          content_type: download ? "application/octet-stream" : "text/plain; charset=utf-8",
          content_length: download ? 8192 : 128,
          truncated: false,
          etag: download ? `"${"f".repeat(64)}"` : '"e2e-ticket-v1"',
          last_modified: "2026-07-19T00:00:00Z",
          range: "none",
          classification: "non_secret",
          expires_at: new Date(Date.now() + 10 * 60 * 1000).toISOString(),
          idle_expires_at: new Date(Date.now() + 5 * 60 * 1000).toISOString(),
          capability_reason: null,
          fallback_actions: [],
        })
      );
      return;
    }
    if (url.includes("/asset-content/")) {
      if (url.endsWith("6".repeat(32))) {
        await route.continue();
        return;
      }
      await route.fulfill({
        status: 200,
        contentType: "text/plain; charset=utf-8",
        body: "Synthetic escaped preview fixture",
      });
      return;
    }
    if (url.includes("/backup-repositories/") && url.includes("/recovery-points")) {
      await route.fulfill(envelope({ items: onlinePoints, next_cursor: null }));
      return;
    }
    if (method === "GET" && /^\/api\/v1\/backup-repositories\/[0-9a-f]{32}\/import-candidates$/.test(parsed.pathname)) {
      await route.fulfill(envelope({ items: [], next_cursor: null }));
      return;
    }
    if (method === "GET" && parsed.pathname === "/api/v1/backup-repositories") {
      await route.fulfill(envelope({ items: guided ? [guidedRepo] : fixture.repositories, next_cursor: null }));
      return;
    }
    if (url.includes("/recovery-points/") && url.includes("/catalog-status")) {
      await route.fulfill(envelope(fixture.recoveryPoints.online[0].catalog));
      return;
    }
    const entryMatch = url.match(/\/recovery-points\/[0-9a-f]{32}\/entries\/([0-9a-f]{64})/);
    if (entryMatch) {
      const entry = fixture.entries.find((candidate) => candidate.entry_id === entryMatch[1]);
      await route.fulfill(entry ? envelope(entry) : envelope(null, 404));
      return;
    }
    if (url.includes("/recovery-points/") && url.includes("/entries")) {
      const parentEntryId = new URL(url).searchParams.get("parent");
      await route.fulfill(envelope(parentEntryId === fixture.ids.directoryEntry
        ? {
            items: [],
            next_cursor: null,
            directory: {
              current: {
                recovery_point_id: fixture.ids.onlineRecoveryPoint,
                entry_id: fixture.ids.directoryEntry,
                name: "synthetic-directory",
              },
              parent: null,
              breadcrumb: [{
                recovery_point_id: fixture.ids.onlineRecoveryPoint,
                entry_id: fixture.ids.directoryEntry,
                name: "synthetic-directory",
              }],
            },
          }
        : {
            items: fixture.entries,
            next_cursor: null,
            directory: { current: null, parent: null, breadcrumb: [] },
          }));
      return;
    }
    if (url.includes("/recovery-points/") && url.includes("/evidence")) {
      await route.fulfill(envelope(fixture.evidence));
      return;
    }
    if (/\/recovery-points\/[0-9a-f]{32}$/.test(url)) {
      await route.fulfill(envelope(onlinePoints[0]));
      return;
    }
    if (
      url.includes("/asset-saved-searches") ||
      url.includes("/asset-favorites") ||
      url.includes("/asset-tags") ||
      url.includes("/asset-recent")
    ) {
      await route.fulfill(envelope({ items: [], next_cursor: null }));
      return;
    }
    await route.fulfill(envelope({}));
  });
}

function paginatedEnvelope(data: unknown[]) {
  return {
    status: 200,
    contentType: "application/json",
    body: JSON.stringify({
      code: 0,
      message: "ok",
      data,
      total: data.length,
      page: 1,
      page_size: 20,
    }),
  };
}

function tooltipTask(id: number, name: string, executorType = "rsync") {
  return {
    id,
    name,
    status: executorType === "rsync" ? "retrying" : "success",
    node_id: 17,
    node: { id: 17, name: "Synthetic node" },
    executor_type: executorType,
    enabled: true,
    rsync_publication: executorType === "rsync"
      ? {
          mode: "legacy_mutable",
          state: "legacy",
          reason_code: "legacy",
          capability_revision: 1,
          task_revision: "1",
          seed_full_copy_required: false,
        }
      : undefined,
  };
}

async function mockTasksTooltip(page: Page) {
  const tasks = [
    tooltipTask(904, "tooltip-first"),
    tooltipTask(903, "filler-one", "command"),
    tooltipTask(902, "filler-two", "command"),
    tooltipTask(901, "tooltip-last"),
  ];

  await page.route("**/api/v1/**", async (route) => {
    const url = new URL(route.request().url());
    const own = ownGuidedRecoveriesReply(url, route.request().method());
    if (own) {
      await route.fulfill(own);
      return;
    }
    if (url.pathname.endsWith("/me/onboarded")) {
      await route.fulfill(envelope({ ok: true }));
      return;
    }
    if (url.pathname.endsWith("/auth/me") || url.pathname.endsWith("/auth/captcha")) {
      await route.fulfill(envelope({ id: 1, username: "admin", role: "admin", totp_enabled: true, onboarded: true }));
      return;
    }
    if (url.pathname === "/api/v1/tasks") {
      await route.fulfill(paginatedEnvelope(tasks));
      return;
    }
    if (url.pathname === "/api/v1/nodes" || url.pathname === "/api/v1/policies") {
      await route.fulfill(envelope([]));
      return;
    }
    await route.fulfill(envelope({}));
  });
}

async function mockEmptyFileSources(
  page: Page,
  role: "admin" | "operator",
  options?: { tasks?: unknown[] },
) {
  const tasks = options?.tasks ?? [{ ...tooltipTask(905, "legacy-rsync"), status: "success" }];

  await page.route("**/api/v1/**", async (route) => {
    const url = new URL(route.request().url());
    const own = ownGuidedRecoveriesReply(url, route.request().method());
    if (own) {
      await route.fulfill(own);
      return;
    }
    if (url.pathname.endsWith("/me/onboarded")) {
      await route.fulfill(envelope({ ok: true }));
      return;
    }
    if (url.pathname.endsWith("/auth/me") || url.pathname.endsWith("/auth/captcha")) {
      await route.fulfill(envelope({ id: 1, username: role, role, totp_enabled: true, onboarded: true }));
      return;
    }
    if (url.pathname.endsWith("/backup-file-sources/nodes") || url.pathname.endsWith("/backup-repositories")) {
      await route.fulfill(envelope({ items: [], next_cursor: null }));
      return;
    }
    if (url.pathname === "/api/v1/tasks") {
      await route.fulfill(paginatedEnvelope(tasks));
      return;
    }
    if (url.pathname === "/api/v1/nodes" || url.pathname === "/api/v1/policies") {
      await route.fulfill(envelope([]));
      return;
    }
    await route.fulfill(envelope({}));
  });
}

test("closed FeatureLive does not open a searchable workspace", async ({ page }) => {
  await seedSession(page);
  await mockClosedFeature(page);
  await page.goto("/app/backups/data");
  await expect(page.getByText(zh.backupAssets.sources.serviceUnavailable)).toBeVisible();
  await expect(page.getByRole("searchbox")).toHaveCount(0);
});

const transportKey = "backup_assets.content_allow_insecure_private_network";
const serviceCapabilities = {
  browse: false, search: false, content: false, publication: false, recovery: false, export: false, retention: false,
};
function serviceStatus(overrides: Record<string, unknown>) {
  return {
    schema_version: 2, requested: true, source: "default", state: "running",
    capabilities: Object.fromEntries(Object.keys(serviceCapabilities).map((name) => [name, true])),
    optional_disabled: [], issues: [], last_checked_at: "2026-12-26T08:00:00Z", retrying: false, actions: ["disable", "retry"],
    class: "existing", status: "ready", inventory_complete: true, inventory_digest: "a".repeat(64),
    export_root_valid: true, key_domains_ready: true, worker_optional: true,
    counts: { candidates: 1, conflicts: 0, unsupported: 0, capability_gaps: 1 }, conflicts: [], ...overrides,
  };
}

for (const scenario of [
  { language: "zh" as const, copy: zh, width: 1280 },
  { language: "en" as const, copy: en, width: 390 },
]) {
  test(`backup file service explains, links and recovers without a confirmation step in ${scenario.language} at ${scenario.width}px`, async ({ page }) => {
    const service = scenario.copy.backupAssets.service;
    await page.setViewportSize({ width: scenario.width, height: 844 });
    await seedSession(page, scenario.language);
    await mockEmptyFileSources(page, "admin");
    let requested = true;
    let refuse = true;
    const writes: unknown[] = [];
    let activeRestoreReads = 0;
    page.on("request", (request) => {
      if (new URL(request.url()).pathname === "/api/v1/recovery-jobs") activeRestoreReads += 1;
    });
    await page.route("**/settings/backup-assets/ga/**", (route) => route.fulfill(envelope(requested
      ? serviceStatus({
        state: "partial",
        capabilities: { ...serviceStatus({}).capabilities, recovery: false, export: false },
        optional_disabled: ["recovery", "export"],
        issues: [
          { code: "unsupported", task_ids: [906], action: "none" },
          { code: "backup_blocked", task_ids: [905], action: "tasks" },
        ],
      })
      : serviceStatus({ state: "disabled", requested: false, source: "db", capabilities: serviceCapabilities, actions: ["enable"] }))));
    await page.route("**/api/v1/settings", (route) => {
      if (route.request().method() !== "PUT") {
        return route.fulfill(envelope({
          definitions: [{
            key: transportKey, env_var: "BACKUP_ASSETS_CONTENT_ALLOW_INSECURE_PRIVATE_NETWORK", code_default: "false",
            type: "bool", category: "backup_assets",
          }],
          values: { [transportKey]: { value: "false", source: "default", updated_at: null } },
        }));
      }
      const body = route.request().postDataJSON() as Record<string, string>;
      writes.push(body);
      const enable = body["backup_assets.enabled"] === "true";
      if (enable && refuse) {
        refuse = false;
        return route.fulfill(envelope(null, 409));
      }
      requested = enable;
      return route.fulfill(envelope(null));
    });

    await page.goto("/app/backups/overview#backup-assets-ga");
    const panel = page.locator("#backup-assets-ga");
    await expect(panel).toHaveAttribute("data-state", "partial");
    await expect(panel.getByText(service.title, { exact: true })).toBeFocused();
    await expect(panel.locator("[data-issue]").first()).toHaveAttribute("data-issue", "backup_blocked");
    await expect(page.getByRole("button", { name: /确认清单|Acknowledge/ })).toHaveCount(0);
    // Features left off are not reported as failing, and nothing asks for restores the server would refuse.
    await expect(panel.getByText(service.turnedOff, { exact: true })).toBeVisible();
    await expect(panel.getByText(service.unavailable, { exact: true })).toHaveCount(0);
    await expect(page.getByRole("link", { name: scenario.copy.backups.overview.openRecovery })).toBeVisible();
    expect(activeRestoreReads).toBe(0);

    const settings = page.locator("details").filter({ has: page.locator("#backup-assets-settings") }).first();
    await expect(settings).not.toHaveAttribute("open", "");
    await settings.locator("summary").first().press("Enter");
    const toggle = page.getByRole("switch", { name: service.settings.switchLabel });
    // The closed inner disclosure must not look open because the outer one is.
    const details = settings.locator("details");
    const arrow = details.locator("summary svg");
    await expect(arrow).toHaveCSS("rotate", "none");
    await details.locator("summary").press("Enter");
    await expect(arrow).toHaveCSS("rotate", "90deg");
    // The drawn track is 22px high; 20px from its centre still belongs to the switch.
    expect(await toggle.evaluate((element) => {
      element.scrollIntoView({ block: "center" });
      const box = element.getBoundingClientRect();
      return [-20, 20].every((offset) =>
        document.elementFromPoint(box.left + box.width / 2, box.top + box.height / 2 + offset) === element);
    })).toBe(true);
    await toggle.focus();
    await toggle.press("Space");
    await page.getByRole("alertdialog").getByRole("button", { name: service.settings.disable, exact: true }).click();
    await expect(panel).toHaveAttribute("data-state", "disabled");
    await expect(toggle).not.toBeChecked();

    await panel.getByRole("button", { name: service.enable, exact: true }).click();
    await expect(panel.getByText(service.outcome.setting.conflict)).toBeVisible();
    await expect(panel).toHaveAttribute("data-state", "disabled");
    await panel.getByRole("button", { name: service.enable, exact: true }).click();
    await expect(panel).toHaveAttribute("data-state", "partial");
    expect(writes).toEqual(["false", "true", "true"].map((value) => ({ "backup_assets.enabled": value })));
    expect(await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth)).toBe(true);

    // A link to the last setting lands on it, both within the page and after a reload.
    const transportHeading = page.locator("#backup-assets-content-transport").getByRole("heading");
    await page.evaluate(() => { window.location.hash = "backup-assets-content-transport"; });
    await expect(transportHeading).toBeFocused();
    await expect(transportHeading).toBeInViewport();
    await page.reload();
    await expect(transportHeading).toBeFocused();
    await expect(page.getByRole("switch", { name: scenario.copy.backupAssets.transport.switchLabel })).toBeInViewport();

    await panel.getByRole("link", { name: new RegExp(service.openTasks) }).click();
    await expect(page).toHaveURL(/\/app\/tasks\?taskIds=905$/);
    await expect(page.getByTestId("task-backup-files-impact").filter({ visible: true })).toContainText(service.taskIssue.backup_blocked);
  });
}

test("full logs return to both batch receipts in the same session", async ({ page }) => {
  await seedSession(page);
  // Full run logs use a snapshot. Keep any live task stream during the route transition on the fixture origin.
  await page.routeWebSocket(/\/api\/v1\/ws\/logs(?:\?.*)?$/, (socket) => {
    socket.onMessage((message) => {
      if (typeof message === "string" && JSON.parse(message).type === "ping") socket.send("pong");
    });
  });
  const tasks = [905, 906].map((id) => ({ ...tooltipTask(id, "backup-" + id), status: "success", revision: "1" }));
  await mockEmptyFileSources(page, "admin", { tasks });
  await page.route(/\/api\/v1\/nodes(?:\?.*)?$/, (route) => route.fulfill(envelope([{ id: 17, name: "test-node", status: "online" }])));
  await page.route("**/credential-access-grants/task-batch-trigger", (route) => route.fulfill(envelope([])));
  await page.route("**/tasks/batch-trigger", (route) => route.fulfill(envelope({ total: 2, results: [
    { task_id: 905, run_id: 77 }, { task_id: 906, error: "该任务正在执行中，请勿重复触发" },
  ] })));
  await page.route("**/task-runs/77", (route) => route.fulfill(envelope({ id: 77, task_id: 905, status: "success", trigger_type: "manual" })));
  await page.route("**/task-runs/77/logs?*", (route) => route.fulfill(envelope([])));
  await page.goto("/app/tasks");
  for (const task of tasks) await page.getByRole("checkbox", { name: "选择任务 " + task.name }).check();
  await page.getByRole("button", { name: /批量操作/ }).click();
  await page.getByRole("menuitem", { name: "触发 2 个任务" }).click();
  await page.getByRole("alertdialog").getByRole("button", { name: "触发 2 个任务" }).click();
  const receipts = page.getByRole("region", { name: zh.tasks.runReceipts.title });
  await receipts.getByRole("button", { name: zh.tasks.storageReview.logs }).click();
  await page.getByRole("dialog").getByRole("link", { name: zh.taskRunDetail.viewFullRunLogs }).click();
  await expect(page).toHaveURL(/logs\?task=905&run=77$/);
  await expect(page.getByRole("dialog")).toHaveCount(0);
  await expect(page.getByText(zh.tasks.executionGuidance.logs)).toBeVisible();
  await page.getByRole("link", { name: zh.tasks.executionGuidance.currentTask }).click();
  await expect(receipts.getByText("运行 #77")).toBeVisible();
  await expect(receipts.getByText(zh.taskErrors.alreadyRunning)).toBeVisible();
});

test("task creation and batch outages keep the goal and read back without replay", async ({ page }) => {
  await seedSession(page);
  const task = { ...tooltipTask(905, "RSSHub"), status: "success", revision: "1" };
  await mockEmptyFileSources(page, "admin", { tasks: [task] });
  const writes: string[] = [];
  await page.route(/\/api\/v1\/nodes(?:\?.*)?$/, (route) => route.fulfill(envelope([{ id: 17, name: "test-node", status: "online" }])));
  await page.route(/\/api\/v1\/tasks(?:\?.*)?$/, (route) => {
    if (route.request().method() !== "POST") return route.fulfill(paginatedEnvelope([task]));
    writes.push("create");
    return route.abort("connectionreset");
  });
  await page.route("**/credential-access-grants/task-batch-trigger", (route) => route.fulfill(envelope([])));
  await page.route("**/tasks/batch-trigger", (route) => {
    writes.push("batch");
    return route.abort("connectionreset");
  });
  await page.route("**/tasks/905/runs?*", (route) => route.fulfill(paginatedEnvelope([{ id: 99, task_id: 905, status: "success", trigger_type: "cron" }])));
  await page.goto("/app/tasks");
  await page.getByRole("button", { name: "新建任务" }).first().click();
  const dialog = page.getByRole("dialog");
  await dialog.getByLabel("任务名称").fill("RSSHub");
  await dialog.getByLabel("数据在哪台节点上").selectOption("17");
  await dialog.getByLabel("要备份的目录").fill("/data");
  await dialog.getByRole("button", { name: "创建任务" }).click();
  await expect(dialog.getByText(zh.tasks.createRecovery.matches)).toBeVisible();
  await expect(dialog.getByRole("button", { name: "创建任务" })).toBeDisabled();
  await dialog.getByRole("button", { name: zh.tasks.createRecovery.continue }).click();
  await expect(dialog.getByLabel("任务名称")).toHaveValue("RSSHub");
  await page.keyboard.press("Escape");
  await page.getByRole("alertdialog").getByRole("button", { name: "放弃修改" }).click();
  await expect(dialog).toHaveCount(0);
  await page.getByRole("checkbox", { name: "选择任务 RSSHub" }).check();
  await page.getByRole("button", { name: /批量操作/ }).click();
  await page.getByRole("menuitem", { name: "触发 1 个任务" }).click();
  await page.getByRole("alertdialog").getByRole("button", { name: "触发 1 个任务" }).click();
  const receipts = page.getByRole("region", { name: zh.tasks.runReceipts.title });
  await expect(receipts.getByText(/最近的历史记录.*#99/)).toBeVisible();
  await expect(receipts.getByText(zh.tasks.runReceipts.status.unknown, { exact: true })).toBeVisible();
  expect(writes).toEqual(["create", "batch"]);
});

for (const language of ["zh", "en"] as const) {
  test(`protected task continues only by explicit choice in ${language}`, async ({ page }) => {
    const copy = language === "zh" ? zh : en;
    await page.setViewportSize({ width: language === "zh" ? 390 : 320, height: 844 });
    await seedSession(page, language);
    const tasks = ["Asspp", "TTRSS", "RSSHub"].map((name, index) => ({
      ...tooltipTask(index + 5, name), revision: "1", rsync_source: `/source/${name}`, rsync_target: `/backup/${name}`,
      status: index === 2 ? "failed" : "success",
      last_error: index === 2 ? "backup asset operation forbidden: legacy_fallback_blocked" : "",
    }));
    await mockEmptyFileSources(page, "admin", { tasks });
    await page.route(/\/api\/v1\/alerts(?:\?.*)?$/, (route) => route.fulfill(paginatedEnvelope(tasks.map(({ id }) => ({
      id, task_id: id, node_id: 0, node_name: "localhost", policy_name: "", severity: "warning", status: "open",
      error_code: `XR-ASSET-AUTO-TASK-${id}`, message: `任务 #${id} 的备份可能被阻止，请核对仓库关联。`,
      retryable: false, triggered_at: "2026-12-26T08:00:00Z",
    })))));
    let linked = false;
    await page.route("**/settings/backup-assets/ga/readiness", (route) => route.fulfill(envelope(serviceStatus({
      issues: ["unlinked", "backup_blocked"].map((code) => ({ code, action: "tasks", task_ids: linked ? [5, 6] : [5, 6, 7] })),
    }))));
    const writes: string[] = [];
    const repairs: string[] = [];
    page.on("request", (request) => {
      const path = new URL(request.url()).pathname;
      if (/^\/api\/v1\/tasks\/\d+\/database-repair$/.test(path)) repairs.push(path);
      if (request.method() !== "GET" && /^\/api\/v1\/(tasks|alerts|backup-repositories)\b/.test(path)) writes.push(path);
    });
    for (const [index, task] of tasks.entries()) {
      await page.route(`**/tasks/${task.id}`, (route) => route.fulfill(envelope(tasks[index])));
    }
    await page.goto("/app/notifications");
    for (const task of tasks) {
      const link = page.locator(`a[href="/app/tasks?taskIds=${task.id}"]:visible`);
      await expect(link).toHaveAccessibleName(copy.tasks.executionGuidance.alertTask);
      await link.focus();
      await page.keyboard.press("Enter");
      await expect(page).toHaveURL(new RegExp(`/app/tasks\\?taskIds=${task.id}$`));
      const opener = page.getByRole("button", { name: new RegExp(copy.tasks.linkBackup) });
      await expect(opener).toHaveAccessibleName(new RegExp(task.name));
      await opener.press("Enter");
      const dialog = page.getByRole("dialog");
      await expect(dialog.getByText(task.rsync_target, { exact: true })).toBeVisible();
      await expect(dialog.getByRole("radio", { name: copy.tasks.linkContinue.linkOnly })).toBeChecked();
      await page.keyboard.press("Tab");
      await expect(dialog.locator(":focus")).toHaveCount(1);
      await page.keyboard.press("Escape");
      await expect(opener).toBeFocused();
      await page.goBack();
      await expect(link).toBeVisible();
    }
    expect(writes).toEqual([]);
    expect(repairs).toEqual([]);
    const continueNow = language === "zh";
    await page.setViewportSize({ width: continueNow ? 1280 : 390, height: 844 });
    const task = tasks[2];
    const triggers: string[] = [];
    const capabilities = { ...fixture.repositories[0].capabilities, diff: false, native_history: false };
    const point = { ...fixture.recoveryPoints.online[0], lineage: { producing_task_id: task.id }, semantics: "mutable_head",
      state: "observed", immutability_level: "mutable", manifest_digest: "", entry_count: 0, logical_bytes: 0,
      captured_at: null, committed_at: null, capabilities, producing_task_name: "RSSHub" };
    await page.route("**/backup-repositories/connect", async (route) => {
      expect(route.request().postDataJSON()).toEqual({ task_id: task.id, expected_revision: "1" });
      linked = true;
      const publication = { ...task.rsync_publication, preview_recovery_point_id: point.id, preview_browse_state: "indexing" };
      tasks[2] = { ...task, rsync_publication: { ...task.rsync_publication!, ...publication } };
      await route.fulfill(envelope({ repository: { ...fixture.repositories[0], provider_kind: "rsync", version_mode: "mutable_head",
        immutability_level: "mutable", capabilities, lineages: [{ ...fixture.repositories[0].lineages[0], task_id: task.id,
          task_name: "RSSHub", publication_mode: "legacy_mutable" }] }, mutable_point: point }));
    });
    await page.route("**/recovery-points/*/catalog-status", (route) => route.fulfill(envelope(point.catalog)));
    await page.route(`**/tasks/${task.id}/trigger**`, (route) => {
      triggers.push(new URL(route.request().url()).search);
      return route.fulfill(envelope({ run_id: 77 }, 202));
    });
    await page.route("**/task-runs/77", (route) => route.fulfill(envelope({ id: 77, task_id: task.id, status: "success", trigger_type: "manual" })));
    await page.goto(`/app/tasks?taskIds=${task.id}`);
    const opener = page.getByRole("button", { name: new RegExp(copy.tasks.linkBackup) });
    await opener.press("Enter");
    const dialog = page.getByRole("dialog");
    await expect(dialog.getByRole("radio", { name: copy.tasks.linkContinue.linkOnly })).toBeChecked();
    const choice = dialog.getByRole("radio", { name: copy.tasks.linkContinue.linkAndBackup });
    await expect(choice).toBeEnabled();
    if (continueNow) await choice.press("Space");
    expect(triggers).toHaveLength(0);
    await dialog.getByRole("button", { name: continueNow ? copy.tasks.linkContinue.confirm : copy.taskPreviewConnect.link.confirm, exact: true }).press("Enter");
    await expect(dialog.getByText(copy.taskPreviewConnect.link.files.ready)).toBeVisible();
    expect(await dialog.evaluate((element) => element.scrollWidth <= element.clientWidth)).toBe(true);
    expect(triggers).toEqual(continueNow ? ["?mode=backup&expected_linked_revision=1"] : []);
    await dialog.getByRole("button", { name: copy.common.close, exact: true }).last().press("Enter");
    if (!continueNow) {
      await expect(page.getByText(copy.tasks.storageReview.linkedHistory)).toBeVisible();
      await expect(page.getByText(copy.taskErrors.writeProtected, { exact: true })).toHaveCount(0);
      await expect(page.locator(`[data-task-actions-trigger="${task.id}"]:visible`)).toBeFocused();
      expect(triggers).toEqual([]);
    }
    if (continueNow) {
      const receipts = page.getByRole("region", { name: copy.tasks.runReceipts.title });
      await expect(receipts.getByText(copy.tasks.runReceipts.status.success)).toBeVisible();
      await receipts.getByRole("button", { name: copy.tasks.storageReview.logs }).click();
      await expect(page.getByRole("dialog").getByRole("link", { name: copy.taskRunDetail.viewFullRunLogs })).toHaveAttribute("href", `/app/logs?task=${task.id}&run=77`);
      await page.keyboard.press("Escape");
      await expect(receipts.getByRole("button", { name: copy.tasks.storageReview.logs })).toBeFocused();
      expect(triggers).toEqual(["?mode=backup&expected_linked_revision=1"]);
    }
    expect(repairs).toEqual([]);
    expect(writes).toEqual(["/api/v1/backup-repositories/connect", ...(continueNow ? [`/api/v1/tasks/${task.id}/trigger`] : [])]);
    expect(await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth)).toBe(true);
  });
}

test("empty admin Files entry leads to viewing a task's files in one action", async ({ page }) => {
  await seedSession(page);
  await page.addInitScript(() => {
    localStorage.setItem("xirang.tasks.view", JSON.stringify("list"));
  });
  await mockEmptyFileSources(page, "admin");
  let catalogRequests = 0;
  let connectRequests = 0;
  const mutableCapabilities = { ...fixture.repositories[0].capabilities, diff: false, native_history: false };
  const mutableRepository = {
    ...fixture.repositories[0], provider_kind: "rsync", version_mode: "mutable_head",
    immutability_level: "mutable", capabilities: mutableCapabilities,
    lineages: [{ ...fixture.repositories[0].lineages[0], task_id: 905, task_name: "legacy-rsync", publication_mode: "legacy_mutable" }],
  };
  const mutablePoint = {
    ...fixture.recoveryPoints.online[0], lineage: { producing_task_id: 905 },
    semantics: "mutable_head", state: "observed", immutability_level: "mutable",
    manifest_digest: "", entry_count: 0, logical_bytes: 0,
    captured_at: null, committed_at: null, capabilities: mutableCapabilities,
    producing_task_name: "legacy-rsync",
  };
  await page.route("**/backup-repositories/connect", async (route) => {
    connectRequests += 1;
    expect(route.request().postDataJSON()).toEqual({ task_id: 905 });
    await route.fulfill(envelope({ repository: mutableRepository, mutable_point: mutablePoint }));
  });
  await page.route("**/recovery-points/*/catalog-status", async (route) => {
    catalogRequests += 1;
    const complete = fixture.recoveryPoints.online[0].catalog;
    await route.fulfill(envelope(catalogRequests <= 2 ? {
      ...complete,
      generation: null,
      latest_build: null,
      coverage: { ...complete.coverage, status: "unavailable", indexed_entries: 0, expected_entries: null },
      staleness: { status: "unknown", observed_at: null, reason: null },
    } : complete));
  });
  const sourcesResponse = page.waitForResponse((response) =>
    new URL(response.url()).pathname === "/api/v1/backup-file-sources/nodes" && response.request().method() === "GET",
  );
  await page.goto("/app/backups/data");
  expect(await (await sourcesResponse).json()).toMatchObject({ data: { items: [], next_cursor: null } });

  const heading = page.getByRole("heading", { name: "还没有可浏览的备份文件" });
  await expect(heading).toBeVisible();
  const onboarding = heading.locator("xpath=..");
  await expect(onboarding).toContainText("「查看备份文件」");
  await expect(page.getByRole("combobox", { name: "节点", exact: true })).toHaveCount(0);
  await expect(page.getByRole("searchbox")).toHaveCount(0);
  await expect(onboarding.getByRole("link", { name: zh.backupAssets.sources.onboarding.openReadiness }))
    .toHaveAttribute("href", "/app/backups/overview#backup-assets-ga");

  await onboarding.getByRole("link", { name: "前往任务" }).click();
  await expect(page).toHaveURL(/\/app\/tasks$/);
  const moreTrigger = page.getByRole("button", { name: "任务 legacy-rsync 更多操作", exact: true });
  await expect(moreTrigger).toBeVisible();
  await moreTrigger.click();
  const previewAction = page.getByRole("menuitem", { name: "查看备份文件", exact: true });
  await expect(previewAction).toBeVisible();
  await expect(previewAction).not.toHaveAttribute("aria-disabled", "true");
  const dialog = page.getByRole("dialog");
  let observedCatalogRequests = 0;
  const secondCatalogRequest = page.waitForRequest((request) =>
    request.url().includes("/catalog-status") && ++observedCatalogRequests === 2,
  );
  const firstCatalogResponse = page.waitForResponse((response) => response.url().includes("/catalog-status"));
  // Choosing the files is the whole action: no separate scan step follows.
  await previewAction.click();
  await firstCatalogResponse;
  await secondCatalogRequest;
  await expect(dialog.getByText("已连接存储，目录扫描正在排队或进行中，可能需要一些时间。可关闭并稍后从任务重新打开。", { exact: true })).toBeVisible();
  await expect(dialog.getByRole("button", { name: "开始扫描", exact: true })).toHaveCount(0);
  expect(catalogRequests).toBeGreaterThanOrEqual(1);
  for (const error of ["当前备份暂不可浏览，请稍后重试。", "扫描文件目录失败，请稍后重试。", "文件目录扫描未完整完成，请稍后重试。", "文件目录当前暂不可用，请稍后重试。", "扫描备份目录失败，请稍后重试。"]) {
    await expect(dialog.getByText(error, { exact: true })).toHaveCount(0);
  }
  await expect(page).toHaveURL(new RegExp(`/app/backups/data\\?taskId=905&recoveryPointId=${fixture.ids.onlineRecoveryPoint}`));
  expect(catalogRequests).toBeGreaterThanOrEqual(2);
  expect(connectRequests).toBe(1);
});

test("remote Rsync preflight opens a usable mobile preview dialog without connecting", async ({ page }) => {
  await page.setViewportSize({ width: 320, height: 720 });
  await seedSession(page, "en");
  await page.addInitScript(() => localStorage.setItem("xirang.tasks.view", JSON.stringify("list")));
  const longTaskName = `legacy-rsync-${"longtaskname".repeat(6)}`;
  const supportedLegacyBase = tooltipTask(905, "legacy-rsync");
  const remoteLegacyBase = tooltipTask(906, "remote-rsync");
  await mockEmptyFileSources(page, "admin", {
    tasks: [
      {
        ...supportedLegacyBase,
        status: "success",
        enabled: false,
        node: { id: 17, name: "SSH source", host: "10.0.0.7" },
        rsync_source: "/data",
        rsync_target: "/backups/data",
        rsync_publication: {
          ...supportedLegacyBase.rsync_publication,
          local_versioning_supported: false,
          remote_versioning_supported: true,
        },
      },
      {
        ...remoteLegacyBase,
        status: "success",
        enabled: false,
        node_id: 18,
        node: { id: 18, name: "Remote node", host: "10.0.0.8" },
        rsync_publication: {
          ...remoteLegacyBase.rsync_publication,
          local_versioning_supported: false,
        },
      },
      { ...tooltipTask(907, longTaskName), status: "success" },
    ],
  });
  await page.route("**/rsync-versioning/preflights", (route) =>
    route.fulfill(envelope({ reason: { code: "local_source_required", params: {} } }, 501)),
  );
  let connectionRequests = 0;
  let catalogRequests = 0;
  await page.route("**/backup-repositories/connect", (route) => {
    connectionRequests += 1;
    expect(route.request().postDataJSON()).toEqual({ task_id: 907 });
    return route.fulfill(envelope({ unavailable_reason: { code: "rsync_single_file_target_unsupported", params: {} } }));
  });
  await page.route("**/recovery-points/*/catalog-status", (route) => {
    catalogRequests += 1;
    return route.fulfill(envelope(fixture.recoveryPoints.online[0].catalog));
  });
  await page.goto("/app/tasks");

  const remoteOpener = page.getByRole("button", { name: "More actions for task remote-rsync", exact: true });
  await remoteOpener.click();
  await expect(page.getByRole("menuitem", { name: "Keep several versions…", exact: true }))
    .toHaveAttribute("aria-disabled", "true");
  await page.keyboard.press("Escape");

  const opener = page.getByRole("button", { name: "More actions for task legacy-rsync", exact: true });
  await opener.focus();
  await opener.press("Enter");
  await page.getByRole("menuitem", { name: "Keep several versions…", exact: true }).click();
  const versioning = page.getByRole("dialog", { name: /Rsync version history/ });
  await versioning.getByRole("button", { name: "Run preflight" }).press("Enter");
  await expect(versioning.getByText(en.rsyncVersioning.notice.local_source_required)).toBeVisible();
  await expect(versioning.getByRole("button", { name: "Enable versioning" })).toBeDisabled();
  await versioning.getByRole("button", { name: "Open file preview scan" }).press("Enter");

  const preview = page.getByRole("dialog", { name: /Scan backup directory/ });
  const confirm = preview.getByRole("button", { name: "Start scan" });
  await expect(confirm).toBeVisible();
  const close = confirm.locator("xpath=..").getByRole("button", { name: "Close" });
  const dialogBounds = (await preview.boundingBox())!;
  for (const action of [close, confirm]) {
    const actionBounds = (await action.boundingBox())!;
    expect(actionBounds.x).toBeGreaterThanOrEqual(dialogBounds.x);
    expect(actionBounds.x + actionBounds.width).toBeLessThanOrEqual(dialogBounds.x + dialogBounds.width);
  }
  await page.keyboard.press("Escape");
  await expect(opener).toBeFocused();
  expect(connectionRequests).toBe(0);

  const singleOpener = page.getByRole("button", { name: `More actions for task ${longTaskName}`, exact: true });
  await singleOpener.click();
  await page.getByRole("menuitem", { name: "View backup files", exact: true }).click();
  const singleDialog = page.getByRole("dialog");
  const titleBounds = (await singleDialog.getByRole("heading").boundingBox())!;
  const closeBounds = (await singleDialog.getByRole("button", { name: "Close", exact: true }).first().boundingBox())!;
  expect(titleBounds.x + titleBounds.width).toBeLessThanOrEqual(closeBounds.x);
  expect(titleBounds.height).toBeGreaterThan(30);
  await expect(singleDialog.getByText("This backup contains a single file. This view lists directories, so it cannot browse this backup.", { exact: true })).toBeVisible();
  await expect(singleDialog.getByRole("button", { name: "Close", exact: true })).toHaveCount(2);
  await expect(singleDialog.getByRole("button")).toHaveCount(2);
  await expect(singleDialog.getByRole("button", { name: "Start scan", exact: true })).toHaveCount(0);
  await expect(singleDialog.getByRole("link")).toHaveCount(0);
  expect(connectionRequests).toBe(1);
  expect(catalogRequests).toBe(0);
  await page.keyboard.press("Escape");
  await expect(singleDialog).toBeHidden();
  await expect(singleOpener).toBeVisible();
  await expect(singleOpener).toBeFocused();
});


test("empty operator Files entry offers only the overview", async ({ page }) => {
  await seedSession(page, "zh", "operator");
  await mockEmptyFileSources(page, "operator");
  await page.goto("/app/backups/data");

  const heading = page.getByRole("heading", { name: "还没有可浏览的备份文件" });
  await expect(heading).toBeVisible();
  const onboarding = heading.locator("xpath=..");
  await expect(onboarding).toContainText("管理员");
  await expect(onboarding.getByRole("link")).toHaveCount(1);
  await expect(onboarding.getByRole("link", { name: "返回概览" })).toHaveAttribute("href", "/app/backups/overview");
  await expect(page.getByRole("link", { name: "前往任务" })).toHaveCount(0);
  await expect(page.getByRole("link", { name: zh.backupAssets.sources.onboarding.openReadiness })).toHaveCount(0);
  await expect(page.locator('a[href="/app/backups/overview#backup-assets-ga"]')).toHaveCount(0);

  const missing = "f".repeat(32);
  await page.route(`**/backup-file-sources/recovery-points/${missing}/source`, (route) => route.fulfill(envelope(null, 404)));
  for (const width of [390, 1440]) {
    await page.setViewportSize({ width, height: 844 });
    await page.goto(`/app/backups/data?taskId=71&recoveryPointId=${missing}`);
    const choose = page.getByRole("button", { name: "选择其他版本" });
    await expect(choose).toBeVisible();
    await expect(page).toHaveURL(new RegExp(`recoveryPointId=${missing}`));
    await expect(page.getByRole("list", { name: "文件列表" })).toHaveCount(0);
    await choose.press("Enter");
    await expect(page).not.toHaveURL(/recoveryPointId=/);
    await page.goBack();
    await expect(choose).toBeVisible();
  }
});

test("live FeatureLive can browse, search, and preview fixtures at a usable height", async ({ page }) => {
  await seedSession(page);
  await mockLiveFeature(page);
  await page.goto(liveRoute);
  await expect(page.getByText(/文件浏览功能未启用|File browsing is not enabled/)).toHaveCount(0);
  await expect(page.getByRole("list", { name: /File list|文件列表/ })).toBeVisible();
  await expect(page.getByText("合成审计日志-synthetic-audit.log")).toBeVisible();

  const search = page.getByRole("searchbox", { name: /Search files|搜索文件/ });
  await expect(search).toBeVisible();
  const searchPosted = page.waitForRequest(
    (request) => request.method() === "POST" && request.url().includes("/asset-search")
  );
  await search.fill("synthetic-audit");
  await search.press("Enter");
  await searchPosted;
  await expect(page.getByText("合成审计日志-synthetic-audit.log")).toBeVisible();

  const previewSourcePosted = page.waitForRequest(
    (request) => request.method() === "POST" && request.url().includes("/preview-source")
  );
  const previewPosted = page.waitForRequest(
    (request) => request.method() === "POST" && request.url().includes("/delivery-tickets")
  );
  await page.getByRole("button", { name: /(?:Open file or directory|打开文件或目录).*synthetic-audit/ }).click();
  const previewSourceRequest = await previewSourcePosted;
  expect(previewSourceRequest.postDataJSON()).toEqual({ schema_version: 1 });
  const previewRequest = await previewPosted;
  expect(previewRequest.postDataJSON()).toEqual({
    schema_version: 1,
    action: "preview",
    preview_intent: "safe_preview_v1",
  });
  await expect(page.getByRole("button", { name: /Load preview|加载预览/ })).toHaveCount(0);
  const viewport = page.getByTestId("asset-preview-viewport");
  await expect(viewport).toBeVisible();
  await expect(viewport.locator("iframe")).toBeVisible();
  await expect(viewport.frameLocator("iframe").locator("body")).toContainText(
    "Synthetic escaped preview fixture"
  );

  await expectPreviewFrameToFillViewport(viewport, "split");

  await page.getByRole("button", { name: /Focused reading|专注阅读/ }).click();
  await expect(page.getByRole("button", { name: /Exit focused reading|退出专注阅读/ })).toBeVisible();
  await expectPreviewFrameToFillViewport(viewport, "focused");
});

// Solid images of different sizes tell the original and its thumbnail apart by their decoded width.
const originalPng = Buffer.from(
  "iVBORw0KGgoAAAANSUhEUgAAAUAAAADICAIAAAAWZq/8AAABvUlEQVR42u3TQQkAAAgEwUtiRDMZ1RC+hIFJsLCpHuCpSAAGBgwMGBgMDBgYMDBgYDAwYGDAwGBgwMCAgQEDg4EBAwMGBgwMBgYMDBgYDAwYGDAwYGAwMGBgwMCAgcHAgIEBA4OBAQMDBgYMDAYGDAwYGAysAhgYMDBgYDAwYGDAwICBwcCAgQEDg4EBAwMGBgwMBgYMDBgYMDAYGDAwYGAwMGBgwMCAgcHAgIEBAwMGBgMDBgYMDAYGDAwYGDAwGBgwMGBgMDBgYMDAgIHBwICBAQMDBgYDAwYGDAwGBgwMGBgwMBgYMDBgYMDAYGDAwICBwcCAgQEDAwYGAwMGBgwMGBgMDBgYMDAYGDAwYGDAwGBgwMCAgcHAgIEBAwMGBgMDBgYMDBgYDAwYGDAwGBgwMGBgwMBgYMDAgIEBA4OBAQMDBgYDAwYGDAwYGAwMGBgwMBhYBTAwYGDAwGBgwMCAgQEDg4EBAwMGBgMDBgYMDBgYDAwYGDAwYGAwMGBgwMBgYMDAgIEBA4OBAQMDBgYMDAYGDAwYGAwMGBgwMGBgMDBgYMDAYGDAwICBAQODgQEDAwYGDAwGBgwMXCxO/gksqr6msAAAAABJRU5ErkJggg==",
  "base64",
);
const thumbnailPng = Buffer.from(
  "iVBORw0KGgoAAAANSUhEUgAAAEAAAAAoCAIAAADBrGu+AAAAPUlEQVR42u3PQQkAAAgEsEtiRDMZ1Qw+hcEKLNXzWgQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQELhbE4bimqWon1wAAAABJRU5ErkJggg==",
  "base64",
);

/**
 * One PNG in a mutable Rsync directory whose recorded type is empty. The server recognizes it only after it
 * has settled the delivery of the original, which the browser can finish showing first.
 */
async function mockTypelessPng(
  page: Page,
  scanResult: "no_finding" | "finding" | "pending",
  { settleDelivery = Promise.resolve(), continuation = Promise.resolve() }: {
    settleDelivery?: Promise<void>;
    continuation?: Promise<void>;
  } = {},
) {
  const entryId = "9".repeat(64);
  const scanId = "8".repeat(32);
  const thumbnailId = "7".repeat(32);
  const entry = { ...fixture.entries[0], entry_id: entryId, name: "typeless-photo", mime_type: "", fingerprint_strength: "none" };
  const entryPath = `/api/v1/recovery-points/${fixture.ids.onlineRecoveryPoint}/entries/${entryId}`;
  const capabilities = { ...fixture.repositories[0].capabilities, diff: false, native_history: false };
  const repository = {
    ...fixture.repositories[0], provider_kind: "rsync", version_mode: "mutable_head", immutability_level: "mutable", capabilities,
    lineages: [{ ...fixture.repositories[0].lineages[0], publication_mode: "legacy_mutable" }],
  };
  const point = {
    ...fixture.recoveryPoints.online[0], lineage: { producing_task_id: 71 }, semantics: "mutable_head", state: "observed",
    immutability_level: "mutable", manifest_digest: "", entry_count: 0, logical_bytes: 0, captured_at: null,
    committed_at: null, capabilities,
  };
  const seen = { tickets: [] as unknown[], jobs: [] as unknown[], cancels: [] as string[], stateReads: 0 };
  let delivered = false;
  let clean = false;
  let ready = false;
  let derivedTickets = 0;
  const result = (overrides: Record<string, unknown>) => ({
    schema_version: 1, state: "native", representation: "thumbnail", capability: "image.thumbnail",
    profile: "raster_thumbnail_v1", retryable: false, fallback_actions: ["native_preview", "download"], terminal: true,
    ...overrides,
  });
  const scan = (overrides: Record<string, unknown> = {}) => result({
    job_id: scanId, capability: "malware.scan", profile: "signature_scan_v1", state: "queued",
    scan_status: "not_scanned", poll_after_seconds: 1, terminal: false, ...overrides,
  });

  await page.route("**/api/v1/**", async (route) => {
    const request = route.request();
    const { pathname } = new URL(request.url());
    const method = request.method();
    if (method === "GET" && pathname === "/api/v1/backup-repositories") {
      return route.fulfill(envelope({ items: [repository], next_cursor: null }));
    }
    if (pathname === `/api/v1/backup-repositories/${repository.id}/recovery-points`) {
      return route.fulfill(envelope({ items: [point], next_cursor: null }));
    }
    if (pathname === `/api/v1/recovery-points/${point.id}`) return route.fulfill(envelope(point));
    if (pathname === `/api/v1/backup-file-sources/sets/${fileSourceSetId}/versions`) {
      return route.fulfill(envelope({
        items: [{
          recovery_point_id: point.id, repository_id: repository.id, producing_task_id: 71, captured_at: null,
          committed_at: null, created_at: point.created_at, lifecycle_state: "observed", catalog_coverage: "complete",
          browse_state: "browsable", content_availability: { available: true, reason: null }, entry_count: 0,
          logical_bytes: 0, permissions: { list: true, preview: false, download: false },
        }],
        next_cursor: null,
      }));
    }
    if (pathname === `/api/v1/recovery-points/${fixture.ids.onlineRecoveryPoint}/entries`) {
      return route.fulfill(envelope({
        items: [entry], next_cursor: null, directory: { current: null, parent: null, breadcrumb: [] },
      }));
    }
    if (pathname === entryPath) return route.fulfill(envelope(entry));
    if (pathname === `${entryPath}/delivery-tickets`) {
      const body = request.postDataJSON();
      seen.tickets.push(body);
      // The first thumbnail ticket is short so the page has to renew it.
      if (body.require_derived) derivedTickets += 1;
      const lifetime = body.require_derived && derivedTickets === 1 ? 31_000 : 600_000;
      const expiresAt = new Date(Date.now() + lifetime).toISOString();
      return route.fulfill(envelope({
        schema_version: 1,
        content_url: `/api/v1/asset-content/${(body.require_derived ? "b" : "a").repeat(31)}${seen.tickets.length % 10}`,
        action: "preview", renderer: "safe_raster", profile: "raster_v1", content_type: "image/png",
        content_length: (body.require_derived ? thumbnailPng : originalPng).length, truncated: false,
        etag: '"typeless-png"', last_modified: null, range: "single", classification: "non_secret",
        expires_at: expiresAt,
        idle_expires_at: expiresAt,
        capability_reason: null, fallback_actions: [],
      }));
    }
    if (/\/asset-content\/[ab]{31}\d$/.test(pathname)) {
      const original = pathname.includes("/asset-content/a");
      await route.fulfill({ status: 200, contentType: "image/png", body: original ? originalPng : thumbnailPng });
      if (original) void settleDelivery.then(() => { delivered = true; });
      return;
    }
    if (pathname === `${entryPath}/processing`) {
      seen.stateReads += 1;
      const thumbnail = !delivered
        ? result({ state: "unsupported", capability: undefined, profile: undefined, reason: "unsupported_format" })
        : result(ready ? { state: "derived", coverage: "complete", scan_status: "no_finding" } : { scan_status: "not_scanned" });
      return route.fulfill(envelope({
        schema_version: 1,
        representations: [thumbnail, ...["text", "document_pages", "media_preview", "archive_index"].map((representation) =>
          result({ representation, state: "unsupported", capability: undefined, profile: undefined, reason: "unsupported_format" }))],
      }));
    }
    if (pathname === `${entryPath}/preview-jobs` && method === "POST") {
      seen.jobs.push(request.postDataJSON());
      if (clean) await continuation;
      return route.fulfill(envelope(clean
        ? result({ job_id: thumbnailId, state: "queued", poll_after_seconds: 1, terminal: false })
        : scan()));
    }
    if (pathname === `${entryPath}/preview-jobs/${scanId}`) {
      if (scanResult === "pending") return route.fulfill(envelope(scan()));
      clean = scanResult === "no_finding";
      return route.fulfill(envelope(scan({
        state: clean ? "native" : "unsupported", scan_status: scanResult, poll_after_seconds: undefined, terminal: true,
      })));
    }
    if (pathname === `${entryPath}/preview-jobs/${thumbnailId}`) {
      ready = true;
      return route.fulfill(envelope(result({
        job_id: thumbnailId, state: "derived", coverage: "complete", scan_status: "no_finding",
      })));
    }
    const canceled = pathname.match(/\/preview-jobs\/([0-9a-f]{32})\/cancel$/);
    if (canceled) {
      seen.cancels.push(canceled[1]);
      return route.fulfill(envelope({ schema_version: 1, canceled: true }));
    }
    return route.fallback();
  });
  return { seen, scanId, thumbnailId };
}

function gate() {
  let open = () => {};
  const opened = new Promise<void>((resolve) => { open = resolve; });
  return { open, opened };
}

async function openTypelessPng(page: Page) {
  await page.goto(liveRoute);
  await page.getByRole("button", { name: /打开文件或目录.*typeless-photo/ }).click();
  const image = page.getByTestId("asset-preview-viewport").getByRole("img", { name: "typeless-photo" });
  await expect.poll(() => image.evaluate((node: HTMLImageElement) => node.naturalWidth)).toBe(320);
  const toggle = page.getByRole("button", { name: zh.backupAssets.preview.processingStatus });
  await expect(toggle).toHaveAttribute("aria-expanded", "false");
  await toggle.click();
  await expect(toggle).toHaveAttribute("aria-expanded", "true");
  await expect(page.getByRole("region", { name: zh.backupAssets.processing.title })).toBeInViewport();
  return image;
}

test("a PNG with no recorded type is scanned, thumbnailed and opened only on request", async ({ page }) => {
  await seedSession(page);
  await mockLiveFeature(page);
  const { seen, scanId } = await mockTypelessPng(page, "no_finding");
  const image = await openTypelessPng(page);
  const width = () => image.evaluate((node: HTMLImageElement) => node.naturalWidth);
  const { actions, progress } = zh.backupAssets.processing;
  await expect(page.getByText(`Rsync · ${zh.backupAssets.pointFacts.current}`)).toBeVisible();
  const start = page.getByRole("button", { name: actions.scanAndGenerate });
  await expect(start).toBeVisible();
  expect(seen.jobs).toEqual([]);

  await start.click();
  await expect(page.getByText(progress.scanning)).toBeVisible();
  await expect(page.getByText(progress.generating)).toBeVisible();
  const open = page.getByRole("button", { name: actions.open });
  await expect(open).toBeVisible();
  expect(seen.jobs).toEqual([
    { schema_version: 1, representation: "thumbnail" },
    { schema_version: 1, representation: "thumbnail", scan_interest_id: scanId },
  ]);
  expect(await width()).toBe(320);

  const safe = { schema_version: 1, action: "preview", preview_intent: "safe_preview_v1" };
  const derived = { schema_version: 1, action: "preview", renderer: "safe_raster", profile: "raster_v1", require_derived: true };
  await open.click();
  await expect.poll(() => seen.tickets).toEqual([safe, derived, derived]);
  await expect.poll(width).toBe(64);
  await page.getByRole("button", { name: actions.native }).click();
  await expect.poll(width).toBe(320);
  expect(seen.tickets).toEqual([safe, derived, derived, safe]);
});

test("a status panel opened early recognizes the original once its late delivery is settled", async ({ page }) => {
  await seedSession(page);
  await mockLiveFeature(page);
  const settlement = gate();
  const { seen } = await mockTypelessPng(page, "pending", { settleDelivery: settlement.opened });
  const arrival = gate();
  await page.route(/\/asset-content\/a/, async (route) => {
    await arrival.opened;
    await route.fallback();
  });
  await page.goto(liveRoute);
  await page.getByRole("button", { name: /打开文件或目录.*typeless-photo/ }).click();
  await expect(page.getByTestId("asset-preview-viewport").getByRole("img", { name: "typeless-photo" })).toBeAttached();
  await page.getByRole("button", { name: zh.backupAssets.preview.processingStatus }).click();
  const { actions, progress, representation } = zh.backupAssets.processing;
  const panel = page.getByRole("region", { name: zh.backupAssets.processing.title });
  await expect.poll(() => seen.stateReads).toBe(1);

  arrival.open();
  await expect(panel.getByText(progress.confirming)).toBeVisible();
  await expect.poll(() => seen.stateReads).toBeGreaterThanOrEqual(3);
  await expect(panel.getByText(representation.unconfirmed, { exact: true })).toBeVisible();
  await expect(panel.getByText(representation.text, { exact: true })).toHaveCount(0);
  await expect(panel.getByRole("button", { name: actions.scanAndGenerate })).toHaveCount(0);

  settlement.open();
  await expect(panel.getByRole("button", { name: actions.scanAndGenerate })).toBeEnabled();
  expect(seen.stateReads).toBeLessThanOrEqual(6);
  expect(seen.jobs).toEqual([]);
  expect(seen.tickets).toHaveLength(1);
});

test("a delivery that never settles stops being re-read and is not called unsupported", async ({ page }) => {
  await seedSession(page);
  await mockLiveFeature(page);
  const { seen } = await mockTypelessPng(page, "pending", { settleDelivery: gate().opened });
  await openTypelessPng(page);
  const { actions, progress, state } = zh.backupAssets.processing;
  const panel = page.getByRole("region", { name: zh.backupAssets.processing.title });
  const recheck = panel.getByRole("button", { name: actions.recheck });
  await expect(recheck).toBeVisible({ timeout: 20_000 });
  await expect(panel.getByText(progress.unconfirmed)).toBeVisible();
  await expect(panel.getByText(state.unsupported, { exact: true })).toHaveCount(0);
  const reads = seen.stateReads;
  expect(reads).toBeLessThanOrEqual(6);
  await recheck.click();
  await expect.poll(() => seen.stateReads).toBe(reads + 1);
  await expect(recheck).toBeVisible();
  expect(seen.jobs).toEqual([]);
});

test("a scan finding keeps the original and never requests a thumbnail", async ({ page }) => {
  await seedSession(page);
  await mockLiveFeature(page);
  const { seen } = await mockTypelessPng(page, "finding");
  const image = await openTypelessPng(page);
  const { actions, progress, scan } = zh.backupAssets.processing;
  await page.getByRole("button", { name: actions.scanAndGenerate }).click();

  await expect(page.getByText(scan.finding, { exact: true })).toBeVisible();
  await expect(page.getByText(progress.blocked)).toBeVisible();
  await expect(page.getByRole("button", { name: actions.open })).toHaveCount(0);
  await expect(page.getByRole("button", { name: actions.scanAndGenerate })).toHaveCount(0);
  await expect(image).toBeVisible();
  expect(seen.jobs).toHaveLength(1);
  expect(seen.tickets).toHaveLength(1);
});

test("canceling a scan stops the thumbnail and leaves it available to start again on a phone", async ({ page }) => {
  await page.setViewportSize({ width: 390, height: 844 });
  await seedSession(page);
  await mockLiveFeature(page);
  const { seen, scanId } = await mockTypelessPng(page, "pending");
  const image = await openTypelessPng(page);
  const { actions } = zh.backupAssets.processing;
  const start = page.getByRole("button", { name: actions.scanAndGenerate });
  await expect(start).toBeInViewport({ ratio: 1 });
  await expect(image).toBeInViewport({ ratio: 1 });
  for (const button of await page.getByRole("region", { name: zh.backupAssets.processing.title }).getByRole("button").all()) {
    expect((await button.boundingBox())!.height).toBeGreaterThanOrEqual(44);
  }
  await start.click();
  await page.getByRole("button", { name: actions.cancel }).click();

  await expect(start).toBeEnabled();
  expect(seen.cancels).toEqual([scanId]);
  expect(seen.jobs).toHaveLength(1);
  expect(await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth)).toBe(true);
});

test("canceling an unanswered thumbnail request cancels the work it turns out to have started", async ({ page }) => {
  await seedSession(page);
  await mockLiveFeature(page);
  const reply = gate();
  const { seen, thumbnailId } = await mockTypelessPng(page, "no_finding", { continuation: reply.opened });
  await openTypelessPng(page);
  const { actions, progress, state } = zh.backupAssets.processing;
  const panel = page.getByRole("region", { name: zh.backupAssets.processing.title });
  await panel.getByRole("button", { name: actions.scanAndGenerate }).click();
  await expect(panel.getByText(progress.continuing)).toBeVisible();
  await expect(panel.getByText(state.native, { exact: true })).toHaveCount(0);
  const cancel = panel.getByRole("button", { name: actions.cancel });
  await cancel.click();
  await expect(cancel).toBeDisabled();
  await expect(panel.getByText(progress.canceling)).toBeVisible();
  expect(seen.cancels).toEqual([]);

  reply.open();
  await expect(panel.getByRole("button", { name: actions.scanAndGenerate })).toBeEnabled();
  expect(seen.cancels).toEqual([thumbnailId]);
  expect(seen.jobs).toHaveLength(2);
  await expect(panel.getByRole("button", { name: actions.open })).toHaveCount(0);
});

test("offline storage refresh reads the recorded status without reconnecting", async ({ page }) => {
  await seedSession(page, "zh");
  await mockLiveFeature(page);
  const writes: string[] = [];
  page.on("request", (request) => {
    if (request.url().includes("/backup-repositories") && request.method() !== "GET") writes.push(request.method());
  });
  const refresh = page.getByRole("button", { name: /刷新状态.*Synthetic Offline Object Archive/ });
  const repositories = "/api/v1/backup-repositories";
  const reads = [repositories, ...fixture.repositories.map(({ id }) => `${repositories}/${id}/import-candidates`)];
  // Each mount loads the candidate queues after the repository list, even for offline storage.
  const waitForRepositoryReads = () => Promise.all(reads.map(async (path) => {
    const request = await page.waitForEvent("requestfinished", (req) =>
      req.method() === "GET" && new URL(req.url()).pathname === path);
    expect((await request.response())?.status()).toBe(200);
  }));
  await Promise.all([waitForRepositoryReads(), page.goto("/app/backups/data?view=repositories")]);
  await expect(page.getByText(zh.backupAssets.repositories.offlineHelp)).toBeVisible();
  await Promise.all([waitForRepositoryReads(), refresh.click()]);
  await expect(refresh).toBeVisible();
  expect(writes).toEqual([]);
});

test("partial search can be checked again before requesting an original download", async ({ page }) => {
  await seedSession(page, "en");
  await mockLiveFeature(page, "default", true);
  const searches: unknown[] = [];
  page.on("request", (request) => {
    if (request.url().endsWith("/asset-search")) searches.push(request.postDataJSON());
  });
  await page.route("**/auth/step-up", (route) => route.fulfill(envelope({
    proof: "eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxIn0.c2lnbmF0dXJl", expires_at: new Date(Date.now() + 300_000).toISOString(), proof_ttl_seconds: 300,
  })));
  await page.goto(liveRoute);
  const search = page.getByRole("searchbox", { name: /Search files/ });
  await search.fill("partial-audit");
  await search.press("Enter");
  const notice = page.getByText(en.backupAssets.states.partialCoverage);
  await expect(notice).toBeVisible();
  await page.getByRole("button", { name: en.backupAssets.sources.recheck }).click();
  await expect(notice).toHaveCount(0);
  await expect.poll(() => searches.length).toBe(2);
  expect(searches[1]).toEqual(searches[0]);
  await page.getByRole("button", { name: /Open file or directory.*synthetic-audit/ }).click();
  await page.getByRole("button", { name: en.backupAssets.preview.prepareDownload }).click();
  await page.getByLabel(en.stepUp.codeLabel).fill("123456");
  await page.getByRole("button", { name: en.stepUp.verify }).click();
  await expect(page.getByText(en.backupAssets.preview.downloadReady)).toBeVisible();
  const downloading = page.waitForEvent("download");
  await page.getByRole("link", { name: /Download .*synthetic-audit/ }).click();
  const file = await downloading;
  expect(await file.failure()).toBeNull();
  const stream = await file.createReadStream();
  let size = 0;
  for await (const chunk of stream) size += chunk.length;
  expect(size).toBe(8192);
  await expect(page.getByText(en.backupAssets.preview.downloadRequested)).toBeVisible();
});

for (const search of ["scope=all_retained", `savedSearchId=${"e".repeat(32)}`]) {
  test(`search export retains its partial result in ${search.split("=")[0]}`, async ({ page }) => {
    await seedSession(page, "en");
    await mockLiveFeature(page);
    const jobId = "9".repeat(32);
    const time = Date.now();
    const job = {
      schema_version: 1, id: jobId, selection_digest: "a".repeat(64), archive_format: "zip", archive_profile: "zip_deflate_v1",
      execution_state: "ready", cleanup_state: "none", result_kind: "partial", item_count: 2, packed_count: 1,
      skipped_count: 0, failed_count: 1, logical_bytes: 1280, provider_bytes: 1280, artifact_bytes: 200,
      created_at: new Date(time - 5000).toISOString(), ready_at: new Date(time).toISOString(),
      expires_at: new Date(time + 300_000).toISOString(), absolute_deadline: new Date(time + 600_000).toISOString(),
      poll_after_seconds: 0, can_cancel: true, can_download: true,
      items: fixture.entries.slice(0, 2).reverse().map((entry, ordinal) => ({
        id: String(ordinal + 1).repeat(32), ordinal, logical_bytes: ordinal ? 1280 : 0, provider_bytes: ordinal ? 1280 : 0,
        state: ordinal ? "packed" : "failed", error_category: ordinal ? undefined : "source_changed",
        ref: { recovery_point_id: entry.recovery_point_id, entry_id: entry.entry_id },
      })),
    };
    let creates = 0;
    await page.route("**/auth/step-up", (route) => route.fulfill(envelope({
      proof: "eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxIn0.c2lnbmF0dXJl", expires_at: new Date(time + 300_000).toISOString(), proof_ttl_seconds: 300,
    })));
    await page.route("**/asset-exports", (route) => {
      creates++;
      return route.fulfill(envelope({ job, replay: false }));
    });
    await page.route(`**/asset-exports/${jobId}?*`, (route) => route.fulfill(envelope(job)));
    await page.goto(`/app/backups/data?view=search&${search}`);
    if (search.startsWith("scope")) {
      const input = page.getByRole("searchbox", { name: /Search files/ });
      await input.fill("synthetic");
      await input.press("Enter");
    }
    for (const entry of fixture.entries.slice(0, 2)) {
      await page.getByRole("checkbox", { name: `Select file or directory ${entry.name}` }).click();
    }
    await page.getByRole("button", { name: en.backupAssets.actions.exportSelected }).click();
    await page.getByRole("button", { name: en.backupAssets.export.create }).click();
    await page.getByLabel(en.stepUp.codeLabel).fill("123456");
    await page.getByRole("button", { name: en.stepUp.verify }).click();
    await expect(page).toHaveURL(new RegExp(`exportJobId=${jobId}`));
    expect(page.url()).toContain(search);
    const panel = page.getByTestId("export-job-panel");
    await expect(panel.getByText(en.backupAssets.export.partial)).toBeVisible();
    const omitted = panel.getByRole("listitem").filter({ hasText: fixture.entries[1].entry_id });
    await expect(omitted).toContainText(en.backupAssets.export.errorCategory.source_changed);
    await expect(omitted).toContainText(fixture.entries[1].name);
    await page.reload();
    await expect(omitted).toBeVisible();
    expect(creates).toBe(1);
  });
}

test("controlled recovery rechecks the original plan after an uncertain submission without writing", async ({ page }) => {
  await seedSession(page, "en");
  await mockLiveFeature(page);
  const planId = "a".repeat(32);
  const jobId = "b".repeat(32);
  const now = new Date().toISOString();
  const facts = { schema_version: 1, target_mode: "isolated", target_node_id: 9, target_root_id: "safe-root",
    estimated_items: 3, estimated_bytes: 4096, created_at: now, updated_at: now };
  let visible = false;
  const writes: string[] = [];
  await page.route("**/api/v1/recovery-*/**", (route) => {
    const request = route.request();
    if (request.method() !== "GET") writes.push(request.method());
    const path = new URL(request.url()).pathname;
    if (path.endsWith(`/recovery-plans/${planId}`)) return route.fulfill(envelope({
      ...facts, id: planId, revision: "3", state: visible ? "executed" : "authorized", repository_id: fixture.ids.onlineRepository,
      recovery_point_id: fixture.ids.onlineRecoveryPoint, conflict_policy: "fail_on_conflict", security_decision: "allow_clean",
      selection_digest: "3".repeat(64), operation_set_digest: "1".repeat(64), delete_set_digest: "2".repeat(64),
    }));
    if (path.endsWith(`/${planId}/controlled-job`)) return route.fulfill(envelope({ schema_version: 1, plan_id: planId, job_id: visible ? jobId : null }));
    if (path.endsWith(`/recovery-jobs/${jobId}`)) return route.fulfill(envelope({
      ...facts, id: jobId, plan_id: planId, state: "succeeded", revision: "4",
      progress: { total_items: 3, completed_items: 3, succeeded_items: 3, failed_items: 0, skipped_items: 0, bytes_written: 4096 },
    }));
    return route.fallback();
  });
  await page.goto(`/app/backups/recovery?planId=${planId}`);
  await expect(page.getByRole("heading", { name: en.backupAssets.recovery.submissionUnknown.title })).toBeVisible();
  visible = true;
  await page.getByRole("button", { name: en.backupAssets.guided.unknown.check }).click();
  await expect(page.getByTestId("recovery-job-outcome")).toContainText(en.backupAssets.recovery.job.outcome.succeeded);
  await expect(page.getByRole("button", { name: en.backupAssets.recovery.cancel })).toHaveCount(0);
  await expect(page).toHaveURL(new RegExp(`planId=${planId}&jobId=${jobId}`));
  expect(writes).toEqual([]);
});

test("closing an unconfirmed controlled recovery keeps its exact handle and allows confirmed retirement", async ({ page }) => {
  await seedSession(page, "en");
  await mockLiveFeature(page);
  const planId = "a".repeat(32);
  const now = new Date().toISOString();
  const plan = {
    schema_version: 1, id: planId, revision: "9", state: "authorized", repository_id: fixture.ids.onlineRepository,
    recovery_point_id: fixture.ids.onlineRecoveryPoint, target_mode: "in_place", target_node_id: 9, target_root_id: "test-root",
    conflict_policy: "exact_mirror", security_decision: "allow_clean", selection_digest: "3".repeat(64),
    operation_set_digest: "1".repeat(64), delete_set_digest: "2".repeat(64), estimated_items: 1, estimated_bytes: 1280,
    created_at: now, updated_at: now,
  };
  const writes: string[] = [];
  await page.route("**/api/v1/recovery-*/**", (route) => {
    const req = route.request();
    const path = new URL(req.url()).pathname;
    if (req.method() !== "GET") writes.push(path);
    if (path.endsWith(`/recovery-plans/${planId}`)) return route.fulfill(envelope(plan));
    if (path.endsWith(`/${planId}/controlled-job`)) return route.fulfill(envelope({ schema_version: 1, plan_id: planId, job_id: null }));
    if (path.endsWith(`/${planId}/cancel`)) {
      expect(req.postDataJSON()).toMatchObject({ expected_revision: "9" });
      plan.state = "canceled";
      plan.revision = "10";
      return route.fulfill(envelope(plan));
    }
    return route.fallback();
  });
  const copy = en.backupAssets.recovery;
  await page.goto(`/app/backups/recovery?planId=${planId}`);
  await expect(page.getByRole("heading", { name: copy.submissionUnknown.title })).toBeVisible();
  await page.getByRole("button", { name: copy.close }).first().click();
  await expect(page).toHaveURL(new RegExp(`planId=${planId}`));
  await expect(page.getByRole("dialog")).toHaveCount(0);
  await page.getByRole("button", { name: copy.replan.viewRequest }).click();
  await expect(page.getByRole("heading", { name: copy.submissionUnknown.title })).toBeVisible();
  await page.getByRole("button", { name: copy.replan.retire }).click();
  await expect(page.getByRole("alertdialog")).toBeVisible();
  expect(writes).toEqual([]);
  await page.getByRole("button", { name: copy.replan.confirmRetire }).click();
  await expect(page.getByRole("heading", { name: copy.replan.readyTitle })).toBeVisible();
  await expect(page.getByRole("link", { name: copy.replan.reselect })).toHaveAttribute("href", new RegExp(fixture.ids.onlineRecoveryPoint));
  expect(writes).toEqual([`/api/v1/recovery-plans/${planId}/cancel`]);
});

for (const outcome of ["accepted", "unconfirmed"] as const) test(`stale controlled recovery preserves exact mirror through reselection and confirmation (${outcome})`, async ({ page }, info) => {
  markEvidenceStage(info, "recovery-prepare");
  await seedSession(page, "en");
  await mockLiveFeature(page, "guided");
  const previous = "a".repeat(32);
  const next = "b".repeat(32);
  const point = fixture.ids.onlineRecoveryPoint;
  let originalKey = "";
  const now = new Date().toISOString();
  const plan = {
    schema_version: 1, id: previous, revision: "1", state: "draft", repository_id: fixture.ids.onlineRepository,
    recovery_point_id: point, target_mode: "in_place", target_node_id: 9, target_root_id: "test-root",
    conflict_policy: "exact_mirror", security_decision: "allow_clean", selection_digest: "3".repeat(64),
    operation_set_digest: "1".repeat(64), delete_set_digest: "2".repeat(64), estimated_items: 1, estimated_bytes: 1280,
    created_at: now, updated_at: now,
  };
  const writes: string[] = [];
  await page.route((url) => url.pathname.startsWith("/api/v1/"), async (route) => {
    const req = route.request();
    const path = new URL(req.url()).pathname.slice("/api/v1".length);
    if (req.method() === "POST" && path.startsWith("/recovery-")) writes.push(path);
    if (path === `/recovery-plan-receipts/controlled/${point}`) {
      expect(req.method()).toBe("GET");
      expect(req.headers()["idempotency-key"]).toBe(originalKey);
      return route.fulfill(envelope({ schema_version: 1, plan_id: next, recovery_point_id: point, kind: "controlled" }));
    }
    if (path === `/recovery-plans/${previous}`) return route.fulfill(envelope(plan));
    if (path === `/recovery-plans/${next}`) return route.fulfill(envelope({ ...plan, id: next, revision: "1", state: "draft" }));
    if (path.endsWith("/controlled-job")) return route.fulfill(envelope({ schema_version: 1, plan_id: path.split("/")[2], job_id: null }));
    if (path === `/recovery-plans/${previous}/preflights`) return route.fulfill(envelope(null, 409));
    if (path === `/recovery-plans/${previous}/cancel`) {
      expect(req.postDataJSON()).toMatchObject({ expected_revision: "1" });
      plan.state = "canceled";
      plan.revision = "2";
      return route.fulfill(envelope(plan));
    }
    if (path === `/backup-file-sources/recovery-points/${point}/source`) return route.fulfill(envelope({
      node_id: fileSourceNodeId, backup_set_id: fileSourceSetId, recovery_point_id: point,
      repository_id: plan.repository_id, producing_task_id: 71, browse_state: "browsable",
    }));
    if (path === "/nodes") return route.fulfill(envelope([{ id: 9, name: "Original node", host: "target.example.test" }]));
    if (path === "/settings/backup-assets/recovery/target-roots") return route.fulfill(envelope({
      schema_version: 1, items: [{ node_id: 9, root_id: "test-root", safe_label: "Original directory" }],
    }));
    if (path === "/recovery-plans") {
      expect(req.postDataJSON()).toMatchObject({ target_node_id: 9, target_root_id: "test-root", target_mode: "in_place",
        recovery_point_id: point, conflict_policy: "exact_mirror", entry_ids: [fixture.entries[0].entry_id] });
      originalKey = req.headers()["idempotency-key"];
      if (outcome === "unconfirmed") return route.fulfill(envelope(null, 503));
      return route.fulfill(envelope({ schema_version: 1, plan_id: next, state: "draft", replay: false }));
    }
    return route.fallback();
  });
  const copy = en.backupAssets.recovery;
  markEvidenceStage(info, "recovery-retire");
  await page.goto(`/app/backups/recovery?planId=${previous}`);
  await page.getByRole("button", { name: copy.preflight.run }).click();
  await page.getByRole("button", { name: copy.replan.retire }).click();
  markEvidenceStage(info, "recovery-reselect");
  await page.getByRole("link", { name: copy.replan.reselect }).click();
  const selected = page.getByRole("checkbox", { name: `Select file or directory ${fixture.entries[0].name}` });
  await selected.click();
  await expect(selected).toBeChecked();
  const review = page.getByRole("button", { name: copy.replan.review });
  await expect(review).toBeEnabled();
  await review.click();
  markEvidenceStage(info, "recovery-confirm");
  await expect(page.getByLabel(copy.target.mode)).toHaveValue("in_place");
  await expect(page.getByLabel(copy.target.conflict)).toHaveValue("exact_mirror");
  await expect(page.getByLabel(copy.target.root)).toHaveValue("test-root");
  await page.getByRole("button", { name: copy.target.create }).click();
  await expect(page.getByRole("alertdialog")).toBeVisible();
  expect(writes).toEqual([`/recovery-plans/${previous}/preflights`, `/recovery-plans/${previous}/cancel`]);
  await page.getByRole("button", { name: copy.target.inPlaceConfirm }).click();
  if (outcome === "unconfirmed") {
    const heading = page.getByRole("heading", { name: copy.planningUnknown.title });
    await expect(page.getByRole("alertdialog")).toHaveCount(0);
    await expect(heading).toBeVisible();
    markEvidenceStage(info, "recovery-reopen");
    // Wait for the nested alertdialog keyboard handoff to focus the phase heading
    // and re-attach the outer dialog Escape handler.
    await expect(heading).toBeFocused();
    await page.keyboard.press("Escape");
    await expect(heading).toBeHidden();
    await page.getByRole("button", { name: copy.replan.viewRequest }).click();
    await expect(heading).toBeVisible();
    await expect(page.getByRole("button", { name: copy.target.create })).toHaveCount(0);
    const resume = page.getByRole("button", { name: copy.receipt.continue });
    await expect(resume).toBeVisible();
    markEvidenceStage(info, "recovery-reload");
    await page.reload();
    await resume.waitFor({ state: "visible" });
    markEvidenceStage(info, "recovery-resume");
    await resume.click();
    await expect(page).toHaveURL(new RegExp(`planId=${next}`));
    await expect(page.getByRole("button", { name: copy.preflight.run })).toBeVisible();
  } else {
    await expect(page).toHaveURL(new RegExp(`planId=${next}`));
    await expect(page.getByRole("button", { name: copy.preflight.run })).toBeVisible();
  }
  expect(writes.slice(2)).toEqual(["/recovery-plans"]);
});

test("directory Up navigation restores origin focus on mobile at 200% text zoom", async ({ page }) => {
  await page.setViewportSize({ width: 390, height: 844 });
  await seedSession(page);
  await mockLiveFeature(page);
  await page.goto(liveRoute);
  await expect(page.getByRole("list", { name: /File list|文件列表/ })).toBeVisible();
  await page.evaluate(() => { document.documentElement.style.fontSize = "200%"; });

  const directory = page.getByRole("button", { name: /(?:Open file or directory|打开文件或目录).*synthetic-directory/ });
  await directory.focus();
  await directory.press("Enter");
  await expect(page).toHaveURL(new RegExp(`parentEntryId=${fixture.ids.directoryEntry}`));
  const up = page.getByRole("button", { name: /Up one directory|返回上级目录/ });
  await expect(up).toBeEnabled();
  await up.click();

  await expect(page).not.toHaveURL(/parentEntryId=/);
  await expect(directory).toBeFocused();
  await expect(page.getByText("合成审计日志-synthetic-audit.log")).toBeVisible();
});

test("long backup actions stay readable at 200% mobile text zoom", async ({ page }) => {
  await page.setViewportSize({ width: 320, height: 800 });
  await seedSession(page, "en");
  await mockLiveFeature(page, "guided");
  await page.goto(liveRoute);
  await expect(page.getByRole("list", { name: "File list" })).toBeVisible();
  const checkbox = page.getByRole("checkbox", { name: /Select file or directory.*synthetic-audit/ });
  await checkbox.press("Space");
  await expect(checkbox).toBeChecked();
  await page.evaluate(() => { document.documentElement.style.fontSize = "200%"; });

  const expectActionFits = async (action: Locator) => {
    await expect(action).toBeVisible();
    await expect.poll(() => action.evaluate((el) => {
      const range = document.createRange();
      range.selectNodeContents(el);
      const box = el.getBoundingClientRect();
      return box.left >= -1 && box.right <= window.innerWidth + 1 &&
        [...range.getClientRects()].every((rect) => rect.left >= box.left - 1 && rect.right <= box.right + 1);
    })).toBe(true);
  };

  await expectActionFits(page.getByRole("button", { name: "Export selected" }));
  await expectActionFits(page.getByRole("button", { name: "Recover selected" }));

  await page.goto(`/app/backups/recovery?taskId=71&recoveryPointId=${fixture.ids.onlineRecoveryPoint}`);
  await page.evaluate(() => { document.documentElement.style.fontSize = "200%"; });
  await expectActionFits(page.getByRole("link", { name: "Browse this recovery point" }));

  await page.getByRole("tab", { name: "Overview" }).click();
  await expectActionFits(page.getByRole("link", { name: "Find backup files" }));
});

test("restore opens from a labeled action and uses registered destination names", async ({ page }) => {
  await page.setViewportSize({ width: 390, height: 844 });
  await seedSession(page, "en");
  await mockLiveFeature(page, "guided");
  await page.route((url) => url.pathname === "/api/v1/nodes", (route) =>
    route.fulfill(envelope([{ id: 9, name: "Test destination", host: "target.example.test" }, { id: 10, name: "Other destination", host: "other.example.test" }])),
  );
  await page.route((url) => url.pathname === "/api/v1/settings/backup-assets/recovery/target-roots", async (route) => {
    expect(new URL(route.request().url()).searchParams.get("node_id")).toBe("9");
    await route.fulfill(envelope({ schema_version: 1, items: [{ node_id: 9, root_id: "test-root", safe_label: "Test restore area" }] }));
  });
  await page.route("**/recovery-plans/guided/launch-options", (route) => route.fulfill(envelope(null, 503)));
  const planRequests: string[] = [];
  page.on("request", (request) => {
    if (request.method() === "POST" && ["/api/v1/recovery-plans", "/api/v1/recovery-plans/guided"].includes(new URL(request.url()).pathname)) {
      planRequests.push(request.url());
    }
  });
  await page.goto(liveRoute);
  await page.getByRole("checkbox", { name: /Select file or directory.*synthetic-audit/ }).press("Space");
  await page.getByRole("button", { name: "Recover selected" }).click();

  const dialog = page.getByRole("dialog", { name: en.backupAssets.guided.formTitle });
  await expect(dialog).toBeVisible();
  await expect(dialog.getByLabel(en.backupAssets.recovery.target.root)).toBeDisabled();
  await dialog.getByLabel(en.backupAssets.recovery.target.node).selectOption({ label: "Test destination" });
  await dialog.getByLabel(en.backupAssets.recovery.target.root).selectOption({ label: "Test restore area" });
  await expect(dialog.getByRole("button", { name: en.guidedPreflight.form.submitCheck })).toBeEnabled();
  expect(planRequests).toEqual([]);
});

for (const scenario of ["lost creation receipt", "refresh after acceptance", "refresh during submission", "canceling verification", "session expiry", "a recovery point without source proof"] as const) test(`guided restores handle ${scenario}`, async ({ page }) => {
  let originalKey = "";
  const reloadDuringStart = scenario === "refresh during submission";
  await page.setViewportSize({ width: 390, height: 844 });
  await seedSession(page, "en");
  await mockLiveFeature(page, scenario === "a recovery point without source proof" ? "unknown-proof" : "composed");
  const repo = guidedRepo;
  // Only the interrupted Start has a server-side unload fixture in database-repair.vite.ts.
  const planId = reloadDuringStart ? "ab".repeat(16) : "a".repeat(32);
  const preflightId = "b".repeat(32);
  const jobId = "c".repeat(32);
  const digest = "8".repeat(64);
  const proof = "eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxIn0.c2lnbmF0dXJl";
  const operation = "1".repeat(64);
  const emptyDelete = "2".repeat(64);
  const calls: string[] = [];
  const time = new Date().toISOString();
  const expiresAt = new Date(Date.now() + 300_000).toISOString();
  const stamp = { created_at: time, updated_at: time };
  const target = { target_mode: "isolated", target_node_id: 9, target_root_id: "test-root" };
  const metrics = { estimated_items: 3, estimated_bytes: 4096 };
  const plan = {
    schema_version: 1, id: planId, revision: "1", state: "draft", ...target, ...metrics, ...stamp,
    repository_id: repo.id, recovery_point_id: fixture.ids.onlineRecoveryPoint, conflict_policy: "fail_on_conflict",
    security_decision: "allow_clean", selection_digest: "3".repeat(64),
    operation_set_digest: operation, delete_set_digest: emptyDelete,
  };

  await page.route((url) => url.pathname.startsWith("/api/v1/"), async (route) => {
    const pathname = new URL(route.request().url()).pathname.slice("/api/v1".length);
    switch (pathname) {
      case "/backup-repositories":
        return route.fulfill(envelope({ items: [repo], next_cursor: null }));
      case "/nodes":
        return route.fulfill(envelope([{ id: 9, name: "Kuma destination", host: "target.example.test" }]));
      case "/settings/backup-assets/recovery/target-roots":
        return route.fulfill(envelope({ schema_version: 1, items: [{ node_id: 9, root_id: "test-root", safe_label: "Services" }] }));
      case "/recovery-plans/guided/launch-options":
        expect(route.request().postDataJSON()).not.toHaveProperty("entry_ids");
        return route.fulfill(envelope({ schema_version: 1, status: "supported", method: "docker_compose" }));
      case `/recovery-plan-receipts/guided/${fixture.ids.onlineRecoveryPoint}`:
        expect(route.request().method()).toBe("GET");
        expect(route.request().headers()["idempotency-key"]).toBe(originalKey);
        return route.fulfill(envelope({ schema_version: 1, plan_id: planId, recovery_point_id: plan.recovery_point_id, kind: "guided" }));
      case `/recovery-plans/${planId}`:
        return route.fulfill(envelope(plan));
      case `/recovery-plans/${planId}/guided-preflight`:
        expect(route.request().method()).toBe("GET");
        return route.fulfill(envelope({ schema_version: 1, plan_id: planId, plan_revision: plan.revision, remaining_ms: 120_000,
          ...(plan.state === "draft" ? { status: "draft" } : { status: "ready", preflight_id: preflightId }) }));
      case "/recovery-plans/guided":
        calls.push("plan");
        originalKey = route.request().headers()["idempotency-key"];
        if (scenario === "lost creation receipt") {
          return route.abort("connectionreset");
        }
        if (scenario === "a recovery point without source proof") {
          return route.fulfill({
            status: 409,
            contentType: "application/json",
            body: JSON.stringify({
              code: 409, message: "此备份缺少恢复所需的来源信息，无法执行引导恢复",
              data: { reason: { code: "composed_source_namespace_missing", params: {} } },
            }),
          });
        }
        return route.fulfill(envelope(plan));
      case `/recovery-plans/${planId}/preflights`:
        calls.push("preflight");
        plan.state = "preflight_ready";
        plan.revision = "2";
        if (scenario === "lost creation receipt") {
          return route.abort("connectionreset");
        }
        return route.fulfill(envelope({
          schema_version: 1, plan_id: planId, plan_revision: "2", persisted: true, eligible: true, preferred: true,
          reasons: [], preflight_id: preflightId, preflight_revision: "p1", target_mode: "isolated", conflict_policy: "fail_on_conflict",
          operation_set_digest: operation, delete_set_digest: emptyDelete,
          impact: { ...metrics, create_count: 3, overwrite_count: 0, skip_count: 0, delete_count: 0 },
          security: { decision: "allow_clean", finding_count: 0, overridable_categories: [] }, observed_at: time, expires_at: expiresAt,
        }));
      case `/recovery-plans/${planId}/launch-preview`:
        calls.push("preview");
        expect(route.request().postDataJSON()).toEqual({});
        return route.fulfill(envelope({
          schema_version: 1, compose_available: true, ports_available: true, images_cached: true,
          available_bytes: 64 * 1024 * 1024 * 1024, services: ["uptime-kuma"],
        }));
      case `/recovery-plans/${planId}/guided-intent`:
        calls.push("intent");
        expect(route.request().postDataJSON()).toMatchObject({ destination: "kuma-restore", start_after_restore: false });
        // Files only: no management choice reaches the server.
        expect(route.request().postDataJSON()).not.toHaveProperty("management");
        return route.fulfill(envelope({ schema_version: 1, intent_digest: digest }));
      case "/auth/step-up":
        calls.push("proof");
        expect(route.request().postDataJSON()).toMatchObject({ step_up_action: "asset.guided_recover", intent_digest: digest });
        return route.fulfill(envelope({ proof, expires_at: expiresAt, proof_ttl_seconds: 300 }));
      case `/recovery-plans/${planId}/guided-start`:
        calls.push("start");
        expect(route.request().postDataJSON()).toMatchObject({ destination: "kuma-restore", start_after_restore: false });
        expect(route.request().postDataJSON()).not.toHaveProperty("management");
        expect(route.request().headers()["x-xirang-step-up"]).toBe(proof);
        if (reloadDuringStart) return;
        if (scenario === "session expiry") return route.fulfill(envelope(null, 401));
        return route.fulfill(envelope({ schema_version: 1, plan_id: planId, job_id: jobId, replay: false }));
      case `/recovery-plans/${planId}/guided-job`:
        expect(route.request().method()).toBe("GET");
        expect(route.request().headers().authorization).toBe("Bearer e2e-admin-token");
        expect(new URL(route.request().url()).search).toBe("");
        if (reloadDuringStart) expect(calls.at(-1)).toBe("start");
        return route.fulfill(envelope({ schema_version: 1, plan_id: planId, job_id: calls.includes("start") ? jobId : null }));
      case `/recovery-jobs/${jobId}`:
        return route.fulfill(envelope({
          schema_version: 1, id: jobId, plan_id: planId, state: "succeeded", revision: "3", ...target, ...metrics, ...stamp,
          progress: { total_items: 3, completed_items: 3, succeeded_items: 3, failed_items: 0, skipped_items: 0, bytes_written: 4096 },
        }));
      case `/recovery-jobs/${jobId}/delivery`:
        return route.fulfill(envelope({ schema_version: 1, job_id: jobId, phase: "succeeded", files_published: true, start_requested: false, destination: "kuma-restore" }));
      default:
        return route.fallback();
    }
  });
  const copy = en.backupAssets.guided;
  await page.goto(liveRoute);
  if (scenario === "canceling verification") {
    await page.evaluate(() => { document.documentElement.style.fontSize = "200%"; });
  }
  await page.getByRole("button", { name: copy.restorePoint }).click();
  const dialog = page.getByRole("dialog", { name: copy.formTitle });
  await dialog.getByLabel(en.backupAssets.recovery.target.node).selectOption({ label: "Kuma destination" });
  await dialog.getByLabel(en.backupAssets.recovery.target.root).selectOption({ label: "Services" });
  await dialog.getByLabel(copy.form.directory).fill("kuma-restore");
  // How to finish is chosen only after the check; the form itself sends nothing until it is submitted.
  await expect(dialog.getByRole("checkbox", { name: copy.launch.start })).toHaveCount(0);
  expect(calls).toEqual([]);
  await dialog.getByRole("button", { name: en.guidedPreflight.form.submitCheck }).click();
  if (scenario === "lost creation receipt") {
    const resume = page.getByRole("button", { name: en.backupAssets.recovery.receipt.continue });
    await expect(resume).toBeVisible();
    await page.keyboard.press("Escape");
    await expect(dialog).toBeHidden();
    await expect(page.getByRole("button", { name: en.backupAssets.recovery.replan.viewRequest })).toBeFocused();
    await page.reload();
    await resume.click();
    await expect(dialog.getByLabel(en.backupAssets.recovery.target.node)).toBeDisabled();
    await expect(dialog.getByLabel(en.backupAssets.recovery.target.root)).toHaveValue("test-root");
    expect(calls).toEqual(["plan"]);
    await dialog.getByLabel(copy.form.directory).fill("kuma-restore");
    await dialog.getByRole("button", { name: en.guidedPreflight.form.submitCheck }).click();
    await expect(dialog.getByText(en.backupAssets.recovery.preflight.unavailable)).toBeVisible();
    await page.reload();
    await resume.click();
    await expect(dialog.getByLabel(en.backupAssets.recovery.target.root)).toBeDisabled();
    await dialog.getByLabel(copy.form.directory).fill("kuma-restore");
    await dialog.getByRole("button", { name: en.guidedPreflight.form.submitCheck }).click();
  }
  if (scenario === "a recovery point without source proof") {
    // The refusal is named with its remedy, in place of the server's text, and nothing proceeds to verification.
    const alert = dialog.getByRole("alert").filter({ hasText: copy.sourceProofMissing.title });
    await expect(alert).toBeVisible();
    await expect(alert).toContainText(copy.sourceProofMissing.body);
    await expect(alert).not.toContainText("此备份缺少恢复所需的来源信息");
    await expect(page.getByRole("dialog", { name: en.stepUp.title })).toHaveCount(0);
    expect(await dialog.evaluate((element) => element.scrollWidth <= element.clientWidth)).toBe(true);
    expect(calls).toEqual(["plan"]);
    return;
  }
  // Compose is available on the target and no port conflicts, so it is preselected; Engine stays offered.
  const finish = dialog.getByRole("group", { name: en.guidedPreflight.finish.legend });
  await expect(finish.getByRole("radio", { name: en.guidedPreflight.finish.compose })).toBeChecked();
  await expect(finish.getByRole("radio", { name: en.guidedPreflight.finish.engine })).not.toBeChecked();
  // The Compose choice states what it adds to the new folder and what it leaves alone.
  await expect(dialog).toContainText(en.guidedPreflight.finish.composeFiles);
  await expect(dialog).toContainText(en.guidedPreflight.finish.composeKeeps);
  // Reviewing writes nothing: no intent, verification or start until the review is confirmed.
  expect(calls).toEqual(["plan", "preflight", "preview"]);
  await finish.getByRole("radio", { name: en.guidedPreflight.finish.files }).check();
  await dialog.getByRole("button", { name: copy.form.submitFiles }).click();
  if (scenario === "canceling verification") {
    const verification = page.getByRole("dialog", { name: en.stepUp.title });
    await expect(page.getByLabel(en.stepUp.codeLabel)).toBeFocused();
    // One Escape cancels only the verification prompt; the restore form stays with its outcome.
    await page.keyboard.press("Escape");
    await expect(verification).toBeHidden();
    await expect(dialog).toBeVisible();
    await expect(dialog.getByText(copy.error.verification_incomplete)).toBeVisible();
    await expect.poll(() => dialog.evaluate((element) => element.contains(document.activeElement))).toBe(true);
    expect(calls).toEqual(["plan", "preflight", "preview", "intent"]);
    // A second, deliberate Escape dismisses the restore form and returns focus to its trigger.
    await page.keyboard.press("Escape");
    await expect(dialog).toBeHidden();
    await expect(page.getByRole("button", { name: en.backupAssets.recovery.replan.viewRequest })).toBeFocused();
    await expect(page.getByRole("button", { name: en.backupAssets.recovery.receipt.continue })).toBeVisible();
    expect(calls).toEqual(["plan", "preflight", "preview", "intent"]);
    return;
  }
  await page.getByLabel(en.stepUp.codeLabel).fill("123456");
  await page.getByRole("button", { name: en.stepUp.verify }).click();

  if (scenario === "session expiry") {
    await expect.poll(() => {
      const url = new URL(page.url());
      return url.pathname === "/login" ? url.searchParams.get("redirect") : null;
    }).toBe(liveRoute);
    expect(calls).toEqual(["plan", "preflight", "preview", "intent", "proof", "start"]);
    return;
  }

  if (reloadDuringStart) {
    await expect.poll(() => calls.at(-1)).toBe("start");
    await expect(page).toHaveURL(/guided=1/);
    expect(new URL(page.url()).searchParams.has("jobId")).toBe(false);
    const lookup = page.waitForResponse((response) =>
      new URL(response.url()).pathname === `/api/v1/recovery-plans/${planId}/guided-job` && response.ok());
    await page.reload();
    await lookup;
    await expect(page).toHaveURL((url) => url.searchParams.get("planId") === planId && url.searchParams.get("jobId") === jobId);
  }

  await expect(page).toHaveURL(/guided=1/);
  const progress = page.getByRole("region", { name: copy.progress.title, exact: true });
  await expectProgressBadge(progress, copy.progress.badge.published, "success");
  await page.reload();
  await expectProgressBadge(progress, copy.progress.badge.published, "success");
  expect(calls).toEqual(["plan", "preflight", "preview", "intent", "proof", "start"]);
});

/**
 * A supported source whose review depends on the start conditions read from the target. `previews` answers each
 * launch-preview in turn (the last repeats); a number answers with that HTTP status. Intent and start bodies are
 * kept so the chosen finish can be checked on the wire.
 */
async function mockGuidedReview(page: Page, previews: Array<Record<string, unknown> | number>) {
  const repo = guidedRepo;
  const planId = "2".repeat(32);
  const jobId = "4".repeat(32);
  const digest = "7".repeat(64);
  const proof = "eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxIn0.c2lnbmF0dXJl";
  const operation = "1".repeat(64);
  const emptyDelete = "2".repeat(64);
  const calls: string[] = [];
  const bodies: Record<"intent" | "start", unknown[]> = { intent: [], start: [] };
  const time = new Date().toISOString();
  const expiresAt = new Date(Date.now() + 300_000).toISOString();
  const target = { target_mode: "isolated", target_node_id: 9, target_root_id: "test-root" };
  const metrics = { estimated_items: 3, estimated_bytes: 4096 };
  await page.route((url) => url.pathname.startsWith("/api/v1/"), async (route) => {
    const request = route.request();
    const pathname = new URL(request.url()).pathname.slice("/api/v1".length);
    switch (pathname) {
      case "/backup-repositories":
        return route.fulfill(envelope({ items: [repo], next_cursor: null }));
      case "/nodes":
        return route.fulfill(envelope([{ id: 9, name: "Kuma destination", host: "target.example.test" }]));
      case "/settings/backup-assets/recovery/target-roots":
        return route.fulfill(envelope({ schema_version: 1, items: [{ node_id: 9, root_id: "test-root", safe_label: "Services" }] }));
      case "/recovery-plans/guided/launch-options":
        return route.fulfill(envelope({ schema_version: 1, status: "supported", method: "docker_compose" }));
      case "/recovery-plans/guided":
        calls.push("plan");
        return route.fulfill(envelope({
          schema_version: 1, id: planId, revision: "1", state: "draft", ...target, ...metrics, created_at: time, updated_at: time,
          repository_id: repo.id, recovery_point_id: fixture.ids.onlineRecoveryPoint, conflict_policy: "fail_on_conflict",
          security_decision: "allow_clean", selection_digest: "3".repeat(64),
          operation_set_digest: operation, delete_set_digest: emptyDelete,
        }));
      case `/recovery-plans/${planId}`:
        return route.fulfill(envelope({
          schema_version: 1, id: planId, revision: "2", state: "preflight_ready", ...target, ...metrics, created_at: time, updated_at: time,
          repository_id: repo.id, recovery_point_id: fixture.ids.onlineRecoveryPoint, conflict_policy: "fail_on_conflict",
          security_decision: "allow_clean", selection_digest: "3".repeat(64), operation_set_digest: operation, delete_set_digest: emptyDelete,
        }));
      case `/recovery-plans/${planId}/guided-preflight`:
        return route.fulfill(envelope({ schema_version: 1, plan_id: planId, plan_revision: "2", status: "ready",
          remaining_ms: 120_000, preflight_id: "8".repeat(32) }));
      case `/recovery-plans/${planId}/preflights`:
        calls.push("preflight");
        return route.fulfill(envelope({
          schema_version: 1, plan_id: planId, plan_revision: "2", persisted: true, eligible: true, preferred: true,
          reasons: [], preflight_id: "8".repeat(32), preflight_revision: "p1", target_mode: "isolated", conflict_policy: "fail_on_conflict",
          operation_set_digest: operation, delete_set_digest: emptyDelete,
          impact: { ...metrics, create_count: 3, overwrite_count: 0, skip_count: 0, delete_count: 0 },
          security: { decision: "allow_clean", finding_count: 0, overridable_categories: [] }, observed_at: time, expires_at: expiresAt,
        }));
      case `/recovery-plans/${planId}/launch-preview`: {
        const reply = previews[Math.min(calls.filter((call) => call === "preview").length, previews.length - 1)];
        calls.push("preview");
        expect(request.postDataJSON()).toEqual({});
        return route.fulfill(typeof reply === "number" ? envelope(null, reply) : envelope({ schema_version: 1, ...reply }));
      }
      case `/recovery-plans/${planId}/guided-intent`:
        calls.push("intent");
        bodies.intent.push(request.postDataJSON());
        return route.fulfill(envelope({ schema_version: 1, intent_digest: digest }));
      case "/auth/step-up":
        calls.push("proof");
        expect(request.postDataJSON()).toMatchObject({ step_up_action: "asset.guided_recover", intent_digest: digest });
        return route.fulfill(envelope({ proof, expires_at: expiresAt, proof_ttl_seconds: 300 }));
      case `/recovery-plans/${planId}/guided-start`:
        calls.push("start");
        bodies.start.push(request.postDataJSON());
        expect(request.headers()["x-xirang-step-up"]).toBe(proof);
        return route.fulfill(envelope({ schema_version: 1, plan_id: planId, job_id: jobId, replay: false }));
      case `/recovery-plans/${planId}/guided-job`:
        return route.fulfill(envelope({ schema_version: 1, plan_id: planId, job_id: calls.includes("start") ? jobId : null }));
      case `/recovery-jobs/${jobId}`:
        return route.fulfill(envelope({
          schema_version: 1, id: jobId, plan_id: planId, state: "succeeded", revision: "3", ...target, ...metrics,
          created_at: time, updated_at: time,
          progress: { total_items: 3, completed_items: 3, succeeded_items: 3, failed_items: 0, skipped_items: 0, bytes_written: 4096 },
        }));
      case `/recovery-jobs/${jobId}/delivery`:
        return route.fulfill(envelope({
          schema_version: 1, job_id: jobId, phase: "succeeded", files_published: true, start_requested: true,
          app_started: true, management: "engine", destination: "kuma-restore",
        }));
      default:
        return route.fallback();
    }
  });
  return { calls, bodies };
}

test("guided review with a taken port offers files only until a recheck finds the port free, on a narrow screen", async ({ page }) => {
  await page.setViewportSize({ width: 360, height: 780 });
  await seedSession(page, "en");
  await mockLiveFeature(page, "composed");
  const { calls } = await mockGuidedReview(page, [
    { compose_available: true, ports_available: false, images_cached: true, services: ["uptime-kuma"] },
    { compose_available: true, ports_available: true, images_cached: true, services: ["uptime-kuma"] },
  ]);
  const copy = en.backupAssets.guided;
  const review = en.guidedPreflight;
  await page.goto(liveRoute);
  await page.getByRole("button", { name: copy.restorePoint }).click();
  const dialog = page.getByRole("dialog", { name: copy.formTitle });
  await dialog.getByLabel(en.backupAssets.recovery.target.node).selectOption({ label: "Kuma destination" });
  await dialog.getByLabel(en.backupAssets.recovery.target.root).selectOption({ label: "Services" });
  await dialog.getByLabel(copy.form.directory).fill("kuma-restore");
  await dialog.getByRole("button", { name: review.form.submitCheck }).click();

  // A known port conflict never offers a start: files only, the reason, and a way to check again.
  const finish = dialog.getByRole("group", { name: review.finish.legend });
  await expect(dialog.getByText(review.finish.portsConflict)).toBeVisible();
  await expect(finish.getByRole("radio", { name: review.finish.files })).toBeChecked();
  await expect(finish.getByRole("radio", { name: review.finish.engine })).toHaveCount(0);
  await expect(finish.getByRole("radio", { name: review.finish.compose })).toHaveCount(0);
  await expect(dialog.getByRole("button", { name: copy.form.submitStart })).toHaveCount(0);
  expect(await dialog.evaluate((element) => element.scrollWidth <= element.clientWidth)).toBe(true);
  await page.screenshot({ path: test.info().outputPath("guided-review-port-conflict-en-narrow.png"), fullPage: true });
  expect(calls).toEqual(["plan", "preflight", "preview"]);

  const again = dialog.getByRole("button", { name: review.review.recheck });
  await again.focus();
  await page.keyboard.press("Enter");
  // The recheck reads the existing check and refreshes only the launch preview.
  await expect(finish.getByRole("radio", { name: review.finish.compose })).toBeChecked();
  await expect(finish.getByRole("radio", { name: review.finish.engine })).toBeVisible();
  await expect(dialog.getByText(review.finish.portsConflict)).toHaveCount(0);
  await expect(dialog.getByRole("button", { name: copy.form.submitStart })).toBeVisible();
  expect(calls).toEqual(["plan", "preflight", "preview", "preview"]);
  expect(await dialog.evaluate((element) => element.scrollWidth <= element.clientWidth)).toBe(true);
});

test("guided review whose start conditions can't be read defaults to files and starts with Engine only by choice, on a narrow screen", async ({ page }) => {
  await page.setViewportSize({ width: 360, height: 780 });
  await seedSession(page, "zh");
  await mockLiveFeature(page, "composed");
  const { calls, bodies } = await mockGuidedReview(page, [503]);
  const copy = zh.backupAssets.guided;
  const review = zh.guidedPreflight;
  await page.goto(liveRoute);
  await page.getByRole("button", { name: copy.restorePoint }).click();
  const dialog = page.getByRole("dialog", { name: copy.formTitle });
  await dialog.getByLabel(zh.backupAssets.recovery.target.node).selectOption({ label: "Kuma destination" });
  await dialog.getByLabel(zh.backupAssets.recovery.target.root).selectOption({ label: "Services" });
  await dialog.getByLabel(copy.form.directory).fill("kuma-restore");
  await dialog.getByRole("button", { name: review.form.submitCheck }).click();

  const finish = dialog.getByRole("group", { name: review.finish.legend });
  await expect(dialog.getByText(review.preview.unknown)).toBeVisible();
  await expect(finish.getByRole("radio", { name: review.finish.files })).toBeChecked();
  await expect(finish.getByRole("radio", { name: review.finish.engine })).not.toBeChecked();
  await expect(finish.getByRole("radio", { name: review.finish.compose })).toHaveCount(0);
  await expect(dialog.getByText(review.finish.engineUnchecked)).toHaveCount(0);

  // Retrying reads the start conditions again and nothing else.
  await dialog.getByRole("button", { name: zh.common.retry, exact: true }).click();
  await expect.poll(() => calls.filter((call) => call === "preview").length).toBe(2);
  await expect(dialog.getByText(review.preview.unknown)).toBeVisible();
  expect(calls).toEqual(["plan", "preflight", "preview", "preview"]);

  // Starting unchecked is an explicit choice, named with its risk.
  await finish.getByRole("radio", { name: review.finish.engine }).check();
  await expect(dialog.getByText(review.finish.engineUnchecked)).toBeVisible();
  expect(await dialog.evaluate((element) => element.scrollWidth <= element.clientWidth)).toBe(true);
  await page.screenshot({ path: test.info().outputPath("guided-review-unchecked-engine-zh-narrow.png"), fullPage: true });
  expect(calls).toEqual(["plan", "preflight", "preview", "preview"]);
  await dialog.getByRole("button", { name: copy.form.submitStart }).click();
  await page.getByLabel(zh.stepUp.codeLabel).fill("123456");
  await page.getByRole("button", { name: zh.stepUp.verify }).click();

  await expect(page).toHaveURL(/guided=1/);
  await expect.poll(() => calls.at(-1)).toBe("start");
  const chosen = { destination: "kuma-restore", start_after_restore: true, management: "engine" };
  expect(bodies.intent).toEqual([expect.objectContaining(chosen)]);
  expect(bodies.start).toEqual([expect.objectContaining(chosen)]);
  expect(calls).toEqual(["plan", "preflight", "preview", "preview", "intent", "proof", "start"]);
});

test("guided restore on a node without registered destinations restores to a full path by keyboard on a narrow screen", async ({ page }) => {
  await page.setViewportSize({ width: 320, height: 720 });
  await seedSession(page, "en");
  await mockLiveFeature(page, "guided");
  const repo = guidedRepo;
  const planId = "d".repeat(32);
  const preflightId = "e".repeat(32);
  const jobId = "f".repeat(32);
  const digest = "9".repeat(64);
  const proof = "eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxIn0.c2lnbmF0dXJl";
  const operation = "1".repeat(64);
  const emptyDelete = "2".repeat(64);
  const calls: string[] = [];
  const time = new Date().toISOString();
  const expiresAt = new Date(Date.now() + 300_000).toISOString();
  const stamp = { created_at: time, updated_at: time };
  // The server issues an opaque root for a path plan; the browser never sees a host path in it.
  const target = { target_mode: "isolated", target_node_id: 12, target_root_id: "g-5f1c2a" };
  const metrics = { estimated_items: 3, estimated_bytes: 4096 };

  await page.route((url) => url.pathname.startsWith("/api/v1/"), async (route) => {
    const request = route.request();
    const pathname = new URL(request.url()).pathname.slice("/api/v1".length);
    if (request.method() !== "GET" && pathname.startsWith("/settings/")) calls.push(`settings:${pathname}`);
    switch (pathname) {
      case "/backup-repositories":
        return route.fulfill(envelope({ items: [repo], next_cursor: null }));
      case "/nodes":
        return route.fulfill(envelope([{ id: 12, name: "racknerd-bf-2025-dc3", host: "target.example.test" }]));
      case "/settings/backup-assets/recovery/target-roots":
        return route.fulfill(envelope({ schema_version: 1, items: [] }));
      case "/recovery-plans/guided/launch-options":
        calls.push("launch-options");
        return route.fulfill(envelope(null, 503));
      case "/recovery-plans/guided":
        calls.push("plan");
        expect(request.postDataJSON()).toMatchObject({ target_node_id: 12, absolute_destination: "/opt/kuma-restored" });
        expect(request.postDataJSON()).not.toHaveProperty("target_root_id");
        return route.fulfill(envelope({
          schema_version: 1, id: planId, revision: "1", state: "draft", ...target, ...metrics, ...stamp,
          repository_id: repo.id, recovery_point_id: fixture.ids.onlineRecoveryPoint, conflict_policy: "fail_on_conflict",
          security_decision: "allow_clean", selection_digest: "3".repeat(64),
          operation_set_digest: operation, delete_set_digest: emptyDelete,
        }));
      case `/recovery-plans/${planId}/preflights`:
        calls.push("preflight");
        return route.fulfill(envelope({
          schema_version: 1, plan_id: planId, plan_revision: "2", persisted: true, eligible: true, preferred: true,
          reasons: [], preflight_id: preflightId, preflight_revision: "p1", target_mode: "isolated", conflict_policy: "fail_on_conflict",
          operation_set_digest: operation, delete_set_digest: emptyDelete,
          impact: { ...metrics, create_count: 3, overwrite_count: 0, skip_count: 0, delete_count: 0 },
          security: { decision: "allow_clean", finding_count: 0, overridable_categories: [] }, observed_at: time, expires_at: expiresAt,
        }));
      case `/recovery-plans/${planId}/guided-intent`:
        calls.push("intent");
        expect(request.postDataJSON()).toMatchObject({ destination: "kuma-restored", start_after_restore: false });
        expect(request.postDataJSON()).not.toHaveProperty("management");
        return route.fulfill(envelope({ schema_version: 1, intent_digest: digest }));
      case "/auth/step-up":
        calls.push("proof");
        expect(request.postDataJSON()).toMatchObject({ step_up_action: "asset.guided_recover", intent_digest: digest });
        return route.fulfill(envelope({ proof, expires_at: expiresAt, proof_ttl_seconds: 300 }));
      case `/recovery-plans/${planId}/guided-start`:
        calls.push("start");
        expect(request.postDataJSON()).toMatchObject({ destination: "kuma-restored", start_after_restore: false });
        expect(request.headers()["x-xirang-step-up"]).toBe(proof);
        return route.fulfill(envelope({ schema_version: 1, plan_id: planId, job_id: jobId, replay: false }));
      case `/recovery-plans/${planId}/guided-job`:
        return route.fulfill(envelope({ schema_version: 1, plan_id: planId, job_id: calls.includes("start") ? jobId : null }));
      case `/recovery-jobs/${jobId}`:
        return route.fulfill(envelope({
          schema_version: 1, id: jobId, plan_id: planId, state: "succeeded", revision: "3", ...target, ...metrics, ...stamp,
          progress: { total_items: 3, completed_items: 3, succeeded_items: 3, failed_items: 0, skipped_items: 0, bytes_written: 4096 },
        }));
      // Core pairs a succeeded job only with a succeeded delivery.
      case `/recovery-jobs/${jobId}/delivery`:
        return route.fulfill(envelope({
          schema_version: 1, job_id: jobId, phase: "succeeded", files_published: true, start_requested: false,
          destination: "kuma-restored", absolute_destination: "/opt/kuma-restored",
        }));
      default:
        return route.fallback();
    }
  });
  const copy = en.backupAssets.guided;
  await page.goto(liveRoute);
  await page.getByRole("button", { name: copy.restorePoint }).click();
  const dialog = page.getByRole("dialog", { name: copy.formTitle });

  // The only node has no registered destinations: one full-path field replaces the destination picker.
  const path = dialog.getByLabel(copy.form.path);
  await expect(path).toBeVisible();
  await expect(dialog.getByLabel(en.backupAssets.recovery.target.root)).toHaveCount(0);
  await expect(dialog.getByText(/administrator/i)).toHaveCount(0);

  // The failed source check is named and retryable.
  const launchError = dialog.getByText(en.guidedPreflight.launch.error);
  await expect(launchError).toBeVisible();
  const launchReads = () => calls.filter((call) => call === "launch-options").length;
  const readsBeforeRetry = launchReads();
  await dialog.getByRole("button", { name: en.common.retry }).press("Enter");
  await expect.poll(launchReads).toBeGreaterThan(readsBeforeRetry);
  await expect(launchError).toBeVisible();
  // Focus stays in the section being retried instead of falling back to the dialog.
  await expect(dialog.getByRole("group", { name: copy.form.afterLegend })).toBeFocused();
  const restoreCalls = () => calls.filter((call) => call !== "launch-options");
  const check = dialog.getByRole("button", { name: en.guidedPreflight.form.submitCheck });
  await expect(check).toBeDisabled();

  // Another job's private workspace is never a destination, at any depth.
  await path.fill("/srv/.xirang-guided-jobs/0123456789abcdef0123456789abcdef/kuma-restored");
  await expect(dialog.getByText(copy.form.pathIssue.workspace)).toBeVisible();
  await expect(path).toHaveAttribute("aria-invalid", "true");
  await expect(check).toBeDisabled();
  await path.fill("");

  await path.focus();
  await page.keyboard.type("/kuma-restored");
  await expect(dialog.getByText(copy.form.pathIssue.top_level)).toBeVisible();
  await expect(check).toBeDisabled();
  await page.keyboard.press("Home");
  await page.keyboard.type("/opt");
  await expect(path).toHaveValue("/opt/kuma-restored");
  await expect(dialog.getByText("racknerd-bf-2025-dc3 · /opt/kuma-restored")).toBeVisible();
  await expect(check).toBeEnabled();
  expect(await dialog.evaluate((element) => element.scrollWidth <= element.clientWidth)).toBe(true);
  expect(restoreCalls()).toEqual([]);

  await page.keyboard.press("Enter");
  // Launch could not be checked, so the review offers files only and says why; it still waits for a confirm.
  await expect(dialog.getByText(en.guidedPreflight.preview.notChecked)).toBeVisible();
  const finish = dialog.getByRole("group", { name: en.guidedPreflight.finish.legend });
  await expect(finish.getByRole("radio", { name: en.guidedPreflight.finish.files })).toBeChecked();
  await expect(finish.getByRole("radio", { name: en.guidedPreflight.finish.engine })).toHaveCount(0);
  await expect(finish.getByRole("radio", { name: en.guidedPreflight.finish.compose })).toHaveCount(0);
  expect(restoreCalls()).toEqual(["plan", "preflight"]);
  expect(await dialog.evaluate((element) => element.scrollWidth <= element.clientWidth)).toBe(true);
  await dialog.getByRole("button", { name: copy.form.submitFiles }).focus();
  await page.keyboard.press("Enter");
  await expect(page.getByLabel(en.stepUp.codeLabel)).toBeFocused();
  await page.keyboard.type("123456");
  await page.keyboard.press("Enter");

  const folder = page.getByRole("definition").filter({ hasText: "racknerd-bf-2025-dc3 · /opt/kuma-restored" });
  await expectProgressBadge(
    page.getByRole("region", { name: copy.progress.title, exact: true }), copy.progress.badge.published, "success",
  );
  await expect(folder).toBeVisible();
  await page.reload();
  await expect(folder).toBeVisible();
  expect(page.url()).not.toContain("kuma-restored");
  expect(await page.evaluate(() => JSON.stringify([{ ...localStorage }, { ...sessionStorage }]))).not.toContain("kuma-restored");
  expect(restoreCalls()).toEqual(["plan", "preflight", "intent", "proof", "start"]);
});

/**
 * Controlled reads for one running direct-path guided restore of 201 items (199,602,176 bytes). Each scenario
 * mutates `reads` to change what the next poll sees. Screenshots land in this test's output directory
 * (`test-results/<test>/guided-*.png`) for visual review; they are not assertions.
 */
async function mockGuidedRun(page: Page, progress: Record<string, unknown>) {
  const planId = "7".repeat(32);
  const jobId = "5".repeat(32);
  const now = Date.now();
  const at = (offsetMs: number) => new Date(now + offsetMs).toISOString();
  const job = (state: string) => ({
    schema_version: 1, id: jobId, plan_id: planId, state, revision: "4", target_mode: "isolated",
    target_node_id: 9, target_root_id: "g-5f1c2a", estimated_items: 201, estimated_bytes: 199_602_176,
    progress: { total_items: 201, skipped_items: 0, failed_items: 0, ...reads.confirmed },
    created_at: at(-600_000), updated_at: at(-5_000),
  });
  const reads = {
    // The job's confirmed items; the observed item is always the next one.
    confirmed: { completed_items: 56, succeeded_items: 56, bytes_written: 31_457_280 },
    jobStatus: 200,
    deliveryStatus: 200,
    jobState: "running",
    cancelBodies: [] as unknown[],
    progress: {
      stage: "uploading", started_at: at(-600_000), deadline_at: at(7_200_000 - 600_000), updated_at: at(-4_000),
      attempt_id: "e".repeat(32),
      item_index: 57, item_bytes: 4_194_304, transferred_bytes: 1_310_720, bytes_per_second: 51_200, ssh_connect_ms: 1_840,
      ...progress,
    } as Record<string, unknown>,
  };
  await page.route((url) => url.pathname.startsWith("/api/v1/"), async (route) => {
    const pathname = new URL(route.request().url()).pathname.slice("/api/v1".length);
    switch (pathname) {
      case "/nodes":
        return route.fulfill(envelope([{ id: 9, name: "Kuma destination", host: "target.example.test" }]));
      case "/settings/backup-assets/recovery/target-roots":
        return route.fulfill(envelope({ schema_version: 1, items: [] }));
      case `/recovery-jobs/${jobId}`:
        return route.fulfill(reads.jobStatus === 200 ? envelope(job(reads.jobState)) : envelope(null, reads.jobStatus));
      case `/recovery-jobs/${jobId}/delivery`:
        return route.fulfill(reads.deliveryStatus === 200
          ? envelope({
            schema_version: 1, job_id: jobId, phase: "awaiting_files", files_published: false, start_requested: false,
            destination: "kuma-restored", absolute_destination: "/opt/kuma-restored", progress: reads.progress,
          })
          : envelope(null, reads.deliveryStatus));
      case `/recovery-jobs/${jobId}/cancel`:
        reads.cancelBodies.push(route.request().postDataJSON());
        reads.jobState = "canceled";
        return route.fulfill(envelope(job("canceled")));
      default:
        return route.fallback();
    }
  });
  return { reads, route: `/app/backups/recovery?planId=${planId}&jobId=${jobId}&guided=1` };
}

const noHorizontalOverflow = (page: Page) => page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth);

type BadgeTone = "success" | "warning" | "destructive" | "info" | "neutral";

function progressBadge(progress: Locator, label: string) {
  const escaped = label.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
  return progress.getByRole("status").filter({ hasText: new RegExp(`^${escaped}$`) });
}

async function expectProgressBadge(progress: Locator, label: string, tone: BadgeTone) {
  const badge = progressBadge(progress, label).getByText(label, { exact: true });
  await expect(badge).toBeVisible();
  await expect(badge).toHaveAttribute("data-tone", tone);
}

/** Standing explanations the restore page no longer shows; a fragment of each former sentence. */
const removedGuidedExplanations = {
  en: [
    "Observed by the server while it works", "Times are shown in this browser's time zone",
    "Checks the started app once more", "Not data progress", "not network round-trip time",
    "each item is checked up to three times", "The restore runs on the Xirang server",
    "Xirang doesn't change them after the restore", "doesn't mean this address is reachable",
  ],
  zh: [
    "由服务器在执行中观察所得", "时间按此浏览器所在时区显示", "再次检查已启动的应用", "不代表数据有进展",
    "不是网络往返时间", "每个条目最多核对三次", "恢复在息壤服务器上执行", "恢复完成后息壤不会再改动它们",
    "节点本机检查通过不代表",
  ],
};

test("guided progress shows a slow but healthy upload with live detail on a desktop", async ({ page }) => {
  await page.setViewportSize({ width: 1280, height: 900 });
  await seedSession(page, "en");
  await mockLiveFeature(page);
  const { route } = await mockGuidedRun(page, { network_issue: "slow_connection" });
  const copy = en.backupAssets.guided.progress;
  await page.goto(route);

  // The current item and the elapsed time lead; rates, SSH timing and the limit wait in the folded details.
  const progress = page.getByRole("region", { name: copy.title, exact: true });
  await expect(progress).toContainText(`${fillCopy(copy.current.uploading, { position: "57/201" })} · 1.3 MB / 4.0 MB`);
  await expect(progress).toContainText(new RegExp(`${copy.timing.elapsed}\\s*10m \\d+s`));
  const details = progress.locator("details").filter({ has: page.locator("summary", { hasText: copy.details.title }) });
  await expect(details.getByText("50.0 KB/s")).toBeHidden();
  await details.locator("summary").click();
  await expect(details).toContainText("50.0 KB/s");
  await expect(details).toContainText("1,840 ms");
  await expect(details).toContainText(/1h 49m \d+s/);
  await expect(page.getByText(copy.network.slow_connection)).toBeVisible();
  // A slow link is information: nothing in the progress is announced as an alert.
  await expect(progress.getByRole("alert")).toHaveCount(0);
  for (const fragment of removedGuidedExplanations.en) await expect(page.locator("main")).not.toContainText(fragment);
  await expect(page.getByRole("button", { name: copy.cancel.action })).toBeVisible();
  expect(await noHorizontalOverflow(page)).toBe(true);
  await page.screenshot({ path: test.info().outputPath("guided-slow-en-desktop.png"), fullPage: true });
});

test("guided progress names a real disconnect in Chinese on a phone", async ({ page }) => {
  await page.setViewportSize({ width: 390, height: 844 });
  await seedSession(page, "zh");
  await mockLiveFeature(page);
  const { route } = await mockGuidedRun(page, { network_issue: "disconnected" });
  await page.goto(route);

  const P = zh.backupAssets.guided.progress;
  await expect(page.getByRole("region", { name: P.title, exact: true }))
    .toContainText(fillCopy(P.current.uploading, { position: "57/201" }));
  await expect(page.getByRole("alert").filter({ hasText: copyPattern(P.network.disconnected) })).toBeVisible();
  expect(await noHorizontalOverflow(page)).toBe(true);
  await page.screenshot({ path: test.info().outputPath("guided-disconnected-zh-mobile.png"), fullPage: true });
});

test("guided progress keeps the last view when this browser can't refresh and recovers after a reload", async ({ page }) => {
  await page.setViewportSize({ width: 390, height: 844 });
  await seedSession(page, "en");
  await mockLiveFeature(page);
  const { reads, route } = await mockGuidedRun(page, {});
  const copy = en.backupAssets.guided.progress;
  await page.goto(route);
  const progress = page.getByRole("region", { name: copy.title, exact: true });
  await expect(progress).toContainText(fillCopy(copy.current.uploading, { position: "57/201" }));

  reads.deliveryStatus = 503;
  const stale = page.getByText(copyPattern(copy.stale));
  await expect(stale).toBeVisible({ timeout: 20_000 });
  // The browser's own refresh failing is never presented as a target-node connection problem or as live activity;
  // the last confirmed totals stay in view.
  for (const issue of Object.values(copy.network)) await expect(page.getByText(copyPattern(issue))).toHaveCount(0);
  await expect(progress).not.toContainText(fillCopy(copy.current.uploading, { position: "57/201" }));
  await expect(progress).toContainText(copyPattern(copy.transfer.value, { total: "190.4 MB", completed: "56", items: "201" }));
  await page.screenshot({ path: test.info().outputPath("guided-stale-en-mobile.png"), fullPage: true });

  reads.deliveryStatus = 200;
  // Item 57 is confirmed (4 MB) before item 58 is observed, as the server records them.
  reads.confirmed = { completed_items: 57, succeeded_items: 57, bytes_written: 31_457_280 + 4_194_304 };
  reads.progress = { ...reads.progress, item_index: 58, transferred_bytes: 0, updated_at: new Date().toISOString() };
  await page.reload();
  await expect(progress).toContainText(fillCopy(copy.current.uploading, { position: "58/201" }));
  await expect(stale).toHaveCount(0);
});

test("guided progress flags a quiet period and cancels by keyboard on a narrow screen", async ({ page }) => {
  await page.setViewportSize({ width: 320, height: 720 });
  await seedSession(page, "en");
  await mockLiveFeature(page);
  const { reads, route } = await mockGuidedRun(page, { updated_at: new Date(Date.now() - 180_000).toISOString() });
  const copy = en.backupAssets.guided.progress;
  await page.goto(route);

  await expect(page.getByText(copyPattern(copy.quiet))).toBeVisible();
  await expect(page.getByRole("region", { name: copy.title }).getByRole("alert")).toHaveCount(0);
  expect(await noHorizontalOverflow(page)).toBe(true);
  await page.screenshot({ path: test.info().outputPath("guided-quiet-en-narrow.png"), fullPage: true });

  const trigger = page.getByRole("button", { name: copy.cancel.action });
  await trigger.focus();
  await page.keyboard.press("Enter");
  const dialog = page.getByRole("alertdialog", { name: copy.cancel.confirmTitle });
  await expect(dialog).toBeVisible();
  await expect(dialog.getByRole("button", { name: copy.cancel.keep })).toBeFocused();
  // Escape keeps the restore running and returns focus to the trigger.
  await page.keyboard.press("Escape");
  await expect(dialog).toBeHidden();
  await expect(trigger).toBeFocused();
  expect(reads.cancelBodies).toEqual([]);

  await page.keyboard.press("Enter");
  await expect(dialog.getByRole("button", { name: copy.cancel.keep })).toBeFocused();
  await page.keyboard.press("Tab");
  await expect(dialog.getByRole("button", { name: copy.cancel.confirm })).toBeFocused();
  await page.keyboard.press("Enter");
  await expectProgressBadge(page.getByRole("region", { name: copy.title, exact: true }), copy.badge.canceled, "warning");
  expect(reads.cancelBodies).toEqual([{ schema_version: 1, expected_revision: "4" }]);
  await expect(page.getByRole("button", { name: copy.cancel.action })).toHaveCount(0);
});

test("guided progress returns to the same restore after the session expires and the user signs in again", async ({ page }) => {
  await page.setViewportSize({ width: 390, height: 844 });
  await seedSession(page, "en");
  await mockLiveFeature(page);
  const { reads, route } = await mockGuidedRun(page, {});
  await page.goto(route);
  const progress = page.getByRole("region", { name: en.backupAssets.guided.progress.title, exact: true });
  await expect(progress).toBeVisible();

  reads.jobStatus = 401;
  await expect.poll(() => {
    const url = new URL(page.url());
    return url.pathname === "/login" ? url.searchParams.get("redirect") : null;
  }, { timeout: 20_000 }).toBe(route);

  // Signing in again follows `redirect`; the seeded session stands in for the login form.
  reads.jobStatus = 200;
  await page.goto(route);
  await expect(progress).toContainText(fillCopy(en.backupAssets.guided.progress.current.uploading, { position: "57/201" }));
});

/** Fills a copy template's {{placeholders}}. */
function fillCopy(template: string, values: Record<string, string | number>) {
  return template.replace(/\{\{(\w+)\}\}/g, (_, key: string) => String(values[key]));
}

/** A copy template as a pattern: each {{placeholder}} matches the given text, or any text when none is given. */
function copyPattern(template: string, values: Record<string, string> = {}) {
  const escape = (text: string) => text.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
  return new RegExp(template.split(/(\{\{\w+\}\})/).map((part) => {
    const key = /^\{\{(\w+)\}\}$/.exec(part)?.[1];
    if (key === undefined) return escape(part);
    return key in values ? escape(values[key]) : ".+?";
  }).join(""));
}

/**
 * One Kuma restore modeled on the reported run (times in Asia/Shanghai): seven items, 199,602,755 bytes, accepted
 * 09:07:00. At 09:16:23 the sixth item (199,602,176 bytes) is fully uploaded and being verified while the job has
 * confirmed only five items and 197 bytes; the worker still reports the workspace preparation as its last operation
 * and its read-backs add up to three passes over the item (571.1 MB). The app starts at 09:21:42, its readiness check
 * begins at 09:21:57, and the server settles the job as a readiness time-out at 09:23:12. A recheck at 09:50:50 finds
 * it ready; from then on every list, job and delivery read carries that persisted result as `guided_readiness`.
 * `reads.stage` moves the server from the running job to the finished one.
 */
async function mockKumaReadinessTimeout(page: Page) {
  const planId = "3".repeat(32);
  const jobId = "6".repeat(32);
  const acceptedAt = "2026-12-14T01:07:00Z";
  const verifyingAt = "2026-12-14T01:16:23Z";
  const finishedAt = "2026-12-14T01:23:12Z";
  const deadlineAt = "2026-12-14T03:07:00Z";
  // One worker attempt observed both the transfer and the readiness check.
  const attemptId = "a".repeat(32);
  const reads = {
    stage: "running" as "running" | "timedOut",
    readiness: null as { status: "ready"; checked_at: string } | null,
    listQueries: [] as URLSearchParams[],
    writes: [] as string[],
    recheckBodies: [] as unknown[],
  };
  const running = () => reads.stage === "running";
  const readiness = () => (reads.readiness === null ? {} : { guided_readiness: reads.readiness });
  const confirmed = () => (running()
    ? { completed_items: 5, succeeded_items: 5, bytes_written: 197 }
    : { completed_items: 7, succeeded_items: 7, bytes_written: 199_602_755 });
  const item = () => ({
    job_id: jobId, plan_id: planId, recovery_point_id: fixture.ids.onlineRecoveryPoint, target_node_id: 9,
    state: running() ? "running" : "needs_attention", phase: running() ? "awaiting_files" : "failed",
    created_at: acceptedAt, updated_at: running() ? verifyingAt : finishedAt,
    estimated_bytes: 199_602_755, total_items: 7, completed_items: confirmed().completed_items,
    bytes_written: confirmed().bytes_written, files_published: !running(), start_requested: true,
    destination: "kuma-restored", task_id: 71, task_name: "kuma-nightly", node_name: "Kuma destination",
    ...(running() ? {} : { failure_code: "readiness_timeout" }),
    ...readiness(),
  });
  const job = () => ({
    schema_version: 1, id: jobId, plan_id: planId, state: running() ? "running" : "needs_attention",
    revision: running() ? "4" : "9", target_mode: "isolated", target_node_id: 9, target_root_id: "g-5f1c2a",
    estimated_items: 7, estimated_bytes: 199_602_755,
    ...(running() ? {} : { failure_category: "guided_delivery_failed" }),
    progress: { total_items: 7, skipped_items: 0, failed_items: 0, ...confirmed() },
    created_at: acceptedAt, updated_at: running() ? verifyingAt : finishedAt,
    ...readiness(),
  });
  const events = [
    { stage: "preparing", at: "2026-12-14T01:07:04Z" },
    { stage: "uploading", at: "2026-12-14T01:07:20Z" },
    { stage: "verifying", at: verifyingAt },
  ];
  const place = { destination: "kuma-restored", absolute_destination: "/opt/kuma-restored" };
  const delivery = () => (running()
    ? {
      schema_version: 1, job_id: jobId, phase: "awaiting_files", files_published: false, start_requested: true, ...place,
      recheck_available: false,
      progress: {
        stage: "verifying", started_at: acceptedAt, deadline_at: deadlineAt, attempt_id: attemptId,
        updated_at: "2026-12-14T01:16:25Z", heartbeat_at: "2026-12-14T01:16:28Z",
        item_index: 6, item_bytes: 199_602_176, transferred_bytes: 199_602_176,
        // Three complete read-backs of the item and a stale operation from before the upload: diagnostics only.
        verified_bytes: 598_806_528, operation: "prepare", bytes_per_second: 412_000, ssh_connect_ms: 4_186, events,
      },
    }
    : {
      schema_version: 1, job_id: jobId, phase: "failed", files_published: true, start_requested: true, ...place,
      failure_code: "readiness_timeout", finished_at: finishedAt, stopped_stage: "checking", app_started: true,
      management: "engine", recheck_available: true,
      services: [{
        name: "uptime-kuma", container_id: "3f9c2b7a1d4e", image: "louislam/uptime-kuma:1",
        ports: [{ host_port: 3001, container_port: 3001 }], restart: "unless-stopped",
        mounts: [{ source: "/opt/kuma-restored/data", target: "/app/data" }],
      }],
      progress: {
        stage: "checking", started_at: acceptedAt, deadline_at: deadlineAt, attempt_id: attemptId,
        updated_at: "2026-12-14T01:22:43Z", heartbeat_at: "2026-12-14T01:23:10Z", operation: "check", checks: 1,
        events: [
          ...events,
          { stage: "publishing", at: "2026-12-14T01:21:30Z" },
          { stage: "starting", at: "2026-12-14T01:21:42Z" },
          { stage: "checking", at: "2026-12-14T01:21:57Z" },
        ],
      },
      ...(reads.readiness === null ? {} : { last_check: reads.readiness }),
      ...readiness(),
    });
  await page.route((url) => url.pathname.startsWith("/api/v1/"), async (route) => {
    const request = route.request();
    const url = new URL(request.url());
    const pathname = url.pathname.slice("/api/v1".length);
    // Any restore write (plan, intent, start, cancel, recheck) is recorded; shell bookkeeping is not.
    if (request.method() !== "GET" && pathname.startsWith("/recovery-")) reads.writes.push(`${request.method()} ${pathname}`);
    switch (pathname) {
      case "/nodes":
        return route.fulfill(envelope([{ id: 9, name: "Kuma destination", host: "target.example.test" }]));
      case "/settings/backup-assets/recovery/target-roots":
        return route.fulfill(envelope({ schema_version: 1, items: [] }));
      case "/recovery-jobs": {
        reads.listQueries.push(url.searchParams);
        const status = url.searchParams.get("status");
        const listed = status === "active" ? running() : status === "history" ? !running() : true;
        return route.fulfill(envelope({ schema_version: 1, active_count: running() ? 1 : 0, items: listed ? [item()] : [] }));
      }
      case `/recovery-plans/${planId}/guided-job`:
        return route.fulfill(envelope({ schema_version: 1, plan_id: planId, job_id: jobId }));
      case `/recovery-jobs/${jobId}`:
        return route.fulfill(envelope(job()));
      case `/recovery-jobs/${jobId}/delivery`:
        return route.fulfill(envelope(delivery()));
      case `/recovery-jobs/${jobId}/recheck`:
        reads.recheckBodies.push(request.postDataJSON());
        reads.readiness = { status: "ready", checked_at: "2026-12-14T01:50:50Z" };
        return route.fulfill(envelope({ schema_version: 1, ...reads.readiness }));
      default:
        return route.fallback();
    }
  });
  return { reads, planId, jobId };
}

test.describe("a guided restore that timed out while checking and was found ready on recheck", () => {
  test.use({ timezoneId: "Asia/Shanghai" });

  for (const scenario of [
    { name: "desktop", language: "zh" as const, viewport: { width: 1280, height: 900 } },
    { name: "narrow", language: "en" as const, viewport: { width: 360, height: 780 } },
  ]) {
    test(`shows real transfer progress, then the time-out, then one recheck's success everywhere (${scenario.name})`, async ({ page }) => {
      await page.clock.setFixedTime(new Date("2026-12-14T01:16:30Z"));
      await page.setViewportSize(scenario.viewport);
      await seedSession(page, scenario.language);
      await mockLiveFeature(page);
      const { reads, planId, jobId } = await mockKumaReadinessTimeout(page);
      const copy = scenario.language === "zh" ? zh : en;
      const history = copy.recoveryHistory;
      const P = copy.backupAssets.guided.progress;
      const main = page.locator("main");
      const shot = async (label: string) => {
        // From the top, so the fixed header and bottom navigation don't land over the content in the full-page capture.
        const viewport = page.viewportSize() ?? scenario.viewport;
        await page.mouse.move(viewport.width / 2, viewport.height / 2);
        await page.mouse.wheel(0, -100_000);
        await expect.poll(() => page.evaluate(() => window.scrollY)).toBe(0);
        await page.screenshot({ path: test.info().outputPath(`guided-readiness-${label}-${scenario.language}-${scenario.name}.png`), fullPage: true });
      };
      const visible = (scope: Locator, text: string) => scope.getByText(text).filter({ visible: true });
      const expectConcise = async () => {
        for (const fragment of removedGuidedExplanations[scenario.language]) await expect(main).not.toContainText(fragment);
        expect(await noHorizontalOverflow(page)).toBe(true);
      };
      const openRow = async (row: Locator) => {
        const open = row.getByRole("link", {
          name: copyPattern(history.row.openLabel, { name: "kuma-nightly", time: "2026-12-14 09:07:00" }),
        });
        if (scenario.name === "narrow") {
          await open.focus();
          await page.keyboard.press("Enter");
        } else {
          await open.click();
        }
        await expect.poll(() => {
          const params = new URL(page.url()).searchParams;
          return [params.get("planId"), params.get("jobId"), params.get("guided")];
        }).toEqual([planId, jobId, "1"]);
      };

      // No link to the job: the restore home lists the user's own restores, this one still running.
      await page.goto("/app/backups/recovery");
      // While a restore runs the heading also carries the in-progress count badge.
      await expect(page.getByRole("heading", { name: new RegExp(`^${history.title}(?:\\s|$)`) })).toBeVisible();
      const list = page.getByRole("list", { name: history.list.label });
      const row = list.getByRole("listitem").filter({ hasText: "kuma-nightly" });
      await expect(row).toHaveCount(1);
      await expect(row).toContainText(history.status.restoring);
      // The row counts confirmed items only; no byte figure that could contradict the detail's transfer.
      await expect(row).toContainText(fillCopy(history.row.items, { completed: 5, total: 7 }));
      for (const bytes of ["197 B", "190.4 MB"]) await expect(row).not.toContainText(bytes);
      await expect(main).not.toContainText("571.1 MB");
      expect(reads.listQueries[0]?.get("status")).toBe("all");
      expect(reads.listQueries.every((query) => !query.has("job_id") && !query.has("plan_id"))).toBe(true);
      expect(await noHorizontalOverflow(page)).toBe(true);
      await shot("home-running");
      await openRow(row);

      // The main bar counts the fully uploaded sixth item on top of the 197 confirmed bytes; the cumulative
      // read-back total and the stale preparation step are never shown.
      const progress = page.getByRole("region", { name: P.title, exact: true });
      await expectProgressBadge(progress, P.badge.verifying, "info");
      const step = (label: string, status: string) =>
        progress.getByRole("listitem").filter({ hasText: label }).filter({ hasText: `— ${status}` });
      // Only the current verification is active. Receiving the whole batch is not yet complete.
      await expect(step(P.step.prepare, P.stepStatus.done)).toHaveCount(1);
      await expect(step(P.step.receive, P.stepStatus.partial)).toHaveCount(1);
      await expect(step(P.step.verify, P.stepStatus.active)).toHaveCount(1);
      await expect(step(P.step.publish, P.stepStatus.pending)).toHaveCount(1);
      const transfer = fillCopy(P.transfer.value, { done: "190.4 MB", total: "190.4 MB", completed: 5, items: 7 });
      await expect(progress.getByRole("progressbar", { name: P.transfer.label })).toHaveAttribute("aria-valuetext", transfer);
      await expect(visible(progress, transfer).first()).toBeVisible();
      await expect(visible(progress, fillCopy(P.current.verifying, { position: "6/7", size: "190.4 MB" })).first()).toBeVisible();
      await expect(main).not.toContainText("571.1 MB");
      // The 197 confirmed bytes are not the transfer figure the page leads with.
      await expect(visible(main, "197 B")).toHaveCount(0);
      await expect(main).not.toContainText(P.live.operations.prepare);
      await expectConcise();
      await shot("progress");

      // The server settles the job; the open page picks it up on its own next read.
      reads.stage = "timedOut";
      await page.clock.setFixedTime(new Date("2026-12-14T01:50:40Z"));
      const timedOut = visible(progress, P.failure.readiness_timeout);
      await expect(timedOut).toHaveCount(1, { timeout: 20_000 });
      await expectProgressBadge(progress, P.badge.startedUnconfirmed, "warning");
      await expect(step(P.step.publish, P.stepStatus.done)).toHaveCount(1);
      await expect(step(P.step.start, P.stepStatus.done)).toHaveCount(1);
      await expect(step(P.step.check, P.stepStatus.failed)).toHaveCount(1);
      const appLink = progress.getByRole("link", { name: "http://target.example.test:3001/" });
      await expect(appLink).toHaveCount(0);
      // The total runs from acceptance to the server's settlement.
      const total = fillCopy(P.live.duration.minutes, { minutes: 16, seconds: 12 });
      await expect(visible(progress, P.timing.total).first()).toBeVisible();
      await expect(visible(progress, total).first()).toBeVisible();
      await expectConcise();
      await shot("timeout");

      // One recheck at 09:50:50 finds the app ready: the restore reads as succeeded with no leftover warning.
      await page.clock.setFixedTime(new Date("2026-12-14T01:50:50Z"));
      await progress.getByRole("button", { name: P.recheck.action }).click();
      await expectProgressBadge(progress, P.badge.running, "success");
      expect(reads.recheckBodies).toEqual([{}]);
      const expectReady = async () => {
        await expectProgressBadge(progress, P.badge.running, "success");
        await expect(progressBadge(progress, P.badge.startedUnconfirmed)).toHaveCount(0);
        await expect(timedOut).toHaveCount(0);
        await expect(progress.getByRole("alert")).toHaveCount(0);
        await expect(step(P.step.check, P.stepStatus.done)).toHaveCount(1);
        await expect(step(P.step.check, P.stepStatus.failed)).toHaveCount(0);
        await expect(visible(progress, fillCopy(P.recheck.last, { status: P.recheck.status.ready, time: "09:50:50" })))
          .toHaveCount(1);
        await expect(visible(progress, total).first()).toBeVisible();
        await expect(progress.getByRole("button", { name: P.recheck.action })).toBeVisible();
        // Ready makes the app reachable straight from the summary.
        await expect(appLink).toHaveAttribute("href", "http://target.example.test:3001/");
        await expectConcise();
      };
      await expectReady();
      await shot("rechecked");

      // The original time-out stays in the execution record at its own time; the recheck is listed separately.
      const record = progress.locator("details").filter({ has: page.locator("summary", { hasText: P.details.title }) });
      await record.locator("summary").click();
      await expect(record.getByRole("listitem")
        .filter({ hasText: fillCopy(P.log.finished, { outcome: P.failure.readiness_timeout }) })
        .filter({ hasText: "09:23:12" })).toHaveCount(1);
      await expect(record.getByRole("listitem")
        .filter({ hasText: fillCopy(P.log.recheck, { status: P.recheck.status.ready }) })
        .filter({ hasText: "09:50:50" })).toHaveCount(1);
      // A finished, ready restore has no current or stopping stage, no pending limit and no current operation.
      for (const label of [P.timing.stageSince, P.timing.stopped, P.timing.timeLimit, P.live.operation, P.live.lastOperation]) {
        await expect(record).not.toContainText(label);
      }
      const manage = progress.locator("details").filter({ has: page.locator("summary", { hasText: P.manage.title }) });
      await manage.locator("summary").click();
      await expect(manage).toContainText("uptime-kuma");
      expect(await noHorizontalOverflow(page)).toBe(true);
      await shot("record");

      // The persisted result is what a reload reads; nothing is sent again.
      await page.reload();
      await expectReady();

      // Back on the restore home the same restore reads as succeeded, also after a reload and on re-entry.
      await page.getByRole("link", { name: history.backToHistory, exact: true }).click();
      await expect.poll(() => {
        const url = new URL(page.url());
        return [url.pathname, url.searchParams.get("jobId")];
      }).toEqual(["/app/backups/recovery", null]);
      const expectReadyRow = async () => {
        await expect(row).toHaveCount(1);
        await expect(row).toContainText(history.status.ready);
        // The row dates its current result by the recheck; the original settlement stays in the execution record.
        await expect(row).toContainText(fillCopy(history.row.rechecked, { time: "2026-12-14 09:50:50" }));
        for (const stale of [history.status.readinessTimeout, history.status.deliveredUnknown, history.status.failed,
          P.failure.readiness_timeout, copyPattern(history.row.lastUpdate), "09:23:12"]) {
          await expect(row).not.toContainText(stale);
        }
        expect(await noHorizontalOverflow(page)).toBe(true);
      };
      await expectReadyRow();
      await shot("home-ready");
      await page.reload();
      await expectReadyRow();
      await openRow(row);
      await expectReady();
      expect(reads.writes).toEqual([`POST /recovery-jobs/${jobId}/recheck`]);
    });
  }
});

for (const scenario of [
  {
    language: "zh" as const,
    firstTrigger: "任务 tooltip-first 更多操作",
    lastTrigger: "任务 tooltip-last 更多操作",
    itemLabel: "查看备份文件",
    disabledReason: zh.tasks.previewConnectDisabledActive,
  },
  {
    language: "en" as const,
    firstTrigger: "More actions for task tooltip-first",
    lastTrigger: "More actions for task tooltip-last",
    itemLabel: "View backup files",
    disabledReason: en.tasks.previewConnectDisabledActive,
  },
]) {
  test(`task table keeps first and last disabled preview menu items inside viewport without horizontal overflow in ${scenario.language}`, async ({ page }) => {
    await page.setViewportSize({ width: 900, height: 720 });
    await seedSession(page, scenario.language);
    await page.addInitScript(() => {
      localStorage.setItem("xirang.tasks.view", JSON.stringify("list"));
      localStorage.setItem("xirang.tasks.sort", JSON.stringify("id_desc"));
    });
    await mockTasksTooltip(page);
    await page.goto("/app/tasks");

    const table = page.getByRole("table");
    await expect(table).toBeVisible();
    const rows = table.locator("tbody tr");
    await expect(rows).toHaveCount(4);
    await expect(rows.first()).toContainText("tooltip-first");
    await expect(rows.last()).toContainText("tooltip-last");
    const firstTrigger = table.getByRole("button", { name: scenario.firstTrigger, exact: true });
    const lastTrigger = table.getByRole("button", { name: scenario.lastTrigger, exact: true });

    for (const trigger of [firstTrigger, lastTrigger]) {
      await trigger.focus();
      // WebKit scrolls a focused element into view in a later task and drops that scroll once the menu takes focus.
      await expect(trigger).toBeInViewport({ ratio: 1 });
      await trigger.press("Enter");
      const menuItem = page.getByRole("menuitem", { name: new RegExp(scenario.itemLabel) });
      await expect(menuItem).toBeVisible();
      await expect(menuItem).toHaveAttribute("aria-disabled", "true");
      await expect(menuItem).toContainText(scenario.disabledReason);
      await page.keyboard.press("Home");
      await expect(menuItem).toBeFocused();
      const nextEnabledItem = page.getByRole("menu").locator('[role="menuitem"]:not([data-disabled]):not([aria-disabled="true"])').first();
      await page.keyboard.press("ArrowDown");
      await expect(nextEnabledItem).toBeFocused();
      await page.keyboard.press("ArrowUp");
      await expect(menuItem).toBeFocused();
      await expect(menuItem).toHaveAccessibleName(new RegExp(scenario.disabledReason));
      await page.keyboard.press("Enter");
      await expect(menuItem).toBeVisible();
      await expect(page.getByRole("dialog")).toHaveCount(0);

      const box = (await menuItem.boundingBox())!;
      expect(box).not.toBeNull();
      expect(box.x).toBeGreaterThanOrEqual(0);
      expect(box.y).toBeGreaterThanOrEqual(0);
      expect(box.x + box.width).toBeLessThanOrEqual(900);
      expect(box.y + box.height).toBeLessThanOrEqual(720);

      const hasHorizontalOverflow = await page.evaluate(
        () => document.documentElement.scrollWidth > window.innerWidth,
      );
      expect(hasHorizontalOverflow).toBe(false);

      await page.keyboard.press("Escape");
      await expect(menuItem).toHaveCount(0);
    }
  });
}
