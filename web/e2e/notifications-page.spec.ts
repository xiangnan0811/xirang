import { expect, test, type Locator, type Page } from "@playwright/test";

type UnreadCounts = { total: number; critical: number; warning: number };
type UnreadMode = "error" | "pending" | "zero" | "success";

const successCounts: UnreadCounts = { total: 7, critical: 2, warning: 5 };

type SharedUnread = {
  setMode: (next: UnreadMode) => void;
  release: () => void;
  next: () => Promise<UnreadCounts | "error">;
};

const scenarios = [
  {
    language: "zh" as const,
    width: 1280,
    height: 800,
    heading: "告警中心",
    open: "待处理告警",
    critical: "严重告警",
    loading: "加载中...",
    failed: "告警统计加载失败",
    retry: "重试告警统计",
    pendingZero: "0 条待处理",
    successPending: "7 条待处理",
  },
  {
    language: "zh" as const,
    width: 390,
    height: 844,
    heading: "告警中心",
    open: "待处理告警",
    critical: "严重告警",
    loading: "加载中...",
    failed: "告警统计加载失败",
    retry: "重试告警统计",
    pendingZero: "0 条待处理",
    successPending: "7 条待处理",
  },
  {
    language: "en" as const,
    width: 1280,
    height: 800,
    heading: "Alert Center",
    open: "Open Alerts",
    critical: "Critical Alerts",
    loading: "Loading...",
    failed: "Failed to load alert counts",
    retry: "Retry alert counts",
    pendingZero: "0 pending",
    successPending: "7 pending",
  },
  {
    language: "en" as const,
    width: 390,
    height: 844,
    heading: "Alert Center",
    open: "Open Alerts",
    critical: "Critical Alerts",
    loading: "Loading...",
    failed: "Failed to load alert counts",
    retry: "Retry alert counts",
    pendingZero: "0 pending",
    successPending: "7 pending",
  },
];

async function seedAdminSession(page: Page, language: "zh" | "en") {
  await page.addInitScript((selectedLanguage) => {
    sessionStorage.setItem("xirang-auth-token", "e2e-admin-token");
    sessionStorage.setItem("xirang-username", "admin");
    sessionStorage.setItem("xirang-role", "admin");
    sessionStorage.setItem("xirang-user-id", "1");
    sessionStorage.setItem("xirang-totp-enabled", "true");
    localStorage.setItem("xirang.language", selectedLanguage);
    localStorage.setItem(
      "xirang.setup-wizard",
      JSON.stringify({ completed: true, dismissed: true, currentStep: 0 }),
    );
  }, language);
}

function envelope(data: unknown, status = 200) {
  return {
    status,
    contentType: "application/json",
    body: JSON.stringify({
      code: status === 200 ? 0 : status,
      message: status === 200 ? "ok" : "unavailable",
      data,
    }),
  };
}

function paginated(data: unknown[]) {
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

function statCard(page: Page, title: string) {
  return page.locator("[data-tone]").filter({ has: page.getByText(title, { exact: true }) });
}

function pageHero(page: Page, heading: string) {
  return page.locator("header").filter({ has: page.getByRole("heading", { name: heading }) });
}

function createSharedUnread(): SharedUnread {
  let mode: UnreadMode = "error";
  const waiting: Array<() => void> = [];
  return {
    setMode(next: UnreadMode) {
      mode = next;
    },
    release() {
      const pending = waiting.splice(0);
      for (const resume of pending) {
        resume();
      }
    },
    async next(): Promise<UnreadCounts | "error"> {
      if (mode === "pending") {
        await new Promise<void>((resolve) => {
          waiting.push(resolve);
        });
      }
      if (mode === "error") {
        return "error";
      }
      if (mode === "success") {
        return successCounts;
      }
      return { total: 0, critical: 0, warning: 0 };
    },
  };
}

async function installNotificationsRoutes(page: Page, unread: SharedUnread) {
  await page.route("**/api/v1/**", async (route) => {
    const url = new URL(route.request().url());
    const path = url.pathname;

    if (path.endsWith("/me/onboarded")) {
      await route.fulfill(envelope({ ok: true }));
      return;
    }
    if (path.endsWith("/auth/me") || path.endsWith("/auth/captcha")) {
      await route.fulfill(envelope({
        id: 1,
        username: "admin",
        role: "admin",
        totp_enabled: true,
        onboarded: true,
      }));
      return;
    }
    if (path.endsWith("/version/check")) {
      await route.fulfill(envelope({
        update_available: false,
        current_version: "e2e",
        latest_version: "e2e",
        release_url: "",
      }));
      return;
    }
    if (path.endsWith("/alerts/unread-count")) {
      const outcome = await unread.next();
      if (outcome === "error") {
        await route.fulfill(envelope({ total: 9, critical: 3, warning: 6 }, 500));
        return;
      }
      await route.fulfill(envelope(outcome));
      return;
    }
    if (path.includes("/delivery-stats")) {
      await route.fulfill(envelope({
        window_hours: 24,
        total_sent: 2,
        total_failed: 0,
        success_rate: 100,
        by_integration: [],
      }));
      return;
    }
    // The admin's own guided-restore outcomes have their own section; nothing is unread here.
    if (path === "/api/v1/recovery-jobs/notifications") {
      await route.fulfill(envelope({ schema_version: 1, unread_count: 0, items: [] }));
      return;
    }
    if (path.endsWith("/tasks/failure-summary")) {
      await route.fulfill(envelope({ failed_tasks: 0, window_hours: 24 }));
      return;
    }
    if (path.endsWith("/integrations")) {
      await route.fulfill(envelope([]));
      return;
    }
    if (path === "/api/v1/alerts") {
      await route.fulfill(paginated([]));
      return;
    }
    if (path === "/api/v1/tasks" || path === "/api/v1/nodes" || path === "/api/v1/policies" || path === "/api/v1/ssh-keys") {
      await route.fulfill(paginated([]));
      return;
    }
    if (path === "/api/v1/overview") {
      await route.fulfill(envelope({ activePolicies: 0 }));
      return;
    }
    await route.fulfill(envelope({}));
  });
}

async function expectNoHorizontalOverflow(page: Page, card: Locator, width: number) {
  const metrics = await page.evaluate(() => ({
    scrollWidth: document.documentElement.scrollWidth,
    clientWidth: document.documentElement.clientWidth,
  }));
  expect(metrics.scrollWidth).toBeLessThanOrEqual(metrics.clientWidth + 1);
  expect(metrics.clientWidth).toBeLessThanOrEqual(width + 1);
  const box = await card.boundingBox();
  expect(box).not.toBeNull();
  expect(box!.x).toBeGreaterThanOrEqual(-1);
  expect(box!.x + box!.width).toBeLessThanOrEqual(width + 1);
}

test("an alert routes to the current task without retrying it on a phone", async ({ page }) => {
  const unread = createSharedUnread();
  unread.setMode("success");
  await page.setViewportSize({ width: 390, height: 844 });
  await seedAdminSession(page, "zh");
  await installNotificationsRoutes(page, unread);
  await page.route(/\/api\/v1\/alerts(?:\?.*)?$/, (route) => route.fulfill(paginated([{
    id: 9, task_id: 905, task_run_id: 22, node_id: 17, node_name: "test", policy_name: "RSSHub",
    error_code: "E_BACKUP", severity: "critical", status: "open", message: "Backup failed",
    triggered_at: new Date().toISOString(), retryable: true,
  }])));
  await page.route(/\/api\/v1\/tasks(?:\?.*)?$/, (route) => route.fulfill(paginated([{
    id: 905,
    name: "RSSHub",
    node_id: 17,
    status: "failed",
    enabled: true,
    last_error: "SSH 连接失败: dial tcp node.test:22: i/o timeout",
  }])));
  await page.route(/\/api\/v1\/nodes(?:\?.*)?$/, (route) => route.fulfill(envelope([{
    id: 17, name: "test", auth_type: "key", ssh_key_id: 3, host: "node.test", port: 22,
  }])));
  await page.route("**/api/v1/ssh-keys/3", (route) => route.fulfill(envelope({ id: 3, name: "team-key" })));
  const writes: string[] = [];
  page.on("request", (request) => {
    if (request.method() !== "GET" && /\/api\/v1\/(tasks|nodes|ssh-keys)\b/.test(request.url())) writes.push(request.url());
  });
  await page.goto("/app/notifications");
  const link = page.getByRole("link", { name: "查看任务当前状态并处理" });
  await expect(link).toBeVisible();
  await expect(page.getByText(/告警状态只记录/).first()).toBeVisible();
  expect(await link.evaluate((element) => element.parentElement!.clientWidth)).toBeGreaterThan(180);
  expect(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth)).toBe(true);
  await link.press("Enter");
  await expect(page).toHaveURL(/\/app\/tasks\?taskIds=905$/);
  await expect(page.getByText("无法通过 SSH 连接节点，请检查节点状态和连接设置")).toBeVisible();
  const diagnose = page.getByRole("link", { name: "排查此节点的连接" });
  await expect(diagnose).toBeVisible();
  await diagnose.press("Enter");
  await expect(page).toHaveURL(/\/app\/nodes\?nodeId=17&returnTask=905$/);
  await page.getByRole("link", { name: "查看绑定密钥及范围" }).press("Enter");
  await expect(page).toHaveURL(/\/app\/ssh-keys\?keyId=3&returnNode=17&returnTask=905$/);
  await expect(page.getByText("SSH 密钥：team-key")).toBeVisible();
  await page.getByRole("link", { name: "返回节点 #17 复查" }).press("Enter");
  await expect(page.getByRole("heading", { name: "连接排查 · test #17" })).toBeVisible();
  await page.getByRole("link", { name: "返回任务 #905" }).press("Enter");
  await expect(page).toHaveURL(/\/app\/tasks\?taskIds=905$/);
  await expect(diagnose).toBeVisible();
  expect(writes).toEqual([]);
});

async function expectInitialUnreadError(
  page: Page,
  scenario: (typeof scenarios)[number],
  unexpectedHeroText: string,
) {
  const open = statCard(page, scenario.open);
  const critical = statCard(page, scenario.critical);
  const hero = pageHero(page, scenario.heading);
  const retry = page.getByRole("button", { name: scenario.retry });

  await expect(page.getByRole("heading", { level: 1, name: scenario.heading })).toBeVisible();
  await expect(open).toContainText(scenario.failed);
  await expect(critical).toContainText(scenario.failed);
  await expect(open.locator(".tabular-nums")).toHaveText("—");
  await expect(critical.locator(".tabular-nums")).toHaveText("—");
  await expect(open).toHaveAttribute("data-tone", "warning");
  await expect(critical).toHaveAttribute("data-tone", "warning");
  await expect(hero).not.toContainText(scenario.failed);
  await expect(hero).not.toContainText(unexpectedHeroText);
  await expect(retry).toHaveCount(1);
  await expect(open.getByRole("button", { name: scenario.retry })).toBeVisible();
  await expectNoHorizontalOverflow(page, open, scenario.width);
  await expectNoHorizontalOverflow(page, critical, scenario.width);
  await expectNoHorizontalOverflow(page, retry, scenario.width);

  return { open, critical, hero, retry };
}

for (const scenario of scenarios) {
  test(`unread counts show an error, then pending zero, without overflow in ${scenario.language} at ${scenario.width}x${scenario.height}`, async ({ page }) => {
    const unread = createSharedUnread();
    await page.setViewportSize({ width: scenario.width, height: scenario.height });
    await seedAdminSession(page, scenario.language);
    await installNotificationsRoutes(page, unread);

    await page.goto("/app/notifications");
    const { open, critical, hero, retry } = await expectInitialUnreadError(page, scenario, scenario.pendingZero);

    unread.setMode("pending");
    await retry.click();
    await expect(open).toContainText(scenario.loading);
    await expect(critical).toContainText(scenario.loading);
    await expect(open.locator(".tabular-nums")).toHaveText("—");
    await expect(critical.locator(".tabular-nums")).toHaveText("—");
    await expect(open).toHaveAttribute("data-tone", "info");
    await expect(critical).toHaveAttribute("data-tone", "info");
    await expect(open).not.toContainText(scenario.failed);
    await expect(critical).not.toContainText(scenario.failed);
    await expect(hero).not.toContainText(scenario.loading);
    await expect(retry).toHaveCount(0);
    await expectNoHorizontalOverflow(page, open, scenario.width);
    await expectNoHorizontalOverflow(page, critical, scenario.width);

    unread.setMode("zero");
    unread.release();
    await expect(open.locator(".tabular-nums")).toHaveText("0");
    await expect(critical.locator(".tabular-nums")).toHaveText("0");
    await expect(open).toHaveAttribute("data-tone", "info");
    await expect(critical).toHaveAttribute("data-tone", "info");
    await expect(open).not.toContainText(scenario.failed);
    await expect(critical).not.toContainText(scenario.failed);
    await expect(open).not.toContainText(scenario.loading);
    await expect(critical).not.toContainText(scenario.loading);
    await expect(hero).not.toContainText(scenario.pendingZero);
    await expect(retry).toHaveCount(0);
    await expectNoHorizontalOverflow(page, open, scenario.width);
    await expectNoHorizontalOverflow(page, critical, scenario.width);
  });
}

for (const scenario of scenarios) {
  test(`unread counts retry an error into success 7/2/5 without overflow in ${scenario.language} at ${scenario.width}x${scenario.height}`, async ({ page }) => {
    const unread = createSharedUnread();
    await page.setViewportSize({ width: scenario.width, height: scenario.height });
    await seedAdminSession(page, scenario.language);
    await installNotificationsRoutes(page, unread);

    await page.goto("/app/notifications");
    const { open, critical, hero, retry } = await expectInitialUnreadError(page, scenario, scenario.successPending);

    unread.setMode("success");
    await retry.click();

    await expect(open.locator(".tabular-nums")).toHaveText("7");
    await expect(critical.locator(".tabular-nums")).toHaveText("2");
    await expect(open).toHaveAttribute("data-tone", "destructive");
    await expect(critical).toHaveAttribute("data-tone", "warning");
    await expect(open).not.toContainText(scenario.failed);
    await expect(critical).not.toContainText(scenario.failed);
    await expect(open).not.toContainText(scenario.loading);
    await expect(critical).not.toContainText(scenario.loading);
    await expect(retry).toHaveCount(0);
    await expect(hero).not.toContainText(scenario.successPending);
    await expectNoHorizontalOverflow(page, open, scenario.width);
    await expectNoHorizontalOverflow(page, critical, scenario.width);
  });
}
