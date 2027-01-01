package recovery

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/backupasset/provider"
	"xirang/backend/internal/backupasset/recoverytarget"
	"xirang/backend/internal/model"
)

// Drive the actual GORM target loader on each side of the write. The fixture
// already covers the repository/network roles separately. Here the only
// external effect is the typed directory target used by the worker tests.
type splitDirectoryAuthority struct {
	db         *gorm.DB
	now        func() time.Time
	revisions  []uint64
	capacities []splitCapacity
}

func (a *splitDirectoryAuthority) ObserveRecoveryAuthority(ctx context.Context, b RecoveryAuthorityBinding) (RecoveryAuthorityObservation, error) {
	var root RecoveryEligibilityTargetRootSnapshot
	err := a.db.Transaction(func(tx *gorm.DB) error {
		var err error
		root, _, err = captureGuidedEligibilityRootTx(ctx, tx, b, a.now())
		return err
	})
	if err != nil {
		return RecoveryAuthorityObservation{}, err
	}
	src := recoveryEligibilityTargetGORMPlanSource{db: a.db, now: a.now}
	plan, err := src.ResolveRecoveryEligibilityTargetPlan(ctx, RecoveryEligibilityTargetObservationRequest{Binding: b, TargetRoot: root, Purpose: TargetPurposePreflight, RequiredBytes: b.RequiredBytes, RequiredInodes: b.RequiredInodes})
	if err != nil {
		return RecoveryAuthorityObservation{}, err
	}
	if plan.guided == nil || b.targetExpectation.absoluteDeadline.IsZero() || !plan.expiresAt.Equal(b.targetExpectation.absoluteDeadline) {
		return RecoveryAuthorityObservation{}, errors.New("missing extended guided execution proof")
	}
	a.revisions = append(a.revisions, plan.guided.deliveryRevision)
	a.capacities = append(a.capacities, b.targetExpectation.splitRemaining)
	return RecoveryAuthorityObservation{observedAt: a.now(), expiresAt: a.now().Add(time.Minute), binding: recoveryEligibilityBinding{authority: b, target: RecoveryEligibilityTargetObservation{guidedDeliveryRevision: plan.guided.deliveryRevision}}}, nil
}
func (a *splitDirectoryAuthority) RevalidateRecoveryAuthorityTx(ctx context.Context, tx *gorm.DB, b RecoveryAuthorityBinding, o RecoveryAuthorityObservation) error {
	if b != o.binding.authority {
		return ErrRecoveryTargetChanged
	}
	return revalidateGuidedEligibilityDeliveryTx(ctx, tx, b.targetExpectation.jobID, o.binding.target.guidedDeliveryRevision)
}

func TestGuidedSplitFirstDirectoryWithConfirmedDatabaseFiles(t *testing.T) {
	testSplitCheckpointSequence(t, nil, SplitAllocation{}, nil)
}

func testSplitCheckpointSequence(t *testing.T, entries []provider.RsyncComposedEntry, allocation SplitAllocation, transfers *splitTransfers, configure ...func(*splitTarget)) *splitLaunch {
	t.Helper()
	ctx := context.Background()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "execution.db")))
	must(err)
	pool, err := db.DB()
	must(err)
	pool.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = pool.Close() })
	f := newAuthorizationReceiptServiceFixtureOnDBWithOptions(t, db, AuthorizationReceiptWriteAuthorize, false, false, true, 0, nil, authorizationReceiptMigrationOptions{rsync: true, composed: true, withDirectory: transfers == nil, composedEntries: entries})
	must(db.AutoMigrate(&model.BackupAssetGuidedTarget{}, &model.BackupAssetRecoverySplitTarget{}, &model.SystemSetting{}, &model.SSHKey{}, &model.TokenRevocation{}))
	_, request := guidedStartFixtureFromService(t, f)
	_, request, plan := scopedGuidedStartFixtureFromServiceWithCredential(t, f, request, true)
	var pf model.BackupAssetRecoveryPreflight
	must(db.Take(&pf, "id=?", request.PreflightID).Error)
	ops, err := decodeRecoveryOperationRows(pf.EncryptedOperationRows)
	must(err)
	if transfers == nil && len(ops) != 2 {
		t.Fatalf("selected %d operations, want directory and file", len(ops))
	}
	byID := make(map[string]provider.RsyncComposedEntry, len(entries))
	for _, e := range entries {
		byID[e.AssetRef.EntryID] = e
	}
	for i := range ops {
		op := &ops[i]
		entry, found := byID[op.Source.AssetRef.EntryID]
		if transfers != nil {
			if !found {
				t.Fatal("operation lost its selected source")
			}
			op.TargetRelativeLocator = entry.RelativePath
		}
		op.TargetRelativeLocator = guidedPayloadPrefix + op.TargetRelativeLocator
		op.TargetPathDigest, err = TargetPathDigest(plan.TargetRootID, plan.RootLocatorDigest, op.TargetRelativeLocator)
		must(err)
		op.SemanticTargetDigest, err = SemanticTargetDigest(TargetMode(plan.TargetMode), plan.TargetRootID, plan.RootLocatorDigest, op.TargetRelativeLocator)
		must(err)
		if entry.Type == backupasset.CatalogEntryDirectory || op.Source.AssetRef.EntryID == strings.Repeat("e", 64) {
			op.DisplayClass = RecoveryDisplayClassDirectory
			op.ExpectedPostBytes, op.EstimatedBytes = 0, 0
			op.ExpectedPostIdentityDigest = recoveryStructuralIdentityDigest(TargetEntryDirectory, "")
		} else if found {
			op.ExpectedPostBytes, op.EstimatedBytes = entry.Size, entry.Size
			op.ExpectedPostIdentityDigest = entry.ContentDigest
		} else {
			op.ExpectedPostBytes, op.EstimatedBytes = 2, 2
			op.ExpectedPostIdentityDigest = recoveryExecutionPayloadDigest(2)
		}
	}
	products, err := NewOperationProducts(RecoveryOperationProductsInput{TargetMode: TargetModeIsolated, ConflictPolicy: ConflictFailOnConflict, Operations: ops, Limits: RecoveryOperationLimits{MaxRows: len(ops), MaxItems: len(ops), MaxBytes: 1 << 24, MaxImpactRows: len(ops)}})
	must(err)
	pf.EncryptedOperationRows, err = encodeRecoveryOperationRows(products.Rows)
	must(err)
	pf.EstimatedBytes, pf.OperationSetDigest, pf.DeleteSetDigest = products.Impact.EstimatedBytes, products.OperationSetDigest, products.DeleteSetDigest
	must(db.Model(&plan).UpdateColumns(map[string]any{"estimated_bytes": pf.EstimatedBytes, "operation_set_digest": pf.OperationSetDigest, "delete_set_digest": pf.DeleteSetDigest}).Error)
	must(db.Save(&pf).Error)
	request.LaunchManifestDigest = ""
	intent, err := f.service.GuidedStartIntentDigest(ctx, request)
	must(err)
	var user model.User
	must(db.Take(&user, "id=?", request.RequesterID).Error)
	request.Proof, _, err = request.JWTManager.GenerateBoundStepUpToken(user, request.Session.JTI, intent)
	must(err)
	started, err := f.service.StartGuidedRecovery(ctx, request)
	must(err)
	c := newRecoveryWorkerCoordinator(t, f)
	claim, ok, err := c.ClaimNext(ctx, "split-directory")
	must(err)
	if !ok || claim.JobID != started.JobID {
		t.Fatal("job not claimed")
	}
	target := &directStructuralLatencyTarget{directLatencyTarget: &directLatencyTarget{guidedWorkerTarget: &guidedWorkerTarget{&recoveryExecutionTargetFake{db: db, now: c.now}}}}
	c.target = target
	c.guidedDelivery = &guidedWorkerPort{t: t, fixture: f, claim: claim}
	if _, err := c.loadOrdinarySourceDeclarationSnapshot(ctx, claim); err != nil {
		t.Fatalf("declaration before arming: %v", err)
	}
	base, err := c.PrepareFirstWrite(ctx, claim)
	must(err)
	x, d, r, err := c.guidedReadState(ctx, claim)
	must(err)
	var job model.BackupAssetRecoveryJob
	must(db.Take(&job, "id=?", claim.JobID).Error)
	must(db.Take(&plan, "id=?", job.PlanID).Error)
	// Seed the already-admitted companion in this local schema. No SSH or
	// live database service is needed for a checkpoint or a revision change.
	s, _ := splitFixture9()
	s.X.NodeID = plan.TargetNodeID
	s.Y.NodeID = plan.TargetNodeID + 1
	s.X.Parent = x.ExpectedParent
	s.SelectionDigest, s.X.RootRevision, s.X.RootID = plan.SelectionDigest, plan.RootRevision, plan.TargetRootID
	s.X.Directory, s.X.NodeRevision, s.X.CredentialRevision = plan.EncryptedTargetRootLocator+"/app", plan.TargetBaseRevision, plan.CredentialScopeRevision
	s.X.Bytes, s.X.Inodes = 2, 3
	s.TransferItems = map[string]splitTransferItem{strings.Repeat("e", 64): {Placement: "application"}, strings.Repeat("f", 64): {Placement: "both", Bytes: 2}}
	if transfers != nil {
		s.TransferItems = splitTransferItems(entries, allocation)
		s.AllocationDigest = allocation.Digest
		s.X.Inodes, s.X.Bytes, err = guidedManifestTotals(allocation.Application)
		must(err)
		s.Y.Inodes, s.Y.Bytes, err = guidedManifestTotals(allocation.Database)
		must(err)
	} else {
		allocation = SplitAllocation{Digest: s.AllocationDigest, Database: []recoverytarget.Item{{Path: "first.sql", Type: "regular"}, {Path: "second.tar", Type: "regular"}}}
	}
	must(db.Create(&model.Node{ID: s.Y.NodeID, Name: "database", Host: "database.invalid", Username: "test", BackupDir: "db", AuthType: "password", Password: "test-only"}).Error)
	credential, err := guidedCapture(t, db, s.Y.NodeID)
	must(err)
	s.Y.NodeRevision, s.Y.CredentialRevision = credential.revisions.NodeRevision, credential.revisions.CredentialRevision
	must(db.Model(&plan).UpdateColumn("database_target_node_id", s.Y.NodeID).Error)
	plan.DatabaseTargetNodeID = s.Y.NodeID
	must(db.Model(&model.BackupAssetRecoveryNodeLease{}).Where("id=?", claim.NodeLeaseID).UpdateColumn("database_node_id", s.Y.NodeID).Error)
	for _, configureTarget := range configure {
		configureTarget(s)
	}
	must(persistSplitTarget(ctx, db, plan, s))
	d.LaunchManifestDigest = s.ManifestDigest
	d.IntentDigest, err = guidedDeliveryIntentDigest(plan, job, d.EncryptedDestination, d.LaunchManifestDigest, "compose", "database")
	must(err)
	r.IntentDigest, r.Management, r.DatabaseScope = d.IntentDigest, "compose", "database"
	r.Split = &splitDeliveryReceipt{NodeID: s.Y.NodeID, Directory: s.Y.Directory, TargetDigest: s.digest(), NetworkID: s.Y.Network.ID, Workspace: true, Marker: s.SelectionDigest, Inspection: r.Inspection, Payload: &GuidedPayloadReceipt{Identity: s.Y.Parent}}
	updated := readinessEncode(t, d, r)
	updated.Revision = 7
	must(db.Save(&updated).Error)
	stored, _, err := loadGuidedDeliveryTx(ctx, db, plan, job)
	if err != nil {
		t.Fatalf("seed persisted delivery: %v", err)
	}
	x, err = guidedRequestFor(ctx, db, plan, job, stored, claim)
	if err != nil {
		t.Fatalf("seed private request: %v", err)
	}
	must(db.Take(&pf, "id=?", request.PreflightID).Error)
	var grant model.BackupAssetRecoveryGrant
	must(db.Take(&grant, "id=?", job.AuthorityGrantID).Error)
	if !extendedGuidedRecoveryBindingTx(ctx, db, claim, plan, job, pf, grant, f.now) {
		t.Fatal("missing extended direct deadline")
	}
	var node model.BackupAssetRecoveryNodeLease
	must(db.Take(&node, "id=?", claim.NodeLeaseID).Error)
	if !matchesRecoveryLeasePlan(plan, job, node) {
		t.Fatal("node lease")
	}
	rows, err := rebuildExecuteOperationRows(plan, pf, db)
	must(err)
	var items []model.BackupAssetRecoveryJobItem
	must(db.Where("job_id=?", claim.JobID).Order("ordinal").Find(&items).Error)
	if _, err := remainingSplitCapacity(s, rows, items, recoveryAuthorityTargetIntent{}); err != nil {
		t.Fatalf("initial capacity: %v", err)
	}
	if _, err := captureRecoveryAuthorityTarget(ctx, db, claim, recoveryAuthorityTargetIntent{phase: recoveryAuthorityTargetCheckpointed}, f.now); err != nil {
		t.Fatalf("seed target snapshot: %v", err)
	}
	must(db.Transaction(func(tx *gorm.DB) error { return BindSplitPlan(ctx, tx, plan) }))
	l := splitLaunch{coordinator: c, claim: claim, x: x, y: s.request(x), target: s, allocation: allocation}
	observer := &splitDirectoryAuthority{db: db, now: c.now}
	c.liveRevalidator = observer
	before, err := c.observeRecoveryAuthorityForJob(ctx, claim, recoveryAuthorityTargetIntent{phase: recoveryAuthorityTargetCheckpointed})
	must(err)
	for _, file := range allocation.Database {
		if file.Type != "regular" {
			continue
		}
		must(l.beginFile(ctx, file.Path))
		must(l.recordFile(ctx, file.Path))
	}
	_, d, r, err = c.guidedReadState(ctx, claim)
	must(err)
	if d.Revision != 11 || len(r.Split.Files) != 2 || r.Split.Pending != "" {
		t.Fatal("database receipt missing")
	}
	if err := db.Transaction(func(tx *gorm.DB) error { return revalidateGuidedEligibilityDeliveryTx(ctx, tx, job.ID, 11) }); err != nil {
		t.Fatal(err)
	}
	if err := db.Transaction(func(tx *gorm.DB) error { return c.revalidateObservedRecoveryAuthorityTx(ctx, tx, plan, pf, before) }); !errors.Is(err, ErrRecoveryTargetChanged) {
		t.Fatalf("old receipt accepted: %v", err)
	}
	snap, err := c.loadOrdinarySourceDeclarationSnapshot(ctx, claim)
	must(err)
	if transfers != nil {
		testEntireSplitLedger(t, c, claim, base, snap, entries, transfers)
		return &l
	}
	h, err := c.loadOrdinaryOperationHandoff(ctx, claim, snap.pendingJobItemIDs[0])
	must(err)
	if h.operation.DisplayClass != RecoveryDisplayClassDirectory {
		t.Fatal("directory must be first")
	}
	h.structural = TargetStructuralExpectation{Kind: TargetEntryDirectory}
	revision := job.TargetChainRevision
	base, err = c.refreshOrdinaryMutationPermit(ctx, claim, base, h, revision)
	must(err)
	permit, err := c.ordinaryItemWritePermit(claim, base, h, revision)
	must(err)
	execution := ordinaryOperationExecution{handoff: h, structural: h.structural, hasEntry: true, entry: provider.RestoreEntry{ExpectedDigest: h.operation.ExpectedPostIdentityDigest}}
	result, err := c.executeOrdinaryOperation(ctx, claim, nil, execution, permit, base, revision, "", nil, provider.RsyncBoundRemoteTarget{})
	must(err)
	if target.verifyCalls != 1 || !result.observationReturned {
		t.Fatal("missing independent target verification")
	}
	// Reproduce the lossy reconstruction: the old phase+ID tuple alone
	// represented the pre-write inode count even after physical verification.
	verified, err := captureRecoveryAuthorityTarget(ctx, db, claim, recoveryAuthorityVerifiedTargetIntent(h), f.now)
	must(err)
	legacy := recoveryAuthorityTargetIntent{phase: verified.phase, itemID: verified.currentItemID}
	withoutCredit, err := captureRecoveryAuthorityTarget(ctx, db, claim, legacy, f.now)
	must(err)
	if withoutCredit.splitRemaining.inodes != verified.splitRemaining.inodes+1 || withoutCredit.splitRemaining.bytes != verified.splitRemaining.bytes {
		t.Fatal("fixture does not distinguish pre- and post-directory state")
	}
	forged := verified
	forged.splitRemaining.creditedCurrent = false
	if recoveryAuthorityTargetDigest(forged) == recoveryAuthorityTargetDigest(verified) {
		t.Fatal("credit omitted from sealed authority")
	}
	if err := db.Transaction(func(tx *gorm.DB) error {
		return revalidateRecoveryAuthorityTargetTx(ctx, tx, claim, forged.intent(), forged, f.now)
	}); !errors.Is(err, ErrRecoveryTargetChanged) {
		t.Fatalf("inconsistent credit accepted: %v", err)
	}
	_, err = c.projectOrdinaryOperation(ctx, claim, h, revision, result, SourceRevalidationMatched)
	must(err)
	n := len(observer.revisions)
	if n < 2 || observer.revisions[n-2] != 11 || observer.revisions[n-1] != 11 {
		t.Fatal("directory activation was not based on the latest Y receipts")
	}
	pre, post := observer.capacities[n-2], observer.capacities[n-1]
	if pre.creditedCurrent || !post.creditedCurrent || pre.inodes != post.inodes+1 || pre.bytes != post.bytes {
		t.Fatalf("directory capacity before=%+v after=%+v", pre, post)
	}
	if _, err := c.projectOrdinaryOperation(ctx, claim, h, revision, result, SourceRevalidationMatched); err == nil {
		t.Fatal("stale post-write handoff completed the directory twice")
	}
	var count int64
	must(db.Model(&model.BackupAssetRecoveryCheckpoint{}).Where("job_id=? AND job_item_id=?", job.ID, h.item.ID).Count(&count).Error)
	if count != 1 {
		t.Fatal("first X directory was not checkpointed exactly once")
	}
	_, d, r, err = c.guidedReadState(ctx, claim)
	must(err)
	if d.Revision != 11 || r.Publication != nil || len(r.Split.Files) != 2 {
		t.Fatal("X checkpoint rewrote Y receipts")
	}
	return &l
}
