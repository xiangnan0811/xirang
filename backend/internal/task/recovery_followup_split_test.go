package task

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"
	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/backupasset/recoverylaunch"
	"xirang/backend/internal/backupasset/recoverytarget"
	"xirang/backend/internal/backupsource"
	"xirang/backend/internal/model"
	"xirang/backend/internal/secure"
	"xirang/backend/internal/sshutil"
	"xirang/backend/internal/task/executor"
)

func TestRecoveryFollowupSplitTransfer(t *testing.T) {
	db, source, _ := followupFixture(t)
	ctx := t.Context()
	if err := db.AutoMigrate(&model.TaskRepositoryLink{}, &model.AppCredential{}, &model.TaskBackupSourceNode{}); err != nil {
		t.Fatal(err)
	}
	if err := db.Exec("CREATE TABLE task_backup_source_credentials (task_id integer,credential_id integer)").Error; err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&model.SSHKey{}); err != nil {
		t.Fatal(err)
	}
	key := model.SSHKey{Name: "y-key", AllowedPurposes: sshutil.PurposeTaskBackup}
	if err := db.Create(&key).Error; err != nil {
		t.Fatal(err)
	}
	y := model.Node{Name: "postgres", Host: "database.invalid", Port: 22, Username: "test", AuthType: "key", BackupDir: "database", SSHKeyID: &key.ID}
	if err := db.Create(&y).Error; err != nil {
		t.Fatal(err)
	}
	cred := model.AppCredential{Name: "database", Type: "docker-postgres", Config: `{"container_name":"target-db","user":"writer"}`}
	if err := db.Create(&cred).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.First(&cred, cred.ID).Error; err != nil {
		t.Fatal(err)
	}
	original := backupsource.Config{Version: 2, Sources: []backupsource.Source{{ID: "app", Kind: "files", NodeID: 1, Path: "/data/original", Output: "app"}, {ID: "orders", Kind: "postgres", NodeID: 1, CredentialID: cred.ID, Database: "orders", Output: "orders.dump"}}}
	raw, err := backupsource.Encode(original)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&model.Task{}).Where("id = ?", source.TaskID).Updates(map[string]any{"executor_type": backupsource.ExecutorType, "backup_sources_json": raw, "rsync_source": ""}).Error; err != nil {
		t.Fatal(err)
	}
	var old model.Task
	if err := db.First(&old, source.TaskID).Error; err != nil {
		t.Fatal(err)
	}
	rev := TaskRevision(old)
	original.Sources[0].Path = "/data/restored/app"
	original.Sources[0].NodeID = source.NodeID
	original.Sources[1].NodeID = y.ID
	source.MappedSources, err = backupsource.Encode(original)
	if err != nil {
		t.Fatal(err)
	}
	h := func(s string) string { return strings.Repeat(s, 64) }
	n := recoverytarget.PGNetwork{ID: strings.Repeat("n", 25), Name: "private", Cluster: strings.Repeat("s", 25), Node: strings.Repeat("a", 25), Peer: strings.Repeat("b", 25), Engine: h("a"), Digest: h("c"), Platform: "linux/amd64"}
	remote := n
	remote.Node, remote.Peer = n.Peer, n.Node
	remote.Engine = h("d")
	source.SplitNetwork = &RecoveryFollowupNetwork{Application: n, Database: remote, DatabaseDirectory: "/data/db", AllocationDigest: h("3")}
	source.MatchesDatabaseNode = func(node model.Node) bool { return node.ID == y.ID && node.Host == "database.invalid" }
	pg := recoverylaunch.SplitDatabaseService{Name: "db", SourceName: "db", ProjectDir: "app", ContainerName: "target-db", Image: "postgres:17-alpine", ImageID: "sha256:" + h("e"), Platform: "linux/amd64", Archive: "app/.xirang-images/" + h("e") + ".tar"}
	source.Evidence = executor.RecoverySourceEvidence{JobID: source.JobID, ProjectName: "xirang-" + source.JobID, Directory: source.Directory, ServiceIDs: map[string]string{"web": h("b"), "db": h("c")}, ServiceImages: map[string]string{"web": "sha256:" + h("f"), "db": pg.ImageID}, PGDigests: map[string][]string{"db": {h("8")}}, PGCredentials: map[uint]string{cred.ID: "target-db"}, DatabaseNodeID: y.ID, DatabaseNetworkID: n.ID, DatabaseNetworkName: n.Name, DatabaseServices: []recoverylaunch.SplitDatabaseService{pg}, DatabaseServiceIDs: map[string]string{"db": h("c")}, DatabaseSources: map[string]string{"orders": "db"}}
	apply := func() (RecoveryFollowupView, error) {
		return ApplyRecoveryFollowup(ctx, db, nil, source, "migrate", rev, followupGrant)
	}
	source.VerifySources = func(context.Context) (map[uint]time.Time, error) {
		return map[uint]time.Time{cred.ID: cred.UpdatedAt}, nil
	}
	// The transport boundary below represents the membership returned by the
	// Y helper. Exercise the real scheduler transaction after the export fence.
	yMembers := []string{source.Evidence.ServiceIDs["db"]}
	source.RecheckSplit = func(context.Context) error {
		if len(yMembers) != 1 || yMembers[0] != source.Evidence.ServiceIDs["db"] {
			return ErrFollowupScope
		}
		return nil
	}
	source.ValidateSplitSSHTx = func(ctx context.Context, tx *gorm.DB) error {
		var current model.SSHKey
		if err := tx.WithContext(ctx).First(&current, key.ID).Error; err != nil {
			return err
		}
		return sshutil.ValidateSSHKeyScope(current, y, sshutil.PurposeTaskBackup)
	}
	var prepared uint
	source.Activate = func(id uint, revision string) error {
		prepared = id
		var staged model.Task
		if err := db.First(&staged, id).Error; err != nil {
			return err
		}
		if staged.Enabled || TaskRevision(staged) != revision || staged.BackupSourcesJSON != source.MappedSources {
			t.Fatal("successor enabled before activation")
		}
		config, err := backupasset.EncodeRsyncPublicationConfig(backupasset.PublicationVersionedFullCopy)
		if err != nil {
			return err
		}
		staged.ExecutorConfig = config
		if err := db.Save(&staged).Error; err != nil {
			return err
		}
		if err := db.Create(&model.TaskRepositoryLink{ID: "split-link", TaskID: &id, RepositoryID: "split", PublicationMode: string(backupasset.PublicationVersionedFullCopy), LinkedAt: time.Now().UTC()}).Error; err != nil {
			return err
		}
		return db.Model(&y).Update("host", "changed.invalid").Error
	}
	source.SplitNetwork.Database.Node = n.Node
	if _, err := apply(); !errors.Is(err, ErrFollowupScope) || prepared != 0 {
		t.Fatal("same network peer accepted", err)
	}
	source.SplitNetwork.Database = remote
	original.Sources[1].NodeID = source.NodeID
	mapped := source.MappedSources
	source.MappedSources, err = backupsource.Encode(original)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := apply(); !errors.Is(err, ErrFollowupScope) || prepared != 0 {
		t.Fatal("postgres source moved to X", err)
	}
	source.MappedSources = mapped
	if _, err := apply(); !errors.Is(err, ErrFollowupScope) || prepared == 0 {
		t.Fatal("Y drift not detected after activation", err)
	}
	if err := db.First(&old, source.TaskID).Error; err != nil || !old.Enabled || old.CronSpec != "@every 1h" || old.BackupSourcesJSON != raw {
		t.Fatal("failed migration lost original", err)
	}
	var queued model.TaskCronOccurrence
	if err := db.First(&queued).Error; err != nil || queued.State != "queued" {
		t.Fatal("queued work canceled too early", err)
	}
	if err := db.Model(&y).Update("host", "database.invalid").Error; err != nil {
		t.Fatal(err)
	}
	// Feed the final transaction the exact version observed by the second
	// remote probe, then change only the set of OTHER credentials. Checking
	// the originally selected row alone cannot detect either interleaving.
	verify := source.VerifySources
	assertRetained := func() {
		t.Helper()
		var staged model.Task
		if err := db.First(&old, source.TaskID).Error; err != nil || !old.Enabled || TaskRevision(old) != rev || old.CronSpec != "@every 1h" {
			t.Fatal("failed revalidation stopped original", err)
		}
		if err := db.First(&queued).Error; err != nil || queued.State != "queued" {
			t.Fatal("failed revalidation canceled occurrence", err)
		}
		if err := db.First(&staged, prepared).Error; err != nil || staged.Enabled || staged.CronSpec != "" {
			t.Fatal("ambiguous successor scheduled", err)
		}
		if receipt, err := ReadRecoveryFollowup(ctx, db, source.RequesterID, source.JobID); err != nil || receipt.Action != "unconfirmed" || receipt.TaskID != 0 {
			t.Fatal("premature receipt", err)
		}
	}
	for _, mode := range []string{"foreign-endpoint", "backup-revoked"} {
		exporting, resume := make(chan struct{}), make(chan struct{})
		probes := 0
		source.VerifySources = func(ctx context.Context) (map[uint]time.Time, error) {
			probes++
			if probes == 2 {
				close(exporting)
				select {
				case <-resume:
				case <-ctx.Done():
					return nil, ctx.Err()
				}
			}
			return verify(ctx)
		}
		done := make(chan error, 1)
		go func() { _, err := apply(); done <- err }()
		select {
		case <-exporting:
		case err := <-done:
			t.Fatalf("%s: failed before export: %v", mode, err)
		}
		if mode == "foreign-endpoint" {
			yMembers = append(yMembers, h("0"))
		} else if err := db.Model(&key).UpdateColumn("allowed_purposes", sshutil.PurposeRecoveryVerify).Error; err != nil {
			close(resume)
			<-done
			t.Fatal(err)
		}
		close(resume)
		if err := <-done; !errors.Is(err, ErrFollowupScope) {
			t.Fatalf("%s accepted after export: %v", mode, err)
		}
		assertRetained()
		yMembers = yMembers[:1]
		if err := db.Model(&key).UpdateColumn("allowed_purposes", sshutil.PurposeTaskBackup).Error; err != nil {
			t.Fatal(err)
		}
	}
	for _, mode := range []string{"unreadable", "insert", "retarget"} {
		duplicate := model.AppCredential{Name: "contender-" + mode, Type: "docker-postgres", Config: `{"container_name":"another-db","user":"writer"}`}
		if mode == "retarget" {
			if err := db.Create(&duplicate).Error; err != nil {
				t.Fatal(err)
			}
		}
		probes := 0
		source.VerifySources = func(ctx context.Context) (map[uint]time.Time, error) {
			versions, err := verify(ctx)
			probes++
			if probes == 2 {
				if mode == "unreadable" {
					return nil, ErrFollowupScope
				}
				duplicate.Config = `{"container_name":"target-db","user":"other"}`
				if err := db.Save(&duplicate).Error; err != nil {
					t.Fatal(err)
				}
			}
			return versions, err
		}
		if _, err := apply(); !errors.Is(err, ErrFollowupScope) || probes != 2 {
			t.Fatalf("%s not rejected at commit: %v", mode, err)
		}
		assertRetained()
		if duplicate.ID != 0 {
			source.VerifySources = verify
			if _, err := apply(); !errors.Is(err, ErrFollowupScope) {
				t.Fatal("ambiguity on retry accepted", err)
			}
			if err := db.Delete(&duplicate).Error; err != nil {
				t.Fatal(err)
			}
		}
	}
	source.VerifySources = verify
	view, err := apply()
	if err != nil || view.TaskID != prepared {
		t.Fatal("verified migration failed", err)
	}
	if replay, err := apply(); err != nil || !replay.Replay || replay.TaskID != prepared {
		t.Fatal("replay did not reuse preparation", err)
	}
	var count int64
	if err := db.Model(&RecoveryFollowup{}).Count(&count).Error; err != nil || count != 1 {
		t.Fatal("unexpected receipt count", count, err)
	}
	if err := db.Model(&model.Task{}).Count(&count).Error; err != nil || count != 2 {
		t.Fatal("duplicate successor created", count, err)
	}
	var ids []uint
	if err := db.Table("task_backup_source_nodes").Where("task_id=?", prepared).Order("node_id").Pluck("node_id", &ids).Error; err != nil || !slices.Equal(ids, []uint{source.NodeID, y.ID}) {
		t.Fatal("missing source nodes", ids, err)
	}
	var row RecoveryFollowup
	if err := db.First(&row, "job_id = ?", source.JobID).Error; err != nil || !secure.IsEncrypted(row.EncryptedSourceEvidence) {
		t.Fatal("missing encrypted receipt", err)
	}
	if err := db.First(&old, source.TaskID).Error; err != nil || old.Enabled || old.CronSpec != "" {
		t.Fatal("original still scheduled", err)
	}
	if err := db.Model(&y).Update("host", "changed-again.invalid").Error; err != nil {
		t.Fatal(err)
	}
	var next model.Task
	if err := db.First(&next, prepared).Error; err != nil {
		t.Fatal(err)
	}
	if _, ok, err := loadRecoverySourceEvidence(ctx, db, next); ok || !errors.Is(err, ErrFollowupScope) {
		t.Fatal("redirected PG reader accepted", err)
	}
}
