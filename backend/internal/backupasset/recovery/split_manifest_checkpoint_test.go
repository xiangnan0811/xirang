package recovery

import (
	"context"
	"testing"

	"gorm.io/gorm"
	"xirang/backend/internal/backupasset/provider"
	"xirang/backend/internal/backupsource"
	"xirang/backend/internal/model"
)

type splitLedgerSource struct {
	recoveryExecutionSourceFake
	entries []provider.RsyncComposedEntry
}

func (s *splitLedgerSource) MaterializeComposedEntries(_ context.Context, _ []provider.RestoreEntry) ([]provider.RsyncComposedEntry, error) {
	return s.entries, nil
}

// Run the real preloaded handoffs and checkpoint transactions against the Y
// observations from the OpenSSH transfer. Include the next X operation after
// a retained entry so that reading a broken checkpoint also fails this test.
func testEntireSplitLedger(t *testing.T, c *WorkerCoordinator, claim RecoveryWorkerClaim, base TargetWritePermit, snap ordinarySourceDeclarationSnapshot, entries []provider.RsyncComposedEntry, transfers *splitTransfers) {
	t.Helper()
	ctx := t.Context()
	src := &splitLedgerSource{entries: entries}
	m, err := c.materializeOrdinarySourceDeclarations(ctx, src, claim, snap)
	if err != nil {
		t.Fatal(err)
	}
	work := make([]ordinaryOperationExecution, len(snap.pendingJobItemIDs))
	if len(work) != len(entries) {
		t.Fatal("missing pending entries")
	}
	for i, id := range snap.pendingJobItemIDs {
		work[i].handoff, err = c.loadOrdinaryOperationHandoff(ctx, claim, id)
		if err != nil {
			t.Fatalf("handoff %d: %v", i, err)
		}
	}
	if err := attachOrdinarySourceMaterialization(work, m); err != nil {
		t.Fatal(err)
	}
	revision := snap.targetChainRevision
	var inventory, dbFile, laterX bool
	for i, execution := range work {
		h := execution.handoff
		name := m.entriesByPlanItem[*h.item.PlanItemID].composed.RelativePath
		base, err = c.refreshOrdinaryMutationPermit(ctx, claim, base, h, revision)
		if err != nil {
			t.Fatalf("refresh %d %s: %v", i, name, err)
		}
		permit, err := c.ordinaryItemWritePermit(claim, base, h, revision)
		if err != nil {
			t.Fatalf("permit %d: %v", i, err)
		}
		result, x, err := transfers.route(execution)
		if err != nil {
			t.Fatalf("route %d %s: %v", i, name, err)
		}
		if x {
			result, err = c.executeOrdinaryOperation(ctx, claim, src, execution, permit, base, revision, "", nil, provider.RsyncBoundRemoteTarget{})
			if err != nil {
				t.Fatalf("X %d %s: %v", i, name, err)
			}
			if inventory && h.operation.DisplayClass == RecoveryDisplayClassRegular {
				laterX = true
			}
		}
		next, err := c.projectOrdinaryOperation(ctx, claim, h, revision, result, SourceRevalidationMatched)
		if err != nil {
			t.Fatalf("checkpoint %d %s: %v", i, name, err)
		}
		var cp model.BackupAssetRecoveryCheckpoint
		if err := c.db.Where("job_id=? AND job_item_id=?", claim.JobID, h.item.ID).Take(&cp).Error; err != nil {
			t.Fatal(err)
		}
		// Sequence zero is the workspace reservation, before all file effects.
		if cp.Sequence != i+1 || cp.Phase != string(CheckpointPhaseOperation) || cp.PriorTargetRevision != revision || cp.NextTargetRevision != next || next == revision {
			t.Fatalf("broken chain at %d", i)
		}
		revision = next
		var item model.BackupAssetRecoveryJobItem
		if err := c.db.Take(&item, "id=?", h.item.ID).Error; err != nil {
			t.Fatal(err)
		}
		if item.Outcome != "succeeded" || item.VerifiedSize != execution.entry.ExpectedSize || item.VerifiedDigest != execution.entry.ExpectedDigest || item.SourceOnly != transfers.retained[name] {
			t.Fatalf("wrong verification %d %s", i, name)
		}
		if item.SourceOnly {
			if item.BytesWritten != 0 || x || result.observationReturned {
				t.Fatal("retained entry credited to a target")
			}
			if name == backupsource.InventoryPath && item.VerifiedSize > 0 {
				inventory = true
			}
		} else if item.BytesWritten != item.VerifiedSize {
			t.Fatalf("missing target bytes: %s", name)
		}
		if name == "db/app.dump" && !x && !item.SourceOnly && result.observationReturned {
			dbFile = true
		}
	}
	if !inventory || !dbFile || !laterX || len(src.opened) != 6 {
		t.Fatalf("inventory=%t Y=%t subsequent X=%t X files=%d", inventory, dbFile, laterX, len(src.opened))
	}
	var facts recoveryAuthorityTargetFacts
	if err := c.db.Transaction(func(tx *gorm.DB) error {
		final, err := c.loadOrdinarySourceDeclarationSnapshotTx(ctx, tx, claim, &facts)
		if err != nil {
			return err
		}
		if final.targetChainRevision != revision || len(final.pendingJobItemIDs) != 0 || len(facts.checkpoints) != len(entries)+1 || facts.checkpoints[0].Phase != string(CheckpointPhaseWorkspaceReserved) {
			return ErrRecoveryWorkerFenceLost
		}
		return validateGuidedCompletedItems(facts, m)
	}); err != nil {
		t.Fatalf("completed ledger reload: %v", err)
	}
	_, delivery, receipts, err := c.guidedReadState(ctx, claim)
	if err != nil || delivery.Revision != 11 || len(receipts.Split.Files) != 2 || receipts.Publication != nil {
		t.Fatalf("Y receipt changed before publish: %v", err)
	}
}
