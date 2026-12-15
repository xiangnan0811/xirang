import {
  isGuidedDestination,
  type GuidedCheckResult,
  type GuidedDelivery,
  type GuidedDeliveryProgress,
  type GuidedManagementInfo,
  type GuidedOperation,
  type GuidedPortBinding,
  type GuidedProgressStage,
} from "@/lib/api/guided-recovery-api";
import type {
  GuidedReadiness,
  RecoveryJob,
  RecoveryPreflight,
  RecoveryPreflightReason,
} from "@/lib/api/backup-recovery-api";
import { formatTime, formatTimeOnly } from "@/lib/date-utils";

/** Opaque plan/job identities a caller may keep in its route to reattach progress. */
export interface GuidedRecoveryRoute {
  planId: string;
  jobId: string | null;
}

export interface GuidedRecoverySource {
  repositoryId: string;
  recoveryPointId: string;
  catalogGenerationId: string;
  /** Undefined restores the whole exact recovery point. */
  entryIds?: readonly string[];
}

const OPAQUE_ID = /^[0-9a-f]{32}$/;
const ENTRY_ID = /^[0-9a-f]{64}$/;

export function isGuidedOpaqueId(value: string): boolean {
  return OPAQUE_ID.test(value);
}

export function validGuidedSource(source: GuidedRecoverySource): boolean {
  const { entryIds } = source;
  return OPAQUE_ID.test(source.repositoryId) && OPAQUE_ID.test(source.recoveryPointId) &&
    OPAQUE_ID.test(source.catalogGenerationId) && (entryIds === undefined || (
      entryIds.length > 0 && entryIds.length <= 10_000 && entryIds.every((id) => ENTRY_ID.test(id)) &&
      new Set(entryIds).size === entryIds.length));
}

/** Stable identity of the exact source selection; any change is a new source. */
export function guidedSourceKey(source: GuidedRecoverySource): string {
  return JSON.stringify([
    source.repositoryId, source.recoveryPointId, source.catalogGenerationId,
    source.entryIds === undefined ? null : [...source.entryIds],
  ]);
}

const pad = (value: number) => String(value).padStart(2, "0");

/** A fresh, root-relative folder name for one restore, e.g. `restored-20261207-1530`. */
export function defaultGuidedDestination(now: Date): string {
  return `restored-${now.getFullYear()}${pad(now.getMonth() + 1)}${pad(now.getDate())}-${pad(now.getHours())}${pad(now.getMinutes())}`;
}

export type GuidedDestinationIssue = "empty" | "reserved" | "invalid";

export function guidedDestinationIssue(value: string): GuidedDestinationIssue | null {
  if (value.length === 0) return "empty";
  if (value.split("/")[0] === "jobs") return "reserved";
  return isGuidedDestination(value) ? null : "invalid";
}

/** Actionable groups for preflight denials; several low-level reasons share one remedy. */
export type GuidedBlockReason = "node" | "source" | "destination" | "space" | "busy" | "conflict" | "security" | "generic";

const REASON_GROUP: Record<RecoveryPreflightReason, GuidedBlockReason> = {
  node_unregistered: "node",
  node_archived: "node",
  node_offline: "node",
  node_unauthorized: "node",
  credential_purpose_invalid: "node",
  tool_unavailable: "node",
  source_unavailable: "source",
  root_not_real: "destination",
  root_noncanonical: "destination",
  device_invalid: "destination",
  mount_invalid: "destination",
  owner_invalid: "destination",
  mode_invalid: "destination",
  symlink_component: "destination",
  xirang_root_overlap: "destination",
  source_root_overlap: "destination",
  insufficient_bytes: "space",
  insufficient_inodes: "space",
  active_writer: "busy",
  target_conflict: "conflict",
  security_blocked: "security",
};

/**
 * Returns null only when the persisted preflight allows this exact isolated, fail-on-conflict plan to
 * start; otherwise the de-duplicated reasons to show. Missing checks are never treated as a pass.
 */
export function guidedPreflightBlock(preflight: RecoveryPreflight): GuidedBlockReason[] | null {
  const groups = [...new Set(preflight.reasons.map((reason) => REASON_GROUP[reason]))];
  if (preflight.security.decision === "block" && !groups.includes("security")) groups.push("security");
  const ready = preflight.persisted && preflight.eligible && preflight.preflightId !== null &&
    preflight.planRevision !== null && preflight.targetMode === "isolated" &&
    preflight.conflictPolicy === "fail_on_conflict" && preflight.security.decision !== "block" &&
    preflight.impact.overwriteCount === 0 && preflight.impact.deleteCount === 0;
  if (ready && groups.length === 0) return null;
  return groups.length > 0 ? groups : ["generic"];
}

export type GuidedStepKey = "prepare" | "receive" | "verify" | "publish" | "start" | "check";
/** `unknown`: the server cannot confirm whether this step took effect; never shown as done or failed. */
export type GuidedStepStatus = "done" | "active" | "partial" | "pending" | "failed" | "unknown";

export type GuidedProgressSummary =
  | "preparing"
  | "receiving"
  | "verifying"
  | "publishing"
  | "published"
  | "starting"
  | "checking"
  | "running"
  /** Files delivered and the app confirmed started, but the restore stopped before readiness was confirmed. */
  | "startedUnconfirmed"
  /** The newest readiness check found the started app not ready. */
  | "notReady"
  | "canceling"
  | "canceled"
  | "failed"
  | "unknown";

/**
 * The app as far as persisted evidence shows. `started`: an exact start receipt, readiness not confirmed;
 * `not_started`: confirmed not started; `unconfirmed`: the restore stopped with no start evidence either way.
 */
export type GuidedAppState = "starting" | "checking" | "ready" | "not_ready" | "started" | "not_started" | "unconfirmed";

export interface GuidedProgressView {
  summary: GuidedProgressSummary;
  steps: Array<{ key: GuidedStepKey; status: GuidedStepStatus }>;
  /** True only when the persisted delivery says the files are in the destination. */
  filesPublished: boolean;
  /** Only when a start was requested and the delivery reached the app or stopped after files were delivered. */
  app: GuidedAppState | null;
  terminal: boolean;
  /** The later readiness that replaced the original readiness outcome; null when the original result stands. */
  readiness: GuidedReadiness | null;
}

const STAGE_STEP: Record<GuidedProgressStage, number> = {
  preparing: 0, uploading: 1, verifying: 2, publishing: 3, starting: 4, checking: 5,
};

const JOB_FAILED: Partial<Record<RecoveryJob["outcome"], true>> = { failed: true, needs_attention: true };
const JOB_FILES_DONE: Partial<Record<RecoveryJob["outcome"], true>> = { succeeded: true, degraded: true };

/** Index of the first step whose persisted evidence is not yet complete. */
function filesProgressIndex(job: RecoveryJob | null, delivery: GuidedDelivery | null): number {
  if (delivery?.filesPublished) return 4;
  if (delivery?.phase === "publishing" || (job !== null && JOB_FILES_DONE[job.outcome])) return 3;
  if (job === null || job.outcome === "queued") return 0;
  if (job.outcome === "verifying") return 2;
  return 1;
}

/** Failures the server records only after the app started: its readiness check timed out or failed. */
const READINESS_FAILURES: Partial<Record<string, true>> = { readiness_timeout: true, readiness_failed: true };

/**
 * The start has server evidence: an exact start receipt, or a readiness failure the server records only for a
 * started app. Nothing else (a stage observation, a phase reached earlier) counts.
 */
export function guidedAppStartConfirmed(delivery: GuidedDelivery): boolean {
  return delivery.filesPublished && delivery.startRequested && (delivery.appStarted === true ||
    (delivery.appStarted === null && delivery.failureCode !== null && READINESS_FAILURES[delivery.failureCode] === true));
}

/**
 * Where a stopped restore halted. Files steps use the persisted job and delivery, refined forward by the
 * recorded stopping stage. An app step counts as done only with an exact start receipt: without one the
 * start step is left unconfirmed rather than marked failed.
 */
function haltedStep(
  delivery: GuidedDelivery | null, current: number, keys: readonly GuidedStepKey[],
): { index: number; confirmed: boolean } | null {
  if (current >= keys.length) return null;
  if (delivery?.filesPublished && delivery.startRequested) {
    if (guidedAppStartConfirmed(delivery)) return { index: 5, confirmed: true };
    return { index: 4, confirmed: delivery.appStarted === false };
  }
  const stopped = delivery?.stoppedStage ?? null;
  const observed = stopped === null ? current : STAGE_STEP[stopped];
  // A recorded stage before the files are delivered can only move the stop later than the job shows.
  const index = observed > current && observed < 4 ? observed : current;
  return { index, confirmed: true };
}

/**
 * Whether this page may itself trust a recheck answer as the restore's current state: files delivered, every
 * service's start confirmed, no unknown dispatch, and the original result either succeeded or stopped only
 * while readiness was being checked.
 */
export function guidedReadinessEligible(delivery: GuidedDelivery): boolean {
  if (!delivery.recheckAvailable || !delivery.filesPublished || !delivery.startRequested || delivery.appStarted !== true) {
    return false;
  }
  if (delivery.phase === "succeeded") return true;
  if (delivery.phase !== "failed") return false;
  const code = delivery.failureCode;
  if (code === null) return false;
  if (READINESS_FAILURES[code] === true) return delivery.stoppedStage === null || delivery.stoppedStage === "checking";
  return (code === "execution_timeout" || code === "unavailable") && delivery.stoppedStage === "checking";
}

/**
 * The newest current readiness: the server's projection on the job or delivery, or this page's own confirmed
 * recheck answer when the page can see the restore qualifies. A later result always replaces an earlier one.
 */
export function guidedCurrentReadiness(
  job: RecoveryJob | null, delivery: GuidedDelivery | null, local: GuidedCheckResult | null,
): GuidedReadiness | null {
  const candidates = [
    job?.guidedReadiness ?? null,
    delivery?.guidedReadiness ?? null,
    delivery !== null && local !== null && guidedReadinessEligible(delivery) ? local : null,
  ];
  let latest: GuidedReadiness | null = null;
  for (const candidate of candidates) {
    if (candidate !== null && (latest === null || candidate.checkedAt > latest.checkedAt)) latest = candidate;
  }
  return latest;
}

/**
 * Derives the display from the persisted job and delivery: a step is done only after the server recorded the
 * evidence for it, and the app steps exist only when a start was requested. A current readiness of a finished,
 * started app replaces the readiness outcome shown; the original result remains the execution record.
 */
export function guidedProgressView(
  job: RecoveryJob | null,
  delivery: GuidedDelivery | null,
  readiness: GuidedReadiness | null = guidedCurrentReadiness(job, delivery, null),
): GuidedProgressView {
  const startRequested = delivery?.startRequested === true;
  const keys: GuidedStepKey[] = ["prepare", "receive", "verify", "publish"];
  if (startRequested) keys.push("start", "check");

  let current = filesProgressIndex(job, delivery);
  if (delivery?.phase === "starting") current = 4;
  if (delivery?.phase === "checking") current = 5;
  if (delivery?.phase === "succeeded") current = keys.length;
  if (delivery?.phase === "published" && !startRequested) current = keys.length;

  let summary: GuidedProgressSummary;
  /** The one step that stopped short: failed, or unconfirmed when the outcome is unknown. */
  let haltedAt: number | null = null;
  /** Whether the halted step's failure is confirmed; otherwise it shows as unknown. */
  let haltConfirmed = true;
  let terminal = false;
  const settled = delivery !== null && (delivery.phase === "failed" || delivery.phase === "unknown");
  if (delivery !== null && settled) {
    const halt = haltedStep(delivery, current, keys);
    haltedAt = halt?.index ?? null;
    haltConfirmed = delivery.phase === "failed" && halt?.confirmed !== false;
    summary = delivery.phase === "failed" ? "failed" : "unknown";
    // A confirmed start is real progress: the stop happened while readiness was being confirmed.
    if (guidedAppStartConfirmed(delivery)) summary = "startedUnconfirmed";
    terminal = true;
  } else if (job !== null && JOB_FAILED[job.outcome] && !delivery?.filesPublished) {
    summary = "failed";
    haltedAt = haltedStep(delivery, current, keys)?.index ?? current;
    terminal = true;
  } else if (job?.outcome === "canceled" && !delivery?.filesPublished) {
    summary = "canceled";
    terminal = true;
  } else if (job?.outcome === "cancel_requested" && !delivery?.filesPublished) {
    summary = "canceling";
  } else if (delivery?.phase === "succeeded") {
    summary = startRequested ? "running" : "published";
    terminal = true;
  } else if (delivery?.phase === "published") {
    // Delivered, but not settled: only the server's succeeded or failed result ends the restore.
    summary = "published";
  } else if (delivery?.phase === "starting" || delivery?.phase === "checking") {
    summary = delivery.phase;
  } else {
    summary = (["preparing", "receiving", "verifying", "publishing"] as const)[Math.min(current, 3)]!;
    // Per-item verification runs between uploads; the stage names what happens now without confirming the batch.
    if (summary === "receiving" && delivery?.progress?.stage === "verifying") summary = "verifying";
  }

  const rechecked = readiness !== null && delivery !== null && startRequested && delivery.filesPublished &&
    (delivery.phase === "succeeded" || delivery.phase === "failed")
    ? readiness.status
    : null;
  // Only a start receipt marks the start done; a check result never infers it.
  const startConfirmed = delivery !== null && guidedAppStartConfirmed(delivery);
  if (rechecked === "ready") {
    summary = "running";
    haltedAt = null;
    current = keys.length;
    terminal = true;
  } else if (rechecked !== null) {
    summary = rechecked === "not_ready" ? "notReady" : "startedUnconfirmed";
    haltedAt = startConfirmed ? 5 : 4;
    haltConfirmed = startConfirmed && rechecked === "not_ready";
    current = haltedAt;
    terminal = true;
  }

  const halted = haltedAt === null ? null : Math.min(haltedAt, keys.length - 1);
  const steps = keys.map((key, index) => {
    let status: GuidedStepStatus;
    if (halted !== null && index === halted) status = haltConfirmed ? "failed" : "unknown";
    else if (index < (halted ?? current)) status = "done";
    // A single file can be under verification while later files are still outstanding.
    else if (summary === "verifying" && key === "receive") status = "partial";
    else if (summary === "verifying" && key === "verify") status = "active";
    else if (index === current && !terminal) status = "active";
    else status = "pending";
    return { key, status };
  });

  let app: GuidedAppState | null = null;
  if (rechecked === "ready") {
    app = "ready";
  } else if (rechecked !== null) {
    app = !startConfirmed ? "unconfirmed" : rechecked === "not_ready" ? "not_ready" : "started";
  } else if (startRequested && delivery !== null) {
    if (delivery.phase === "starting") app = "starting";
    else if (delivery.phase === "checking") app = "checking";
    else if (delivery.phase === "succeeded") app = "ready";
    else if (settled && delivery.filesPublished) {
      app = guidedAppStartConfirmed(delivery)
        ? "started"
        : delivery.appStarted === false ? "not_started" : "unconfirmed";
    }
  }

  return {
    summary, steps, filesPublished: delivery?.filesPublished === true, app, terminal,
    readiness: rechecked !== null ? readiness : null,
  };
}

/** Whether to offer a readiness recheck: only a finished restore the server says accepts one now. */
export function guidedRecheckable(delivery: GuidedDelivery, view: GuidedProgressView): boolean {
  return view.terminal && delivery.recheckAvailable;
}

const JOB_CANCELABLE: Partial<Record<RecoveryJob["outcome"], true>> = { queued: true, running: true, verifying: true };

/**
 * Whether to offer Cancel: only before publication is dispatched. Once `publishing` the target helper may
 * already be placing the folder, so a cancel could not stop it. The server still decides the outcome.
 */
export function guidedCancelable(job: RecoveryJob, delivery: GuidedDelivery, view: GuidedProgressView): boolean {
  return !view.terminal && !delivery.filesPublished && JOB_CANCELABLE[job.outcome] === true &&
    delivery.phase === "awaiting_files";
}

export type GuidedItemStage = "preparing" | "uploading" | "verifying";

export interface GuidedFilesProgress {
  completedItems: number;
  totalItems: number;
  /** Confirmed bytes, plus the current item's upload while it is in flight; never above the estimate. */
  bytes: number;
  estimatedBytes: number;
  /** The item being worked on now; only from an observation consistent with the confirmed count. */
  item: { stage: GuidedItemStage; index: number; size: number | null; transferred: number | null } | null;
}

const JOB_ACTIVE: Partial<Record<RecoveryJob["outcome"], true>> = { running: true, verifying: true };
const ITEM_STAGES: Partial<Record<GuidedProgressStage, GuidedItemStage>> = {
  preparing: "preparing", uploading: "uploading", verifying: "verifying",
};

/**
 * The single source for the files bar, its text and its accessible value. The current item's upload counts
 * only while the job runs, before delivery, and when it is exactly the item after the confirmed ones, so a
 * read on either side of the item being committed never counts it twice.
 */
export function guidedFilesProgress(job: RecoveryJob, delivery: GuidedDelivery): GuidedFilesProgress {
  const { completedItems, totalItems, bytesWritten } = job.progress;
  const confirmed = {
    completedItems, totalItems, bytes: Math.min(bytesWritten, job.estimatedBytes), estimatedBytes: job.estimatedBytes,
    item: null,
  };
  const progress = delivery.progress;
  const stage = progress === null ? undefined : ITEM_STAGES[progress.stage];
  if (!JOB_ACTIVE[job.outcome] || delivery.filesPublished || delivery.phase !== "awaiting_files" ||
    progress === null || stage === undefined || progress.itemIndex !== completedItems + 1) {
    return confirmed;
  }
  const { itemBytes: size, transferredBytes: transferred } = progress;
  const inFlight = stage !== "preparing" && size !== null && transferred !== null && transferred <= size;
  return {
    ...confirmed,
    bytes: inFlight ? Math.min(job.estimatedBytes, bytesWritten + transferred) : confirmed.bytes,
    item: {
      stage, index: progress.itemIndex, size,
      // Upload bytes describe the current item only while it uploads.
      transferred: stage === "uploading" ? transferred : null,
    },
  };
}

const OPERATION_STAGE: Record<GuidedOperation, GuidedProgressStage> = {
  inspect: "preparing", prepare: "preparing", publish: "publishing", describe: "starting", resolve_image: "starting",
  create_network: "starting", create_container: "starting", connect: "starting", start: "starting",
  compose_up: "starting", check: "checking",
};

/** The reported operation only when it belongs to the reported stage; a value left from an earlier stage is dropped. */
export function guidedStageOperation(progress: GuidedDeliveryProgress): GuidedOperation | null {
  const { operation } = progress;
  return operation !== null && OPERATION_STAGE[operation] === progress.stage ? operation : null;
}

/**
 * Without a newer observation for this long the page says so. Progress only changes on observed events or
 * bytes, so this is not evidence of a connection problem: one large item on a slow link looks the same.
 */
export const GUIDED_QUIET_AFTER_MS = 90_000;

/**
 * Best estimate of the server's current time: never earlier than the newest server instant already seen,
 * advanced by the browser clock since that read. A browser clock running behind cannot show a negative age;
 * one running ahead can only overstate elapsed time and understate what is left.
 */
export function guidedServerNow(clientNow: number, observedAt: number | null, serverInstant: number | null): number {
  if (observedAt === null || serverInstant === null) return clientNow;
  return Math.max(clientNow, serverInstant + Math.max(0, clientNow - observedAt));
}

/**
 * `running`: accepted until now; `total`: accepted until the recorded finish; `observed`: finished, but only
 * the last observation is known, so the duration is a lower bound and never presented as the total.
 */
export type GuidedElapsedKind = "running" | "total" | "observed";

export interface GuidedTiming {
  /** When the server accepted the job; the execution limit counts from here, queue time included. */
  acceptedAt: number;
  elapsedMs: number | null;
  elapsedKind: GuidedElapsedKind;
  remainingMs: number | null;
  /** The recorded limit has passed but the server has not settled the job yet; never shown as a timeout. */
  deadlinePassed: boolean;
  /** How long after the limit the server settled the job, when both instants are recorded. */
  overrunMs: number | null;
  /** Set only while the job runs and no data progress was observed for `GUIDED_QUIET_AFTER_MS`. */
  quietSince: number | null;
  /** While quiet: a heartbeat newer than that window shows the worker is still alive. */
  heartbeatFresh: boolean;
}

export interface GuidedTimingInput {
  /** Job acceptance: the progress `started_at`, else the job's creation time. */
  acceptedAt: number;
  progress: GuidedDeliveryProgress | null;
  finishedAt: number | null;
  now: number;
  terminal: boolean;
}

export function guidedTiming({ acceptedAt, progress, finishedAt, now, terminal }: GuidedTimingInput): GuidedTiming {
  const deadlineAt = progress?.deadlineAt ?? null;
  let elapsedKind: GuidedElapsedKind = "running";
  let end: number | null = now;
  if (terminal) {
    elapsedKind = finishedAt !== null ? "total" : "observed";
    end = finishedAt ?? progress?.updatedAt ?? null;
  }
  const quietSince = !terminal && progress !== null && now - progress.updatedAt >= GUIDED_QUIET_AFTER_MS
    ? progress.updatedAt
    : null;
  const heartbeatAt = progress?.heartbeatAt ?? null;
  return {
    acceptedAt,
    elapsedMs: end === null ? null : Math.max(0, end - acceptedAt),
    elapsedKind,
    remainingMs: deadlineAt === null || terminal ? null : Math.max(0, deadlineAt - now),
    deadlinePassed: !terminal && deadlineAt !== null && now >= deadlineAt,
    overrunMs: terminal && finishedAt !== null && deadlineAt !== null && finishedAt > deadlineAt
      ? finishedAt - deadlineAt
      : null,
    quietSince,
    heartbeatFresh: quietSince !== null && heartbeatAt !== null && now - heartbeatAt < GUIDED_QUIET_AFTER_MS,
  };
}

/** When the stage now in progress (or last stopped in) was entered, from the recorded stage events. */
export function guidedStageSince(progress: GuidedDeliveryProgress, stage: GuidedProgressStage): number | null {
  for (let index = progress.events.length - 1; index >= 0; index -= 1) {
    const event = progress.events[index]!;
    if (event.stage === stage) return event.at;
  }
  return null;
}

/**
 * Whether the app is confirmed ready now, from the trusted current state only: the applied current readiness,
 * else a delivery that succeeded. A bare recorded check or an answer the page cannot trust never counts.
 */
export function guidedAppReady(delivery: GuidedDelivery, readiness: GuidedReadiness | null): boolean {
  return readiness !== null ? readiness.status === "ready" : delivery.phase === "succeeded" && delivery.startRequested;
}

/** Images whose published container port is known to serve the app over plain HTTP at `/`. */
const KNOWN_HTTP_APPS: ReadonlyArray<{ image: RegExp; containerPort: number }> = [
  { image: /^(?:(?:docker\.io|registry-1\.docker\.io)\/)?louislam\/uptime-kuma(?:[:@]|$)/, containerPort: 3001 },
];

const IPV4 = /^(25[0-5]|2[0-4]\d|1\d\d|[1-9]?\d)\.(25[0-5]|2[0-4]\d|1\d\d|[1-9]?\d)\.(25[0-5]|2[0-4]\d|1\d\d|[1-9]?\d)\.(25[0-5]|2[0-4]\d|1\d\d|[1-9]?\d)$/;
/** A multi-label DNS name whose last label starts with a letter, so it can never be read as a number. */
const DNS_NAME = /^(?=.{1,253}$)(?:[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z](?:[a-z0-9-]{0,61}[a-z0-9])?$/i;

type HostClass = "usable" | "wildcard" | "loopback" | "invalid";

/** Classifies an address for an access link: never loopback, wildcard, link-local, multicast or broadcast. */
function classifyHost(value: string): HostClass {
  const v4 = IPV4.exec(value);
  if (v4 !== null) {
    const [a, b] = [Number(v4[1]), Number(v4[2])];
    if (value === "0.0.0.0") return "wildcard";
    if (a === 127) return "loopback";
    return a === 0 || (a === 169 && b === 254) || a >= 224 ? "invalid" : "usable";
  }
  if (value.includes(":")) {
    if (!/^[0-9a-f:]{2,39}$/i.test(value)) return "invalid";
    let hostname: string;
    try {
      hostname = new URL(`http://[${value}]/`).hostname;
    } catch {
      return "invalid";
    }
    if (hostname === "[::]") return "wildcard";
    if (hostname === "[::1]") return "loopback";
    return /^\[(?:fe[89ab]|ff)/i.test(hostname) ? "invalid" : "usable";
  }
  if (!DNS_NAME.test(value)) return "invalid";
  return /(?:^|\.)localhost$/i.test(value) ? "loopback" : "usable";
}

/**
 * How to reach one published port. `link`: a plain-HTTP URL built only for a known web app that is confirmed
 * ready, on a validated non-loopback address (a specific bind IP, else the node's registered address).
 * `local`: bound to the node itself. `pending`: known app, not confirmed ready. `no_address`: no trustworthy
 * address. Null: not a known web port, so no access is suggested.
 */
export type GuidedAppAccess =
  | { kind: "link"; url: string }
  | { kind: "local" | "pending" | "no_address"; port: number };

export function guidedAppAccess(
  image: string | null, port: GuidedPortBinding, nodeHost: string | null, ready: boolean,
): GuidedAppAccess | null {
  if (image === null || !KNOWN_HTTP_APPS.some((app) => app.containerPort === port.containerPort && app.image.test(image))) {
    return null;
  }
  const bind = port.hostIp === null ? "wildcard" : classifyHost(port.hostIp);
  if (bind === "loopback") return { kind: "local", port: port.hostPort };
  if (!ready) return { kind: "pending", port: port.hostPort };
  const host = bind === "usable" ? port.hostIp : nodeHost !== null && classifyHost(nodeHost) === "usable" ? nodeHost : null;
  if (bind === "invalid" || host === null) return { kind: "no_address", port: port.hostPort };
  const url = new URL(`http://${host.includes(":") ? `[${host}]` : host}:${port.hostPort}/`);
  return url.protocol === "http:" && url.port === String(port.hostPort) ? { kind: "link", url: url.href } : { kind: "no_address", port: port.hostPort };
}

/**
 * Local wall-clock text for a server instant: time only on the reference day, the full date otherwise, so a
 * restore that crossed midnight or is read days later is never ambiguous.
 */
export function formatGuidedInstant(epoch: number, reference: number): string {
  const iso = new Date(epoch).toISOString();
  return new Date(epoch).toDateString() === new Date(reference).toDateString() ? formatTimeOnly(iso) : formatTime(iso);
}

export type GuidedCommandKey = "ps" | "logs" | "stop" | "start";

/** POSIX single-quoted shell word; the path is already free of control characters. */
function shellQuote(value: string): string {
  return `'${value.replaceAll("'", `'\\''`)}'`;
}

/**
 * Commands that only inspect, stop or start the recorded containers; nothing recreates them. The job ID,
 * Compose project name and container IDs are validated tokens and a path is shell-quoted, so each command is
 * safe to paste. `absoluteFolder` names the delivered folder when known; otherwise the commands run inside it.
 */
export function guidedManagementCommands(
  jobId: string, info: GuidedManagementInfo, absoluteFolder: string | null,
): Array<{ key: GuidedCommandKey; command: string }> | null {
  if (info.management === "compose") {
    // The start runs Compose from a manifest Xirang generated in the delivered folder, never the original file,
    // and no env file, so a kept `.env` cannot change what these commands address.
    const manifest = `.xirang-compose-${jobId}.json`;
    const file = absoluteFolder !== null ? shellQuote(`${absoluteFolder}/${manifest}`) : manifest;
    const base = `docker compose --env-file /dev/null -p ${info.projectName ?? `xirang-${jobId}`} -f ${file}`;
    return [
      { key: "ps", command: `${base} ps` },
      { key: "logs", command: `${base} logs --tail 200` },
      { key: "stop", command: `${base} stop` },
      { key: "start", command: `${base} start` },
    ];
  }
  if (info.management === "engine" && info.services.length > 0) {
    const ids = info.services.map((service) => service.containerId).join(" ");
    return [
      { key: "ps", command: `docker ps -a ${info.services.map((service) => `--filter id=${service.containerId}`).join(" ")}` },
      { key: "stop", command: `docker stop ${ids}` },
      { key: "start", command: `docker start ${ids}` },
    ];
  }
  return null;
}

/** Whole hours, minutes and seconds of a nonnegative duration, for localized display. */
export function guidedDurationParts(ms: number): { hours: number; minutes: number; seconds: number } {
  const total = Math.floor(Math.max(0, ms) / 1_000);
  return { hours: Math.floor(total / 3_600), minutes: Math.floor((total % 3_600) / 60), seconds: total % 60 };
}

/** Delivery failure codes the server documents; anything else uses a generic message. */
export const GUIDED_FAILURE_CODES = [
  "conflict", "insufficient_space", "source_drift", "unavailable", "invalid_request", "launch_failed",
  "dispatch_unknown", "execution_timeout", "readiness_timeout", "readiness_failed",
] as const;

export function guidedFailureKey(code: string | null): string {
  return code !== null && (GUIDED_FAILURE_CODES as readonly string[]).includes(code)
    ? `backupAssets.guided.progress.failure.${code}`
    : "backupAssets.guided.progress.failure.generic";
}
