package task

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"gorm.io/gorm"
	"xirang/backend/internal/backupasset"
	backuprepo "xirang/backend/internal/backupasset/repository"
	"xirang/backend/internal/model"
	"xirang/backend/internal/repository"
)

func followupFixture(t *testing.T) (*gorm.DB, RecoveryFollowupSource, string) {
	t.Helper()
	db := openManagerTestDB(t)
	t.Setenv("RSYNC_ALLOWED_SOURCE_PREFIXES", "/data")
	t.Setenv("RSYNC_ALLOWED_TARGET_PREFIXES", "/backup")
	if err := db.AutoMigrate(&RecoveryFollowup{}, &followupPreparation{}, &model.NodeOwner{}); err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.User{ID: 7, Username: "followup", Role: "admin"}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Exec(`CREATE TABLE backup_asset_auto_links(task_id INTEGER PRIMARY KEY,actor_id INTEGER,fingerprint TEXT,target_identity TEXT)`).Error; err != nil {
		t.Fatal(err)
	}
	old := model.Node{Name: "offline", Host: "source.invalid", Port: 22, Username: "test", AuthType: "key", BackupDir: "old"}
	target := model.Node{Name: "target", Host: "target.invalid", Port: 22, Username: "test", AuthType: "key", BackupDir: "new"}
	if err := db.Create(&old).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&target).Error; err != nil {
		t.Fatal(err)
	}
	original := model.Task{NodeID: old.ID, Name: "old", ExecutorType: "rsync", RsyncSource: "/data/a", RsyncTarget: "/backup/old", Enabled: true, CronSpec: "@every 1h", Status: "success"}
	if err := db.Create(&original).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.First(&original, original.ID).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.TaskCronOccurrence{TaskID: original.ID, ScheduledAt: time.Unix(2, 0).UTC(), State: "queued"}).Error; err != nil {
		t.Fatal(err)
	}
	return db, RecoveryFollowupSource{JobID: strings.Repeat("a", 32), RequesterID: 7, TaskID: original.ID, NodeID: target.ID, Directory: "/data/restored", WholePoint: true, MatchesNode: func(n model.Node) bool { return n.ID == target.ID && n.Host == target.Host }}, TaskRevision(original)
}

func followupGrant(ctx context.Context, repo repository.TaskRepository, id uint) error {
	return backuprepo.SetAutoLinkGrantTx(ctx, repo.(interface{ TransactionDB() *gorm.DB }).TransactionDB(), id, 7)
}

func TestRecoveryFollowupScheduleOwnership(t *testing.T) {
	for _, action := range []string{"create", "migrate"} {
		t.Run(action, func(t *testing.T) {
			db, source, rev := followupFixture(t)
			ctx := t.Context()
			var wg sync.WaitGroup
			results := [2]RecoveryFollowupView{}
			errs := [2]error{}
			for i := range 2 {
				wg.Go(func() { results[i], errs[i] = ApplyRecoveryFollowup(ctx, db, nil, source, action, rev, followupGrant) })
			}
			wg.Wait()
			if errs[0] != nil || errs[1] != nil || results[0].Replay == results[1].Replay || results[0].TaskID != results[1].TaskID {
				t.Fatalf("%+v %v", results, errs)
			}
			var tasks []model.Task
			if err := db.Order("id").Find(&tasks).Error; err != nil || len(tasks) != 2 {
				t.Fatalf("tasks %d: %v", len(tasks), err)
			}
			var occurrence model.TaskCronOccurrence
			if err := db.First(&occurrence).Error; err != nil {
				t.Fatal(err)
			}
			if tasks[1].NodeID != source.NodeID || tasks[1].RsyncSource != source.Directory || tasks[1].RsyncTarget == tasks[0].RsyncTarget || !tasks[1].Enabled {
				t.Fatal("successor does not own its restored directory and independent target")
			}
			if action == "migrate" {
				if tasks[0].Enabled || tasks[0].CronSpec != "" || tasks[1].CronSpec != "@every 1h" || occurrence.State != "canceled" {
					t.Fatal("schedule did not transfer exclusively")
				}
			} else if !tasks[0].Enabled || tasks[0].CronSpec != "@every 1h" || tasks[1].CronSpec != "" || occurrence.State != "queued" {
				t.Fatal("manual copy changed original schedule")
			}
			other := "migrate"
			if action == other {
				other = "create"
			}
			if _, err := ApplyRecoveryFollowup(ctx, db, nil, source, other, rev, followupGrant); !errors.Is(err, backupasset.ErrConflict) {
				t.Fatal("changed replay accepted", err)
			}
			if result, err := ReadRecoveryFollowup(ctx, db, 8, source.JobID); err != nil || result.TaskID != 0 || result.Action != "unconfirmed" {
				t.Fatal("receipt leaked", err)
			}
		})
	}
}

func TestRecoveryFollowupPreserveVersioning(t *testing.T) {
	db, source, _ := followupFixture(t)
	var original model.Task
	if err := db.First(&original, source.TaskID).Error; err != nil {
		t.Fatal(err)
	}
	config, err := backupasset.EncodeRsyncPublicationConfig(backupasset.PublicationVersionedFullCopy)
	if err != nil {
		t.Fatal(err)
	}
	original.ExecutorConfig = config
	if err := db.Save(&original).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.First(&original, source.TaskID).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := ApplyRecoveryFollowup(t.Context(), db, nil, source, "migrate", TaskRevision(original), followupGrant); !errors.Is(err, ErrFollowupScope) {
		t.Fatal("versioned backup silently became mutable", err)
	}
	if err := db.First(&original, source.TaskID).Error; err != nil || !original.Enabled || original.CronSpec == "" || original.ExecutorConfig != config {
		t.Fatal("existing versioned task changed", err)
	}
}

func TestRecoveryFollowupRollback(t *testing.T) {
	db, source, rev := followupFixture(t)
	ctx := t.Context()
	if _, err := ApplyRecoveryFollowup(ctx, db, nil, source, "migrate", "1", followupGrant); !errors.Is(err, backupasset.ErrConflict) {
		t.Fatal("stale revision accepted", err)
	}
	source.WholePoint = false
	if _, err := ApplyRecoveryFollowup(ctx, db, nil, source, "migrate", rev, followupGrant); !errors.Is(err, backupasset.ErrConflict) {
		t.Fatal("partial selection migrated", err)
	}
	source.WholePoint = true
	if err := db.Model(&model.Node{}).Where("id = ?", source.NodeID).Update("host", "other.invalid").Error; err != nil {
		t.Fatal(err)
	}
	if _, err := ApplyRecoveryFollowup(ctx, db, nil, source, "migrate", rev, followupGrant); !errors.Is(err, backupasset.ErrConflict) {
		t.Fatal("redirected target accepted", err)
	}
	if err := db.Model(&model.Node{}).Where("id = ?", source.NodeID).Update("host", "target.invalid").Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Exec(`CREATE TRIGGER refuse_receipt BEFORE INSERT ON recovery_followups BEGIN SELECT RAISE(ABORT,'receipt rejected'); END`).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := ApplyRecoveryFollowup(ctx, db, nil, source, "migrate", rev, followupGrant); err == nil || !strings.Contains(err.Error(), "receipt rejected") {
		t.Fatal(err)
	}
	var original model.Task
	var occurrence model.TaskCronOccurrence
	if err := db.First(&original).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.First(&occurrence).Error; err != nil {
		t.Fatal(err)
	}
	if !original.Enabled || original.CronSpec != "@every 1h" || occurrence.State != "queued" {
		t.Fatal("rollback lost schedule")
	}
	for table, want := range map[string]int64{"tasks": 1, "backup_asset_auto_links": 0, "recovery_followups": 0} {
		var count int64
		if err := db.Table(table).Count(&count).Error; err != nil || count != want {
			t.Fatalf("%s count=%d %v", table, count, err)
		}
	}
}
