package task

import (
	"context"
	"errors"
	"testing"
	"time"

	"gorm.io/gorm"
	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/backupsource"
	"xirang/backend/internal/model"
)

func TestRecoveryFollowupMappedSchedule(t *testing.T) {
	db, source, _ := followupFixture(t)
	if err := db.AutoMigrate(&model.TaskRepositoryLink{}); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"task_backup_source_credentials (task_id integer,credential_id integer)", "task_backup_source_nodes (task_id integer,node_id integer)"} {
		if err := db.Exec("CREATE TABLE " + name).Error; err != nil {
			t.Fatal(err)
		}
	}
	originalConfig := backupsource.Config{Version: 2, Sources: []backupsource.Source{{ID: "app", Kind: "files", NodeID: 1, Path: "/data/original", Output: "app"}, {ID: "db", Kind: "sqlite", NodeID: 1, Path: "/data/original/db", Output: "app/db"}}}
	raw, err := backupsource.Encode(originalConfig)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&model.Task{}).Where("id = ?", source.TaskID).Updates(map[string]any{"executor_type": backupsource.ExecutorType, "backup_sources_json": raw, "rsync_source": ""}).Error; err != nil {
		t.Fatal(err)
	}
	var original model.Task
	if err := db.First(&original, source.TaskID).Error; err != nil {
		t.Fatal(err)
	}
	revision := TaskRevision(original)
	apply := func() (RecoveryFollowupView, error) {
		return ApplyRecoveryFollowup(t.Context(), db, nil, source, "migrate", revision, followupGrant)
	}
	unchanged := func() {
		t.Helper()
		var old model.Task
		var occurrence model.TaskCronOccurrence
		if err := db.First(&old, source.TaskID).Error; err != nil {
			t.Fatal(err)
		}
		if err := db.First(&occurrence).Error; err != nil {
			t.Fatal(err)
		}
		if !old.Enabled || old.CronSpec != original.CronSpec || TaskRevision(old) != revision || occurrence.State != "queued" {
			t.Fatal("unverified migration disturbed original schedule")
		}
	}
	if _, err := apply(); !errors.Is(err, ErrFollowupScope) {
		t.Fatal("directory downgrade accepted", err)
	}
	unchanged()
	for i := range originalConfig.Sources {
		src := &originalConfig.Sources[i]
		src.Path = source.Directory + "/" + src.Output
		src.NodeID = source.NodeID
	}
	source.MappedSources, err = backupsource.Encode(originalConfig)
	if err != nil {
		t.Fatal(err)
	}
	source.VerifySources = func(context.Context) (map[uint]time.Time, error) { return nil, ErrFollowupScope }
	var staged uint
	blocked := errors.New("activation unavailable")
	source.Activate = func(id uint, revision string) error { staged = id; return blocked }
	if _, err := apply(); !errors.Is(err, ErrFollowupScope) || staged != 0 {
		t.Fatal("unverified sources reached activation", err)
	}
	unchanged()
	source.VerifySources = func(context.Context) (map[uint]time.Time, error) { return map[uint]time.Time{}, nil }
	if _, err := apply(); !errors.Is(err, blocked) || staged == 0 {
		t.Fatal("failed activation did not leave a disabled preparation", err)
	}
	unchanged()
	var next model.Task
	if err := db.First(&next, staged).Error; err != nil {
		t.Fatal(err)
	}
	if next.Enabled || next.CronSpec != "" || next.ExecutorType != backupsource.ExecutorType || next.RsyncSource != "" || next.BackupSourcesJSON != source.MappedSources {
		t.Fatal("staging lost source mapping or scheduled early")
	}
	// Resume from the durable state left by the repository owner after a
	// successful activation, before the scheduler transaction was committed.
	config, err := backupasset.EncodeRsyncPublicationConfig(backupasset.PublicationVersionedFullCopy)
	if err != nil {
		t.Fatal(err)
	}
	next.ExecutorConfig = config
	if err := db.Save(&next).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.TaskRepositoryLink{ID: "mapped-link", TaskID: &staged, RepositoryID: "mapped", PublicationMode: string(backupasset.PublicationVersionedFullCopy), LinkedAt: time.Now().UTC()}).Error; err != nil {
		t.Fatal(err)
	}
	probes := 0
	source.VerifySources = func(context.Context) (map[uint]time.Time, error) {
		probes++
		if probes == 2 {
			return nil, ErrFollowupScope
		}
		return map[uint]time.Time{}, nil
	}
	if _, err := apply(); !errors.Is(err, ErrFollowupScope) {
		t.Fatal("post-activation drift accepted", err)
	}
	unchanged()
	result, err := apply()
	if err != nil || result.TaskID != staged || result.Replay {
		t.Fatal(result, err)
	}
	if err := db.First(&next, staged).Error; err != nil {
		t.Fatal(err)
	}
	if !next.Enabled || next.CronSpec != original.CronSpec || next.BackupSourcesJSON != source.MappedSources {
		t.Fatal("activated successor did not retain the mapped scope")
	}
	var tasks int64
	if err := db.Model(&model.Task{}).Count(&tasks).Error; err != nil || tasks != 2 {
		t.Fatal(tasks, err)
	}
}

func TestRecoveryFollowupWriterConsentDoesNotTransfer(t *testing.T) {
	cfg := backupsource.Config{Version: 2, Sources: []backupsource.Source{{ID: "app", Kind: "files", NodeID: 1, Path: "/data/app", Output: "app", PauseWriters: true}}}
	before, err := backupsource.Encode(cfg)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Sources[0].NodeID = 2
	cfg.Sources[0].Path = "/target/app"
	after, err := backupsource.Encode(cfg)
	if err != nil {
		t.Fatal(err)
	}
	err = checkMappedSources(nil, model.Task{BackupSourcesJSON: before}, RecoveryFollowupSource{NodeID: 2, Directory: "/target", MappedSources: after}, nil)
	if !errors.Is(err, ErrFollowupScope) {
		t.Fatal("inherited pause consent", err)
	}
}

func TestRecoveryFollowupCredentialDrift(t *testing.T) {
	db := openManagerTestDB(t)
	if err := db.AutoMigrate(&model.AppCredential{}); err != nil {
		t.Fatal(err)
	}
	credential := model.AppCredential{ID: 1, Name: "target", Type: "docker-postgres", Config: `{"container_name":"target-db"}`}
	if err := db.Create(&credential).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.First(&credential, 1).Error; err != nil {
		t.Fatal(err)
	}
	cfg := backupsource.Config{Version: 2, Sources: []backupsource.Source{{ID: "db", Kind: "postgres", Database: "app", CredentialID: 1, NodeID: 1, Output: "db.dump"}}}
	before, err := backupsource.Encode(cfg)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Sources[0].NodeID = 2
	after, err := backupsource.Encode(cfg)
	if err != nil {
		t.Fatal(err)
	}
	check := func(versions map[uint]time.Time) error {
		return db.Transaction(func(tx *gorm.DB) error {
			source := RecoveryFollowupSource{NodeID: 2, MappedSources: after}
			source.Evidence.PGCredentials = map[uint]string{1: "target-db"}
			return checkMappedSources(tx, model.Task{BackupSourcesJSON: before}, source, versions)
		})
	}
	if err := check(map[uint]time.Time{1: credential.UpdatedAt}); err != nil {
		t.Fatal(err)
	}
	for _, stamps := range []map[uint]time.Time{nil, {1: credential.UpdatedAt.Add(-time.Second)}} {
		if !errors.Is(check(stamps), ErrFollowupScope) {
			t.Fatal("unverified credential accepted")
		}
	}
}
