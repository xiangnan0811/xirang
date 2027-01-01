import { screen, waitFor, within } from "@testing-library/react";
import { http, HttpResponse } from "msw";
import { expect, it, vi } from "vitest";

import i18n from "@/i18n";
import { server } from "@/test/mocks/server";
import { renderBackupSurface } from "./__tests__/test-utils";
import { GuidedRecoveryProgress } from "./guided-recovery-progress";

const jobId = "6".repeat(32);
const planId = "2".repeat(32);
const path = `/api/v1/recovery-jobs/${jobId}`;
const at = "2026-12-07T01:00:00Z";
const ok = (data: unknown) => HttpResponse.json({ code: 200, message: "ok", data });
const P = "backupAssets.guided.progress";

it("shows split delivery while job detail is unavailable and requires a matched pair before reporting completion", async () => {
  const onDelivery = vi.fn();
  let available = false;
  server.use(
    http.get(path, () => available ? ok({
      schema_version: 1, id: jobId, plan_id: planId, state: "succeeded", revision: "3", target_mode: "isolated",
      target_node_id: 8, target_root_id: "g-root", estimated_items: 3, estimated_bytes: 400,
      progress: { total_items: 3, completed_items: 3, succeeded_items: 3, failed_items: 0, skipped_items: 0,
        bytes_written: 300, transfer_total_bytes: 500, transfer_confirmed_bytes: 500 },
      created_at: at, updated_at: at,
    }) : HttpResponse.json({ code: 503, message: "temporary" }, { status: 503 })),
    http.get(`${path}/delivery`, () => ok({
      schema_version: 1, job_id: jobId, phase: "succeeded", files_published: true, start_requested: true,
      destination: "shop", absolute_destination: "/srv/shop", database_target_node_id: 9,
      database_absolute_destination: "/srv/db", database_files_published: true, database_phase: "succeeded",
      database_status: "imported", database_connection_verified: true, database_container_ids: ["d".repeat(64)],
      app_started: true, management: "compose", project_name: "shop", services: [{ name: "web", container_id: "c".repeat(64) }],
      business_status: "unverified", fidelity_limited: false, finished_at: at,
    })),
    http.get("/api/v1/nodes", () => ok([{ id: 8, name: "app", host: "app.local" }, { id: 9, name: "db", host: "db.local" }])),
    http.get("/api/v1/settings/backup-assets/recovery/target-roots", () => ok({ schema_version: 1, items: [] })),
  );
  renderBackupSurface(<GuidedRecoveryProgress planId={planId} jobId={jobId} pollIntervalMs={50} onDelivery={onDelivery} />);
  const facts = within(await screen.findByTestId("guided-partial-delivery"));
  expect(facts.getByText(i18n.t(`${P}.partialJobUnavailable`))).toBeVisible();
  expect(facts.getByTestId("guided-partial-card-app")).toHaveTextContent("/srv/shop");
  expect(facts.getByTestId("guided-partial-card-database")).toHaveTextContent("/srv/db");
  expect(facts.getByText(i18n.t(`${P}.evidence.status.imported`))).toBeVisible();
  expect(screen.queryByText(i18n.t(`${P}.manage.title`))).toBeNull();
  expect(screen.queryByRole("button", { name: i18n.t(`${P}.cancel.action`) })).toBeNull();
  expect(onDelivery).not.toHaveBeenCalled();
  available = true;
  await waitFor(() => expect(onDelivery).toHaveBeenCalledTimes(1));
  expect(screen.queryByTestId("guided-partial-delivery")).toBeNull();
  expect(screen.getByTestId("guided-split-results")).toBeVisible();
});
