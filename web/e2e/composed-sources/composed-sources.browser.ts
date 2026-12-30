import { expect, test, type Page, type Route } from "@playwright/test";
import { installWalkthroughMocks } from "../walkthrough/mock-handlers";
import {
  attachTelemetry,
  checkHorizontalOverflow,
  createTelemetry,
  installWalkthroughEnvironment,
  runAxeAudit,
  type TelemetryState,
} from "../walkthrough/helpers";
import type { WalkthroughScenario } from "../walkthrough/scenarios.mjs";

// Controlled-HTTP browser flow for composed backup sources on the Tasks page:
// create → draft check → setup dialog → activate → explicit resume, plus the
// blocked/unavailable states. These replies prove browser behavior for the
// declared data only; they are not backend, SSH, sqlite3/pg_dump or Rsync evidence.

test.setTimeout(90_000);

const TASK_ID = 901;
const NODE_ID = 1;

type Json = Record<string, unknown>;

interface ComposedBackend {
  requests: Array<{ method: string; pathname: string; body: unknown }>;
  task: Json | null;
  preflightReplies: Array<{ status: number; data: unknown }>;
  activateReply: { status: number; data: unknown } | null;
}

function envelope(status: number, data: unknown): string {
  return JSON.stringify(status < 400 ? { code: 0, message: "ok", data } : { code: status, message: "service unavailable", data: null });
}

// Real Task writes return the authoritative top-level node_id beside an
// unloaded zero-value node relation, and an unbound composed task reports the
// legacy default publication summary until setup activates it.
function publicationSummary(revision: string, patch: Json = {}): Json {
  return {
    mode: "legacy_mutable",
    state: "legacy",
    reason_code: "legacy",
    capability_revision: 1,
    task_revision: revision,
    seed_full_copy_required: false,
    ...patch,
  };
}

const ACTIVATED = { mode: "versioned_full_copy", state: "ready", reason_code: "ready" };
const COMMITTED_POINT_ID = "0123456789abcdef0123456789abcdef";

function composedTaskRow(backupSources: unknown, patch: Json = {}): Json {
  return {
    id: TASK_ID,
    name: "app-composed",
    status: "pending",
    node_id: NODE_ID,
    node: { id: 0, name: "", host: "" },
    executor_type: "composed",
    revision: "1",
    enabled: false,
    has_active_run: false,
    cron_spec: "",
    backup_sources: backupSources,
    rsync_publication: publicationSummary("1"),
    created_at: "2026-11-30T08:00:00Z",
    updated_at: "2026-11-30T08:00:00Z",
    ...patch,
  };
}

async function installComposedRoutes(page: Page, backend: ComposedBackend): Promise<void> {
  const record = (route: Route) => {
    const request = route.request();
    let body: unknown = null;
    try {
      body = request.postDataJSON();
    } catch {
      body = null;
    }
    backend.requests.push({ method: request.method(), pathname: new URL(request.url()).pathname, body });
    return body;
  };
  const reply = (route: Route, status: number, data: unknown) =>
    route.fulfill({ status, contentType: "application/json", body: envelope(status, data) });

  // Registered after the walkthrough catch-all, so these take precedence.
  await page.route(/\/api\/v1\/tasks(?:\?.*)?$/, async (route) => {
    const method = route.request().method();
    if (method === "POST") {
      const body = record(route) as Json;
      backend.task = composedTaskRow(body.backup_sources);
      await reply(route, 201, backend.task);
      return;
    }
    if (method === "GET") {
      const rows = backend.task ? [backend.task] : [];
      await route.fulfill({
        status: 200,
        contentType: "application/json",
        body: JSON.stringify({ code: 0, message: "ok", data: rows, total: rows.length, page: 1, page_size: 100 }),
      });
      return;
    }
    await route.fallback();
  });
  await page.route(/\/api\/v1\/tasks\/composed\/preflight$/, async (route) => {
    record(route);
    const next = backend.preflightReplies.shift() ?? { status: 599, data: null };
    await reply(route, next.status, next.data);
  });
  await page.route(new RegExp(`/api/v1/tasks/${TASK_ID}/composed/activate$`), async (route) => {
    record(route);
    const next = backend.activateReply ?? { status: 599, data: null };
    if (next.status < 400 && backend.task) {
      backend.task = { ...backend.task, revision: "2", rsync_publication: publicationSummary("2", ACTIVATED) };
      await reply(route, next.status, backend.task);
      return;
    }
    await reply(route, next.status, next.data);
  });
  await page.route(new RegExp(`/api/v1/tasks/${TASK_ID}/resume$`), async (route) => {
    record(route);
    if (backend.task) {
      backend.task = {
        ...backend.task,
        enabled: true,
        revision: "3",
        rsync_publication: { ...(backend.task.rsync_publication as Json), task_revision: "3" },
      };
    }
    await reply(route, 200, { ok: true });
  });
  await page.route(new RegExp(`/api/v1/tasks/${TASK_ID}$`), async (route) => {
    if (route.request().method() !== "GET" || !backend.task) {
      await route.fallback();
      return;
    }
    await reply(route, 200, backend.task);
  });
  await page.route(/\/api\/v1\/app-credentials(?:\?.*)?$/, async (route) => {
    if (route.request().method() !== "GET") {
      await route.fallback();
      return;
    }
    await reply(route, 200, [
      {
        id: 7, name: "app-postgres", type: "docker-postgres", description: "", config: {},
        has_password: true, reference_count: 0, created_at: "2026-11-01T00:00:00Z", updated_at: "2026-11-01T00:00:00Z",
      },
      {
        id: 8, name: "legacy-mysql", type: "mysql", description: "", config: {},
        has_password: true, reference_count: 0, created_at: "2026-11-01T00:00:00Z", updated_at: "2026-11-01T00:00:00Z",
      },
    ]);
  });
}

async function openTasks(page: Page, viewport: { width: number; height: number }) {
  const scenario: WalkthroughScenario = {
    id: "composed-sources",
    category: "route",
    path: "/app/tasks",
    language: "en",
    viewport,
    theme: "light",
    role: "admin",
    scenario: "standard",
  };
  await installWalkthroughEnvironment(page, scenario);
  const shell = await installWalkthroughMocks(page, scenario);
  const telemetry: TelemetryState = createTelemetry();
  attachTelemetry(page, telemetry);
  return { shell, telemetry };
}

async function expectNoAxeViolations(page: Page) {
  const audit = await runAxeAudit(page);
  expect(audit.violations.map((rule) => `${rule.id}: ${rule.nodes.length}`)).toEqual([]);
}

const READY_ALL = (ids: string[]) => ({ ready: true, sources: ids.map((id) => ({ id, status: "ready" })) });

for (const viewport of [{ width: 1280, height: 900 }, { width: 390, height: 844 }]) {
  test(`composed sources: create, check, activate and resume on explicit choice (${viewport.width}px)`, async ({ page }) => {
    const backend: ComposedBackend = {
      requests: [],
      task: null,
      preflightReplies: [
        { status: 200, data: { ready: false, sources: [{ id: "files-1", status: "ready" }, { id: "postgres-1", status: "blocked", code: "credential_unavailable" }] } },
        { status: 200, data: READY_ALL(["files-1", "postgres-1"]) },
        { status: 200, data: READY_ALL(["files-1", "postgres-1"]) },
      ],
      activateReply: { status: 200, data: null },
    };
    const { shell, telemetry } = await openTasks(page, viewport);
    await installComposedRoutes(page, backend);

    await page.goto("/app/tasks");
    await page.getByRole("button", { name: "New task", exact: true }).first().click();
    const editor = page.getByRole("dialog", { name: "New Task" });
    await editor.getByLabel("Task Name").fill("app-composed");
    await editor.getByLabel("Which node holds the data").selectOption({ index: 1 });
    await editor.getByRole("radio", { name: "Files and databases together" }).check();

    await editor.getByRole("button", { name: "Add files" }).click();
    await expect(editor.getByRole("textbox", { name: "File or directory" })).toBeFocused();
    await editor.getByRole("textbox", { name: "File or directory" }).fill("/srv/app");
    await editor.getByText("Exclude patterns and location in the backup").click();
    await editor.getByLabel("Exclude patterns", { exact: true }).fill("*.tmp\ncache/");
    await editor.getByRole("button", { name: "Add PostgreSQL" }).click();
    const credential = editor.getByLabel("Database credential");
    await expect(credential.locator("option", { hasText: "app-postgres" })).toHaveCount(1);
    await expect(credential.locator("option", { hasText: "legacy-mysql" })).toHaveCount(0);
    await credential.selectOption("7");
    await editor.getByLabel("Database name").fill("app");

    await editor.getByRole("button", { name: "Check sources" }).click();
    await expect(editor.getByText("The credential is missing, unreadable, or can't connect.")).toBeVisible();
    await editor.getByRole("button", { name: "Check sources" }).click();
    await expect(editor.getByText("All sources are ready on this node.")).toBeVisible();
    await expectNoAxeViolations(page);
    expect((await checkHorizontalOverflow(page)).isOverflow).toBe(false);

    await editor.getByRole("button", { name: "Create Task" }).click();
    const setup = page.getByRole("dialog", { name: "Set up sources: app-composed" });
    await expect(setup.getByText(`Task #${TASK_ID} was created and is paused.`)).toBeVisible();
    await expect(setup.getByRole("button", { name: "Activate" })).toBeDisabled();
    await setup.getByRole("button", { name: "Check sources" }).click();
    await expect(setup.getByRole("button", { name: "Activate" })).toBeEnabled();
    await expectNoAxeViolations(page);
    await setup.getByRole("button", { name: "Activate" }).click();
    await expect(setup.getByText("Sources activated")).toBeVisible();
    await expect(setup.getByText(/\.xirang-sources\.json/)).toBeVisible();
    expect(backend.requests.some((entry) => entry.pathname.endsWith("/resume"))).toBe(false);
    expect((await checkHorizontalOverflow(page)).isOverflow).toBe(false);

    await setup.getByRole("button", { name: "Enable task" }).click();
    await expect(setup).toBeHidden();

    // Activated and resumed: setup guidance is gone and the ordinary primary action returns.
    await expect(page.getByText("Setup required")).toHaveCount(0);
    await expect(page.getByRole("button", { name: "Set up sources for task app-composed" })).toHaveCount(0);
    await expect(page.getByRole("button", { name: "Back up now", exact: true }).first()).toBeVisible();

    // A committed managed point is browsable from the task menu with its own task and point context.
    backend.task = {
      ...(backend.task as Json),
      rsync_publication: publicationSummary("3", {
        ...ACTIVATED,
        state: "committed",
        preview_recovery_point_id: COMMITTED_POINT_ID,
        preview_browse_state: "browsable",
      }),
    };
    await page.reload();
    await page.getByRole("button", { name: "More actions for task app-composed" }).first().click();
    await expect(page.getByRole("menuitem", { name: "View backup files", exact: true }))
      .toHaveAttribute("href", `/app/backups/data?taskId=${TASK_ID}&recoveryPointId=${COMMITTED_POINT_ID}`);
    await expect(page.getByRole("menuitem", { name: "Refresh backup storage link…" })).toHaveCount(0);
    await page.keyboard.press("Escape");

    const create = backend.requests.find((entry) => entry.method === "POST" && entry.pathname === "/api/v1/tasks");
    expect(create?.body).toMatchObject({
      name: "app-composed",
      node_id: NODE_ID,
      executor_type: "composed",
      backup_sources: {
        version: 1,
        sources: [
          { id: "files-1", kind: "files", path: "/srv/app", output: "files/files-1", excludes: ["*.tmp", "cache/"] },
          { id: "postgres-1", kind: "postgres", credential_id: 7, database: "app", output: "postgres/postgres-1" },
        ],
      },
    });
    expect(create?.body).not.toHaveProperty("rsync_source");
    const preflights = backend.requests.filter((entry) => entry.pathname.endsWith("/composed/preflight"));
    expect(preflights.every((entry) => (entry.body as Json).node_id === NODE_ID)).toBe(true);
    const activate = backend.requests.find((entry) => entry.pathname.endsWith("/composed/activate"));
    expect(activate?.body).toEqual({ expected_revision: "1" });
    expect(backend.requests.filter((entry) => entry.pathname.endsWith("/resume"))).toHaveLength(1);

    expect(shell.unknownRequests).toEqual([]);
    expect(telemetry.pageErrors).toEqual([]);
  });
}

test("composed sources: unavailable activation keeps the saved task paused and retryable", async ({ page }) => {
  const backend: ComposedBackend = {
    requests: [],
    task: composedTaskRow({
      version: 1,
      sources: [{ id: "sqlite-1", kind: "sqlite", path: "/srv/app.db", output: "db/app.db" }],
    }),
    preflightReplies: [{ status: 200, data: READY_ALL(["sqlite-1"]) }],
    activateReply: { status: 503, data: null },
  };
  const { telemetry } = await openTasks(page, { width: 1280, height: 900 });
  await installComposedRoutes(page, backend);

  await page.goto("/app/tasks");
  // Reentry from the inventory DTO: an unbound task is guided to setup, never to resume or trigger.
  await expect(page.getByText("Setup required").first()).toBeVisible();
  await expect(page.getByRole("button", { name: "Enable task", exact: true })).toHaveCount(0);
  await expect(page.getByRole("button", { name: "Back up now", exact: true })).toHaveCount(0);
  await page.getByRole("button", { name: "Set up sources for task app-composed" }).first().click();
  const setup = page.getByRole("dialog", { name: "Set up sources: app-composed" });
  await setup.getByRole("button", { name: "Check sources" }).click();
  await setup.getByRole("button", { name: "Activate" }).click();
  const preflight = backend.requests.find((entry) => entry.pathname.endsWith("/composed/preflight"));
  expect((preflight?.body as Json | undefined)?.node_id).toBe(NODE_ID);
  await expect(setup.getByText(/The task stays saved and paused/)).toBeVisible();
  await expect(setup.getByText("Sources activated")).toHaveCount(0);
  await expect(setup.getByRole("button", { name: "Check again" })).toBeEnabled();
  await expectNoAxeViolations(page);

  await page.keyboard.press("Escape");
  await expect(setup).toBeHidden();
  expect(telemetry.pageErrors).toEqual([]);
});
