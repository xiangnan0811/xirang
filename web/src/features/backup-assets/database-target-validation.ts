import type { RecoveryDatabaseTarget } from "@/lib/api/backup-recovery-api";
import { isGuidedAbsoluteDestination } from "@/lib/api/guided-destination";
import type { RecoveryTargetNode } from "./use-recovery-target-options";

export function databaseTargetValid(
  value: RecoveryDatabaseTarget | undefined,
  applicationNodeId: number | null,
  nodes?: readonly RecoveryTargetNode[],
): boolean {
  if (value === undefined) return true;
  return applicationNodeId !== null && value.targetNodeId !== applicationNodeId &&
    Number.isSafeInteger(value.targetNodeId) && value.targetNodeId > 0 &&
    (!nodes || nodes.some((node) => node.id === value.targetNodeId)) &&
    isGuidedAbsoluteDestination(value.absoluteDestination);
}
