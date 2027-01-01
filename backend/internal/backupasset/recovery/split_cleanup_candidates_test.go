package recovery

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"xirang/backend/internal/model"
	"xirang/backend/internal/task"
)

func TestSplitCleanupCandidatesSQLite(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "split-cleanup.sqlite")), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		t.Fatal(err)
	}
	testSplitCleanupCandidates(t, db)
}

func TestSplitCleanupCandidatesPostgres(t *testing.T) {
	testSplitCleanupCandidates(t, newAuthorizationReceiptPostgresScopedDB(t))
}

func testSplitCleanupCandidates(t *testing.T, db *gorm.DB) {
	t.Helper()
	if err := db.AutoMigrate(&model.BackupAssetRecoveryPlan{}, &model.BackupAssetRecoveryJob{},
		&model.BackupAssetRecoveryResultSet{}, &model.BackupAssetRecoveryNodeLease{},
		&model.Node{}, &model.Task{}, &model.TaskRun{}, &model.TaskRunSourceNode{}); err != nil {
		t.Fatal(err)
	}
	for _, id := range []uint{10, 20, 40} {
		name := fmt.Sprintf("cleanup-node-%d", id)
		if err := db.Create(&model.Node{ID: id, Name: name, Host: "localhost", Username: "test", BackupDir: name}).Error; err != nil {
			t.Fatal(err)
		}
		if err := db.Create(&model.Task{ID: id, Name: name, NodeID: id, ExecutorType: "local", Status: "success"}).Error; err != nil {
			t.Fatal(err)
		}
	}
	now := time.Date(2026, 8, 13, 8, 9, 10, 0, time.UTC)
	deadline := now.Add(-time.Hour)
	plans := []model.BackupAssetRecoveryPlan{
		{ID: strings.Repeat("1", 32), TargetNodeID: 10, DatabaseTargetNodeID: 20},
		{ID: strings.Repeat("2", 32), TargetNodeID: 30},
	}
	if err := db.Create(&plans).Error; err != nil {
		t.Fatal(err)
	}
	jobs := []model.BackupAssetRecoveryJob{
		{ID: strings.Repeat("3", 32), PlanID: plans[0].ID, TargetNodeID: 10},
		{ID: strings.Repeat("4", 32), PlanID: plans[1].ID, TargetNodeID: 30},
	}
	for i := range jobs {
		jobs[i].State = string(JobStateFailed)
		jobs[i].TargetMode = string(TargetModeIsolated)
		jobs[i].WorkspacePhase = string(WorkspacePhaseCleanupDue)
		jobs[i].WorkspaceCleanupPhase = string(CleanupPhaseClaimed)
		jobs[i].EncryptedWorkspaceRelativeLocator = "jobs/" + jobs[i].ID
		jobs[i].WorkspaceBindingDigest = strings.Repeat("a", 64)
		jobs[i].WorkspaceMarkerBindingDigest = strings.Repeat("b", 64)
		jobs[i].WorkspaceOwner = "workspace-owner"
		jobs[i].WorkspaceFence = 1
		jobs[i].PlaintextDeadline = &deadline
		jobs[i].CreatedAt = now.Add(-4 * time.Hour)
		jobs[i].UpdatedAt = now.Add(time.Duration(i-2) * time.Hour)
	}
	if err := db.Session(&gorm.Session{SkipHooks: true}).Create(&jobs).Error; err != nil {
		t.Fatal(err)
	}
	service := &ResultLifecycleService{db: db, now: func() time.Time { return now }}
	check := func(want string) {
		t.Helper()
		got, err := service.ListScheduledCleanupCandidates(context.Background(), 1)
		if err != nil || len(got) != 1 || got[0].ID != want {
			t.Fatalf("candidate = %+v, error = %v, want %s", got, err, want)
		}
	}
	clear := func() {
		t.Helper()
		for _, table := range []any{&model.TaskRunSourceNode{}, &model.TaskRun{}, &model.BackupAssetRecoveryNodeLease{}} {
			if err := db.Session(&gorm.Session{AllowGlobalUpdate: true}).Delete(table).Error; err != nil {
				t.Fatal(err)
			}
		}
	}
	lease := func(primary, database uint, state string, expiry time.Time) {
		t.Helper()
		row := model.BackupAssetRecoveryNodeLease{ID: strings.Repeat("5", 32), NodeID: primary, DatabaseNodeID: database,
			HolderKind: "recovery_job", JobID: strings.Repeat("6", 32), OwnerID: "other", Fence: 1,
			State: state, LeaseExpiresAt: expiry, CreatedAt: now.Add(-time.Hour), UpdatedAt: now}
		if err := db.Create(&row).Error; err != nil {
			t.Fatal(err)
		}
	}
	run := func(primary, source uint, pause bool, status string) {
		t.Helper()
		row := model.TaskRun{TaskID: primary, NodeIDSnapshot: primary, Status: status, CreatedAt: now, UpdatedAt: now}
		if err := db.Create(&row).Error; err != nil {
			t.Fatal(err)
		}
		if source != 0 {
			if err := db.Create(&model.TaskRunSourceNode{RunID: row.ID, NodeID: source, PauseWriters: pause}).Error; err != nil {
				t.Fatal(err)
			}
		}
	}
	cases := []struct {
		name    string
		setup   func()
		blocked bool
	}{
		{"task on application", func() { run(10, 0, false, "running") }, true},
		{"task on database", func() { run(20, 0, false, "pending") }, true},
		{"paused application source", func() { run(40, 10, true, "retrying") }, true},
		{"paused database source", func() { run(40, 20, true, "running") }, true},
		{"unpaused source", func() { run(40, 20, false, "running") }, false},
		{"finished task", func() { run(20, 20, true, "success") }, false},
		{"primary lease on application", func() { lease(10, 40, "active", now.Add(time.Hour)) }, true},
		{"primary lease on database", func() { lease(20, 40, "active", now.Add(time.Hour)) }, true},
		{"database lease on application", func() { lease(40, 10, "active", now.Add(time.Hour)) }, true},
		{"database lease on database", func() { lease(40, 20, "active", now.Add(time.Hour)) }, true},
		{"unrelated lease", func() { lease(40, 50, "active", now.Add(time.Hour)) }, false},
		{"expired lease", func() { lease(20, 0, "active", now) }, false},
		{"released lease", func() { lease(20, 0, "released", now.Add(time.Hour)) }, false},
	}
	runCases := func(first, second string) {
		for _, tc := range cases {
			clear()
			tc.setup()
			want := first
			if tc.blocked {
				want = second
			}
			got, err := service.ListScheduledCleanupCandidates(context.Background(), 1)
			if err != nil || len(got) != 1 || got[0].ID != want {
				t.Fatalf("%s: candidate = %+v, error = %v, want %s", tc.name, got, err, want)
			}
		}
	}
	runCases(jobs[0].ID, jobs[1].ID)
	clear()
	if err := db.Model(&plans[0]).UpdateColumn("database_target_node_id", 0).Error; err != nil {
		t.Fatal(err)
	}
	lease(40, 10, "active", now.Add(time.Hour))
	check(jobs[1].ID)
	clear()
	check(jobs[0].ID)

	// Eligibility remains authoritative before ordering and the batch limit.
	if err := db.Model(&jobs[0]).UpdateColumn("state", string(JobStateRunning)).Error; err != nil {
		t.Fatal(err)
	}
	check(jobs[1].ID)
	if err := db.Model(&jobs[0]).UpdateColumns(map[string]any{"state": string(JobStateFailed), "workspace_cleanup_retry_at": now.Add(time.Hour)}).Error; err != nil {
		t.Fatal(err)
	}
	check(jobs[1].ID)

	if err := db.Model(&plans[0]).UpdateColumn("database_target_node_id", 20).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&model.BackupAssetRecoveryJob{}).Where("id IN ?", []string{jobs[0].ID, jobs[1].ID}).
		UpdateColumns(map[string]any{"state": string(JobStateSucceeded), "workspace_phase": string(WorkspacePhasePublished)}).Error; err != nil {
		t.Fatal(err)
	}
	sets := []model.BackupAssetRecoveryResultSet{
		{ID: strings.Repeat("7", 32), JobID: jobs[0].ID, PlaintextDeadline: now.Add(-2 * time.Hour)},
		{ID: strings.Repeat("8", 32), JobID: jobs[1].ID, PlaintextDeadline: now.Add(-time.Hour)},
	}
	for i := range sets {
		sets[i].State = string(ResultSetStateReady)
		sets[i].CleanupPhase = string(CleanupPhaseClaimed)
		sets[i].MarkerBindingDigest = jobs[i].WorkspaceMarkerBindingDigest
		sets[i].HardDeadline = now.Add(time.Hour)
		sets[i].CreatedAt = now.Add(-3 * time.Hour)
		sets[i].UpdatedAt = now.Add(-time.Hour)
	}
	if err := db.Create(&sets).Error; err != nil {
		t.Fatal(err)
	}
	runCases(sets[0].ID, sets[1].ID)
	clear()
	if err := db.Model(&sets[0]).UpdateColumn("plaintext_deadline", now.Add(time.Hour)).Error; err != nil {
		t.Fatal(err)
	}
	check(sets[1].ID)
	if err := db.Model(&sets[0]).UpdateColumn("plaintext_deadline", now.Add(-time.Hour)).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&jobs[0]).UpdateColumn("state", string(JobStateRunning)).Error; err != nil {
		t.Fatal(err)
	}
	check(sets[1].ID)
}

func TestSplitCleanupCandidateSkipsBusyAndClaimsUnrelatedSQLite(t *testing.T) {
	testSplitCleanupCandidateSkipsBusyAndClaimsUnrelated(t, newRecoveryResultLifecycleFixture(t))
}

func TestSplitCleanupCandidateSkipsBusyAndClaimsUnrelatedPostgres(t *testing.T) {
	testSplitCleanupCandidateSkipsBusyAndClaimsUnrelated(t, newRecoveryResultLifecyclePostgresFixture(t))
}

func testSplitCleanupCandidateSkipsBusyAndClaimsUnrelated(t *testing.T, fixture *recoveryResultLifecycleFixture) {
	t.Helper()
	job := fixture.prepareWorkspaceCleanupDue(t)
	primary, database := job.TargetNodeID+100, job.TargetNodeID+101
	plan := model.BackupAssetRecoveryPlan{ID: strings.Repeat("a", 32), TargetNodeID: primary, DatabaseTargetNodeID: database}
	if err := fixture.db.Create(&plan).Error; err != nil {
		t.Fatal(err)
	}
	old := job
	old.ID, old.PlanID, old.TargetNodeID = strings.Repeat("b", 32), plan.ID, primary
	old.CreatedAt, old.UpdatedAt = fixture.now.Add(-2*time.Hour), fixture.now.Add(-time.Hour)
	if err := fixture.db.Session(&gorm.Session{SkipHooks: true}).Create(&old).Error; err != nil {
		t.Fatal(err)
	}
	lease := model.BackupAssetRecoveryNodeLease{ID: strings.Repeat("c", 32), NodeID: database,
		HolderKind: "recovery_job", JobID: strings.Repeat("d", 32), OwnerID: "other", Fence: 1,
		State: "active", LeaseExpiresAt: fixture.now.Add(time.Hour), CreatedAt: fixture.now, UpdatedAt: fixture.now}
	if err := fixture.db.Create(&lease).Error; err != nil {
		t.Fatal(err)
	}
	candidates, err := fixture.service.ListScheduledCleanupCandidates(context.Background(), 1)
	if err != nil || len(candidates) != 1 || candidates[0].ID != job.ID {
		t.Fatalf("candidate = %+v, error = %v, want %s", candidates, err, job.ID)
	}
	claim, err := fixture.service.ClaimWorkspaceCleanup(context.Background(), ClaimRecoveryWorkspaceCleanupRequest{
		JobID: candidates[0].ID, WorkerID: "cleanup-worker",
	})
	if err != nil || claim.JobID != job.ID {
		t.Fatalf("claim unrelated cleanup = %+v, error = %v", claim, err)
	}
}

func TestSplitCleanupCandidateClaimRechecksAdmissionSQLite(t *testing.T) {
	testSplitCleanupCandidateClaimRechecksAdmission(t, newRecoveryResultLifecycleFixture(t))
}

func TestSplitCleanupCandidateClaimRechecksAdmissionPostgres(t *testing.T) {
	testSplitCleanupCandidateClaimRechecksAdmission(t, newRecoveryResultLifecyclePostgresFixture(t))
}

func testSplitCleanupCandidateClaimRechecksAdmission(t *testing.T, fixture *recoveryResultLifecycleFixture) {
	t.Helper()
	fixture.prepareWorkspaceCleanupDue(t)
	candidates, err := fixture.service.ListScheduledCleanupCandidates(context.Background(), 1)
	if err != nil || len(candidates) != 1 || candidates[0].ID != fixture.job.ID {
		t.Fatalf("candidate = %+v, error = %v", candidates, err)
	}
	fixture.nodeAdmission.err = task.ErrNodeWriteConflict
	_, err = fixture.service.ClaimWorkspaceCleanup(context.Background(), ClaimRecoveryWorkspaceCleanupRequest{
		JobID: fixture.job.ID, WorkerID: "cleanup-worker",
	})
	if !errors.Is(err, ErrRecoveryResultCleanupBusy) {
		t.Fatalf("claim after competing admission = %v, want busy", err)
	}
	fixture.assertWorkspaceCleanupLeaseCount(t, 0)
}
