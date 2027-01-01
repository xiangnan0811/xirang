import type { BackupRecoveryPoint, BackupRepository } from "@/types/domain";

export interface RecoveryPointAdmission {
  /** True when the repository uses the Rsync provider. */
  rsync: boolean;
  /** True when an `xirang_manifest` point explicitly lacks stored source proof. */
  limited: boolean;
  /** True when a composed point explicitly lacks stored source proof (rejected before scan). */
  composedMissingProof: boolean;
  /** True when an ordinary (non-composed) Rsync point may restore only to its original node. */
  sourceOnly: boolean;
  /** True when an `xirang_manifest` point exceeds configured whole-point recovery limits. */
  overLimit: boolean;
  /** Complete active Catalog generation ID when available, otherwise null. */
  recoveryGenerationId: string | null;
  /**
   * True when the repository and point satisfy provider, availability, catalog coverage, proof,
   * and original-node requirements for managed quick restore (before checking user role or the
   * `recoveryEnabled` setting).
   */
  restoreCapable: boolean;
}

/** Checks repository-level prerequisites for managed Rsync quick restore. */
export function isRepositoryRestoreCapable(
  repository: BackupRepository | null | undefined,
): boolean {
  return Boolean(
    repository &&
      repository.providerKind === "rsync" &&
      repository.status === "online" &&
      repository.accessActive &&
      repository.capabilities.restore,
  );
}

/**
 * Shared quick-restore admission rules used by the Files page and the recovery batch wizard.
 * Keeps ordinary legacy points (source-node only) distinct from composed points missing proof
 * (not eligible for quick restore at all).
 */
export function evaluateRecoveryPointAdmission(
  repository: BackupRepository | null | undefined,
  point: BackupRecoveryPoint | null | undefined,
): RecoveryPointAdmission {
  const rsync = repository?.providerKind === "rsync";
  const catalog = point?.catalog.status === "available" ? point.catalog.value : null;
  const recoveryGenerationId = catalog?.generation?.state === "complete"
    ? catalog.generation.id
    : null;
  const coverageComplete = catalog?.coverage.status === "complete";
  const contentAvailable = catalog?.contentAvailability.available === true;
  const limited = point?.semantics === "xirang_manifest" && point.sourceProofStored === false;
  const composedMissingProof = Boolean(point?.composedSource && point.sourceProofStored === false);
  const sourceOnly = Boolean(
    rsync &&
      point &&
      !point.composedSource &&
      (point.semantics !== "xirang_manifest" || limited),
  );
  const overLimit = point?.semantics === "xirang_manifest" && (
    (point.recoveryMaxItems !== undefined && point.entryCount > point.recoveryMaxItems) ||
    (point.recoveryMaxBytes !== undefined && point.logicalBytes > point.recoveryMaxBytes)
  );
  const restoreCapable = Boolean(
    isRepositoryRestoreCapable(repository) &&
      point &&
      (!sourceOnly || point.producingNodeId > 0) &&
      !composedMissingProof &&
      point.capabilities.restore &&
      point.state === "committed" &&
      point.physicalAvailability === "online" &&
      recoveryGenerationId !== null &&
      coverageComplete &&
      contentAvailable,
  );

  return {
    rsync,
    limited,
    composedMissingProof,
    sourceOnly,
    overLimit,
    recoveryGenerationId,
    restoreCapable,
  };
}
