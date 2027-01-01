import { describe, expect, it } from "vitest";

import type { RecoveryJob } from "@/lib/api/backup-recovery-api";
import type { GuidedDelivery, GuidedDeliveryProgress } from "@/lib/api/guided-recovery-api";

import { guidedFilesProgress } from "./guided-recovery-model";

const jobId = "6".repeat(32);
const planId = "1".repeat(32);
const attemptA = "a".repeat(32);
const attemptB = "b".repeat(32);

function jobFixture(overrides: Partial<RecoveryJob> = {}, progressOverrides: Partial<RecoveryJob["progress"]> = {}): RecoveryJob {
  return {
    id: jobId,
    planId,
    outcome: "running",
    revision: "2",
    targetMode: "isolated",
    targetNodeId: 9,
    targetRootId: "g-5f1c2a",
    estimatedItems: 4,
    estimatedBytes: 1000,
    progress: {
      totalItems: 4,
      completedItems: 0,
      succeededItems: 0,
      skippedItems: 0,
      failedItems: 0,
      bytesWritten: 0,
      ...progressOverrides,
    },
    failureCategory: null,
    deleteCheckpoint: null,
    resultSet: null,
    plaintextDeadline: null,
    guidedReadiness: null,
    createdAt: "2026-12-12T08:00:00.000Z",
    updatedAt: "2026-12-12T08:05:00.000Z",
    ...overrides,
  };
}

function progressFixture(overrides: Partial<GuidedDeliveryProgress> = {}): GuidedDeliveryProgress {
  return {
    attemptId: attemptA,
    stage: "uploading",
    startedAt: Date.parse("2026-12-12T08:00:00Z"),
    deadlineAt: Date.parse("2026-12-12T10:00:00Z"),
    updatedAt: Date.parse("2026-12-12T08:05:00Z"),
    itemIndex: 1,
    itemBytes: 1000,
    transferredBytes: 0,
    bytesPerSecond: 100,
    sshConnectMs: 50,
    networkIssue: null,
    heartbeatAt: null,
    verifiedBytes: null,
    operation: null,
    checks: null,
    events: [],
    ...overrides,
  };
}

function deliveryFixture(overrides: Partial<GuidedDelivery> = {}): GuidedDelivery {
  return {
    jobId,
    phase: "awaiting_files",
    filesPublished: false,
    databaseStatus: "pending",
    businessStatus: "unverified",
    fidelityLimited: false,
    startRequested: true,
    destination: "shop",
    absoluteDestination: "/srv/shop",
    failureCode: null,
    progress: progressFixture(),
    finishedAt: null,
    stoppedStage: null,
    appStarted: null,
    management: null,
    lastCheck: null,
    guidedReadiness: null,
    recheckAvailable: false,
    ...overrides,
  };
}

describe("guidedFilesProgress", () => {
  it("preserves legacy single-node progress and strict itemIndex matching", () => {
    const job = jobFixture({ estimatedBytes: 1000 }, { completedItems: 1, succeededItems: 1, bytesWritten: 400 });
    const matching = deliveryFixture({
      progress: progressFixture({ itemIndex: 2, itemBytes: 600, transferredBytes: 250 }),
    });
    expect(guidedFilesProgress(job, matching)).toEqual({
      completedItems: 1,
      totalItems: 4,
      bytes: 650,
      estimatedBytes: 1000,
      item: { stage: "uploading", index: 2, size: 600, transferred: 250 },
    });

    const mismatched = deliveryFixture({
      progress: progressFixture({ itemIndex: 1, itemBytes: 600, transferredBytes: 250 }),
    });
    expect(guidedFilesProgress(job, mismatched)).toEqual({
      completedItems: 1,
      totalItems: 4,
      bytes: 400,
      estimatedBytes: 1000,
      item: null,
    });

    const oversized = deliveryFixture({
      progress: progressFixture({ itemIndex: 2, itemBytes: 600, transferredBytes: 601 }),
    });
    expect(guidedFilesProgress(job, oversized)).toEqual({
      completedItems: 1,
      totalItems: 4,
      bytes: 400,
      estimatedBytes: 1000,
      item: { stage: "uploading", index: 2, size: 600, transferred: 601 },
    });

    const verifying = deliveryFixture({
      progress: progressFixture({ stage: "verifying", itemIndex: 2, itemBytes: 600, transferredBytes: 600 }),
    });
    expect(guidedFilesProgress(job, verifying)).toEqual({
      completedItems: 1,
      totalItems: 4,
      bytes: 1000,
      estimatedBytes: 1000,
      item: { stage: "verifying", index: 2, size: 600, transferred: null },
    });
  });

  it("handles zero-write source_only items and preserves explicit zero transfer totals", () => {
    const zeroTotalJob = jobFixture(
      { estimatedBytes: 512 },
      { completedItems: 1, succeededItems: 1, bytesWritten: 0, transferTotalBytes: 0, transferConfirmedBytes: 0 },
    );
    const zeroDelivery = deliveryFixture({
      progress: progressFixture({ itemIndex: 1, itemBytes: 0, transferredBytes: 0, transferConfirmedBytes: 0 }),
    });
    expect(guidedFilesProgress(zeroTotalJob, zeroDelivery)).toMatchObject({
      completedItems: 1,
      totalItems: 4,
      bytes: 0,
      estimatedBytes: 0,
    });

    const sourceOnlyDone = jobFixture(
      { estimatedBytes: 2048 },
      { completedItems: 2, succeededItems: 2, bytesWritten: 0, transferTotalBytes: 2000, transferConfirmedBytes: 0 },
    );
    const uploadingFirst = deliveryFixture({
      progress: progressFixture({ itemIndex: 1, itemBytes: 1000, transferredBytes: 300, transferConfirmedBytes: 0 }),
    });
    // Split itemIndex is the actual transfer sequence index, independent of completedItems.
    expect(guidedFilesProgress(sourceOnlyDone, uploadingFirst)).toEqual({
      completedItems: 2,
      totalItems: 4,
      bytes: 300,
      estimatedBytes: 2000,
      item: { stage: "uploading", index: 1, size: 1000, transferred: 300 },
    });
  });

  it("counts both copies of a shared image without capping at logical estimatedBytes", () => {
    const yInFlight = jobFixture(
      { estimatedBytes: 1000 },
      { completedItems: 0, succeededItems: 0, bytesWritten: 0, transferTotalBytes: 2000, transferConfirmedBytes: 0 },
    );
    expect(guidedFilesProgress(yInFlight, deliveryFixture({
      progress: progressFixture({ itemIndex: 1, itemBytes: 1000, transferredBytes: 400, transferConfirmedBytes: 0 }),
    }))).toEqual({
      completedItems: 0,
      totalItems: 4,
      bytes: 400,
      estimatedBytes: 2000,
      item: { stage: "uploading", index: 1, size: 1000, transferred: 400 },
    });

    const xInFlight = jobFixture(
      { estimatedBytes: 1000 },
      { completedItems: 1, succeededItems: 1, bytesWritten: 0, transferTotalBytes: 2000, transferConfirmedBytes: 1000 },
    );
    expect(guidedFilesProgress(xInFlight, deliveryFixture({
      progress: progressFixture({ itemIndex: 2, itemBytes: 1000, transferredBytes: 350, transferConfirmedBytes: 1000 }),
    }))).toEqual({
      completedItems: 1,
      totalItems: 4,
      bytes: 1350,
      estimatedBytes: 2000,
      item: { stage: "uploading", index: 2, size: 1000, transferred: 350 },
    });

    const bothConfirmed = jobFixture(
      { outcome: "succeeded", estimatedBytes: 1000 },
      { completedItems: 4, succeededItems: 4, bytesWritten: 1000, transferTotalBytes: 2000, transferConfirmedBytes: 2000 },
    );
    expect(guidedFilesProgress(bothConfirmed, deliveryFixture({
      phase: "succeeded",
      filesPublished: true,
      progress: progressFixture({ itemIndex: 2, itemBytes: 1000, transferredBytes: 1000, transferConfirmedBytes: 1000 }),
    }))).toEqual({
      completedItems: 4,
      totalItems: 4,
      bytes: 2000,
      estimatedBytes: 2000,
      item: null,
    });
  });

  it("avoids double counting before and after each item commits and clamps to transferTotalBytes", () => {
    const beforeCommit = jobFixture(
      { estimatedBytes: 1500 },
      { completedItems: 1, succeededItems: 1, bytesWritten: 0, transferTotalBytes: 2500, transferConfirmedBytes: 1000 },
    );
    const sameObservation = deliveryFixture({
      progress: progressFixture({ itemIndex: 2, itemBytes: 1000, transferredBytes: 600, transferConfirmedBytes: 1000 }),
    });
    expect(guidedFilesProgress(beforeCommit, sameObservation).bytes).toBe(1600);

    const afterCommit = jobFixture(
      { estimatedBytes: 1500 },
      { completedItems: 2, succeededItems: 2, bytesWritten: 600, transferTotalBytes: 2500, transferConfirmedBytes: 1600 },
    );
    expect(guidedFilesProgress(afterCommit, sameObservation).bytes).toBe(1600);

    const staleEarlierBytes = deliveryFixture({
      progress: progressFixture({ itemIndex: 2, itemBytes: 1000, transferredBytes: 200, transferConfirmedBytes: 1000 }),
    });
    expect(guidedFilesProgress(afterCommit, staleEarlierBytes).bytes).toBe(1600);

    const overTotal = deliveryFixture({
      progress: progressFixture({ itemIndex: 3, itemBytes: 1000, transferredBytes: 1000, transferConfirmedBytes: 1600 }),
    });
    expect(guidedFilesProgress(afterCommit, overTotal).bytes).toBe(2500);
  });

  it("keeps confirmed progress across worker takeover without regressing", () => {
    const afterTakeoverJob = jobFixture(
      { estimatedBytes: 2000 },
      { completedItems: 1, succeededItems: 1, bytesWritten: 0, transferTotalBytes: 3000, transferConfirmedBytes: 1000 },
    );
    const staleAttempt = deliveryFixture({
      progress: progressFixture({
        attemptId: attemptA, itemIndex: 1, itemBytes: 1000, transferredBytes: 400, transferConfirmedBytes: 0,
      }),
    });
    expect(guidedFilesProgress(afterTakeoverJob, staleAttempt).bytes).toBe(1000);

    const resumedAttempt = deliveryFixture({
      progress: progressFixture({
        attemptId: attemptB, itemIndex: 2, itemBytes: 1000, transferredBytes: 250, transferConfirmedBytes: 1000,
      }),
    });
    expect(guidedFilesProgress(afterTakeoverJob, resumedAttempt)).toEqual({
      completedItems: 1,
      totalItems: 4,
      bytes: 1250,
      estimatedBytes: 3000,
      item: { stage: "uploading", index: 2, size: 1000, transferred: 250 },
    });
  });

  it("ignores in-flight transfer when transferredBytes exceeds itemBytes on split jobs", () => {
    const job = jobFixture(
      { estimatedBytes: 1000 },
      { completedItems: 0, succeededItems: 0, bytesWritten: 0, transferTotalBytes: 2000, transferConfirmedBytes: 500 },
    );
    const bad = deliveryFixture({
      progress: progressFixture({ itemIndex: 2, itemBytes: 500, transferredBytes: 501, transferConfirmedBytes: 500 }),
    });
    expect(guidedFilesProgress(job, bad)).toEqual({
      completedItems: 0,
      totalItems: 4,
      bytes: 500,
      estimatedBytes: 2000,
      item: { stage: "uploading", index: 2, size: 500, transferred: null },
    });

    const missingDeliveryConfirmed = deliveryFixture({
      progress: progressFixture({ itemIndex: 2, itemBytes: 500, transferredBytes: 200 }),
    });
    expect(guidedFilesProgress(job, missingDeliveryConfirmed)).toEqual({
      completedItems: 0,
      totalItems: 4,
      bytes: 500,
      estimatedBytes: 2000,
      item: { stage: "uploading", index: 2, size: 500, transferred: 200 },
    });
  });
});
