import { isGuidedDestination, type GuidedDelivery } from "@/lib/api/guided-recovery-api";
import type { RecoveryJob, RecoveryPreflight, RecoveryPreflightReason } from "@/lib/api/backup-recovery-api";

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
export type GuidedStepStatus = "done" | "active" | "pending" | "failed" | "unknown";

export type GuidedProgressSummary =
  | "preparing"
  | "receiving"
  | "verifying"
  | "publishing"
  | "published"
  | "starting"
  | "checking"
  | "running"
  | "canceling"
  | "canceled"
  | "failed"
  | "unknown";

export interface GuidedProgressView {
  summary: GuidedProgressSummary;
  steps: Array<{ key: GuidedStepKey; status: GuidedStepStatus }>;
  /** True only when the persisted delivery says the files are in the destination. */
  filesPublished: boolean;
  /** Only when the persisted delivery reached a readiness phase. */
  appReadiness: "checking" | "ready" | null;
  terminal: boolean;
}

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

/**
 * Derives the display purely from the persisted job and delivery: a step is done only after the server
 * recorded the evidence for it, and the app steps exist only when a start was requested.
 */
export function guidedProgressView(job: RecoveryJob | null, delivery: GuidedDelivery | null): GuidedProgressView {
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
  let terminal = false;
  if (delivery?.phase === "failed") {
    summary = "failed";
    haltedAt = delivery.failureCode === "launch_failed" && startRequested && delivery.filesPublished ? 4 : current;
    terminal = true;
  } else if (delivery?.phase === "unknown") {
    summary = "unknown";
    // Steps before `current` keep their durable evidence; past the last step nothing is left unconfirmed.
    haltedAt = current < keys.length ? current : null;
    terminal = true;
  } else if (job !== null && JOB_FAILED[job.outcome] && !delivery?.filesPublished) {
    summary = "failed";
    haltedAt = current;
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
    summary = "published";
    terminal = !startRequested;
  } else if (delivery?.phase === "starting" || delivery?.phase === "checking") {
    summary = delivery.phase;
  } else {
    summary = (["preparing", "receiving", "verifying", "publishing"] as const)[Math.min(current, 3)]!;
  }

  const steps = keys.map((key, index) => {
    let status: GuidedStepStatus;
    if (haltedAt !== null && index === Math.min(haltedAt, keys.length - 1)) {
      status = summary === "unknown" ? "unknown" : "failed";
    } else if (index < current) status = "done";
    else if (index === current && !terminal) status = "active";
    else status = "pending";
    return { key, status };
  });

  let appReadiness: GuidedProgressView["appReadiness"] = null;
  if (startRequested && delivery?.phase === "checking") appReadiness = "checking";
  if (startRequested && delivery?.phase === "succeeded") appReadiness = "ready";

  return { summary, steps, filesPublished: delivery?.filesPublished === true, appReadiness, terminal };
}

/** Delivery failure codes the server documents; anything else uses a generic message. */
export const GUIDED_FAILURE_CODES = [
  "conflict", "insufficient_space", "source_drift", "unavailable", "invalid_request", "launch_failed",
  "dispatch_unknown",
] as const;

export function guidedFailureKey(code: string | null): string {
  return code !== null && (GUIDED_FAILURE_CODES as readonly string[]).includes(code)
    ? `backupAssets.guided.progress.failure.${code}`
    : "backupAssets.guided.progress.failure.generic";
}
