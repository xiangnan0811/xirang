package repository

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/backupsource"
	"xirang/backend/internal/model"
	"xirang/backend/internal/task/scheduler"
)

func TestComposedPostgresRotationAndCronPublication(t *testing.T) {
	container := os.Getenv("TEST_COMPOSED_POSTGRES_CONTAINER")
	if container == "" {
		t.Skip("Docker PostgreSQL fixture not configured")
	}
	if strings.HasPrefix(container, "-") {
		t.Fatal("invalid Docker PostgreSQL fixture")
	}
	db, setup, configured, files := composedSetupFixture(t)
	prepareComposedPublicationTables(t, db)
	suffix, err := backupasset.NewOpaqueID()
	if err != nil {
		t.Fatal(err)
	}
	name := "composed_" + suffix
	role := "reader_" + suffix
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	psql := func(ctx context.Context, database, statement string) {
		t.Helper()
		cmd := exec.CommandContext(ctx, "docker", "exec", container, "psql", "-X", "-v", "ON_ERROR_STOP=1", "-U", "postgres", "-d", database, "-c", statement)
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("configure Docker PostgreSQL fixture: %v: %s", err, output)
		}
	}
	psql(ctx, "postgres", "CREATE ROLE "+role+" LOGIN")
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		psql(ctx, "postgres", "DROP ROLE "+role)
	})
	psql(ctx, "postgres", "CREATE DATABASE "+name+" OWNER "+role)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		psql(ctx, "postgres", "DROP DATABASE "+name)
	})
	psql(ctx, name, "SET ROLE "+role+"; CREATE TABLE fixture(value text); INSERT INTO fixture VALUES ('ready')")

	credential := model.AppCredential{Name: "rotate after publication", Type: "docker-postgres"}
	setCredentialUser := func(user string) {
		t.Helper()
		config, err := json.Marshal(map[string]string{"container_name": container, "user": user})
		if err != nil {
			t.Fatal(err)
		}
		credential.Config = string(config)
		if err := db.Save(&credential).Error; err != nil {
			t.Fatal(err)
		}
	}
	setCredentialUser("postgres")
	if err := os.WriteFile(filepath.Join(files, "app.txt"), []byte("app file"), 0600); err != nil {
		t.Fatal(err)
	}
	encoded, err := backupsource.Encode(backupsource.Config{Version: 1, Sources: []backupsource.Source{
		{ID: "files", Kind: backupsource.KindFiles, Path: files, Output: "files"},
		{ID: "database", Kind: backupsource.KindPostgres, Database: name, CredentialID: credential.ID, Output: "db.dump"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&configured).Update("backup_sources_json", encoded).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Preload("Node").First(&configured, configured.ID).Error; err != nil {
		t.Fatal(err)
	}
	if err := setup.ActivateComposedBackup(ctx, configured.ID, composedRevision(configured), RequestContext{}); err != nil {
		t.Fatal(err)
	}
	// Keep the intentionally failed manual run terminal so it cannot reserve
	// the task for a retry when the independently scheduled run is registered.
	policy := model.Policy{Name: "composed rotation " + suffix, SourcePath: files, TargetPath: configured.RsyncTarget, Enabled: true}
	if err := db.Create(&policy).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&policy).Updates(map[string]any{"max_retries": 0, "verify_enabled": false}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&configured).Update("policy_id", policy.ID).Error; err != nil {
		t.Fatal(err)
	}
	manager, publisher := composedPublicationManager(t, db, setup, nil)
	if err := manager.Resume(configured.ID); err != nil {
		t.Fatal(err)
	}

	waitRun := func(trigger string, id uint) model.TaskRun {
		t.Helper()
		ticker := time.NewTicker(20 * time.Millisecond)
		defer ticker.Stop()
		for {
			var run model.TaskRun
			if err := db.Where("task_id = ? AND trigger_type = ? AND id >= ? AND finished_at IS NOT NULL", configured.ID, trigger, id).Order("id").Limit(1).Find(&run).Error; err != nil {
				t.Fatal(err)
			}
			if run.ID != 0 {
				return run
			}
			select {
			case <-ctx.Done():
				t.Fatalf("%s run did not finish: %v", trigger, ctx.Err())
			case <-ticker.C:
			}
		}
	}
	manual := func() model.TaskRun {
		t.Helper()
		id, err := manager.TriggerManual(configured.ID)
		if err != nil {
			t.Fatal(err)
		}
		run := waitRun("manual", id)
		// A terminal TaskRun can be visible before its worker releases the run slot.
		if err := manager.Shutdown(ctx); err != nil {
			t.Fatalf("drain backup run %d: %v", id, err)
		}
		return run
	}
	commit := func(run model.TaskRun) string {
		t.Helper()
		if run.Status != model.TaskRunStatusSuccess {
			t.Fatalf("run %d failed: %s (%s)", run.ID, run.Status, run.LastError)
		}
		var point model.RecoveryPoint
		if err := db.Where("producing_task_run_id = ?", run.ID).First(&point).Error; err != nil {
			t.Fatal(err)
		}
		result, err := publisher.ProcessPoint(ctx, point.ID)
		if err != nil || result.State != backupasset.RecoveryPointCommitted {
			t.Fatalf("commit point: %s %v", result.State, err)
		}
		tree := filepath.Join(configured.RsyncTarget, "points", point.ID, "tree")
		if contents, err := os.ReadFile(filepath.Join(tree, "files", "app.txt")); err != nil || string(contents) != "app file" {
			t.Fatalf("published file: %q %v", contents, err)
		}
		if info, err := os.Stat(filepath.Join(tree, "db.dump")); err != nil || info.Size() <= 0 {
			t.Fatalf("published database archive absent: %v", err)
		}
		return point.ID
	}
	older := commit(manual())
	setCredentialUser("missing_" + suffix)
	manager, publisher = composedPublicationManager(t, db, setup, nil)
	failure := manual()
	if failure.Status != model.TaskRunStatusFailed || !strings.Contains(failure.LastError, "database") {
		t.Fatalf("invalid rotated credential should fail its source: %s (%s)", failure.Status, failure.LastError)
	}
	var failedTask model.Task
	if err := db.First(&failedTask, configured.ID).Error; err != nil {
		t.Fatal(err)
	}
	if failedTask.Status != "failed" || failedTask.RetryCount != 0 {
		t.Fatalf("failed backup left task in %s with %d retries", failedTask.Status, failedTask.RetryCount)
	}
	var count int64
	if err := db.Model(&model.RecoveryPoint{}).Where("producing_task_run_id = ? AND state = ?", failure.ID, string(backupasset.RecoveryPointCommitted)).Count(&count).Error; err != nil || count != 0 {
		t.Fatalf("failed backup committed a point: %d %v", count, err)
	}
	if err := db.Model(&model.RecoveryPoint{}).Where("id = ? AND state = ?", older, string(backupasset.RecoveryPointCommitted)).Count(&count).Error; err != nil || count != 1 {
		t.Fatalf("previous point no longer committed: %d %v", count, err)
	}

	setCredentialUser(role)
	if err := db.Model(&configured).Update("cron_spec", "@every 2s").Error; err != nil {
		t.Fatal(err)
	}
	cron := scheduler.NewCronScheduler()
	manager, publisher = composedPublicationManager(t, db, setup, cron)
	if err := manager.SyncSchedule(configured); err != nil {
		t.Fatal(err)
	}
	cron.Start()
	defer cron.Stop()
	scheduled := waitRun("cron", failure.ID+1)
	if scheduled.CronScheduledAt == nil {
		t.Fatal("scheduled backup lost its cron occurrence")
	}
	if newer := commit(scheduled); newer == older {
		t.Fatal("scheduled backup overwrote the previous point")
	}
}
