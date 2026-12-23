package recovery

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/backupasset/provider"
	"xirang/backend/internal/backupsource"
	"xirang/backend/internal/model"
	"xirang/backend/internal/secure"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func TestComposedNamespaceRequiresExactCommittedEvidence(t *testing.T) {
	testCommittedNamespace(t, true)
}

func TestRsyncNamespaceRequiresExactCommittedEvidence(t *testing.T) {
	testCommittedNamespace(t, false)
}

func testCommittedNamespace(t *testing.T, composed bool) {
	t.Setenv("APP_ENV", "development")
	t.Setenv("DATA_ENCRYPTION_KEY", "composed-namespace-test-key")
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "points.sqlite")), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&model.RecoveryPoint{}); err != nil {
		t.Fatal(err)
	}
	repo, pointID, attemptID := strings.Repeat("a", 32), strings.Repeat("b", 32), strings.Repeat("c", 32)
	fence := strings.Repeat("d", 64)
	taskID, runID := uint(1), uint(2)
	attempt := provider.RsyncTreeAttemptV1{RepositoryID: repo, RecoveryPointID: pointID, TaskRepositoryLinkID: strings.Repeat("e", 32), AttemptID: attemptID, TaskID: taskID, TaskRunID: runID, PublicationMode: backupasset.PublicationVersionedFullCopy, PointDeadlineAt: time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC), ExpectedTaskRevision: 1, RepositoryMarkerDigest: strings.Repeat("a", 64), ManagedRootIdentityDigest: strings.Repeat("b", 64), StagingComponent: pointID + "." + attemptID, FinalComponent: pointID, CommandProfileVersion: 1, PreflightID: strings.Repeat("f", 32), PreflightDigest: strings.Repeat("c", 64)}
	tagged, err := provider.EncodePublicationAttempt(provider.NewRsyncTreePublicationAttempt(attempt))
	if err != nil {
		t.Fatal(err)
	}
	plain, err := backupsource.EncodeNamespaceEnvelope(backupsource.NamespaceEnvelope{Version: 1, RepositoryID: repo, RecoveryPointID: pointID, TaskID: taskID, TaskRunID: runID, TaggedAttempt: tagged, FenceDigest: fence, Evidence: backupsource.NamespaceEvidence{Operands: []backupsource.NamespaceOperand{{Kind: backupsource.KindFiles, Path: "/source", FilesystemIDs: []uint64{1}}}}})
	if err != nil {
		t.Fatal(err)
	}
	sealed, err := secure.EncryptString(plain)
	if err != nil {
		t.Fatal(err)
	}
	locator, err := json.Marshal(map[string]string{"tagged_attempt": tagged, "child_fence_digest": fence})
	if err != nil {
		t.Fatal(err)
	}
	point := model.RecoveryPoint{ID: pointID, RepositoryID: repo, ProducingTaskID: &taskID, ProducingTaskRunID: &runID, ComposedSource: true, State: "committed", PointRevision: 1, EncryptedProviderLocator: string(locator), EncryptedSourceNamespace: sealed, Semantics: "snapshot", ImmutabilityLevel: "xirang_managed", PhysicalAvailability: "available", HoldState: "none"}
	column := "encrypted_source_namespace"
	if !composed {
		point.ComposedSource = false
		point.Semantics = string(backupasset.PointXirangManifest)
		point.EncryptedSourceNamespace = ""
		point.EncryptedRsyncNamespace = &sealed
		column = "encrypted_rsync_namespace"
	}
	if err := db.Create(&point).Error; err != nil {
		t.Fatal(err)
	}
	request := recoverySourceNamespaceRequest{sourceRef: provider.RsyncRestoreSourceRef{RepositoryID: repo, RecoveryPointID: pointID}, producingTaskID: taskID, composedSource: true, repositoryBindingRevision: "binding", provenanceRevision: "provenance"}
	request.composedSource, request.offlineRsync = composed, !composed
	durable := newRecoverySourceNamespaceGORMDurable(time.Now)
	var captured recoverySourceNamespaceSnapshot
	load := func() error {
		return db.Transaction(func(tx *gorm.DB) error {
			var err error
			captured, err = durable.CaptureRecoverySourceNamespaceTx(context.Background(), tx, request)
			return err
		})
	}
	if err := load(); err != nil || captured.namespaceDigest == "" {
		t.Fatalf("exact proof: %v", err)
	}
	// Keep the authenticated envelope intact so each rejection proves the
	// committed row's identity is checked independently of missing evidence.
	for _, tc := range []struct {
		name, column      string
		invalid, original any
	}{
		{"wrong classification", "composed_source", !composed, composed},
		{"missing evidence", column, "", sealed},
		{"uncommitted", "state", "verifying", "committed"},
		{"wrong task", "producing_task_id", uint(9), taskID},
		{"missing run", "producing_task_run_id", uint(0), runID},
	} {
		t.Run(tc.name, func(t *testing.T) {
			update := func(value any) {
				t.Helper()
				if err := db.Model(&model.RecoveryPoint{}).Where("id = ?", pointID).UpdateColumn(tc.column, value).Error; err != nil {
					t.Fatal(err)
				}
			}
			update(tc.invalid)
			if err := load(); err == nil {
				t.Fatal("accepted changed committed point identity")
			}
			update(tc.original)
			if err := load(); err != nil {
				t.Fatalf("restored committed point: %v", err)
			}
		})
	}
	if err := db.Model(&model.RecoveryPoint{}).Where("id = ?", pointID).UpdateColumn(column, sealed[:len(sealed)-1]+"!").Error; err != nil {
		t.Fatal(err)
	}
	if err := load(); err == nil {
		t.Fatal("accepted tampered evidence")
	}
	other, err := backupsource.EncodeNamespaceEnvelope(backupsource.NamespaceEnvelope{Version: 1, RepositoryID: repo, RecoveryPointID: strings.Repeat("9", 32), TaskID: taskID, TaskRunID: runID, TaggedAttempt: tagged, FenceDigest: fence, Evidence: backupsource.NamespaceEvidence{Operands: []backupsource.NamespaceOperand{}}})
	if err != nil {
		t.Fatal(err)
	}
	swapped, err := secure.EncryptString(other)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&model.RecoveryPoint{}).Where("id = ?", pointID).UpdateColumn(column, swapped).Error; err != nil {
		t.Fatal(err)
	}
	if err := load(); err == nil {
		t.Fatal("accepted evidence from another point")
	}
}
