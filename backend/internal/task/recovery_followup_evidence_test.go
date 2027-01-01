package task

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	"xirang/backend/internal/backupsource"
	"xirang/backend/internal/model"
	"xirang/backend/internal/secure"
	"xirang/backend/internal/task/executor"
)

func TestRecoveryFollowupDurableEvidence(t *testing.T) {
	db, source, _ := followupFixture(t)
	var node model.Node
	if err := db.First(&node, source.NodeID).Error; err != nil {
		t.Fatal(err)
	}
	next := model.Task{ID: 100, NodeID: source.NodeID, ExecutorType: backupsource.ExecutorType, BackupSourcesJSON: `{"version":2,"sources":[{"id":"app","kind":"files","node_id":2,"path":"/data/restored/app","output":"app"}]}`}
	row := RecoveryFollowup{JobID: source.JobID, RequesterID: source.RequesterID, SourceTaskID: source.TaskID, TaskID: next.ID, Action: "migrate"}
	source.Evidence = executor.RecoverySourceEvidence{JobID: row.JobID, Directory: source.Directory, ProjectName: "xirang-" + source.JobID, ServiceIDs: map[string]string{"db": strings.Repeat("d", 64)}, ServiceImages: map[string]string{"db": "sha256:" + strings.Repeat("e", 64)}, PGDigests: map[string][]string{"db": {strings.Repeat("b", 64), strings.Repeat("a", 64)}}}
	source.Evidence.ServiceIDs["cache"] = strings.Repeat("5", 64)
	source.Evidence.ServiceImages["cache"] = "sha256:" + strings.Repeat("6", 64)
	source.Evidence.ServiceRepositoryDigests = map[string]string{"cache": "redis@sha256:" + strings.Repeat("7", 64)}
	encrypted, err := sealRecoverySourceEvidence(row, next, node, source)
	if err != nil || !secure.IsEncrypted(encrypted) || strings.Contains(encrypted, source.Directory) || strings.Contains(encrypted, "redis@sha256:") {
		t.Fatal("recovery evidence was not protected", err)
	}
	row.EncryptedSourceEvidence = encrypted
	if err := db.Create(&row).Error; err != nil {
		t.Fatal(err)
	}
	saved, ok, err := loadRecoverySourceEvidence(t.Context(), db, next)
	if err != nil || !ok || !reflect.DeepEqual(saved, source.Evidence) {
		t.Fatal("missing original ordered service evidence", err)
	}
	reject := func() {
		t.Helper()
		if _, ok, err := loadRecoverySourceEvidence(t.Context(), db, next); ok || !errors.Is(err, ErrFollowupScope) {
			t.Fatal("stale evidence accepted", err)
		}
	}
	initial := next.BackupSourcesJSON
	next.BackupSourcesJSON = "{}"
	reject()
	next.BackupSourcesJSON = initial
	if err := db.Model(&row).Update("requester_id", 9).Error; err != nil {
		t.Fatal(err)
	}
	reject()
	if err := db.Model(&row).Update("requester_id", source.RequesterID).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&node).Update("host", "changed.invalid").Error; err != nil {
		t.Fatal(err)
	}
	reject()
	source.Evidence.ServiceRepositoryDigests["other"] = source.Evidence.ServiceRepositoryDigests["cache"]
	if _, err := sealRecoverySourceEvidence(row, next, node, source); !errors.Is(err, ErrFollowupScope) {
		t.Fatal("unbound image proof sealed")
	}
	delete(source.Evidence.ServiceRepositoryDigests, "other")
	source.Evidence.ServiceImages = nil
	if _, err := sealRecoverySourceEvidence(row, next, node, source); !errors.Is(err, ErrFollowupScope) {
		t.Fatal("incomplete identity sealed", err)
	}
}
