import { expect, test, type Locator, type Page } from "@playwright/test";

import fixture from "../src/lib/api/__fixtures__/backup-assets.fixture.json" with { type: "json" };
import en from "../src/i18n/locales/en";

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

async function mockLiveFeature(page: Page) {
  await page.route("**/api/v1/**", async (route) => {
    const url = route.request().url();
    const method = route.request().method();
    if (url.includes("/me/onboarded")) {
      await route.fulfill(envelope({ ok: true }));
      return;
    }
    if (url.includes("/auth/me") || url.includes("/auth/captcha")) {
      await route.fulfill(envelope({ id: 1, username: "admin", role: "admin", totp_enabled: true, onboarded: true }));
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
      await route.fulfill(
        envelope({
          query_generation: "d".repeat(64),
          indexes: [
            {
              recovery_point_id: fixture.ids.onlineRecoveryPoint,
              catalog_generation_id: "10101010101010101010101010101010",
              search_generation_id: "40404040404040404040404040404040",
              projection_revision: 1,
              coverage: "complete",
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
          total: 2,
          total_relation: "exact",
          authoritative_empty: false,
          coverage: { status: "complete" },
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
      await route.fulfill(
        envelope({
          schema_version: 1,
          content_url: `/api/v1/asset-content/${"5".repeat(32)}`,
          action: "preview",
          renderer: "plain_text",
          profile: "text_v2",
          content_type: "text/plain; charset=utf-8",
          content_length: 128,
          truncated: false,
          etag: '"e2e-ticket-v1"',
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
      await route.fulfill({
        status: 200,
        contentType: "text/plain; charset=utf-8",
        body: "Synthetic escaped preview fixture",
      });
      return;
    }
    if (url.includes("/backup-repositories/") && url.includes("/recovery-points")) {
      await route.fulfill(envelope({ items: fixture.recoveryPoints.online, next_cursor: null }));
      return;
    }
    if (url.includes("/backup-repositories")) {
      await route.fulfill(envelope({ items: fixture.repositories, next_cursor: null }));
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
      await route.fulfill(envelope(fixture.recoveryPoints.online[0]));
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
  await expect(page.getByText(/文件来源当前不可用|The file source is currently unavailable/)).toBeVisible();
  await expect(page.getByRole("searchbox")).toHaveCount(0);
});

test("empty admin Files entry leads to the visible Tasks file preview action", async ({ page }) => {
  await seedSession(page);
  await page.addInitScript(() => {
    localStorage.setItem("xirang.tasks.view", JSON.stringify("list"));
  });
  await mockEmptyFileSources(page, "admin");
  let catalogRequests = 0;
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
  await expect(onboarding).toContainText("「文件预览」");
  await expect(page.getByRole("combobox", { name: "节点", exact: true })).toHaveCount(0);
  await expect(page.getByRole("searchbox")).toHaveCount(0);
  await expect(onboarding.getByRole("link", { name: "查看备份资产就绪状态" }))
    .toHaveAttribute("href", "/app/backups/overview#backup-assets-ga");

  await onboarding.getByRole("link", { name: "前往任务" }).click();
  await expect(page).toHaveURL(/\/app\/tasks$/);
  const moreTrigger = page.getByRole("button", { name: "任务 legacy-rsync 更多操作", exact: true });
  await expect(moreTrigger).toBeVisible();
  await moreTrigger.click();
  const previewAction = page.getByRole("menuitem", { name: "查看备份文件", exact: true });
  await expect(previewAction).toBeVisible();
  await expect(previewAction).not.toHaveAttribute("aria-disabled", "true");
  await previewAction.click();
  const dialog = page.getByRole("dialog");
  let observedCatalogRequests = 0;
  const secondCatalogRequest = page.waitForRequest((request) =>
    request.url().includes("/catalog-status") && ++observedCatalogRequests === 2,
  );
  const firstCatalogResponse = page.waitForResponse((response) => response.url().includes("/catalog-status"));
  const start = dialog.getByRole("button", { name: "开始扫描", exact: true });
  const close = dialog.getByRole("button", { name: "关闭", exact: true }).last();
  await start.focus();
  await start.press("Enter");
  await expect(close).toBeFocused();
  await firstCatalogResponse;
  await secondCatalogRequest;
  await expect(dialog.getByText("已连接存储，目录扫描正在排队或进行中，可能需要一些时间。可关闭并稍后从任务重新打开。", { exact: true })).toBeVisible();
  await expect(close).toBeFocused();
  expect(catalogRequests).toBeGreaterThanOrEqual(1);
  for (const error of ["当前备份暂不可浏览，请稍后重试。", "扫描文件目录失败，请稍后重试。", "文件目录扫描未完整完成，请稍后重试。", "文件目录当前暂不可用，请稍后重试。", "扫描备份目录失败，请稍后重试。"]) {
    await expect(dialog.getByText(error, { exact: true })).toHaveCount(0);
  }
  await expect(page).toHaveURL(new RegExp(`/app/backups/data\\?taskId=905&recoveryPointId=${fixture.ids.onlineRecoveryPoint}`));
  expect(catalogRequests).toBeGreaterThanOrEqual(2);
});

test("remote Rsync preflight opens a usable mobile preview dialog without connecting", async ({ page }) => {
  await page.setViewportSize({ width: 320, height: 720 });
  await seedSession(page, "en");
  await page.addInitScript(() => localStorage.setItem("xirang.tasks.view", JSON.stringify("list")));
  const longTaskName = `legacy-rsync-${"longtaskname".repeat(6)}`;
  const localLegacyBase = tooltipTask(905, "legacy-rsync");
  const remoteLegacyBase = tooltipTask(906, "remote-rsync");
  await mockEmptyFileSources(page, "admin", {
    tasks: [
      {
        ...localLegacyBase,
        status: "success",
        enabled: false,
        rsync_publication: {
          ...localLegacyBase.rsync_publication,
          local_versioning_supported: true,
        },
      },
      {
        ...remoteLegacyBase,
        status: "success",
        enabled: false,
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
  await expect(page.getByRole("menuitem", { name: "Versioned recovery points…", exact: true })).toHaveCount(0);
  await page.keyboard.press("Escape");

  const opener = page.getByRole("button", { name: "More actions for task legacy-rsync", exact: true });
  await opener.focus();
  await opener.press("Enter");
  await page.getByRole("menuitem", { name: "Versioned recovery points…", exact: true }).click();
  const versioning = page.getByRole("dialog", { name: /Rsync version history/ });
  await versioning.getByRole("button", { name: "Run preflight" }).press("Enter");
  await expect(versioning.getByText(/This task reads from a remote node/)).toBeVisible();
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
  const singleStart = singleDialog.getByRole("button", { name: "Start scan", exact: true });
  const singleClose = singleDialog.getByRole("button", { name: "Close", exact: true }).last();
  const titleBounds = (await singleDialog.getByRole("heading").boundingBox())!;
  const closeBounds = (await singleDialog.getByRole("button", { name: "Close", exact: true }).first().boundingBox())!;
  expect(titleBounds.x + titleBounds.width).toBeLessThanOrEqual(closeBounds.x);
  expect(titleBounds.height).toBeGreaterThan(30);
  await singleStart.focus();
  await singleStart.press("Enter");
  await expect(singleClose).toBeFocused();
  await expect(singleDialog.getByText("This backup contains a single file. This view lists directories, so it cannot browse this backup.", { exact: true })).toBeVisible();
  await expect(singleDialog.getByRole("button", { name: "Close", exact: true })).toHaveCount(2);
  await expect(singleDialog.getByRole("button")).toHaveCount(2);
  await expect(singleDialog.getByRole("button", { name: "Start scan", exact: true })).toHaveCount(0);
  await expect(singleDialog.getByRole("link")).toHaveCount(0);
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
  await expect(page.getByRole("link", { name: "查看备份资产就绪状态" })).toHaveCount(0);
  await expect(page.locator('a[href="/app/backups/overview#backup-assets-ga"]')).toHaveCount(0);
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
  await mockLiveFeature(page);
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
  await expectActionFits(page.getByRole("link", { name: "Browse backup files" }));
});

test("restore opens from a labeled action and uses registered destination names", async ({ page }) => {
  await page.setViewportSize({ width: 390, height: 844 });
  await seedSession(page, "en");
  await mockLiveFeature(page);
  await page.route((url) => url.pathname === "/api/v1/nodes", (route) =>
    route.fulfill(envelope([{ id: 9, name: "Test destination", host: "target.example.test" }])),
  );
  await page.route((url) => url.pathname === "/api/v1/settings/backup-assets/recovery/target-roots", async (route) => {
    expect(new URL(route.request().url()).searchParams.get("node_id")).toBe("9");
    await route.fulfill(envelope({ schema_version: 1, items: [{ node_id: 9, root_id: "test-root", safe_label: "Test restore area" }] }));
  });
  const planRequests: string[] = [];
  page.on("request", (request) => {
    if (request.method() === "POST" && new URL(request.url()).pathname === "/api/v1/recovery-plans") {
      planRequests.push(request.url());
    }
  });
  await page.goto(liveRoute);
  await page.getByRole("checkbox", { name: /Select file or directory.*synthetic-audit/ }).press("Space");
  await page.getByRole("button", { name: "Recover selected" }).click();

  const dialog = page.getByRole("dialog", { name: "Recover backup assets" });
  await expect(dialog).toBeVisible();
  await expect(dialog.getByLabel("Restore destination")).toBeDisabled();
  await dialog.getByLabel("Target node").selectOption({ label: "Test destination" });
  await dialog.getByLabel("Restore destination").selectOption({ label: "Test restore area" });
  await expect(dialog.getByRole("button", { name: "Create recovery plan" })).toBeEnabled();
  expect(planRequests).toEqual([]);
});

for (const scenario of ["refresh after acceptance", "refresh during submission", "canceling verification", "session expiry", "a recovery point without source proof"] as const) test(`guided restores handle ${scenario}`, async ({ page }) => {
  const reloadDuringStart = scenario === "refresh during submission";
  await page.setViewportSize({ width: 390, height: 844 });
  await seedSession(page, "en");
  await mockLiveFeature(page);
  const repo = { ...fixture.repositories[0], provider_kind: "rsync", version_mode: "full_copy_tree" };
  const planId = "a".repeat(32);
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
      case "/recovery-plans/guided":
        calls.push("plan");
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
        return route.fulfill(envelope({
          schema_version: 1, plan_id: planId, plan_revision: "2", persisted: true, eligible: true, preferred: true,
          reasons: [], preflight_id: preflightId, preflight_revision: "p1", target_mode: "isolated", conflict_policy: "fail_on_conflict",
          operation_set_digest: operation, delete_set_digest: emptyDelete,
          impact: { ...metrics, create_count: 3, overwrite_count: 0, skip_count: 0, delete_count: 0 },
          security: { decision: "allow_clean", finding_count: 0, overridable_categories: [] }, observed_at: time, expires_at: expiresAt,
        }));
      case `/recovery-plans/${planId}/guided-intent`:
        calls.push("intent");
        expect(route.request().postDataJSON()).toMatchObject({ destination: "kuma-restore", start_after_restore: false });
        return route.fulfill(envelope({ schema_version: 1, intent_digest: digest }));
      case "/auth/step-up":
        calls.push("proof");
        expect(route.request().postDataJSON()).toMatchObject({ step_up_action: "asset.guided_recover", intent_digest: digest });
        return route.fulfill(envelope({ proof, expires_at: expiresAt, proof_ttl_seconds: 300 }));
      case `/recovery-plans/${planId}/guided-start`:
        calls.push("start");
        expect(route.request().postDataJSON()).toMatchObject({ destination: "kuma-restore", start_after_restore: false });
        expect(route.request().headers()["x-xirang-step-up"]).toBe(proof);
        if (reloadDuringStart) return;
        if (scenario === "session expiry") return route.fulfill(envelope(null, 401));
        return route.fulfill(envelope({ schema_version: 1, plan_id: planId, job_id: jobId, replay: false }));
      case `/recovery-plans/${planId}/guided-job`:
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
  const startup = dialog.getByRole("checkbox", { name: copy.launch.start });
  await expect(startup).toBeChecked();
  await startup.uncheck();
  expect(calls).toEqual([]);
  await dialog.getByRole("button", { name: copy.form.submitFiles }).click();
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
  if (scenario === "canceling verification") {
    const verification = page.getByRole("dialog", { name: en.stepUp.title });
    await expect(page.getByLabel(en.stepUp.codeLabel)).toBeFocused();
    // One Escape cancels only the verification prompt; the restore form stays with its outcome.
    await page.keyboard.press("Escape");
    await expect(verification).toBeHidden();
    await expect(dialog).toBeVisible();
    await expect(dialog.getByText(copy.error.verification_incomplete)).toBeVisible();
    await expect.poll(() => dialog.evaluate((element) => element.contains(document.activeElement))).toBe(true);
    expect(calls).toEqual(["plan", "preflight", "intent"]);
    // A second, deliberate Escape dismisses the restore form and returns focus to its trigger.
    await page.keyboard.press("Escape");
    await expect(dialog).toBeHidden();
    await expect(page.getByRole("button", { name: copy.restorePoint })).toBeFocused();
    expect(calls).toEqual(["plan", "preflight", "intent"]);
    return;
  }
  await page.getByLabel(en.stepUp.codeLabel).fill("123456");
  await page.getByRole("button", { name: en.stepUp.verify }).click();

  if (scenario === "session expiry") {
    await expect.poll(() => {
      const url = new URL(page.url());
      return url.pathname === "/login" ? url.searchParams.get("redirect") : null;
    }).toBe(liveRoute);
    expect(calls).toEqual(["plan", "preflight", "intent", "proof", "start"]);
    return;
  }

  if (reloadDuringStart) {
    await expect.poll(() => calls.at(-1)).toBe("start");
    await expect(page).toHaveURL(/guided=1/);
    await page.reload();
  }

  await expect(page).toHaveURL(/guided=1/);
  await expect(page.getByText(copy.progress.filesPublished, { exact: true })).toBeVisible();
  await page.reload();
  await expect(page.getByText(copy.progress.filesPublished, { exact: true })).toBeVisible();
  expect(calls).toEqual(["plan", "preflight", "intent", "proof", "start"]);
});

test("guided restore on a node without registered destinations restores to a full path by keyboard on a narrow screen", async ({ page }) => {
  await page.setViewportSize({ width: 320, height: 720 });
  await seedSession(page, "en");
  await mockLiveFeature(page);
  const repo = { ...fixture.repositories[0], provider_kind: "rsync", version_mode: "full_copy_tree" };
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

  // The failed source check is named, retryable, and never silently turns into a files-only restore.
  await expect(dialog.getByText(copy.launch.error)).toBeVisible();
  const launchReads = () => calls.filter((call) => call === "launch-options").length;
  const readsBeforeRetry = launchReads();
  await dialog.getByRole("button", { name: en.common.retry }).press("Enter");
  await expect.poll(launchReads).toBeGreaterThan(readsBeforeRetry);
  await expect(dialog.getByText(copy.launch.error)).toBeVisible();
  // Focus stays in the section being retried instead of falling back to the dialog.
  await expect(dialog.getByRole("group", { name: copy.form.afterLegend })).toBeFocused();
  const restoreCalls = () => calls.filter((call) => call !== "launch-options");
  const filesOnly = dialog.getByRole("button", { name: copy.form.submitFilesOnly });
  await expect(filesOnly).toBeDisabled();

  // Another job's private workspace is never a destination, at any depth.
  await path.fill("/srv/.xirang-guided-jobs/0123456789abcdef0123456789abcdef/kuma-restored");
  await expect(dialog.getByText(copy.form.pathIssue.workspace)).toBeVisible();
  await expect(path).toHaveAttribute("aria-invalid", "true");
  await expect(filesOnly).toBeDisabled();
  await path.fill("");

  await path.focus();
  await page.keyboard.type("/kuma-restored");
  await expect(dialog.getByText(copy.form.pathIssue.top_level)).toBeVisible();
  await expect(filesOnly).toBeDisabled();
  await page.keyboard.press("Home");
  await page.keyboard.type("/opt");
  await expect(path).toHaveValue("/opt/kuma-restored");
  await expect(dialog.getByText("racknerd-bf-2025-dc3 · /opt/kuma-restored")).toBeVisible();
  await expect(filesOnly).toBeEnabled();
  expect(await dialog.evaluate((element) => element.scrollWidth <= element.clientWidth)).toBe(true);
  expect(restoreCalls()).toEqual([]);

  await page.keyboard.press("Enter");
  await expect(page.getByLabel(en.stepUp.codeLabel)).toBeFocused();
  await page.keyboard.type("123456");
  await page.keyboard.press("Enter");

  const folder = page.getByRole("definition").filter({ hasText: "racknerd-bf-2025-dc3 · /opt/kuma-restored" });
  await expect(page.getByText(copy.progress.filesPublished, { exact: true })).toBeVisible();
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
    progress: { total_items: 201, completed_items: 56, succeeded_items: 56, skipped_items: 0, failed_items: 0, bytes_written: 31_457_280 },
    created_at: at(-600_000), updated_at: at(-5_000),
  });
  const reads = {
    jobStatus: 200,
    deliveryStatus: 200,
    jobState: "running",
    cancelBodies: [] as unknown[],
    progress: {
      stage: "uploading", started_at: at(-600_000), deadline_at: at(7_200_000 - 600_000), updated_at: at(-4_000),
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

test("guided progress shows a slow but healthy upload with live detail on a desktop", async ({ page }) => {
  await page.setViewportSize({ width: 1280, height: 900 });
  await seedSession(page, "en");
  await mockLiveFeature(page);
  const { route } = await mockGuidedRun(page, { network_issue: "slow_connection" });
  const copy = en.backupAssets.guided.progress;
  await page.goto(route);

  const live = page.getByRole("region", { name: copy.live.title });
  await expect(live).toBeVisible();
  await expect(live).toContainText("Uploading files · item 57 of 201");
  await expect(live).toContainText("1.3 MB of 4.0 MB uploaded");
  await expect(live).toContainText("50.0 KB/s");
  await expect(live).toContainText("1,840 ms");
  await expect(live).toContainText(copy.live.sshHint);
  await expect(live).toContainText(/Elapsed\s*10m \d+s/);
  await expect(live).toContainText(/1h 49m left/);
  await expect(page.getByText(copy.network.slow_connection)).toBeVisible();
  // A slow link is information: nothing in the progress is announced as an alert.
  await expect(page.getByRole("region", { name: copy.title }).getByRole("alert")).toHaveCount(0);
  await expect(page.getByText(/Closing this page or signing out doesn't stop it/)).toBeVisible();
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

  await expect(page.getByRole("region", { name: "执行观察" })).toContainText("第 57 / 201 项");
  await expect(page.getByRole("alert").filter({ hasText: "到目标节点的连接已断开" })).toBeVisible();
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
  const live = page.getByRole("region", { name: copy.live.title });
  await expect(live).toContainText("item 57 of 201");

  reads.deliveryStatus = 503;
  const stale = page.getByText(/^Showing the status read at \d{2}:\d{2}:\d{2}\. A newer status hasn't been read yet/);
  await expect(stale).toBeVisible({ timeout: 20_000 });
  // The browser's own refresh failing is never presented as a target-node connection problem or as live activity.
  await expect(stale).toContainText("says nothing about the target node's connection");
  await expect(page.getByText(/connection to the target node (dropped|is slow)|timed out/)).toHaveCount(0);
  await expect(live).toContainText("item 57 of 201");
  await expect(live).toContainText(copy.live.lastStage);
  await expect(live.getByRole("progressbar")).toHaveCount(0);
  await page.screenshot({ path: test.info().outputPath("guided-stale-en-mobile.png"), fullPage: true });

  reads.deliveryStatus = 200;
  reads.progress = { ...reads.progress, item_index: 58, updated_at: new Date().toISOString() };
  await page.reload();
  await expect(live).toContainText("item 58 of 201");
  await expect(stale).toHaveCount(0);
});

test("guided progress flags a quiet period and cancels by keyboard on a narrow screen", async ({ page }) => {
  await page.setViewportSize({ width: 320, height: 720 });
  await seedSession(page, "en");
  await mockLiveFeature(page);
  const { reads, route } = await mockGuidedRun(page, { updated_at: new Date(Date.now() - 180_000).toISOString() });
  const copy = en.backupAssets.guided.progress;
  await page.goto(route);

  await expect(page.getByText(/No new activity has been observed since/)).toBeVisible();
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
  await expect(page.getByText(en.backupAssets.guided.progress.summary.canceled)).toBeVisible();
  expect(reads.cancelBodies).toEqual([{ schema_version: 1, expected_revision: "4" }]);
  await expect(page.getByRole("button", { name: copy.cancel.action })).toHaveCount(0);
});

test("guided progress returns to the same restore after the session expires and the user signs in again", async ({ page }) => {
  await page.setViewportSize({ width: 390, height: 844 });
  await seedSession(page, "en");
  await mockLiveFeature(page);
  const { reads, route } = await mockGuidedRun(page, {});
  await page.goto(route);
  await expect(page.getByRole("region", { name: en.backupAssets.guided.progress.live.title })).toBeVisible();

  reads.jobStatus = 401;
  await expect.poll(() => {
    const url = new URL(page.url());
    return url.pathname === "/login" ? url.searchParams.get("redirect") : null;
  }, { timeout: 20_000 }).toBe(route);

  // Signing in again follows `redirect`; the seeded session stands in for the login form.
  reads.jobStatus = 200;
  await page.goto(route);
  await expect(page.getByRole("region", { name: en.backupAssets.guided.progress.live.title })).toContainText("item 57 of 201");
});

for (const scenario of [
  {
    language: "zh" as const,
    firstTrigger: "任务 tooltip-first 更多操作",
    lastTrigger: "任务 tooltip-last 更多操作",
    itemLabel: "查看备份文件",
    disabledReason: "请等当前任务运行结束后再接入文件预览。",
  },
  {
    language: "en" as const,
    firstTrigger: "More actions for task tooltip-first",
    lastTrigger: "More actions for task tooltip-last",
    itemLabel: "View backup files",
    disabledReason: "Wait for the current run to finish to connect file preview.",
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
