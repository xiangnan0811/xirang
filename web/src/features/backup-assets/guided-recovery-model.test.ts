import { describe, expect, it } from "vitest";

import type { RecoveryJob } from "@/lib/api/backup-recovery-api";
import type { GuidedDelivery, GuidedManagementInfo } from "@/lib/api/guided-recovery-api";

import {
  guidedAppAccess,
  guidedAppReady,
  guidedCancelable,
  guidedCurrentReadiness,
  guidedDeliveryFailureKey,
  guidedEvidenceView,
  guidedManagementCommands,
  guidedNeedsReadOnlyRecheck,
  guidedProgressView,
  guidedReadinessEligible,
  guidedRecheckable,
  guidedSplitManagementCommands,
  guidedSplitView,
} from "./guided-recovery-model";

const kuma = "louislam/uptime-kuma:1";
const port = (hostIp: string | null, hostPort = 3001, containerPort = 3001) => ({ hostIp, hostPort, containerPort });

describe("guidedAppAccess", () => {
  it.each([
    ["the node address for a wildcard bind", port("0.0.0.0"), "nas.example.lan", "http://nas.example.lan:3001/"],
    ["the node address for an unrecorded bind", port(null, 8080), "10.0.0.9", "http://10.0.0.9:8080/"],
    ["a specific bind address over the node address", port("192.168.1.20"), "10.0.0.9", "http://192.168.1.20:3001/"],
    ["a bracketed IPv6 bind", port("2001:db8::7"), null, "http://[2001:db8::7]:3001/"],
  ])("links %s", (_label, binding, nodeHost, url) => {
    expect(guidedAppAccess(`docker.io/${kuma}`, binding, nodeHost, true)).toEqual({ kind: "link", url });
  });

  it.each([
    ["a bare node name", "nas-east"],
    ["localhost", "localhost"],
    ["a link-local address", "169.254.1.1"],
    ["a numeric-looking name", "10.0.9"],
    ["a scheme or credentials", "http://evil@10.0.0.9"],
    ["an address with a port", "10.0.0.9:22"],
    ["an IPv6 wildcard", "::"],
  ])("refuses %s as the node address", (_label, nodeHost) => {
    expect(guidedAppAccess(kuma, port("0.0.0.0"), nodeHost, true)).toEqual({ kind: "no_address", port: 3001 });
  });

  it("never links before readiness is confirmed, nor a port bound to the node itself", () => {
    expect(guidedAppAccess(kuma, port("0.0.0.0"), "10.0.0.9", false)).toEqual({ kind: "pending", port: 3001 });
    expect(guidedAppAccess(kuma, port("127.0.0.1"), "10.0.0.9", true)).toEqual({ kind: "local", port: 3001 });
    expect(guidedAppAccess(kuma, port("::1"), "10.0.0.9", true)).toEqual({ kind: "local", port: 3001 });
  });

  it("suggests nothing for ports or images not known to serve plain HTTP", () => {
    expect(guidedAppAccess("postgres:16", port("0.0.0.0", 5432, 5432), "10.0.0.9", true)).toBeNull();
    expect(guidedAppAccess(kuma, port("0.0.0.0", 9000, 9000), "10.0.0.9", true)).toBeNull();
    expect(guidedAppAccess("evil/louislam/uptime-kuma:1", port("0.0.0.0"), "10.0.0.9", true)).toBeNull();
    expect(guidedAppAccess(null, port("0.0.0.0"), "10.0.0.9", true)).toBeNull();
  });
});

function deliveryFixture(overrides: Partial<GuidedDelivery> = {}): GuidedDelivery {
  return {
    jobId: "6".repeat(32),
    phase: "succeeded",
    filesPublished: true,
    databaseStatus: "imported",
    businessStatus: "unverified",
    fidelityLimited: false,
    startRequested: true,
    destination: "apps/kuma-restored",
    absoluteDestination: null,
    failureCode: null,
    progress: null,
    finishedAt: Date.parse("2026-12-12T10:00:00Z"),
    stoppedStage: null,
    appStarted: true,
    management: null,
    lastCheck: null,
    guidedReadiness: null,
    recheckAvailable: false,
    ...overrides,
  };
}

describe("guidedEvidenceView", () => {
  it("keeps file delivery, database, startup, readiness and business verification independent", () => {
    const ok = deliveryFixture();
    expect(guidedEvidenceView(ok, guidedProgressView(null, ok))).toEqual([
      { key: "files", status: "delivered" },
      { key: "database", status: "imported" },
      { key: "start", status: "started" },
      { key: "readiness", status: "ready" },
      { key: "business", status: "unverified" },
    ]);

    const readyAfterRecheckWithDbFailed = deliveryFixture({
      phase: "failed",
      failureCode: "readiness_timeout",
      databaseStatus: "failed",
      guidedReadiness: { status: "ready", checkedAt: Date.parse("2026-12-12T10:05:00Z") },
    });
    expect(guidedEvidenceView(readyAfterRecheckWithDbFailed, guidedProgressView(null, readyAfterRecheckWithDbFailed)))
      .toEqual([
        { key: "files", status: "delivered" },
        { key: "database", status: "failed" },
        { key: "start", status: "started" },
        { key: "readiness", status: "ready" },
        { key: "business", status: "unverified" },
      ]);
  });

  it("preserves legacy receipts without inventing database import or startup confirmation", () => {
    const legacy = deliveryFixture({ databaseStatus: null, appStarted: null });
    expect(guidedEvidenceView(legacy, guidedProgressView(null, legacy))).toEqual([
      { key: "files", status: "delivered" },
      { key: "database", status: "not_reported" },
      { key: "start", status: "unknown" },
      { key: "readiness", status: "ready" },
      { key: "business", status: "unverified" },
    ]);
  });

  it("requests read-only recheck only when a terminal delivery or database outcome is unknown", () => {
    const unknownPhase = deliveryFixture({ phase: "unknown", failureCode: "dispatch_unknown", appStarted: null });
    const unknownDb = deliveryFixture({ phase: "failed", failureCode: "launch_failed", databaseStatus: "unknown" });
    const runningUnknownDb = deliveryFixture({ phase: "checking", databaseStatus: "unknown" });
    const failedKnownDb = deliveryFixture({ phase: "failed", failureCode: "launch_failed", databaseStatus: "failed" });

    expect(guidedNeedsReadOnlyRecheck(unknownPhase, guidedProgressView(null, unknownPhase))).toBe(true);
    expect(guidedNeedsReadOnlyRecheck(unknownDb, guidedProgressView(null, unknownDb))).toBe(true);
    expect(guidedNeedsReadOnlyRecheck(runningUnknownDb, guidedProgressView(null, runningUnknownDb))).toBe(false);
    expect(guidedNeedsReadOnlyRecheck(failedKnownDb, guidedProgressView(null, failedKnownDb))).toBe(false);
  });

  it("keeps file steps done and projects database outcomes accurately across all four F38/F31/#9 classes", () => {
    // 1. No-start, files delivered, PG import failed (without and with pg_role_blocked).
    const noStartPgFailed = deliveryFixture({
      phase: "failed",
      filesPublished: true,
      startRequested: false,
      appStarted: null,
      databaseStatus: "failed",
      failureCode: "launch_failed",
    });
    const noStartPgFailedView = guidedProgressView(null, noStartPgFailed);
    expect(noStartPgFailedView.steps).toEqual([
      { key: "prepare", status: "done" },
      { key: "receive", status: "done" },
      { key: "verify", status: "done" },
      { key: "publish", status: "done" },
      { key: "database", status: "failed" },
    ]);
    expect(guidedEvidenceView(noStartPgFailed, noStartPgFailedView)).toEqual([
      { key: "files", status: "delivered" },
      { key: "database", status: "failed" },
      { key: "start", status: "not_requested" },
      { key: "readiness", status: "not_requested" },
      { key: "business", status: "unverified" },
    ]);
    expect(guidedDeliveryFailureKey(noStartPgFailed, noStartPgFailedView))
      .toBe("backupAssets.guided.progress.failure.database_failed");

    const roleBlocked = deliveryFixture({
      phase: "failed",
      filesPublished: true,
      startRequested: false,
      appStarted: null,
      databaseStatus: "failed",
      databaseReason: "pg_role_blocked",
      failureCode: "launch_failed",
    });
    expect(guidedDeliveryFailureKey(roleBlocked, guidedProgressView(null, roleBlocked)))
      .toBe("backupAssets.guided.error.pg_role_blocked");

    // 2. Dispatch unknown (both explicit unknown and pending projected after terminal unknown).
    const unknownPg = deliveryFixture({
      phase: "unknown",
      filesPublished: true,
      startRequested: false,
      appStarted: null,
      databaseStatus: "pending",
      failureCode: "dispatch_unknown",
    });
    const unknownPgView = guidedProgressView(null, unknownPg);
    expect(unknownPgView.steps).toEqual([
      { key: "prepare", status: "done" },
      { key: "receive", status: "done" },
      { key: "verify", status: "done" },
      { key: "publish", status: "done" },
      { key: "database", status: "unknown" },
    ]);
    expect(guidedEvidenceView(unknownPg, unknownPgView)).toEqual([
      { key: "files", status: "delivered" },
      { key: "database", status: "unknown" },
      { key: "start", status: "not_requested" },
      { key: "readiness", status: "not_requested" },
      { key: "business", status: "unverified" },
    ]);
    expect(guidedNeedsReadOnlyRecheck(unknownPg, unknownPgView)).toBe(true);
    expect(guidedDeliveryFailureKey(unknownPg, unknownPgView))
      .toBe("backupAssets.guided.progress.failure.dispatch_unknown_database");

    // 3. Confirmed database import kept as imported when subsequent app startup fails.
    const importedLaunchFailed = deliveryFixture({
      phase: "failed",
      filesPublished: true,
      startRequested: true,
      appStarted: false,
      databaseStatus: "imported",
      failureCode: "launch_failed",
    });
    const importedLaunchFailedView = guidedProgressView(null, importedLaunchFailed);
    expect(importedLaunchFailedView.steps).toEqual([
      { key: "prepare", status: "done" },
      { key: "receive", status: "done" },
      { key: "verify", status: "done" },
      { key: "publish", status: "done" },
      { key: "database", status: "done" },
      { key: "start", status: "failed" },
      { key: "check", status: "pending" },
    ]);
    expect(guidedEvidenceView(importedLaunchFailed, importedLaunchFailedView)).toEqual([
      { key: "files", status: "delivered" },
      { key: "database", status: "imported" },
      { key: "start", status: "not_started" },
      { key: "readiness", status: "not_started" },
      { key: "business", status: "unverified" },
    ]);
    expect(guidedDeliveryFailureKey(importedLaunchFailed, importedLaunchFailedView))
      .toBe("backupAssets.guided.progress.failure.database_imported_launch_failed");

    // 4. Pure file delivery (no database, no start) and pre-dispatch cancellation (#9: database=failed).
    const filesOnly = deliveryFixture({
      phase: "succeeded",
      filesPublished: true,
      startRequested: false,
      appStarted: null,
      databaseStatus: "not_requested",
    });
    const filesOnlyView = guidedProgressView(null, filesOnly);
    expect(filesOnlyView.steps).toEqual([
      { key: "prepare", status: "done" },
      { key: "receive", status: "done" },
      { key: "verify", status: "done" },
      { key: "publish", status: "done" },
    ]);
    expect(guidedEvidenceView(filesOnly, filesOnlyView)).toEqual([
      { key: "files", status: "delivered" },
      { key: "database", status: "not_requested" },
      { key: "start", status: "not_requested" },
      { key: "readiness", status: "not_requested" },
      { key: "business", status: "unverified" },
    ]);

    const canceledJob = { outcome: "canceled" } as RecoveryJob;
    const preDispatchCancel = deliveryFixture({
      phase: "awaiting_files",
      filesPublished: false,
      startRequested: true,
      appStarted: null,
      databaseStatus: "pending",
      finishedAt: null,
    });
    const canceledView = guidedProgressView(canceledJob, preDispatchCancel);
    expect(guidedEvidenceView(preDispatchCancel, canceledView)).toEqual([
      { key: "files", status: "canceled" },
      { key: "database", status: "failed" },
      { key: "start", status: "canceled" },
      { key: "readiness", status: "canceled" },
      { key: "business", status: "unverified" },
    ]);
    expect(guidedNeedsReadOnlyRecheck(preDispatchCancel, canceledView)).toBe(false);
  });
});

describe("guidedManagementCommands", () => {
  const jobId = "6".repeat(32);
  const pgId = "a".repeat(64);
  const appId = "b".repeat(64);
  const service = (name: string, containerId: string, image: string) => ({
    name,
    containerId,
    image,
    ports: [],
    restart: "unless-stopped",
    mounts: [],
  });

  it("manages historical whole-package PostgreSQL purely by full container ID without Compose references", () => {
    const commands = guidedManagementCommands(jobId, null, "/opt/pg", [pgId]);
    expect(commands).toEqual([
      { key: "ps", command: `docker ps -a --filter id=${pgId}` },
      { key: "logs", command: `docker logs --tail 200 ${pgId}` },
      { key: "stop", command: `docker stop ${pgId}` },
      { key: "start", command: `docker start ${pgId}` },
    ]);
  });

  it("manages pure-PG Compose deliveries strictly by container ID", () => {
    const info: GuidedManagementInfo = {
      management: "compose",
      projectName: `xirang-${jobId}`,
      services: [service("db", pgId, "postgres:16")],
    };
    const commands = guidedManagementCommands(jobId, info, "/opt/pg", [pgId]);
    expect(commands).toEqual([
      { key: "ps", command: `docker ps -a --filter id=${pgId}` },
      { key: "logs", command: `docker logs --tail 200 ${pgId}` },
      { key: "stop", command: `docker stop ${pgId}` },
      { key: "start", command: `docker start ${pgId}` },
    ]);
  });

  it("manages mixed Compose+PG deliveries strictly by deduplicated explicit container IDs", () => {
    const info: GuidedManagementInfo = {
      management: "compose",
      projectName: `xirang-${jobId}`,
      services: [service("web", appId, "nginx:1"), service("db", pgId, "postgres:16")],
    };
    const commands = guidedManagementCommands(jobId, info, "/opt/app", [pgId]);
    expect(commands).toEqual([
      { key: "ps", command: `docker ps -a --filter id=${appId} --filter id=${pgId}` },
      { key: "stop", command: `docker stop ${appId} ${pgId}` },
      { key: "start", command: `docker start ${appId} ${pgId}` },
    ]);
  });

  it("manages confirmed PostgreSQL container by ID when subsequent Compose launch fails", () => {
    const info: GuidedManagementInfo = {
      management: "compose",
      projectName: `xirang-${jobId}`,
      services: [],
    };
    const commands = guidedManagementCommands(jobId, info, "/opt/app", [pgId]);
    expect(commands).toEqual([
      { key: "ps", command: `docker ps -a --filter id=${pgId}` },
      { key: "logs", command: `docker logs --tail 200 ${pgId}` },
      { key: "stop", command: `docker stop ${pgId}` },
      { key: "start", command: `docker start ${pgId}` },
    ]);
  });

  it("keeps ordinary Compose commands when no confirmed database container identity evidence exists", () => {
    const info: GuidedManagementInfo = {
      management: "compose",
      projectName: `xirang-${jobId}`,
      services: [service("postgres", pgId, "postgres:16")],
    };
    const commands = guidedManagementCommands(jobId, info, null, []);
    expect(commands?.[0]?.command).toContain(`docker compose --env-file /dev/null -p xirang-${jobId} -f .xirang-compose-${jobId}.json ps`);
  });

  it("returns null instead of emitting unsafe or partial commands for invalid database container IDs", () => {
    const info: GuidedManagementInfo = {
      management: "compose",
      projectName: `xirang-${jobId}`,
      services: [service("web", appId, "nginx:1")],
    };
    expect(guidedManagementCommands(jobId, info, null, ["short-id"])).toBeNull();
    expect(guidedManagementCommands(jobId, info, null, ["A".repeat(64)])).toBeNull();
    expect(guidedManagementCommands(jobId, info, null, [`${"a".repeat(63)};`])).toBeNull();
  });
});

describe("split-target recovery model", () => {
  const jobId = "6".repeat(32);
  const pgId = "a".repeat(64);
  const appId = "b".repeat(64);
  const expectedTarget = { targetNodeId: 12, absoluteDestination: "/srv/app-db" };

  function jobFixture(overrides: Partial<RecoveryJob> = {}): RecoveryJob {
    return {
      id: jobId,
      planId: "1".repeat(32),
      outcome: "succeeded",
      revision: "3",
      targetMode: "isolated",
      targetNodeId: 9,
      targetRootId: "g-5f1c2a",
      estimatedItems: 4,
      estimatedBytes: 4096,
      progress: {
        totalItems: 4,
        completedItems: 4,
        succeededItems: 4,
        skippedItems: 0,
        failedItems: 0,
        bytesWritten: 4096,
      },
      failureCategory: null,
      deleteCheckpoint: null,
      resultSet: null,
      plaintextDeadline: null,
      guidedReadiness: null,
      createdAt: "2026-12-12T09:50:00Z",
      updatedAt: "2026-12-12T10:00:00Z",
      ...overrides,
    };
  }

  function splitDelivery(overrides: Partial<GuidedDelivery> = {}): GuidedDelivery {
    return deliveryFixture({
      absoluteDestination: "/srv/app",
      destination: "app",
      databaseTarget: expectedTarget,
      databaseFilesPublished: true,
      databasePhase: "succeeded",
      databaseConnectionVerified: true,
      databaseStatus: "imported",
      databaseContainerIds: [pgId],
      appStarted: true,
      recheckAvailable: true,
      ...overrides,
    });
  }

  it("confirms complete split success while keeping business data unverified", () => {
    const delivery = splitDelivery();
    const view = guidedProgressView(jobFixture(), delivery, null, expectedTarget);
    const split = guidedSplitView(delivery, view, expectedTarget);

    expect(view.summary).toBe("running");
    expect(view.terminal).toBe(true);
    expect(split).toMatchObject({
      drift: "none",
      missingEvidence: [],
      databasePhase: "succeeded",
      appFiles: "delivered",
      databaseFiles: "delivered",
      database: "imported",
      connection: "verified",
      appStart: "started",
      appReadiness: "ready",
      business: "unverified",
      databaseUnknown: false,
      appUnknown: false,
      databaseKept: true,
      completeSuccess: true,
      blocksSuccess: false,
      headlineKey: null,
    });
    expect(guidedNeedsReadOnlyRecheck(delivery, view, expectedTarget)).toBe(false);
    expect(guidedRecheckable(delivery, view, expectedTarget)).toBe(true);
    expect(guidedAppReady(delivery, null, expectedTarget)).toBe(true);
    expect(guidedReadinessEligible(delivery, expectedTarget)).toBe(true);
  });

  it("supports historical split deliveries with no expected target", () => {
    const delivery = splitDelivery();
    const view = guidedProgressView(jobFixture(), delivery);
    const split = guidedSplitView(delivery, view);

    expect(view.summary).toBe("running");
    expect(split.drift).toBe("none");
    expect(split.completeSuccess).toBe(true);
    expect(split.blocksSuccess).toBe(false);
  });

  it("blocks success, readiness and recheck when Y is unknown even if X claims succeeded", () => {
    const delivery = splitDelivery({
      phase: "succeeded",
      databasePhase: "unknown",
      databaseStatus: "unknown",
      databaseConnectionVerified: false,
    });
    const view = guidedProgressView(jobFixture(), delivery, null, expectedTarget);
    const split = guidedSplitView(delivery, view, expectedTarget);

    expect(view.summary).toBe("unknown");
    expect(view.terminal).toBe(true);
    expect(split.databaseUnknown).toBe(true);
    expect(split.blocksSuccess).toBe(true);
    expect(split.headlineKey).toBe("databaseUnknown");
    expect(split.appReadiness).toBe("unknown");
    expect(split.connection).toBe("unverified");
    expect(guidedNeedsReadOnlyRecheck(delivery, view, expectedTarget)).toBe(true);
    expect(guidedRecheckable(delivery, view, expectedTarget)).toBe(false);
    expect(guidedAppReady(delivery, { status: "ready", checkedAt: 2 }, expectedTarget)).toBe(false);
    expect(guidedReadinessEligible(delivery, expectedTarget)).toBe(false);
  });

  it("preserves Y imported when X files are not yet delivered and disables cancel", () => {
    const delivery = splitDelivery({
      phase: "awaiting_files",
      filesPublished: false,
      databaseFilesPublished: true,
      databasePhase: "succeeded",
      databaseStatus: "imported",
      databaseConnectionVerified: false,
      appStarted: null,
      finishedAt: null,
    });
    const runningJob = jobFixture({ outcome: "running" });
    const view = guidedProgressView(runningJob, delivery, null, expectedTarget);
    const split = guidedSplitView(delivery, view, expectedTarget);

    expect(view.terminal).toBe(false);
    expect(split.appFiles).toBe("pending");
    expect(split.databaseFiles).toBe("delivered");
    expect(split.database).toBe("imported");
    expect(split.connection).toBe("pending");
    expect(guidedCancelable(runningJob, delivery, view)).toBe(false);
  });

  it("marks terminal unverified connection as unverified rather than failed", () => {
    const delivery = splitDelivery({
      phase: "failed",
      failureCode: "launch_failed",
      databaseConnectionVerified: false,
      appStarted: false,
    });
    const view = guidedProgressView(jobFixture({ outcome: "needs_attention" }), delivery, null, expectedTarget);
    const split = guidedSplitView(delivery, view, expectedTarget);

    expect(view.summary).toBe("failed");
    expect(split.connection).toBe("unverified");
    expect(split.databaseKept).toBe(true);
    expect(split.headlineKey).toBe("connectionUnverified");
    expect(split.blocksSuccess).toBe(true);
  });

  it("treats Y failure separately and reports app failure with database kept when connection was verified", () => {
    const dbFailed = splitDelivery({
      phase: "failed",
      failureCode: "launch_failed",
      databaseFilesPublished: true,
      databasePhase: "failed",
      databaseStatus: "failed",
      databaseConnectionVerified: false,
      appStarted: false,
    });
    const dbFailedView = guidedProgressView(jobFixture({ outcome: "needs_attention" }), dbFailed, null, expectedTarget);
    expect(guidedSplitView(dbFailed, dbFailedView, expectedTarget).headlineKey).toBe("databaseFailed");

    const appFailed = splitDelivery({
      phase: "failed",
      failureCode: "launch_failed",
      databaseFilesPublished: true,
      databasePhase: "succeeded",
      databaseStatus: "imported",
      databaseConnectionVerified: true,
      appStarted: false,
    });
    const appFailedView = guidedProgressView(jobFixture({ outcome: "needs_attention" }), appFailed, null, expectedTarget);
    expect(guidedSplitView(appFailed, appFailedView, expectedTarget).headlineKey).toBe("appFailedDatabaseKept");
  });

  it("detects missing evidence and target drift without allowing success", () => {
    const missingEvidence = splitDelivery({
      databaseFilesPublished: undefined,
      databasePhase: undefined,
      databaseConnectionVerified: undefined,
      databaseStatus: null,
    });
    const missingView = guidedProgressView(jobFixture(), missingEvidence, null, expectedTarget);
    const missingSplit = guidedSplitView(missingEvidence, missingView, expectedTarget);
    expect(missingView.summary).toBe("unknown");
    expect(missingSplit.missingEvidence).toEqual([
      "databaseFiles", "databasePhase", "connection", "databaseStatus",
    ]);
    expect(guidedNeedsReadOnlyRecheck(missingEvidence, missingView, expectedTarget)).toBe(true);
    expect(guidedRecheckable(missingEvidence, missingView, expectedTarget)).toBe(false);

    const missingTarget = deliveryFixture({ databaseStatus: "imported" });
    const missingTargetView = guidedProgressView(jobFixture(), missingTarget, null, expectedTarget);
    expect(guidedSplitView(missingTarget, missingTargetView, expectedTarget).drift).toBe("missing");
    expect(missingTargetView.summary).toBe("unknown");
    expect(guidedNeedsReadOnlyRecheck(missingTarget, missingTargetView, expectedTarget)).toBe(true);

    const mismatch = splitDelivery({
      databaseTarget: { targetNodeId: 15, absoluteDestination: "/srv/other-db" },
    });
    const mismatchView = guidedProgressView(jobFixture(), mismatch, null, expectedTarget);
    expect(guidedSplitView(mismatch, mismatchView, expectedTarget).drift).toBe("mismatch");
    expect(mismatchView.summary).toBe("unknown");
    expect(guidedNeedsReadOnlyRecheck(mismatch, mismatchView, expectedTarget)).toBe(true);
  });

  it("stops with unknown summary and non-failed X file state when Y goes unknown mid-flight", () => {
    const midFlightUnknown = splitDelivery({
      phase: "awaiting_files",
      filesPublished: false,
      databaseFilesPublished: true,
      databasePhase: "unknown",
      databaseStatus: "unknown",
      databaseConnectionVerified: false,
      appStarted: null,
      finishedAt: null,
    });
    const view = guidedProgressView(jobFixture({ outcome: "running" }), midFlightUnknown, null, expectedTarget);
    const split = guidedSplitView(midFlightUnknown, view, expectedTarget);
    expect(view.summary).toBe("unknown");
    expect(view.terminal).toBe(true);
    expect(split.appFiles).toBe("unknown");
    expect(split.database).toBe("unknown");
    expect(split.headlineKey).toBe("databaseUnknown");
    expect(guidedNeedsReadOnlyRecheck(midFlightUnknown, view, expectedTarget)).toBe(true);
  });

  it("strictly separates X service commands from Y container-ID commands", () => {
    const info: GuidedManagementInfo = {
      management: "compose",
      projectName: `xirang-${jobId}`,
      services: [
        { name: "web", containerId: appId, image: "nginx:1", ports: [], restart: "unless-stopped", mounts: [] },
        // Even if a receipt mistakenly lists a Y container ID under X services, X commands exclude it.
        { name: "db", containerId: pgId, image: "postgres:16", ports: [], restart: "unless-stopped", mounts: [] },
      ],
    };
    const commands = guidedSplitManagementCommands(jobId, info, "/srv/app", [pgId], true);
    expect(commands.app).toEqual([
      { key: "ps", command: `docker compose --env-file /dev/null -p xirang-${jobId} -f '/srv/app/.xirang-compose-${jobId}.json' ps` },
      { key: "logs", command: `docker compose --env-file /dev/null -p xirang-${jobId} -f '/srv/app/.xirang-compose-${jobId}.json' logs --tail 200` },
      { key: "stop", command: `docker compose --env-file /dev/null -p xirang-${jobId} -f '/srv/app/.xirang-compose-${jobId}.json' stop` },
      { key: "start", command: `docker compose --env-file /dev/null -p xirang-${jobId} -f '/srv/app/.xirang-compose-${jobId}.json' start` },
    ]);
    expect(commands.database).toEqual([
      { key: "ps", command: `docker ps -a --filter id=${pgId}` },
      { key: "logs", command: `docker logs --tail 200 ${pgId}` },
      { key: "stop", command: `docker stop ${pgId}` },
      { key: "start", command: `docker start ${pgId}` },
    ]);
    expect(commands.database?.every((item) => !item.command.includes(".xirang-compose-") && !item.command.includes(appId))).toBe(true);

    const engineInfo: GuidedManagementInfo = {
      management: "engine",
      projectName: null,
      services: [
        { name: "web", containerId: appId, image: "nginx:1", ports: [], restart: "unless-stopped", mounts: [] },
        { name: "db", containerId: pgId, image: "postgres:16", ports: [], restart: "unless-stopped", mounts: [] },
      ],
    };
    const engineCommands = guidedSplitManagementCommands(jobId, engineInfo, null, [pgId], true);
    expect(engineCommands.app?.find((item) => item.key === "stop")?.command).toBe(`docker stop ${appId}`);
    expect(engineCommands.database?.find((item) => item.key === "stop")?.command).toBe(`docker stop ${pgId}`);

    const invalidDb = guidedSplitManagementCommands(jobId, info, "/srv/app", ["short-id"], true);
    expect(invalidDb.app).not.toBeNull();
    expect(invalidDb.database).toBeNull();
  });

  it("requires confirmed start, X services and Compose project before emitting split X commands while keeping Y", () => {
    const webOnly = { name: "web", containerId: appId, image: "nginx:1", ports: [], restart: "unless-stopped", mounts: [] };
    const pgOnly = { name: "db", containerId: pgId, image: "postgres:16", ports: [], restart: "unless-stopped", mounts: [] };
    const fullCompose: GuidedManagementInfo = {
      management: "compose",
      projectName: `xirang-${jobId}`,
      services: [webOnly],
    };

    // Unconfirmed startup (including default omitted flag) blocks X commands while keeping Y.
    expect(guidedSplitManagementCommands(jobId, fullCompose, "/srv/app", [pgId])).toEqual({
      app: null,
      database: expect.arrayContaining([{ key: "stop", command: `docker stop ${pgId}` }]),
    });
    expect(guidedSplitManagementCommands(jobId, fullCompose, "/srv/app", [pgId], false).app).toBeNull();

    // Missing project name or empty/Y-only services blocks X Compose commands while keeping Y.
    expect(guidedSplitManagementCommands(
      jobId, { management: "compose", projectName: null, services: [webOnly] }, "/srv/app", [pgId], true,
    )).toEqual({ app: null, database: expect.arrayContaining([{ key: "stop", command: `docker stop ${pgId}` }]) });
    expect(guidedSplitManagementCommands(
      jobId, { management: "compose", projectName: `xirang-${jobId}`, services: [] }, "/srv/app", [pgId], true,
    )).toEqual({ app: null, database: expect.arrayContaining([{ key: "stop", command: `docker stop ${pgId}` }]) });
    expect(guidedSplitManagementCommands(
      jobId, { management: "compose", projectName: `xirang-${jobId}`, services: [pgOnly] }, "/srv/app", [pgId], true,
    )).toEqual({ app: null, database: expect.arrayContaining([{ key: "stop", command: `docker stop ${pgId}` }]) });

    // Engine also requires confirmed start.
    expect(guidedSplitManagementCommands(
      jobId, { management: "engine", projectName: null, services: [webOnly] }, "/srv/app", [pgId], false,
    ).app).toBeNull();
  });

  it("lets latest trusted recheck override split readiness failure while keeping unknown network closed and fidelity warnings intact (S11)", () => {
    const readyAt = Date.parse("2026-12-12T10:05:00Z");
    const timedOut = splitDelivery({
      phase: "failed",
      failureCode: "readiness_timeout",
      stoppedStage: "checking",
      fidelityLimited: true,
      guidedReadiness: { status: "ready", checkedAt: readyAt },
    });
    const readyView = guidedProgressView(jobFixture({ outcome: "needs_attention" }), timedOut, timedOut.guidedReadiness, expectedTarget);
    const readySplit = guidedSplitView(timedOut, readyView, expectedTarget);
    expect(readyView.summary).toBe("running");
    expect(readyView.app).toBe("ready");
    expect(readySplit.appReadiness).toBe("ready");
    expect(readySplit.headlineKey).toBeNull();
    expect(guidedAppReady(timedOut, readyView.readiness, expectedTarget)).toBe(true);
    expect(guidedReadinessEligible(timedOut, expectedTarget)).toBe(true);

    const drifted = splitDelivery({
      phase: "failed",
      failureCode: "readiness_timeout",
      stoppedStage: "checking",
      guidedReadiness: { status: "unknown", checkedAt: readyAt + 1_000 },
    });
    const driftedView = guidedProgressView(jobFixture({ outcome: "needs_attention" }), drifted, drifted.guidedReadiness, expectedTarget);
    const driftedSplit = guidedSplitView(drifted, driftedView, expectedTarget);
    expect(driftedView.summary).toBe("startedUnconfirmed");
    expect(driftedSplit.appReadiness).toBe("unknown");
    expect(driftedSplit.headlineKey).toBeNull();
    expect(guidedAppReady(drifted, driftedView.readiness, expectedTarget)).toBe(false);

    // Local recheck answer is ignored when expectedDatabaseTarget drifts.
    const mismatched = splitDelivery({
      databaseTarget: { targetNodeId: 15, absoluteDestination: "/srv/other-db" },
    });
    expect(guidedCurrentReadiness(jobFixture(), mismatched, { status: "ready", checkedAt: readyAt }, expectedTarget)).toBeNull();
  });

  it("models #9 app_started:false vs null across S20 not-dispatched, probe unknown, dispatched unknown, and #8 early preparation failure", () => {
    const notDispatched = splitDelivery({
      phase: "failed",
      failureCode: "launch_failed",
      databaseConnectionVerified: false,
      appStarted: false,
      management: { management: "compose", projectName: null, services: [] },
    });
    const notDispatchedView = guidedProgressView(jobFixture({ outcome: "needs_attention" }), notDispatched, null, expectedTarget);
    const notDispatchedSplit = guidedSplitView(notDispatched, notDispatchedView, expectedTarget);
    expect(notDispatchedView.app).toBe("not_started");
    expect(notDispatchedSplit.appStart).toBe("not_started");
    expect(notDispatchedSplit.appReadiness).toBe("not_started");
    expect(notDispatchedSplit.connection).toBe("unverified");
    expect(notDispatchedSplit.headlineKey).toBe("connectionUnverified");
    expect(guidedSplitManagementCommands(jobId, notDispatched.management, "/srv/app", [pgId], false)).toEqual({
      app: null,
      database: expect.arrayContaining([{ key: "stop", command: `docker stop ${pgId}` }]),
    });

    const probeUnknown = splitDelivery({
      phase: "failed",
      failureCode: "launch_failed",
      databaseConnectionVerified: false,
      appStarted: null,
      management: { management: "compose", projectName: null, services: [] },
    });
    const probeUnknownView = guidedProgressView(jobFixture({ outcome: "needs_attention" }), probeUnknown, null, expectedTarget);
    expect(probeUnknownView.app).toBe("unconfirmed");
    expect(guidedSplitView(probeUnknown, probeUnknownView, expectedTarget).appStart).toBe("unknown");

    const dispatchedUnknown = splitDelivery({
      phase: "unknown",
      failureCode: "dispatch_unknown",
      databaseConnectionVerified: true,
      appStarted: null,
      management: {
        management: "compose",
        projectName: `xirang-${jobId}`,
        services: [{ name: "web", containerId: appId, image: "nginx:1", ports: [], restart: "unless-stopped", mounts: [] }],
      },
    });
    const dispatchedUnknownView = guidedProgressView(jobFixture({ outcome: "needs_attention" }), dispatchedUnknown, null, expectedTarget);
    expect(dispatchedUnknownView.app).toBe("unconfirmed");
    expect(guidedSplitView(dispatchedUnknown, dispatchedUnknownView, expectedTarget).headlineKey).toBe("appUnknown");
    expect(guidedSplitManagementCommands(jobId, dispatchedUnknown.management, "/srv/app", [pgId], false).app).toBeNull();

    const earlyFailure = splitDelivery({
      phase: "failed",
      filesPublished: false,
      failureCode: "launch_failed",
      databaseFilesPublished: false,
      databasePhase: "failed",
      databaseStatus: "failed",
      databaseConnectionVerified: false,
      databaseContainerIds: undefined,
      appStarted: false,
    });
    const earlyFailureView = guidedProgressView(jobFixture({ outcome: "needs_attention" }), earlyFailure, null, expectedTarget);
    const earlyFailureSplit = guidedSplitView(earlyFailure, earlyFailureView, expectedTarget);
    expect(earlyFailureView.summary).toBe("failed");
    expect(earlyFailureSplit.appFiles).toBe("failed");
    expect(earlyFailureSplit.databaseFiles).toBe("failed");
    expect(earlyFailureSplit.database).toBe("failed");
    expect(earlyFailureSplit.connection).toBe("unverified");
    expect(earlyFailureSplit.appStart).toBe("not_started");
    expect(earlyFailureSplit.headlineKey).toBe("databaseFailed");
  });

  it("keeps single-machine behavior untouched when no database target is set", () => {
    const single = deliveryFixture({ databaseStatus: "not_requested" });
    const view = guidedProgressView(jobFixture(), single);
    expect(view.summary).toBe("running");
    expect(guidedNeedsReadOnlyRecheck(single, view)).toBe(false);
    expect(guidedAppReady(single, null)).toBe(true);
  });
});
