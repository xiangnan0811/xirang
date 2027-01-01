package recovery

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"xirang/backend/internal/backupasset/recoverytarget"
	"xirang/backend/internal/backupsource"
	"xirang/backend/internal/model"
	"xirang/backend/internal/secure"
)

func TestSplitManifestJobProjection(t *testing.T) {
	ctx := t.Context()
	entries, plan := splitManifestFixture(t)
	allocation, err := SplitManifest(entries, plan)
	if err != nil {
		t.Fatal(err)
	}
	s, _ := splitFixture9()
	s.Plan, s.AllocationDigest = plan, allocation.Digest
	s.TransferItems = splitTransferItems(entries, allocation)
	s.X.Inodes, s.X.Bytes, err = guidedManifestTotals(allocation.Application)
	if err != nil {
		t.Fatal(err)
	}
	s.Y.Inodes, s.Y.Bytes, err = guidedManifestTotals(allocation.Database)
	if err != nil {
		t.Fatal(err)
	}
	db, err := gorm.Open(sqlite.Open(":memory:"))
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = sqlDB.Close() })
	if err = db.AutoMigrate(&model.BackupAssetRecoveryPlan{}, &model.BackupAssetRecoveryPlanItem{}, &model.BackupAssetRecoveryJob{}, &model.BackupAssetRecoveryJobItem{}, &model.BackupAssetRecoverySplitTarget{}, &model.BackupAssetRecoveryDelivery{}, &model.BackupAssetRecoveryResultSet{}); err != nil {
		t.Fatal(err)
	}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now().UTC()
	p := model.BackupAssetRecoveryPlan{ID: strings.Repeat("1", 32), RequesterID: 31, BindingDigest: strings.Repeat("b", 64), Endpoint: GuidedPlanEndpoint, State: string(PlanStateExecuted), TransitionRevision: 3, TargetMode: string(TargetModeIsolated), TargetRootID: "root", TargetNodeID: s.X.NodeID, DatabaseTargetNodeID: s.Y.NodeID, ConflictPolicy: string(ConflictFailOnConflict), SelectionDigest: s.SelectionDigest, CreatedAt: now, UpdatedAt: now}
	must(db.Create(&p).Error)
	raw, err := json.Marshal(s)
	must(err)
	must(StoreSplitTargetTx(db, model.BackupAssetRecoverySplitTarget{PlanID: p.ID, TargetNodeID: s.Y.NodeID, BindingDigest: p.BindingDigest, Evidence: string(raw), CreatedAt: now}))
	job := model.BackupAssetRecoveryJob{ID: strings.Repeat("2", 32), PlanID: p.ID, State: string(JobStateQueued), TransitionRevision: 1, TargetNodeID: p.TargetNodeID, TargetRootID: p.TargetRootID, TargetMode: p.TargetMode, EstimatedItems: int64(len(entries)), CreatedAt: now, UpdatedAt: now}
	for _, e := range entries {
		job.EstimatedBytes += e.Size
	}
	must(db.Create(&job).Error)
	for i, e := range entries {
		pi := model.BackupAssetRecoveryPlanItem{ID: fmt.Sprintf("%032x", i+1), EntryID: e.AssetRef.EntryID, PlanID: p.ID, Ordinal: i, CreatedAt: now}
		must(db.Create(&pi).Error)
		must(db.Create(&model.BackupAssetRecoveryJobItem{ID: fmt.Sprintf("%032x", i+20), PlanID: p.ID, JobID: job.ID, PlanItemID: &pi.ID, OperationKind: "create", Ordinal: i, EstimatedBytes: e.Size, CreatedAt: now, UpdatedAt: now}).Error)
	}
	r := guidedReceipts{Version: 1, Management: "compose", DatabaseScope: "database", IntentDigest: strings.Repeat("c", 64), Split: &splitDeliveryReceipt{Directory: s.Y.Directory, NodeID: s.Y.NodeID, TargetDigest: s.digest(), NetworkID: s.Y.Network.ID, Files: map[string]bool{}}}
	raw, err = json.Marshal(r)
	must(err)
	must(db.Create(&model.BackupAssetRecoveryDelivery{JobID: job.ID, RequesterID: p.RequesterID, IntentDigest: r.IntentDigest, EncryptedExecutionReceipts: string(raw), Phase: "awaiting_files", CreatedAt: now, UpdatedAt: now}).Error)
	save := func() {
		t.Helper()
		data, err := json.Marshal(r)
		must(err)
		cipher, err := secure.EncryptString(string(data))
		must(err)
		must(db.Model(&model.BackupAssetRecoveryDelivery{}).Where("job_id=?", job.ID).UpdateColumn("encrypted_execution_receipts", cipher).Error)
	}
	svc, err := NewAPIService(APIServiceDependencies{DB: db, Now: func() time.Time { return now }})
	must(err)
	check := func(written, confirmed int64) {
		t.Helper()
		v, err := svc.GetJob(ctx, p.RequesterID, job.ID)
		must(err)
		if v.Progress.TransferConfirmedBytes == nil || *v.Progress.TransferConfirmedBytes != confirmed || v.Progress.TransferTotalBytes == nil || *v.Progress.TransferTotalBytes != 175 || v.Progress.BytesWritten != written {
			t.Fatalf("unexpected totals %+v want %d confirmed %d", v.Progress, written, confirmed)
		}
	}
	check(0, 0)
	setState := func(state JobState, category string) {
		t.Helper()
		must(db.Model(&job).Updates(map[string]any{"state": string(state), "failure_category": category}).Error)
	}
	setState(JobStateRunning, "")
	r.Split.Workspace = true
	r.Split.Marker = strings.Repeat("d", 64)
	r.Split.Inspection = &GuidedDeliveryInspection{Identity: recoverytarget.IdentitySet{Root: s.Y.Parent, Parent: s.Y.Parent}}
	r.Split.Payload = &GuidedPayloadReceipt{Identity: s.Y.Parent}
	var y int64
	for _, e := range entries {
		transfer := s.TransferItems[e.AssetRef.EntryID]
		if transfer.FileKey != "" {
			r.Split.Files[transfer.FileKey] = true
			save()
			y += e.Size
			check(0, y)
		}
	}
	var x, written int64
	for i, e := range entries {
		placement := s.TransferItems[e.AssetRef.EntryID].Placement
		size := e.Size
		if placement == splitSourceOnly {
			size = 0
		}
		if placement == "application" || placement == "both" {
			x += size
		}
		written += size
		must(db.Model(&model.BackupAssetRecoveryJobItem{}).Where("job_id=? AND ordinal=?", job.ID, i).Updates(map[string]any{"outcome": "succeeded", "source_only": placement == splitSourceOnly, "bytes_written": size, "verified_size": e.Size}).Error)
		check(written, x+y)
		page, err := svc.ListJobItems(ctx, p.RequesterID, job.ID, RecoveryPageRequest{Page: i + 1, PageSize: 1})
		must(err)
		if len(page.Items) != 1 || page.Items[0].Placement != placement || page.Items[0].BytesWritten != size || page.Items[0].VerifiedSize != e.Size {
			t.Fatalf("invalid item %d", i)
		}
		if e.RelativePath == backupsource.InventoryPath {
			setState(JobStateFailed, "source_revalidation_failed")
			check(0, y)
			setState(JobStateRunning, "")
		}
	}
	r.Split.Files = nil
	r.Split.Publication = &GuidedPublicationReceipt{Identity: s.Y.Parent, LogicalBytes: s.Y.Bytes, ItemCount: s.Y.Inodes}
	r.Split.PublicationDigest = strings.Repeat("f", 64)
	save()
	setState(JobStateSucceeded, "")
	check(written, x+y)
	total, confirmed, err := SplitHistoryTotals(ctx, db, p.RequesterID, job.ID)
	must(err)
	if total != x+y || confirmed != total {
		t.Fatal("history double counted shared image")
	}
	if _, _, err := SplitHistoryTotals(ctx, db, p.RequesterID+1, job.ID); !errors.Is(err, ErrRecoveryAPIObjectNotFound) {
		t.Fatal("other owner accessed split history")
	}
	must(db.Model(&model.BackupAssetRecoveryJobItem{}).Where("job_id=? AND ordinal=0", job.ID).UpdateColumn("source_only", false).Error)
	if _, err := svc.ListJobItems(ctx, p.RequesterID, job.ID, RecoveryPageRequest{Page: 2, PageSize: 1}); !errors.Is(err, ErrRecoveryAPIUnavailable) {
		t.Fatal("off-page missing source evidence accepted")
	}
}
