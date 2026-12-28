package repository

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/backupasset/provider"
	"xirang/backend/internal/backupasset/publication"
	"xirang/backend/internal/model"
)

func TestIsolatedRsyncMissingGrantClassification(t *testing.T) {
	if !isolatedRsyncIdentitySupported() {
		t.Skip("isolated Rsync identity is unavailable")
	}
	for _, enabled := range []bool{false, true} {
		for _, scenario := range []string{"missing grant", "demoted grant actor", "missing capture layout", "probe failure", "identity conflict", "active lease"} {
			t.Run(map[bool]string{false: "disabled", true: "managed"}[enabled]+"/"+scenario, func(t *testing.T) {
				db := autoLinkIntegrationDB(t)
				mode := publication.AdmissionRollbackSafe
				if enabled {
					mode = publication.AdmissionManaged
				}
				fixture := newPublicationFixtureWithDB(t, db, enabled, mode, time.Now().UTC())
				fixture.connectExactLegacyRsyncBinding(t)
				if err := db.Delete(&fixture.repository).Error; err != nil {
					t.Fatal(err)
				}
				var protected model.TaskRepositoryLink
				if err := db.Where("task_id = ?", fixture.task.ID).First(&protected).Error; err != nil {
					t.Fatal(err)
				}
				seedManagedHistoryPoint(t, db, strings.Repeat("9", 32), protected.RepositoryID, backupasset.PointXirangManifest, backupasset.RecoveryPointCommitted, fixture.now)
				target := filepath.Join(t.TempDir(), "target")
				taskEntity := seedTask(t, db, "rsync", target, "")
				if err := db.Model(&taskEntity).Update("rsync_source", "/source/").Error; err != nil {
					t.Fatal(err)
				}
				if err := db.Preload("Node").First(&taskEntity, taskEntity.ID).Error; err != nil {
					t.Fatal(err)
				}
				taskEntity.RsyncCaptureLayout = model.TaskRunCaptureLayoutDirectoryRoot
				run := model.TaskRun{TaskID: taskEntity.ID, NodeIDSnapshot: taskEntity.NodeID, ExecutorTypeSnapshot: "rsync", TriggerType: "manual", Status: model.TaskRunStatusRunning, BackupConfigFingerprint: model.TaskRunBackupConfigFingerprint(taskEntity)}
				if err := db.Create(&run).Error; err != nil {
					t.Fatal(err)
				}
				if scenario != "missing grant" {
					autoLinkIntegrationGrant(t, db, taskEntity.ID, 1)
				}
				if scenario == "demoted grant actor" {
					if err := db.Model(&model.User{}).Where("id = ?", 1).Update("role", "viewer").Error; err != nil {
						t.Fatal(err)
					}
				}
				if scenario == "missing capture layout" {
					taskEntity.RsyncCaptureLayout = ""
				}
				if scenario == "identity conflict" {
					if err := os.Mkdir(target, 0700); err != nil {
						t.Fatal(err)
					}
				}
				prober := scopedObservationProber(backupasset.ProviderRsync)
				probeErr := errors.New("temporary probe failure")
				if scenario == "probe failure" {
					prober.probe = func(provider.AccessBinding) (provider.RepositoryObservation, error) {
						return provider.RepositoryObservation{}, probeErr
					}
				}
				repository, _ := autoLinkIntegrationService(t, db, backupasset.ProviderRsync, prober)
				fixture.service.SetBootstrapRepository(repository)
				if scenario == "active lease" {
					lease := model.RecoveryPointLease{ID: strings.Repeat("8", 32), RecoveryPointID: strings.Repeat("9", 32), Status: string(backupasset.LeaseActive), HolderType: string(backupasset.LeaseHolderPointPublication), OwnerID: "owner", AttemptID: strings.Repeat("7", 32), FenceToken: strings.Repeat("6", 64), LeaseExpiresAt: fixture.now.Add(time.Hour), AbsoluteDeadline: fixture.now.Add(time.Hour), LastHeartbeatAt: fixture.now}
					if err := db.Create(&lease).Error; err != nil {
						t.Fatal(err)
					}
				}
				request := publication.Run{Task: taskEntity, TaskRunID: run.ID, Audit: backupasset.PublicationAuditContext{Actor: backupasset.AuditActor{UserID: 1, Role: "admin"}, CorrelationID: "retry-classification"}}
				if scenario == "identity conflict" {
					if err := fixture.service.authorizeIsolatedRsyncBackup(context.Background(), request); !errors.Is(err, backupasset.ErrConflict) {
						t.Fatalf("expected target identity conflict, got %v", err)
					}
				}
				if scenario == "probe failure" {
					if err := fixture.service.authorizeIsolatedRsyncBackup(context.Background(), request); !errors.Is(err, probeErr) {
						t.Fatalf("expected probe failure, got %v", err)
					}
				}
				execution, err := fixture.service.Prepare(context.Background(), request)
				if err == nil {
					_ = execution.CompleteCompatibility(context.Background())
					t.Fatal("unsafe legacy fallback was admitted")
				}
				var blocked *backupasset.LegacyFallbackBlockedError
				if !errors.As(err, &blocked) || !errors.Is(err, backupasset.ErrForbidden) || err.Error() != (&backupasset.LegacyFallbackBlockedError{}).Error() {
					t.Fatalf("public block changed: %v", err)
				}
				wantMissing := scenario == "missing grant"
				if got := errors.Is(err, backupasset.ErrIsolatedRsyncGrantMissing); got != wantMissing {
					t.Fatalf("missing grant=%v want %v, reason=%s err=%v", got, wantMissing, blocked.Reason, err)
				}
				if scenario == "probe failure" && prober.calls == 0 {
					t.Fatal("probe failure was not exercised")
				}
				if scenario == "active lease" && blocked.Reason != "active_publication_lease" {
					t.Fatalf("lease reason=%q", blocked.Reason)
				}
			})
		}
	}
}
