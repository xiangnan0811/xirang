package recovery

import (
	"context"

	"gorm.io/gorm"

	"xirang/backend/internal/backupasset/provider"
	"xirang/backend/internal/model"
)

const splitSourceOnly = "source_only"

// This index lives inside the encrypted, plan-bound split target. Public jobs
// never need to reopen the repository or disclose a path to explain a count.
type splitTransferItem struct {
	Placement string
	Bytes     int64
	FileKey   string `json:",omitempty"`
}

func splitTransferItems(entries []provider.RsyncComposedEntry, allocation SplitAllocation) map[string]splitTransferItem {
	paths := make(map[string]splitTransferItem, len(entries))
	for _, item := range allocation.Application {
		paths[item.Path] = splitTransferItem{Placement: "application"}
	}
	for _, item := range allocation.Database {
		placement := "database"
		if paths[item.Path].Placement != "" {
			placement = "both"
		}
		transfer := splitTransferItem{Placement: placement}
		if item.Type == "regular" {
			transfer.FileKey = framedDigest("xirang/split/file/v1", allocation.Digest, item.Path)
		}
		paths[item.Path] = transfer
	}
	index := make(map[string]splitTransferItem, len(entries))
	for _, entry := range entries {
		transfer := paths[entry.RelativePath]
		if transfer.Placement == "" {
			transfer.Placement = splitSourceOnly
		}
		transfer.Bytes = entry.Size
		index[entry.AssetRef.EntryID] = transfer
	}
	return index
}

func projectSplitTransfers(tx *gorm.DB, job recoveryAPIJobRow, rows []recoveryAPIJobItemRow, progress *RecoveryJobProgressView) error {
	if job.PlanEndpoint != GuidedPlanEndpoint || TargetMode(job.TargetMode) != TargetModeIsolated {
		return ErrRecoveryAPIUnavailable
	}
	s, err := readSplitTarget(tx.Statement.Context, tx, job.PlanID, job.DatabaseTargetNodeID)
	if err != nil || s.X.NodeID != job.TargetNodeID || len(s.TransferItems) != len(rows) || len(rows) == 0 {
		return ErrRecoveryAPIUnavailable
	}
	var delivery model.BackupAssetRecoveryDelivery
	if err := tx.Select("intent_digest", "encrypted_execution_receipts").Where("job_id = ? AND requester_id = ?", job.ID, job.PlanRequesterID).Take(&delivery).Error; err != nil {
		return ErrRecoveryAPIUnavailable
	}
	r, err := readGuidedReceipts(delivery)
	if err != nil || r.Split == nil || r.Split.NodeID != s.Y.NodeID || r.Split.TargetDigest != s.digest() {
		return ErrRecoveryAPIUnavailable
	}
	var x, y, confirmed int64
	// The target was decoded for this read. Consume each entry exactly once.
	for i := range rows {
		row := &rows[i]
		item, ok := s.TransferItems[row.EntryID]
		if !ok || row.OperationKind != string(RecoveryOperationCreate) || item.Bytes != row.EstimatedBytes || item.Bytes < 0 || item.Bytes > recoveryAPIMaxSafeInteger-x-y {
			return ErrRecoveryAPIUnavailable
		}
		delete(s.TransferItems, row.EntryID)
		row.placement = item.Placement
		switch item.Placement {
		case splitSourceOnly:
			continue
		case "application", "both":
			x += item.Bytes
			if row.Outcome == string(RecoveryJobItemSucceeded) {
				confirmed += item.Bytes
			}
		case "database":
		default:
			return ErrRecoveryAPIUnavailable
		}
		if item.Placement == "database" || item.Placement == "both" {
			if item.Bytes > recoveryAPIMaxSafeInteger-x-y || item.Bytes > 0 && !validDigest(item.FileKey) {
				return ErrRecoveryAPIUnavailable
			}
			y += item.Bytes
			// Y checkpoints precede the ordinary per-entry ledger. Publication
			// replaces those checkpoints, never adds another copy of the bytes.
			if r.Split.Publication != nil || r.Split.Files[item.FileKey] {
				confirmed += item.Bytes
			} else if item.Bytes > 0 && row.Outcome == string(RecoveryJobItemSucceeded) {
				return ErrRecoveryAPIUnavailable
			}
		}
	}
	if uint64(x) != s.X.Bytes || uint64(y) != s.Y.Bytes {
		return ErrRecoveryAPIUnavailable
	}
	total := x + y
	progress.TransferTotalBytes, progress.TransferConfirmedBytes = &total, &confirmed
	return nil
}

// SplitHistoryTotals uses the same owner-scoped evidence as job detail.
func SplitHistoryTotals(ctx context.Context, db *gorm.DB, owner uint, jobID string) (int64, int64, error) {
	var p RecoveryJobProgressView
	err := db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		job, err := loadOwnedRecoveryAPIJob(tx, owner, jobID)
		if err != nil {
			return err
		}
		if job.DatabaseTargetNodeID == 0 {
			return ErrRecoveryAPIUnavailable
		}
		_, p, err = loadValidatedRecoveryAPIJobProduct(tx, job)
		return err
	})
	if err != nil {
		return 0, 0, err
	}
	return *p.TransferTotalBytes, *p.TransferConfirmedBytes, nil
}
