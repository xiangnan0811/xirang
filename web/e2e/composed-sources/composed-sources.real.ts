import { execFileSync } from "node:child_process";
import { mkdirSync, readFileSync, writeFileSync } from "node:fs";
import path from "node:path";
import { expect, test } from "@playwright/test";
import { login } from "../real-backend-session";

interface SSHFixture {
  port: number;
  username: string;
  sqlitePath: string;
  privateKeyPath: string;
}

const taskName = "Composed real backend";
const nodeName = "Composed test node";

test("publishes real SSH sources, browses their point, and filters by source", async ({ page }) => {
  test.setTimeout(130_000);
  page.setDefaultTimeout(10_000);
  const runtime = process.env.E2E_RUNTIME_DIR;
  if (!runtime) throw new Error("missing isolated backend runtime");
  const fixture = JSON.parse(readFileSync(path.join(runtime, "fixture.json"), "utf8")) as SSHFixture;
  const first = path.join(runtime, "first", "data");
  const second = path.join(runtime, "second", "data");
  const third = path.join(runtime, "standalone.txt");
  for (const [location, filename] of [[first, "alpha-proof.txt"], [second, "beta-proof.txt"]]) {
    mkdirSync(location, { recursive: true, mode: 0o700 });
    writeFileSync(path.join(location, filename), filename, { mode: 0o600 });
  }
  writeFileSync(third, "standalone source", { mode: 0o600 });
  for (let index = 0; index < 205; index++) {
    const filename = `page-${String(index).padStart(3, "0")}.txt`;
    writeFileSync(path.join(first, filename), filename, { mode: 0o600 });
  }

  await login(page);
  const created = await page.evaluate(async ({ port, username, key, name }) => {
    const token = sessionStorage.getItem("xirang-auth-token");
    const response = await fetch("/api/v1/nodes", {
      method: "POST",
      headers: { Authorization: `Bearer ${token ?? ""}`, "Content-Type": "application/json" },
      body: JSON.stringify({ name, host: "e2e-ssh.invalid", port, username, auth_type: "key", private_key: key, base_path: "/" }),
    });
    const body = await response.json() as { data?: { id?: number } };
    return { status: response.status, id: body.data?.id };
  }, { port: fixture.port, username: fixture.username, key: readFileSync(fixture.privateKeyPath, "utf8"), name: nodeName });
  expect(created.status).toBe(201);
  const nodeID = created.id;
  if (typeof nodeID !== "number" || !Number.isSafeInteger(nodeID) || nodeID <= 0) throw new Error("invalid fixture node ID");
  // The public API blocks administrator configuration of loopback SSH targets.
  // Only the test-owned node is retargeted inside the isolated fixture DB.
  execFileSync("sqlite3", [fixture.sqlitePath, `UPDATE nodes SET host='127.0.0.1' WHERE id=${nodeID} AND host='e2e-ssh.invalid'`]);

  await page.goto("/app/tasks");
  await page.getByRole("button", { name: "New task", exact: true }).first().click();
  const editor = page.getByRole("dialog", { name: "New Task" });
  await editor.getByLabel("Task Name").fill(taskName);
  await editor.getByLabel("Which node holds the data").selectOption(String(nodeID));
  await editor.getByRole("radio", { name: "Files and databases together" }).check();
  for (const [index, location, output] of [[0, first, "alpha"], [1, second, "beta"], [2, third, "metadata/proof.txt"]] as const) {
    await editor.getByRole("button", { name: "Add files" }).click();
    await editor.getByRole("textbox", { name: "File or directory" }).nth(index).fill(location);
    await editor.getByText("Exclude patterns and location in the backup").nth(index).click();
    await editor.getByLabel("Location in the backup", { exact: true }).nth(index).fill(output);
  }
  const checkResponse = page.waitForResponse((res) => res.url().endsWith("/tasks/composed/preflight") && res.request().method() === "POST");
  await editor.getByRole("button", { name: "Check sources" }).click();
  expect(await (await checkResponse).json()).toMatchObject({ data: { ready: true } });
  await editor.getByRole("button", { name: "Create Task" }).click();
  const setup = page.getByRole("dialog", { name: `Set up sources: ${taskName}` });
  await setup.getByRole("button", { name: "Check sources" }).click();
  await setup.getByRole("button", { name: "Activate", exact: true }).click();
  await setup.getByRole("button", { name: "Enable task", exact: true }).click();
  await expect(setup).toBeHidden();

  const trigger = page.getByRole("button", { name: "Back up now", exact: true }).first();
  const started = page.waitForResponse((res) => /\/tasks\/\d+\/trigger(?:\?|$)/.test(res.url()) && res.request().method() === "POST");
  await trigger.click();
  expect((await started).status()).toBeLessThan(300);
  await expect.poll(async () => page.evaluate(async (name) => {
    const token = sessionStorage.getItem("xirang-auth-token");
    const response = await fetch("/api/v1/tasks", { headers: { Authorization: `Bearer ${token ?? ""}` } });
    const body = await response.json() as { data?: Array<{ name: string; rsync_publication?: { preview_recovery_point_id?: string; preview_browse_state?: string } }> };
    const publication = body.data?.find((task) => task.name === name)?.rsync_publication;
    return publication?.preview_browse_state === "browsable" ? publication.preview_recovery_point_id : "";
  }, taskName), { timeout: 95_000 }).toMatch(/^[a-f0-9]{32}$/);

  await page.reload();
  const actions = page.getByRole("button", { name: `More actions for task ${taskName}` }).first();
  await actions.click();
  await page.getByRole("menuitem", { name: "View backup files", exact: true }).click();
  await expect(page).toHaveURL(/\/app\/backups\/data/);
  await expect(page.getByText("alpha", { exact: true })).toBeVisible({ timeout: 15_000 });
  await expect(page.getByText("beta", { exact: true })).toBeVisible();

  const source = page.getByLabel("Backup source", { exact: true });
  await expect(source.locator("option[value='files-1']")).toHaveText(/files-1.*alpha/);
  await source.selectOption("files-1");
  const details = page.getByText("Selected backup source", { exact: true });
  await details.click();
  await expect(page.getByText("Capture inventory", { exact: true })).toBeVisible();
  await expect(page.getByText("Verified", { exact: true })).toBeVisible();
  await details.click();
  const selected = page.getByRole("checkbox", { name: "Select file or directory alpha-proof.txt", exact: true });
  await selected.check();
  const more = page.getByRole("button", { name: "Load more", exact: true });
  await more.click();
  await expect(more).toBeHidden();
  await expect(selected).toBeChecked();

  const browseURL = new URL(page.url());
  const results = page.getByRole("region", { name: "File results" });
  await results.getByRole("searchbox", { name: "Search files" }).fill("alpha-proof.txt");
  await results.getByLabel("Search scope").selectOption("all_retained");
  const search = results.getByRole("button", { name: "Search", exact: true });
  await search.focus();
  await search.press("Enter");
  await expect(page).toHaveURL(/scope=all_retained/);
  await expect(search).toBeFocused();
  await results.getByRole("button", { name: "Clear query" }).click();
  await expect(page).toHaveURL((url) =>
    url.searchParams.get("recoveryPointId") === browseURL.searchParams.get("recoveryPointId") &&
    url.searchParams.get("parentEntryId") === browseURL.searchParams.get("parentEntryId"),
  );
  await expect(source).toHaveValue("files-1");
  await expect(selected).toBeVisible();

  await source.selectOption("files-3");
  const standalone = page.getByRole("checkbox", { name: "Select file or directory proof.txt", exact: true });
  await expect(standalone).toBeVisible();
  await expect(standalone).not.toBeChecked();
  await expect(selected).toHaveCount(0);
  await source.selectOption({ label: "All files" });
  await expect(page.getByText("beta", { exact: true })).toBeVisible();

  const pointId = new URL(page.url()).searchParams.get("recoveryPointId");
  expect(pointId).toMatch(/^[a-f0-9]{32}$/);
  await page.goto("/app/tasks");
  await page.getByRole("button", { name: new RegExp(`^View execution history for ${taskName}`) }).first().click();
  const history = page.getByRole("dialog", { name: `Execution History — ${taskName}`, exact: true });
  await history.getByRole("button", { name: /#\d+/ }).click();
  await history.getByRole("link", { name: "View backup files", exact: true }).click();
  await expect(page).toHaveURL(new RegExp(`recoveryPointId=${pointId}`));
});
