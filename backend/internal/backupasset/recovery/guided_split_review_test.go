package recovery

import (
	"context"
	"errors"
	"path"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"
	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/backupasset/recoveryhelpertransport"
	"xirang/backend/internal/backupasset/recoverytarget"
	"xirang/backend/internal/model"
)

func TestGuidedSplitRemainingCapacity(t *testing.T) {
	s, _ := splitFixture9()
	s.X.Bytes = 60
	s.X.Inodes = 4
	s.TransferItems = map[string]splitTransferItem{"a": {Placement: "application", Bytes: 20}, "b": {Placement: "both", Bytes: 40}, "y": {Placement: "database", Bytes: 200}, "core": {Placement: splitSourceOnly, Bytes: 100}, "dir": {Placement: "application"}}
	var rows []executeOperationRow
	var items []model.BackupAssetRecoveryJobItem
	for _, id := range []string{"dir", "a", "y", "core", "b"} {
		ref := backupasset.AssetRef{EntryID: id}
		op := RecoveryOperation{Kind: RecoveryOperationCreate, Source: RecoveryOperationSource{Kind: RecoveryOperationSourceAssetRef, AssetRef: &ref}, ExpectedPostBytes: s.TransferItems[id].Bytes, ExpectedPostIdentityDigest: s.ManifestDigest}
		rows = append(rows, executeOperationRow{operation: op})
		items = append(items, model.BackupAssetRecoveryJobItem{ID: id})
	}
	check := func(intent recoveryAuthorityTargetIntent, bytes, inodes int64) {
		t.Helper()
		left, err := remainingSplitCapacity(s, rows, items, intent)
		if err != nil || !left.bound || left.bytes != bytes || left.inodes != inodes {
			t.Fatalf("remaining=%+v want=%d/%d error=%v", left, bytes, inodes, err)
		}
		if !recoveryEligibilityCapacityAvailable(bytes+5, left.bytes, 5) || recoveryEligibilityCapacityAvailable(bytes+4, left.bytes, 5) {
			t.Fatal("reserve or real shortfall lost")
		}
	}
	complete := func(i int) {
		items[i].Outcome = "succeeded"
		items[i].BytesWritten = rows[i].operation.ExpectedPostBytes
		items[i].VerifiedSize = items[i].BytesWritten
		items[i].VerifiedDigest = s.ManifestDigest
	}
	before := recoveryAuthorityTargetIntent{phase: recoveryAuthorityTargetCheckpointed}
	check(before, 60, 3)
	complete(0)
	post := func(i int) recoveryAuthorityTargetIntent {
		return recoveryAuthorityVerifiedTargetIntent(interruptedOperationHandoff{plan: model.BackupAssetRecoveryPlan{DatabaseTargetNodeID: 2, TargetMode: string(TargetModeIsolated)}, operation: rows[i].operation, item: items[i]})
	}
	before.itemID = "a"
	check(before, 60, 2)
	check(post(1), 40, 1)
	complete(1)
	check(post(1), 40, 1)
	check(post(2), 40, 1)
	complete(2)
	check(post(3), 40, 1)
	complete(3)
	items[3].BytesWritten = 0
	check(post(4), 0, 0)
	complete(4)
	check(before, 0, 0)
	items[4].VerifiedDigest = ""
	if _, err := remainingSplitCapacity(s, rows, items, before); err == nil {
		t.Fatal("unverified item credited")
	}
}

func TestGuidedSplitPreflightCommitRevocation(t *testing.T) {
	f := newPreflightPersistenceFixture(t)
	ctx := context.Background()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(f.db.AutoMigrate(&model.Node{}, &model.SSHKey{}, &model.BackupAssetRecoverySplitTarget{}, &model.SystemSetting{}))
	var p model.BackupAssetRecoveryPlan
	must(f.db.Where("id=?", f.planID).Take(&p).Error)
	p.Endpoint = GuidedPlanEndpoint
	p.DatabaseTargetNodeID = 42
	must(f.db.Model(&model.BackupAssetRecoveryPlan{}).Where("id=?", p.ID).UpdateColumns(map[string]any{"endpoint": p.Endpoint, "database_target_node_id": p.DatabaseTargetNodeID}).Error)
	s, _ := splitFixture9()
	s.X.NodeID = p.TargetNodeID
	s.Y.NodeID = p.DatabaseTargetNodeID
	s.SelectionDigest = p.SelectionDigest
	s.X.RootRevision = p.RootRevision
	s.X.RootID = p.TargetRootID
	s.X.Directory = path.Join(p.EncryptedTargetRootLocator, "new")
	for _, side := range []*splitEndpoint{&s.X, &s.Y} {
		name := side.Network.Node
		node := model.Node{ID: side.NodeID, Name: name, Host: name + ".invalid", Username: "test", BackupDir: name, AuthType: "password", Password: "synthetic-test"}
		must(f.db.Create(&node).Error)
		c, err := guidedCapture(t, f.db, node.ID)
		must(err)
		side.NodeRevision, side.CredentialRevision = c.revisions.NodeRevision, c.revisions.CredentialRevision
	}
	must(f.db.Transaction(func(tx *gorm.DB) error { return persistSplitTarget(ctx, tx, p, s) }))
	must(f.db.Transaction(func(tx *gorm.DB) error { return BindSplitPlan(ctx, tx, p) }))
	changed := false
	f.authority.afterObserve = func() {
		changed = true
		must(f.db.Model(&model.Node{}).Where("id=?", s.Y.NodeID).UpdateColumn("username", "rotated").Error)
	}
	_, err := f.service.EvaluateAndPersist(ctx, f.request)
	if !changed || !errors.Is(err, ErrSplitTargetUnavailable) {
		t.Fatalf("overlapping change=%t err=%v", changed, err)
	}
	assertPreflightPersistenceWriteSet(t, f, 0, PlanStateDraft, 1)
}

func TestGuidedSplitRootAndErrorClassification(t *testing.T) {
	f := newTargetRootAuthorityServiceFixture(t)
	ctx := context.Background()
	root := f.request("/srv/root", "TEST_SCOPE")
	if _, err := f.service.Register(ctx, root); err != nil {
		t.Fatal(err)
	}
	if err := validateGuidedParent(ctx, f.db, root.NodeID, "/srv/root/other", true); err != nil {
		t.Fatal(err)
	}
	err := validateGuidedParent(ctx, f.db, root.NodeID, "/srv/root-sibling", true)
	if !errors.Is(err, ErrSplitTargetUnavailable) || !errors.Is(publicPlanCreateError(ctx, classifyPlanCreateError(ctx, err)), ErrSplitTargetUnavailable) || !errors.Is(publicAuthorizationReadError(ctx, err), ErrSplitTargetUnavailable) {
		t.Fatal("split conflict identity lost")
	}
	if err := validateGuidedParent(ctx, f.db, root.NodeID, "/srv/root-sibling", false); !errors.Is(err, ErrRecoveryTargetChanged) {
		t.Fatal("legacy registration contract changed")
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if !errors.Is(publicPlanCreateError(canceled, err), context.Canceled) || !errors.Is(publicAuthorizationReadError(ctx, ErrAuthorizationDenied), ErrAuthorizationDenied) || !errors.Is(publicPlanCreateError(ctx, errors.New("database offline")), ErrRecoveryPlanUnavailable) {
		t.Fatal("cancellation, authorization or DB error mislabeled")
	}
}

func TestGuidedSplitStoppedProgressSurvivesHelperFailure(t *testing.T) {
	for _, operation := range []string{"pg_network", "create_workspace", "cleanup_workspace", "pg_verify", "pg_import"} {
		t.Run(operation, func(t *testing.T) {
			req, permit, _, _, _ := guidedTestValues()
			claim := RecoveryWorkerClaim{JobID: req.JobID, AttemptID: strings.Repeat("a", 32), AbsoluteDeadline: time.Now().Add(time.Minute)}
			registry := NewGuidedProgressRegistry()
			ctx, stop := beginGuidedProgress(WithGuidedProgressRegistry(context.Background(), registry), claim, time.Now())
			guidedItem(ctx, 3, 19)
			guidedStage(ctx, "starting")
			wire := guidedFrame(req, operation)
			if operation == "pg_verify" || operation == "pg_import" {
				wire.Operation = "launch"
				wire.Launch = &recoverytarget.LaunchCommand{Action: operation}
			}
			helper := &guidedTestHelper{run: func(context.Context, recoverytarget.Request) (recoverytarget.Response, error) {
				return recoverytarget.Response{}, errors.New("interrupted")
			}}
			if _, err := guidedRun(ctx, helper, permit, req, recoveryhelpertransport.Frame{}, wire); !errors.Is(err, ErrGuidedDeliveryUnknown) {
				t.Fatal(err)
			}
			p := registry.Snapshot(claim.JobID)
			stop()
			d := model.BackupAssetRecoveryDelivery{IntentDigest: req.IntentDigest, Phase: "unknown"}
			stored := readinessEncode(t, d, guidedReceipts{Version: 1, IntentDigest: d.IntentDigest, Progress: p})
			got := GuidedReceiptProgress(stored)
			if got == nil || got.Stage != "starting" || got.Operation != "" || got.ItemIndex == nil || *got.ItemIndex != 3 || len(got.Events) == 0 {
				t.Fatalf("lost persisted progress: %+v", got)
			}
		})
	}
}

func TestGuidedSplitBridgeMatchesPublishedServices(t *testing.T) {
	d, r := readinessFixture(t)
	s, _ := splitFixture9()
	a := r.Effects[0]
	id := strings.Repeat("5", 64)
	svc := &a.ServicesEvidence[0]
	svc.BridgeID = id
	if validGuidedComposeReceipt(a, d.JobID) {
		t.Fatal("single-host accepted a split bridge")
	}
	a.SplitNetwork = s.X.Network.ID
	svc.NetworkID = a.SplitNetwork
	if validGuidedComposeReceipt(a, d.JobID) {
		t.Fatal("service without ports joined a bridge")
	}
	svc.Metadata = &recoverytarget.LaunchServiceMetadata{Image: "app:1", Mounts: []recoverytarget.LaunchMount{}, Ports: []recoverytarget.LaunchPort{{HostPort: 18080, ContainerPort: 8080, Protocol: "tcp"}}}
	if !validGuidedComposeReceipt(a, d.JobID) || s.matchesApplicationPorts(a.ServicesEvidence) {
		t.Fatal("unapproved mapping or unusable bridge")
	}
	svc.BridgeID = ""
	if validGuidedComposeReceipt(a, d.JobID) {
		t.Fatal("missing bridge accepted")
	}
	svc.BridgeID = id
	second := *svc
	second.Service = "other"
	second.ContainerID = strings.Repeat("9", 64)
	second.BridgeID = strings.Repeat("6", 64)
	a.ServicesEvidence = append(a.ServicesEvidence, second)
	if validGuidedComposeReceipt(a, d.JobID) {
		t.Fatal("different project bridges accepted")
	}
}

func TestGuidedSplitRecheckIndependentOfMigration(t *testing.T) {
	d, r := readinessFixture(t)
	s, _ := splitFixture9()
	d.LaunchManifestDigest = s.ManifestDigest
	r.DatabaseScope = "database"
	r.Effects[0].SplitNetwork = s.X.Network.ID
	r.Effects[0].ServicesEvidence[0].NetworkID = s.X.Network.ID
	r.Split = &splitDeliveryReceipt{NodeID: s.Y.NodeID, Directory: s.Y.Directory, TargetDigest: s.digest(), NetworkID: s.Y.Network.ID, Verified: true, Workspace: true, Marker: s.ManifestDigest, Inspection: &GuidedDeliveryInspection{}, Payload: &GuidedPayloadReceipt{Identity: s.Y.Parent}, Publication: &GuidedPublicationReceipt{Identity: s.Y.Parent, FidelityLimited: new(true)}, PublicationDigest: s.ManifestDigest}
	r.Database = &GuidedLaunchEffectReceipt{Effect: guidedImportEffect(r.IntentDigest, s.Imports), PGIdentities: []string{s.ManifestDigest}, PGImported: []string{s.Imports[0].SHA256}, PGContainers: []string{s.ManifestDigest}}
	initial := guidedObservationSnapshot{plan: model.BackupAssetRecoveryPlan{TargetNodeID: 1, DatabaseTargetNodeID: 2, SelectionDigest: s.SelectionDigest}, delivery: d, receipts: r, job: model.BackupAssetRecoveryJob{State: string(JobStateNeedsAttention), FailureCategory: "guided_delivery_failed"}}
	if !s.readinessBound(initial) || splitFullFidelity(r.Split.Publication) {
		t.Fatal("timed-out split needs a readiness check but must not migrate")
	}
	ready := ProjectGuidedReadiness(JobStateNeedsAttention, initial.job.FailureCategory, readinessEncode(t, d, r))
	if ready == nil || ready.Status != "ready" || d.FailureCode != "readiness_timeout" {
		t.Fatal("latest readiness overwrote outcome or was lost")
	}
	initial.job.State = string(JobStateSucceeded)
	initial.delivery.Phase = "succeeded"
	initial.delivery.FailureCode = ""
	if !s.readinessBound(initial) {
		t.Fatal("fidelity-limited successful job cannot recheck")
	}
	r.Split.NetworkID = strings.Repeat("m", 25)
	if s.readinessBound(initial) {
		t.Fatal("changed network allowed")
	}
	r.Split.NetworkID = s.X.Network.ID
	r.Split.Pending = "cleanup"
	if s.readinessBound(initial) {
		t.Fatal("pending dispatch allowed")
	}
}
