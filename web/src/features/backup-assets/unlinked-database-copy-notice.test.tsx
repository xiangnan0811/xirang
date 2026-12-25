import "@testing-library/jest-dom/vitest";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { render, screen, waitFor } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";
import i18n from "@/i18n";
import type { TaskRecord } from "@/types/domain";
import { UnlinkedDatabaseCopyNotice } from "./unlinked-database-copy-notice";

const { getDatabaseRepairMock, contextRef } = vi.hoisted(() => ({
  getDatabaseRepairMock: vi.fn(),
  contextRef: { current: null as unknown },
}));

vi.mock("@/lib/api/database-repair", () => ({
  createDatabaseRepairApi: () => ({ getDatabaseRepair: getDatabaseRepairMock }),
}));
vi.mock("@/context/tasks-context.hooks", () => ({ useTasksContextOptional: () => contextRef.current }));
vi.mock("@/context/auth-context.hooks", () => ({ useAuth: () => ({ token: "token", role: "admin" }) }));

function task(id: number, nodeId: number, overrides: Partial<TaskRecord> = {}): TaskRecord {
  return {
    id, name: `task-${id}`, policyName: "p", policyId: 5, nodeId, nodeName: "node", status: "failed", progress: 0,
    startedAt: "-", speedMbps: 0, enabled: true, executorType: "rsync", ...overrides,
  };
}

function preview(taskId: number, status?: "present" | "missing") {
  return {
    taskId, revision: "r", state: "available", reason: "legacy_export_source", affectedTaskIds: [], canRepair: true,
    canResume: false, oldCopy: status ? { status, size: 1, integrity: "unchecked" } : undefined,
  };
}

function renderNotice() {
  return render(<MemoryRouter><UnlinkedDatabaseCopyNotice token="token" nodeId={2} /></MemoryRouter>);
}

describe("UnlinkedDatabaseCopyNotice", () => {
  beforeEach(() => {
    vi.resetAllMocks();
    contextRef.current = { tasks: [], tasksLoaded: true, refreshTasks: vi.fn() };
  });

  it("names the selected node's unlisted files with their real state and ignores other tasks", async () => {
    contextRef.current = {
      tasks: [task(2, 2), task(3, 2), task(4, 9), task(5, 2, { policyId: null }), task(6, 2, { executorType: "restic" })],
      tasksLoaded: true,
      refreshTasks: vi.fn(),
    };
    getDatabaseRepairMock.mockImplementation((_token: string, id: number) =>
      Promise.resolve(preview(id, id === 2 ? "present" : "missing")));
    renderNotice();

    expect(await screen.findByText(`task-2：${i18n.t("databaseRepair.oldCopy.status.present")}`)).toBeInTheDocument();
    expect(await screen.findByText(`task-3：${i18n.t("databaseRepair.oldCopy.status.missing")}`)).toBeInTheDocument();
    expect(getDatabaseRepairMock.mock.calls.map((call) => call[1]).sort()).toEqual([2, 3]);
  });

  it("says nothing when no old file exists", async () => {
    contextRef.current = { tasks: [task(2, 2)], tasksLoaded: true, refreshTasks: vi.fn() };
    getDatabaseRepairMock.mockResolvedValue(preview(2));
    const { container } = renderNotice();
    await waitFor(() => expect(getDatabaseRepairMock).toHaveBeenCalled());
    expect(container).toBeEmptyDOMElement();
  });

  it("loads tasks when Files is the first page opened", () => {
    const refreshTasks = vi.fn();
    contextRef.current = { tasks: [], tasksLoaded: false, refreshTasks };
    renderNotice();
    expect(refreshTasks).toHaveBeenCalledTimes(1);
  });
});
