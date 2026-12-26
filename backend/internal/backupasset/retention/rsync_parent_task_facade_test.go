package retention

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/backupasset/provider"
	"xirang/backend/internal/model"
	"xirang/backend/internal/task"
)

func TestManagedTaskRetentionSkipsOnlyUnsettledRsyncParent(t *testing.T) {
	db := newLifecycleCoordinatorTestDB(t)
	now := time.Date(2026, 8, 17, 15, 0, 0, 0, time.UTC)
	repositoryID, linkID, policyID := testOpaqueID(950), testOpaqueID(951), testOpaqueID(952)
	taskID := uint(77)
	seedRetentionUsersAndRepository(t, db, repositoryID)
	if err := db.Model(&model.BackupRepository{}).Where("id = ?", repositoryID).Update("provider_kind", backupasset.ProviderRsync).Error; err != nil {
		t.Fatal(err)
	}
	seedManagedTaskPolicyBinding(t, db, taskID, 91)
	if err := db.Create(&model.TaskRepositoryLink{ID: linkID, TaskID: &taskID, RepositoryID: repositoryID, TaskNameSnapshot: "managed task", NodeIDSnapshot: 1, NodeNameSnapshot: "node", PublicationMode: string(backupasset.PublicationVersionedHardlink), LinkedAt: now, CreatedAt: now, UpdatedAt: now}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.BackupRetentionPolicy{ID: policyID, ScopeKind: string(backupasset.RetentionPolicyScopeTaskLink), ScopeID: linkID, Revision: 1, RulesJSON: `{"version":1,"count":{"keep_latest":1}}`, Status: string(backupasset.RetentionPolicyActive), CreatedBy: 1, UpdatedBy: 1, CreatedAt: now, UpdatedAt: now}).Error; err != nil {
		t.Fatal(err)
	}
	pointIDs := []string{testOpaqueID(953), testOpaqueID(954), testOpaqueID(955)}
	for index, id := range pointIDs {
		point := newSelectionPoint(id, repositoryID, &taskID, now.Add(time.Duration(index)*time.Minute), 2)
		point.LineageJSON = testRetentionLineage(t, taskID, linkID, now)
		if err := db.Create(&point).Error; err != nil {
			t.Fatal(err)
		}
	}
	childID, attemptID := testOpaqueID(956), testOpaqueID(957)
	attempt := provider.RsyncTreeAttemptV1{RepositoryID: repositoryID, TaskRepositoryLinkID: linkID, RecoveryPointID: childID, AttemptID: attemptID, TaskID: taskID, TaskRunID: 1, PublicationMode: backupasset.PublicationVersionedHardlink, PointDeadlineAt: now.Add(time.Hour), ExpectedTaskRevision: 1, RepositoryMarkerDigest: strings.Repeat("a", 64), ManagedRootIdentityDigest: strings.Repeat("b", 64), ParentRecoveryPointID: pointIDs[0], ParentCommitDigest: strings.Repeat("c", 64), ParentManifestDigest: strings.Repeat("d", 64), StagingComponent: childID + "." + attemptID, FinalComponent: childID, CommandProfileVersion: 1, PreflightID: testOpaqueID(958), PreflightDigest: strings.Repeat("e", 64)}
	tagged, err := provider.EncodePublicationAttempt(provider.NewRsyncTreePublicationAttempt(attempt))
	if err != nil {
		t.Fatal(err)
	}
	payload, err := json.Marshal(struct {
		Version          int    `json:"version"`
		TaggedAttempt    string `json:"tagged_attempt"`
		ChildFenceDigest string `json:"child_fence_digest"`
	}{1, tagged, strings.Repeat("f", 64)})
	if err != nil {
		t.Fatal(err)
	}
	child := newSelectionPoint(childID, repositoryID, &taskID, now.Add(3*time.Minute), 2)
	child.State = string(backupasset.RecoveryPointPreparing)
	child.EncryptedProviderLocator = string(payload)
	if err := db.Create(&child).Error; err != nil {
		t.Fatal(err)
	}
	leases, err := backupasset.NewLeaseService(db, func() time.Time { return now }, backupasset.LeaseConfig{Duration: 5 * time.Minute, Heartbeat: time.Minute, AbsoluteDeadline: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	coordinator, err := NewCoordinator(CoordinatorDependencies{DB: db, Leases: leases, Holds: mustNewLifecycleHoldService(t, db, func() time.Time { return now }), Now: func() time.Time { return now }, LeaseOwnerID: "parent-batch"})
	if err != nil {
		t.Fatal(err)
	}
	policies, err := NewPolicyService(PolicyServiceDependencies{DB: db, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	facade, err := NewManagedTaskRetentionFacade(ManagedTaskRetentionFacadeDependencies{DB: db, Policies: policies, Coordinator: coordinator, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	if err := facade.EnforceManagedRetention(context.Background(), task.ManagedRecoveryPointRetentionRequest{TaskID: taskID, PolicyID: 91, RepositoryID: repositoryID, RecoveryPointIDs: pointIDs}); err != nil {
		t.Fatal(err)
	}
	assertLifecyclePointState(t, db, pointIDs[0], backupasset.RecoveryPointCommitted)
	assertLifecyclePointState(t, db, pointIDs[1], backupasset.RecoveryPointExpiring)
	assertLifecyclePointState(t, db, pointIDs[2], backupasset.RecoveryPointCommitted)
}
