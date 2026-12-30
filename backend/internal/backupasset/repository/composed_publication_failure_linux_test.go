package repository

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/backupasset/provider"
	"xirang/backend/internal/backupsource"
	"xirang/backend/internal/model"
	"xirang/backend/internal/task"

	"gorm.io/gorm"
)

type replaceRootAfterCapture struct{ provider.PublicationStrategy }

func (s replaceRootAfterCapture) Prepare(ctx context.Context, request provider.PublicationPrepareRequest) (provider.PreparedPublication, error) {
	if err := replaceBoundRoot(request.RsyncTreeInput.ManagedRoot); err != nil {
		return provider.PreparedPublication{}, err
	}
	return s.PublicationStrategy.Prepare(ctx, request)
}

func replaceBoundRoot(root string) error {
	// Retain the authenticated marker and children, replacing only the bound directory.
	old := root + ".original"
	if err := os.Rename(root, old); err != nil {
		return err
	}
	return os.CopyFS(root, os.DirFS(old))
}

func TestComposedPublicationRejectsChangedRepository(t *testing.T) {
	if _, err := exec.LookPath("rsync"); err != nil {
		t.Skip("rsync not installed")
	}
	for _, tc := range []struct{ name, want string }{
		{"replaced root", "仓库根身份不匹配"},
		{"missing staging", "无法验证仓库根身份（仓库目录不存在）"},
		{"after capture", "仓库根身份不匹配"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, setup, configured, source := composedSetupFixture(t)
			serializeFirstBackupTestDB(t, db)
			prepareComposedPublicationTables(t, db)
			if err := os.WriteFile(filepath.Join(source, "data"), []byte("fixture"), 0600); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			if err := setup.ActivateComposedBackup(ctx, configured.ID, composedRevision(configured), RequestContext{}); err != nil {
				t.Fatal(err)
			}
			strategy, err := provider.NewLocalRsyncTreePublicationStrategy(time.Now)
			if err != nil {
				t.Fatal(err)
			}
			late := tc.name == "after capture"
			if late {
				strategy = replaceRootAfterCapture{strategy}
			}
			manager, _ := composedManagerWithStrategy(t, db, setup, nil, strategy)
			if err := manager.Resume(configured.ID); err != nil {
				t.Fatal(err)
			}
			root := configured.RsyncTarget
			switch tc.name {
			case "replaced root":
				err = replaceBoundRoot(root)
			case "missing staging":
				err = os.Remove(filepath.Join(root, "staging"))
			}
			if err != nil {
				t.Fatal(err)
			}
			run, point := runFailedComposedPublication(t, ctx, manager, db, configured.ID)
			if (point.EncryptedSourceNamespace != "") != late || point.State != string(backupasset.RecoveryPointFailed) || point.CapturedAt != nil || point.CommittedAt != nil || point.ManifestDigest != "" {
				t.Fatalf("unexpected capture or publication state: run=%s point=%s proof=%t", run.Status, point.State, point.EncryptedSourceNamespace != "")
			}
			for _, dir := range []string{"points", "staging"} {
				entries, err := os.ReadDir(filepath.Join(root, dir))
				if tc.name == "missing staging" && dir == "staging" && os.IsNotExist(err) {
					continue
				}
				if err != nil || len(entries) != 0 || (tc.name == "missing staging" && dir == "staging") {
					t.Fatalf("unexpected repository change under %s: %v", dir, err)
				}
			}
			var lease model.RecoveryPointLease
			if err := db.First(&lease, "recovery_point_id = ?", point.ID).Error; err != nil || lease.Status != string(backupasset.LeaseReleased) {
				t.Fatalf("preparation lease not released: %s %v", lease.Status, err)
			}
			diagnostic := model.DecodeTaskRunDiagnostic(run.DiagnosticJSON)
			if diagnostic == nil || diagnostic.Stage != "preparation" || diagnostic.Reason != "preparation_failed" ||
				(late && diagnostic.WriteStarted != nil) || (!late && (diagnostic.WriteStarted == nil || *diagnostic.WriteStarted)) {
				t.Fatalf("invalid preparation diagnostic: %+v", diagnostic)
			}
			if !strings.Contains(run.LastError, tc.want) || strings.Contains(run.LastError, root) {
				t.Fatalf("expected safe preparation diagnosis %q, got %q", tc.want, run.LastError)
			}
		})
	}
}

func runFailedComposedPublication(t *testing.T, ctx context.Context, manager *task.Manager, db *gorm.DB, id uint) (model.TaskRun, model.RecoveryPoint) {
	t.Helper()
	runID, err := manager.TriggerManualBackup(ctx, id, 1, "admin")
	if err != nil {
		t.Fatal(err)
	}
	poll := time.NewTicker(15 * time.Millisecond)
	defer poll.Stop()
	var run model.TaskRun
	for run.FinishedAt == nil {
		select {
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-poll.C:
			if err := db.First(&run, runID).Error; err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := manager.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	var point model.RecoveryPoint
	if err := db.Where("producing_task_run_id = ?", runID).First(&point).Error; err != nil {
		t.Fatal(err)
	}
	var stored model.Task
	if err := db.First(&stored, id).Error; err != nil {
		t.Fatal(err)
	}
	if run.Status != model.TaskRunStatusFailed || stored.LastError != run.LastError {
		t.Fatalf("unexpected task outcome: status=%s proof=%t", run.Status, point.EncryptedSourceNamespace != "")
	}
	return run, point
}

type lostRsyncCommitReceipt struct{ provider.PublicationStrategy }

func (lostRsyncCommitReceipt) RecordCommit(context.Context, provider.PreparedPublication, provider.ProviderExecutionResult) (provider.ProviderCommit, error) {
	return provider.ProviderCommit{}, errors.New("FAKE_PRIVATE_RECEIPT")
}

func TestComposedPublicationReconcilesLostCommitReceipt(t *testing.T) {
	for _, binary := range []string{"rsync", "python3"} {
		if _, err := exec.LookPath(binary); err != nil {
			t.Skipf("%s not installed", binary)
		}
	}
	t.Run("provider receipt", func(t *testing.T) { testLostRsyncReceipt(t, false) })
	t.Run("core persistence", func(t *testing.T) { testLostRsyncReceipt(t, true) })
}

func testLostRsyncReceipt(t *testing.T, failPersistence bool) {
	t.Helper()
	db, setup, configured, source := composedSetupFixture(t)
	serializeFirstBackupTestDB(t, db)
	prepareComposedPublicationTables(t, db)
	path := filepath.Join(source, "state.db")
	live, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = live.Close() })
	if _, err := live.Exec("PRAGMA journal_mode=WAL; CREATE TABLE events (id INTEGER); INSERT INTO events VALUES (42)"); err != nil {
		t.Fatal(err)
	}
	sources, err := backupsource.Encode(backupsource.Config{Version: 1, Sources: []backupsource.Source{
		{ID: "files", Kind: backupsource.KindFiles, Path: source, Output: "app"},
		{ID: "db", Kind: backupsource.KindSQLite, Path: path, Output: "app/state.db"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&configured).Update("backup_sources_json", sources).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Preload("Node").First(&configured, configured.ID).Error; err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err := setup.ActivateComposedBackup(ctx, configured.ID, composedRevision(configured), RequestContext{}); err != nil {
		t.Fatal(err)
	}
	strategy, err := provider.NewLocalRsyncTreePublicationStrategy(time.Now)
	if err != nil {
		t.Fatal(err)
	}
	var publicationStrategy provider.PublicationStrategy = lostRsyncCommitReceipt{strategy}
	if failPersistence {
		publicationStrategy = strategy
		if err := db.Exec(`CREATE TRIGGER fail_rsync_receipt BEFORE UPDATE OF state ON recovery_points
			WHEN NEW.state = 'verifying' BEGIN SELECT RAISE(ABORT, 'FAKE_PRIVATE_RECEIPT'); END`).Error; err != nil {
			t.Fatal(err)
		}
	}
	manager, publisher := composedManagerWithStrategy(t, db, setup, nil, publicationStrategy)
	if err := manager.Resume(configured.ID); err != nil {
		t.Fatal(err)
	}
	run, point := runFailedComposedPublication(t, ctx, manager, db, configured.ID)
	if failPersistence {
		if err := db.Exec(`DROP TRIGGER fail_rsync_receipt`).Error; err != nil {
			t.Fatal(err)
		}
	}
	var retries int64
	if err := db.Model(&model.TaskRunEffect{}).Where("task_run_id = ? AND effect_type = ?", run.ID, model.TaskRunEffectTypeRetry).Count(&retries).Error; err != nil || retries != 0 {
		t.Fatalf("unconfirmed copy scheduled retries: %d, err=%v", retries, err)
	}
	if run.LastError != "Rsync 传输已结束，恢复点提交未确认" || point.State != string(backupasset.RecoveryPointPreparing) || point.EncryptedSourceNamespace == "" {
		t.Fatalf("unexpected lost receipt outcome: %s %s", run.LastError, point.State)
	}
	if diagnostic := model.DecodeTaskRunDiagnostic(run.DiagnosticJSON); diagnostic == nil || diagnostic.Stage != "verification" || diagnostic.Reason != "publication_unconfirmed" {
		t.Fatalf("missing recovery guidance: %+v", diagnostic)
	}
	if _, err := publisher.ProcessPoint(ctx, point.ID); !errors.Is(err, backupasset.ErrPublicationInProgress) {
		t.Fatalf("live lease was not respected: %v", err)
	}
	if err := db.Model(&model.RecoveryPointLease{}).Where("recovery_point_id = ?", point.ID).Update("lease_expires_at", time.Now().UTC().Add(-time.Second)).Error; err != nil {
		t.Fatal(err)
	}
	for _, state := range []backupasset.RecoveryPointState{backupasset.RecoveryPointVerifying, backupasset.RecoveryPointCommitted} {
		outcome, err := publisher.ProcessPoint(ctx, point.ID)
		if err != nil || outcome.State != state || !outcome.ProviderCommitRecorded {
			t.Fatalf("reconcile: %s %v", outcome.State, err)
		}
	}
	copyPath := filepath.Join(configured.RsyncTarget, "points", point.ID, "tree", "app", "state.db")
	snapshot, err := sql.Open("sqlite3", "file:"+copyPath+"?mode=ro&immutable=1")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = snapshot.Close() }()
	var got int
	if err := snapshot.QueryRow("SELECT id FROM events").Scan(&got); err != nil || got != 42 {
		t.Fatalf("reconciled snapshot lost committed WAL row: %d %v", got, err)
	}
}
