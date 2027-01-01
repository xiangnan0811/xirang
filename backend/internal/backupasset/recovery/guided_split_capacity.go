package recovery

import "xirang/backend/internal/model"

type splitCapacity struct {
	bound           bool
	creditedCurrent bool
	bytes, inodes   int64
}

// The caller has validated the locked operation history. An X file can be
// credited immediately after verification, before its own checkpoint exists.
// Y-only and source-only rows never consume X capacity. The payload root has
// its own workspace receipt and is not another recoverable entry.
func remainingSplitCapacity(s *splitTarget, rows []executeOperationRow, items []model.BackupAssetRecoveryJobItem, intent recoveryAuthorityTargetIntent) (splitCapacity, error) {
	var zero splitCapacity
	if len(rows) == 0 || len(rows) != len(items) || len(s.TransferItems) != len(rows) {
		return zero, ErrRecoveryWorkerFenceLost
	}
	left := splitCapacity{bound: true}
	var total int64
	for i, row := range rows {
		op, item := row.operation, items[i]
		if op.Source.AssetRef == nil || op.Kind != RecoveryOperationCreate {
			return zero, ErrRecoveryWorkerFenceLost
		}
		allocation, ok := s.TransferItems[op.Source.AssetRef.EntryID]
		if !ok || allocation.Bytes < 0 || allocation.Bytes != op.ExpectedPostBytes {
			return zero, ErrRecoveryWorkerFenceLost
		}
		switch allocation.Placement {
		case "database", splitSourceOnly:
			continue
		case "application", "both":
		default:
			return zero, ErrRecoveryWorkerFenceLost
		}
		if allocation.Bytes > recoveryAPIMaxSafeInteger-total {
			return zero, ErrRecoveryWorkerFenceLost
		}
		total += allocation.Bytes
		if item.Outcome == "succeeded" {
			if item.BytesWritten != allocation.Bytes || item.VerifiedSize != allocation.Bytes || item.VerifiedDigest != op.ExpectedPostIdentityDigest {
				return zero, ErrRecoveryWorkerFenceLost
			}
			continue
		}
		if intent.splitPostVerified && intent.phase == recoveryAuthorityTargetCheckpointed && item.ID != "" && item.ID == intent.itemID {
			left.creditedCurrent = true
			continue
		}
		left.bytes += allocation.Bytes
		left.inodes++
	}
	if uint64(total) != s.X.Bytes || uint64(left.inodes) > s.X.Inodes {
		return zero, ErrRecoveryWorkerFenceLost
	}
	return left, nil
}
