import { describe, expect, it } from "vitest";

import type { GuidedHistoryItem } from "@/lib/api/guided-recovery-history-api";
import { parseBackupAssetsRoute } from "./backup-assets-route-state";
import {
  localDayBound,
  recoveryHistoryDetailHref,
  recoveryHistoryHasReadiness,
  recoveryHistoryStatus,
} from "./recovery-history-model";

const base: GuidedHistoryItem = {
  jobId: "6".repeat(32), planId: "1".repeat(32), recoveryPointId: "3".repeat(32), targetNodeId: 9,
  databaseTargetNodeId: null, state: "running", phase: "awaiting_files", createdAt: 0, updatedAt: 0,
  estimatedBytes: 0, totalItems: 7, completedItems: 3, bytesWritten: 0, filesPublished: false, startRequested: true,
  destination: "kuma", absoluteDestination: null, taskId: null, taskName: null, nodeName: null,
  databaseNodeName: null, failureCode: null, guidedReadiness: null,
};

describe("recoveryHistoryStatus", () => {
  it.each([
    [{ state: "queued" }, "queued", "info", true],
    [{ state: "running" }, "restoring", "info", true],
    [{ state: "running", phase: "publishing" }, "publishing", "info", true],
    [{ state: "cancel_requested" }, "canceling", "info", true],
    [{ state: "succeeded", phase: "checking", filesPublished: true }, "checking", "info", true],
    [{ state: "succeeded", phase: "succeeded", filesPublished: true }, "ready", "success", false],
    [{ state: "succeeded", phase: "succeeded", filesPublished: true, startRequested: false }, "delivered", "success", false],
    [{ state: "failed", phase: "failed" }, "failed", "destructive", false],
    [{ state: "canceled", phase: "awaiting_files" }, "canceled", "neutral", false],
    [{ state: "succeeded", phase: "unknown" }, "unknown", "warning", false],
  ] as const)("labels %o as %s", (overrides, key, tone, inProgress) => {
    expect(recoveryHistoryStatus({ ...base, ...overrides })).toEqual({ key, tone, inProgress });
  });

  it("keeps delivered files visible when the job timed out while the app was being checked", () => {
    expect(recoveryHistoryStatus({
      ...base, state: "needs_attention", phase: "checking", filesPublished: true, failureCode: "execution_timeout",
    })).toEqual({ key: "deliveredUnknown", tone: "warning", inProgress: false });
    expect(recoveryHistoryStatus({
      ...base, state: "needs_attention", phase: "failed", filesPublished: true, failureCode: "launch_failed",
    })).toEqual({ key: "appFailed", tone: "warning", inProgress: false });
    expect(recoveryHistoryStatus({
      ...base, state: "needs_attention", phase: "failed", filesPublished: true, failureCode: "execution_timeout",
    })).toEqual({ key: "deliveredUnknown", tone: "warning", inProgress: false });
  });

  it.each([
    ["readiness_timeout", "readinessTimeout"],
    ["readiness_failed", "readinessFailed"],
  ] as const)("names a %s readiness failure after delivery without calling the restore failed", (failureCode, key) => {
    expect(recoveryHistoryStatus({
      ...base, state: "succeeded", phase: "failed", filesPublished: true, failureCode,
    })).toEqual({ key, tone: "warning", inProgress: false });
  });

  it("shows the latest readiness check of a timed-out delivery instead of the recorded timeout", () => {
    const timedOut = {
      ...base, state: "needs_attention", phase: "failed", filesPublished: true, failureCode: "readiness_timeout",
    } as const;
    expect(recoveryHistoryStatus({ ...timedOut, guidedReadiness: { status: "ready", checkedAt: 1 } }))
      .toEqual({ key: "ready", tone: "success", inProgress: false });
    expect(recoveryHistoryStatus({ ...timedOut, guidedReadiness: { status: "not_ready", checkedAt: 2 } }))
      .toEqual({ key: "readinessFailed", tone: "warning", inProgress: false });
    expect(recoveryHistoryStatus({ ...timedOut, guidedReadiness: { status: "unknown", checkedAt: 3 } }))
      .toEqual({ key: "deliveredUnknown", tone: "warning", inProgress: false });
  });

  it("withdraws an earlier success when the latest check is not ready or unknown", () => {
    expect(recoveryHistoryStatus({
      ...base, state: "succeeded", phase: "succeeded", filesPublished: true,
      guidedReadiness: { status: "not_ready", checkedAt: 1 },
    })).toEqual({ key: "readinessFailed", tone: "warning", inProgress: false });
    expect(recoveryHistoryStatus({
      ...base, state: "succeeded", phase: "succeeded", filesPublished: true,
      guidedReadiness: { status: "unknown", checkedAt: 2 },
    })).toEqual({ key: "deliveredUnknown", tone: "warning", inProgress: false });
  });

  it("lets a later ready check supersede an unavailable failure after checking", () => {
    expect(recoveryHistoryStatus({
      ...base, state: "needs_attention", phase: "failed", filesPublished: true,
      failureCode: "unavailable", guidedReadiness: { status: "ready", checkedAt: 1 },
    })).toEqual({ key: "ready", tone: "success", inProgress: false });
  });

  it("does not apply a readiness check to canceled, running or files-only jobs", () => {
    const canceled: GuidedHistoryItem = {
      ...base, state: "canceled", phase: "failed", filesPublished: true,
      guidedReadiness: { status: "ready", checkedAt: 1 },
    };
    expect(recoveryHistoryHasReadiness(canceled)).toBe(false);
    expect(recoveryHistoryStatus(canceled)).toEqual({ key: "appFailed", tone: "warning", inProgress: false });

    const filesOnly: GuidedHistoryItem = {
      ...base, state: "succeeded", phase: "succeeded", filesPublished: true, startRequested: false,
      guidedReadiness: { status: "ready", checkedAt: 1 },
    };
    expect(recoveryHistoryHasReadiness(filesOnly)).toBe(false);
    expect(recoveryHistoryStatus(filesOnly)).toEqual({ key: "delivered", tone: "success", inProgress: false });

    const running: GuidedHistoryItem = {
      ...base, state: "running", phase: "checking", filesPublished: true,
      guidedReadiness: { status: "ready", checkedAt: 1 },
    };
    expect(recoveryHistoryHasReadiness(running)).toBe(false);
  });

  it("does not let an unrecognized failure code borrow a label", () => {
    expect(recoveryHistoryStatus({
      ...base, state: "failed", phase: "failed", filesPublished: true, failureCode: "constructor",
    })).toEqual({ key: "appFailed", tone: "warning", inProgress: false });
  });
});

describe("recoveryHistoryDetailHref", () => {
  it("links to the guided job route that reattaches by plan and job", () => {
    const href = recoveryHistoryDetailHref(base);
    expect(href).toBe(`/app/backups/recovery?planId=${base.planId}&jobId=${base.jobId}&guided=1`);
    const [pathname, search] = href.split("?");
    expect(parseBackupAssetsRoute(pathname, `?${search}`)).toMatchObject({
      status: "valid", state: { planId: base.planId, jobId: base.jobId, guided: true },
    });
  });
});

describe("localDayBound", () => {
  it("spans the whole local day and rejects impossible dates", () => {
    expect(localDayBound("2026-12-13", false)).toEqual(new Date(2026, 11, 13, 0, 0, 0));
    expect(localDayBound("2026-12-13", true)).toEqual(new Date(2026, 11, 13, 23, 59, 59));
    expect(localDayBound("2026-02-30", false)).toBeNull();
    expect(localDayBound("", true)).toBeNull();
  });
});
