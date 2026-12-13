package recovery

import "xirang/backend/internal/model"

// ValidGuidedHistoryResultSet preserves the job API's result-set validation
// for a batched owner-scoped history projection.
func ValidGuidedHistoryResultSet(set model.BackupAssetRecoveryResultSet, state JobState) bool {
	row := recoveryAPIResultSetRow{
		ID: set.ID, State: set.State, PlaintextDeadline: set.PlaintextDeadline, HardDeadline: set.HardDeadline,
		CleanupPhase: set.CleanupPhase, CleanupOwner: set.CleanupOwner, CleanupLeaseExpiresAt: set.CleanupLeaseExpiresAt,
		CleanupFence: set.CleanupFence, NodeLeaseID: set.NodeLeaseID, NodeFence: set.NodeFence,
		CleanupAttempt: set.CleanupAttempt, CreatedAt: set.CreatedAt, UpdatedAt: set.UpdatedAt,
	}
	return row.valid() && (state == JobStateSucceeded || state == JobStateDegraded)
}
