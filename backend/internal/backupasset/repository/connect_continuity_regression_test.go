package repository

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"

	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/backupasset/provider"
	"xirang/backend/internal/backupasset/publication"
	"xirang/backend/internal/model"
)

func TestManualRsyncFirstConnectRejectsActiveRunsSQLite(t *testing.T) {
	testManualRsyncFirstConnectRejectsActiveRuns(t, newRepositoryTestDB)
}

func TestManualRsyncFirstConnectRejectsActiveRunsPostgres(t *testing.T) {
	testManualRsyncFirstConnectRejectsActiveRuns(t, func(t *testing.T) *gorm.DB {
		return openProducerRetentionIntegrationDB(t, "postgres")
	})
}

func testManualRsyncFirstConnectRejectsActiveRuns(t *testing.T, openDB func(*testing.T) *gorm.DB) {
	t.Helper()
	for _, status := range model.TaskRunActiveStatuses() {
		for _, duringProbe := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/during_probe_%t", status, duringProbe), func(t *testing.T) {
				ctx := context.Background()
				db := openDB(t)
				target := t.TempDir()
				if err := os.WriteFile(filepath.Join(target, "existing"), []byte("untouched"), 0600); err != nil {
					t.Fatal(err)
				}
				task := seedTask(t, db, "rsync", target, "")
				limits, err := provider.NewMetadataOperationLimits(time.Minute, 1<<20)
				if err != nil {
					t.Fatal(err)
				}
				adapter, err := provider.NewRsyncAdapter(provider.NewCursorCodec(backupasset.NewKeyring(db, time.Now), time.Now, time.Hour), limits, 100, time.Now)
				if err != nil {
					t.Fatal(err)
				}
				startRun := func() {
					t.Helper()
					run := model.TaskRun{TaskID: task.ID, NodeIDSnapshot: task.NodeID, Status: status, TriggerType: "manual"}
					if err := db.Create(&run).Error; err != nil {
						t.Fatal(err)
					}
				}
				if !duringProbe {
					startRun()
				}
				prober := &scriptedProber{probe: func(binding provider.AccessBinding) (provider.RepositoryObservation, error) {
					observation, err := adapter.Probe(ctx, binding, limits)
					if err == nil && duringProbe {
						startRun()
					}
					return observation, err
				}}
				service := newRepositoryServiceForTest(t, db, backupasset.ProviderRsync, prober)
				if _, err := service.Connect(ctx, ConnectRequest{TaskID: task.ID}, RequestContext{}); !errors.Is(err, backupasset.ErrConflict) {
					t.Fatalf("active %s connect error=%v", status, err)
				}
				if got := autoLinkIntegrationCounts(t, db); got != [4]int64{} {
					t.Fatalf("rejected connect created rows: %v", got)
				}
				data, err := os.ReadFile(filepath.Join(target, "existing"))
				if err != nil || string(data) != "untouched" {
					t.Fatalf("existing content=%q error=%v", data, err)
				}
			})
		}
	}
}

func TestManualRsyncReconnectPermitsActiveRun(t *testing.T) {
	ctx := context.Background()
	db := newRepositoryTestDB(t)
	task := seedTask(t, db, "rsync", t.TempDir(), "")
	service := newRepositoryServiceForTest(t, db, backupasset.ProviderRsync, scopedObservationProber(backupasset.ProviderRsync))
	first, err := service.Connect(ctx, ConnectRequest{TaskID: task.ID}, RequestContext{})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.TaskRun{TaskID: task.ID, NodeIDSnapshot: task.NodeID, Status: model.TaskRunStatusRunning, TriggerType: "manual"}).Error; err != nil {
		t.Fatal(err)
	}
	repeated, err := service.Connect(ctx, ConnectRequest{TaskID: task.ID}, RequestContext{})
	if err != nil || repeated.Repository.ID != first.Repository.ID || repeated.MutablePoint == nil || repeated.MutablePoint.ID != first.MutablePoint.ID {
		t.Fatalf("existing link reconnect: first=%+v repeated=%+v error=%v", first, repeated, err)
	}
}

// The three unlinked trees mirror the affected historical Rsync tasks: prior
// verified runs exist, but none has granted automatic association authority.
func TestExplicitRsyncConnectRestoresOnlySelectedLegacyTask(t *testing.T) {
	for _, enabled := range []bool{true, false} {
		t.Run(fmt.Sprintf("managed_%t", enabled), func(t *testing.T) {
			ctx := context.Background()
			db := autoLinkIntegrationDB(t)
			now := time.Now().UTC()
			mode := publication.AdmissionManaged
			if !enabled {
				mode = publication.AdmissionRollbackSafe
			}
			pub := newPublicationFixtureWithDB(t, db, enabled, mode, now)
			limits, err := provider.NewMetadataOperationLimits(time.Minute, 1<<20)
			if err != nil {
				t.Fatal(err)
			}
			adapter, err := provider.NewRsyncAdapter(provider.NewCursorCodec(backupasset.NewKeyring(db, time.Now), time.Now, time.Hour), limits, 100, time.Now)
			if err != nil {
				t.Fatal(err)
			}
			registry := provider.NewRegistry()
			if err := registry.Register(backupasset.ProviderRsync, provider.Registration{Prober: adapter}); err != nil {
				t.Fatal(err)
			}
			connect, err := NewService(Dependencies{DB: db, Foundation: enabledFoundation(), Registry: registry})
			if err != nil {
				t.Fatal(err)
			}
			connect.SetAutoConnectAdmission(func(context.Context, *gorm.DB) error { return nil })
			pub.service.SetBootstrapRepository(connect)

			root := t.TempDir()
			tasks := make([]model.Task, 4)
			runs := make([]model.TaskRun, 4)
			fileInfo := make([]os.FileInfo, 4)
			for i, name := range []string{"already-linked", "RSSHub", "TTRSS", "Asspp"} {
				target := filepath.Join(root, name)
				if err := os.Mkdir(target, 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(target, "existing"), []byte(name+" original\n"), 0600); err != nil {
					t.Fatal(err)
				}
				fileInfo[i], err = os.Stat(filepath.Join(target, "existing"))
				if err != nil {
					t.Fatal(err)
				}
				tasks[i] = seedTask(t, db, "rsync", target, "")
				if i == 0 {
					if err := db.Model(&model.Node{}).Where("id = ?", tasks[i].NodeID).Update("host", "").Error; err != nil {
						t.Fatal(err)
					}
				} else {
					tasks[i].NodeID = tasks[0].NodeID
					if err := db.Model(&tasks[i]).Update("node_id", tasks[0].NodeID).Error; err != nil {
						t.Fatal(err)
					}
				}
				if err := db.First(&tasks[i].Node, tasks[i].NodeID).Error; err != nil {
					t.Fatal(err)
				}
				finished := now.Add(-time.Hour)
				old := model.TaskRun{TaskID: tasks[i].ID, NodeIDSnapshot: tasks[i].NodeID, TriggerType: "manual", Status: model.TaskRunStatusSuccess, FinishedAt: &finished, BackupGenerationState: model.TaskRunGenerationStateVerified, BackupConfigFingerprint: model.TaskRunBackupConfigFingerprint(tasks[i])}
				if err := db.Create(&old).Error; err != nil {
					t.Fatal(err)
				}
				if i == 3 {
					for range 4 {
						failed := model.TaskRun{TaskID: tasks[i].ID, NodeIDSnapshot: tasks[i].NodeID, TriggerType: "manual", Status: model.TaskRunStatusFailed, FinishedAt: &finished, BackupGenerationState: model.TaskRunGenerationStateNoStart, LastError: "admission blocked before write"}
						if err := db.Create(&failed).Error; err != nil {
							t.Fatal(err)
						}
					}
				}
				runs[i] = old
			}
			first, err := connect.Connect(ctx, ConnectRequest{TaskID: tasks[0].ID}, RequestContext{})
			if err != nil {
				t.Fatal(err)
			}
			seedManagedHistoryPoint(t, db, strings.Repeat("9", 32), pub.repository.ID, backupasset.PointNativeSnapshot, backupasset.RecoveryPointCommitted, now)
			var beforeRuns []model.TaskRun
			if err := db.Order("id").Find(&beforeRuns).Error; err != nil {
				t.Fatal(err)
			}
			before := autoLinkIntegrationCounts(t, db)
			var grantCount int64
			if err := db.Model(&autoLinkGrant{}).Count(&grantCount).Error; err != nil || grantCount != 0 {
				t.Fatalf("unexpected automatic grants=%d error=%v", grantCount, err)
			}
			if err := connect.AutoConnect(ctx); err != nil {
				t.Fatal(err)
			}
			if got := autoLinkIntegrationCounts(t, db); got != before {
				t.Fatalf("automatic association without grants: before=%v after=%v", before, got)
			}

			prepare := func(index int, allowed bool, reason string) {
				t.Helper()
				run := publication.Run{Task: tasks[index], TaskRunID: runs[index].ID, Trigger: "manual", StartedAt: now, Audit: backupasset.PublicationAuditContext{Actor: backupasset.AuditActor{UserID: 1, Username: "admin", Role: "admin"}, CorrelationID: "continuity"}}
				execution, err := pub.service.Prepare(ctx, run)
				if !allowed {
					var blocked *backupasset.LegacyFallbackBlockedError
					if execution != nil || !errors.As(err, &blocked) || blocked.Reason != reason {
						t.Fatalf("task %d prepare execution=%v error=%v, want block %s", index, execution, err, reason)
					}
					return
				}
				if err != nil {
					t.Fatalf("task %d prepare: %v", index, err)
				}
				if execution.Mode() != publication.ModeCompatibility || execution.Attempt() != nil {
					t.Fatalf("task %d execution=%s attempt=%v", index, execution.Mode(), execution.Attempt())
				}
				if err := execution.CompleteCompatibility(ctx); err != nil {
					t.Fatal(err)
				}
			}
			prepare(0, true, "")
			for i := 1; i < 4; i++ {
				prepare(i, false, "installation_managed_history")
			}

			// A failed probe for one tree must not prevent connecting another.
			missing := tasks[1].RsyncTarget
			if err := os.Rename(missing, missing+"-offline"); err != nil {
				t.Fatal(err)
			}
			if _, err := connect.Connect(ctx, ConnectRequest{TaskID: tasks[1].ID}, RequestContext{}); err == nil {
				t.Fatal("missing directory was connected")
			}
			if got := autoLinkIntegrationCounts(t, db); got != before {
				t.Fatalf("failed probe changed association rows: %v -> %v", before, got)
			}
			if !enabled {
				disabled, err := NewService(Dependencies{DB: db, Foundation: backupasset.NewFoundationService(completeRepositoryFoundationSettings(false)), Registry: registry})
				if err != nil {
					t.Fatal(err)
				}
				if _, err := disabled.Connect(ctx, ConnectRequest{TaskID: tasks[1].ID}, RequestContext{}); !errors.Is(err, backupasset.ErrCapabilityUnavailable) {
					t.Fatalf("disabled connect error=%v", err)
				}
			}
			linked := map[int]string{0: first.Repository.ID}
			for _, index := range []int{2, 1, 3} {
				result, err := connect.Connect(ctx, ConnectRequest{TaskID: tasks[index].ID}, RequestContext{})
				if err != nil {
					t.Fatalf("connect task %d: %v", index, err)
				}
				if result.MutablePoint == nil || result.MutablePoint.RepositoryID != result.Repository.ID || result.MutablePoint.Semantics != backupasset.PointMutableHead || result.MutablePoint.State != backupasset.RecoveryPointObserved {
					t.Fatalf("task %d unexpected mutable point: %+v", index, result.MutablePoint)
				}
				var link model.TaskRepositoryLink
				if err := db.Where("task_id = ? AND unlinked_at IS NULL", tasks[index].ID).First(&link).Error; err != nil || link.RepositoryID != result.Repository.ID || link.PublicationMode != string(backupasset.PublicationLegacyMutable) {
					t.Fatalf("task %d unexpected link: %+v error=%v", index, link, err)
				}
				for other, id := range linked {
					if result.Repository.ID == id {
						t.Fatalf("tasks %d and %d share repository", index, other)
					}
				}
				linked[index] = result.Repository.ID
				for i := range tasks {
					_, ok := linked[i]
					if ok {
						prepare(i, true, "")
					} else {
						prepare(i, false, "installation_managed_history")
					}
				}
				if got := autoLinkIntegrationCounts(t, db); got != [4]int64{before[0] + int64(len(linked)-1), before[1] + int64(len(linked)-1), before[2] + int64(len(linked)-1), before[3] + int64(len(linked)-1)} {
					t.Fatalf("task %d association counts=%v", index, got)
				}
				if index == 2 {
					repeated, err := connect.Connect(ctx, ConnectRequest{TaskID: tasks[index].ID}, RequestContext{})
					if err != nil || repeated.Repository.ID != result.Repository.ID || repeated.MutablePoint == nil || repeated.MutablePoint.ID != result.MutablePoint.ID {
						t.Fatalf("repeat connect changed association: first=%+v repeated=%+v error=%v", result, repeated, err)
					}
					if got := autoLinkIntegrationCounts(t, db); got != [4]int64{before[0] + 1, before[1] + 1, before[2] + 1, before[3] + 1} {
						t.Fatalf("repeat connect changed counts: %v", got)
					}
					if err := os.Rename(missing+"-offline", missing); err != nil {
						t.Fatal(err)
					}
				}
			}
			if err := db.Model(&autoLinkGrant{}).Count(&grantCount).Error; err != nil || grantCount != 0 {
				t.Fatalf("explicit connect created automatic grants=%d error=%v", grantCount, err)
			}
			var firstLink model.TaskRepositoryLink
			if err := db.Where("task_id = ? AND unlinked_at IS NULL", tasks[0].ID).First(&firstLink).Error; err != nil || firstLink.RepositoryID != first.Repository.ID {
				t.Fatalf("existing link changed: %+v, %v", firstLink, err)
			}
			var afterRuns []model.TaskRun
			if err := db.Order("id").Find(&afterRuns).Error; err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(beforeRuns, afterRuns) {
				t.Fatal("connect or prepare altered historical run records")
			}
			for i, name := range []string{"already-linked", "RSSHub", "TTRSS", "Asspp"} {
				data, err := os.ReadFile(filepath.Join(tasks[i].RsyncTarget, "existing"))
				if err != nil || string(data) != name+" original\n" {
					t.Fatalf("task %d original data=%q error=%v", i, data, err)
				}
				info, err := os.Stat(filepath.Join(tasks[i].RsyncTarget, "existing"))
				if err != nil || info.Mode() != fileInfo[i].Mode() || !info.ModTime().Equal(fileInfo[i].ModTime()) {
					t.Fatalf("task %d file metadata changed: before=%v after=%v error=%v", i, fileInfo[i], info, err)
				}
				entries, err := os.ReadDir(tasks[i].RsyncTarget)
				if err != nil || len(entries) != 1 || entries[0].Name() != "existing" {
					t.Fatalf("task %d directory changed: %v error=%v", i, entries, err)
				}
			}
			// An explicit legacy connection is not authority to bypass managed history
			// subsequently found on that very repository.
			seedManagedHistoryPoint(t, db, strings.Repeat("8", 32), linked[1], backupasset.PointXirangManifest, backupasset.RecoveryPointFailed, now)
			prepare(1, false, "repository_managed_history")
			prepare(2, true, "")
			lease := model.RecoveryPointLease{
				ID: strings.Repeat("a", 32), RecoveryPointID: strings.Repeat("9", 32), HolderType: string(backupasset.LeaseHolderPointPublication),
				OwnerID: "continuity-test", AttemptID: strings.Repeat("b", 32), FenceToken: strings.Repeat("c", 64),
				Status: string(backupasset.LeaseActive), LeaseExpiresAt: now.Add(time.Minute), AbsoluteDeadline: now.Add(time.Hour),
				LastHeartbeatAt: now, CreatedAt: now, UpdatedAt: now,
			}
			if err := db.Create(&lease).Error; err != nil {
				t.Fatal(err)
			}
			prepare(0, false, "active_publication_lease")
			prepare(2, false, "active_publication_lease")
		})
	}
}
