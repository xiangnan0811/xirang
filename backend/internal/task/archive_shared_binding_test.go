package task

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/backupasset/provider"
	"xirang/backend/internal/backupasset/repository/bindingcodec"
	"xirang/backend/internal/model"
)

func TestTaskArchiveSharedResticBinding(t *testing.T) {
	for _, historical := range []bool{false, true} {
		name := "active owner link"
		if historical {
			name = "historical owner link"
		}
		t.Run(name, func(t *testing.T) {
			runTaskArchiveSharedResticBinding(t, newTaskArchiveFixture(t), historical)
		})
	}
}

func TestTaskArchiveSharedResticBindingPostgres(t *testing.T) {
	dsn := strings.TrimSpace(os.Getenv("TEST_POSTGRES_DSN"))
	if dsn == "" {
		t.Skip("TEST_POSTGRES_DSN is not configured")
	}
	for _, historical := range []bool{false, true} {
		name := "active owner link"
		if historical {
			name = "historical owner link"
		}
		t.Run(name, func(t *testing.T) {
			db := openTaskTerminalPostgresDB(t, dsn)
			runTaskArchiveSharedResticBinding(t, newTaskArchiveFixtureWithDB(t, db, "", backupasset.PublicationNativeSnapshot), historical)
		})
	}
}

func runTaskArchiveSharedResticBinding(t *testing.T, fixture *taskArchiveFixture, historical bool) {
	t.Helper()
	db := fixture.db
	if err := db.AutoMigrate(&model.RepositoryAccessBinding{}); err != nil {
		t.Fatal(err)
	}
	other := model.Task{Name: "other-restic", NodeID: fixture.node.ID, ExecutorType: "restic", Status: "pending", Enabled: false}
	if err := db.Create(&other).Error; err != nil {
		t.Fatal(err)
	}
	otherLink := model.TaskRepositoryLink{ID: "dddddddddddddddddddddddddddddddd", TaskID: &other.ID, RepositoryID: fixture.repository.ID,
		TaskNameSnapshot: other.Name, NodeIDSnapshot: fixture.node.ID, PublicationMode: string(backupasset.PublicationNativeSnapshot), LinkedAt: fixture.now}
	if err := db.Create(&otherLink).Error; err != nil {
		t.Fatal(err)
	}
	if historical {
		if err := db.Model(&model.TaskRepositoryLink{}).Where("id = ?", fixture.link.ID).Update("unlinked_at", fixture.now.Add(-1)).Error; err != nil {
			t.Fatal(err)
		}
	}
	document := bindingcodec.Document{Version: bindingcodec.Version, Provider: backupasset.ProviderRestic, IdentityClass: provider.IdentityNativeRepository,
		TaskID: fixture.task.ID, NodeID: fixture.node.ID, IdentitySalt: strings.Repeat("07", provider.IdentitySaltBytes), Locator: "repo", Secret: "secret",
		EndpointFacts: []string{"task:1", "node:1"}, NativeRepositoryID: strings.Repeat("a", 64), AdapterRevision: "test:v1"}
	payload, err := json.Marshal(document)
	if err != nil {
		t.Fatal(err)
	}
	binding := model.RepositoryAccessBinding{ID: "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee", RepositoryID: fixture.repository.ID, BindingKind: "task_derived_v1", EncryptedConfig: string(payload), ConfigFingerprint: "fingerprint", Status: "active"}
	if err := db.Create(&binding).Error; err != nil {
		t.Fatal(err)
	}
	policy := model.BackupRetentionPolicy{ID: "ffffffffffffffffffffffffffffffff", ScopeKind: "task_link", ScopeID: fixture.link.ID, Revision: 1, RulesJSON: `{}`, Status: "active"}
	if err := db.Create(&policy).Error; err != nil {
		t.Fatal(err)
	}
	var encryptedBefore string
	if err := db.Table("repository_access_bindings").Select("encrypted_config").Where("id = ?", binding.ID).Scan(&encryptedBefore).Error; err != nil {
		t.Fatal(err)
	}
	remover := &recordingScheduleRemover{}
	auditor := &recordingArchiveAuditor{}
	service := NewArchiveService(ArchiveDependencies{DB: db, RemoveSchedule: remover.RemoveSchedule, WriteTx: auditor.WriteTx, Now: func() time.Time { return fixture.now }})
	if _, err := service.Archive(context.Background(), fixture.task.ID); !errors.Is(err, ErrTaskArchiveSharedBinding) {
		t.Fatalf("archive shared binding owner: %v", err)
	}
	if len(remover.calls) != 0 || auditor.writes != 0 {
		t.Fatalf("conflict performed post-commit or audit work: schedules=%v audit writes=%d", remover.calls, auditor.writes)
	}
	var owner model.Task
	if err := db.First(&owner, fixture.task.ID).Error; err != nil || owner.ArchivedAt != nil || !owner.Enabled || owner.ExecutorConfig != fixture.executorConfig {
		t.Fatalf("owner changed on conflict: %+v, %v", owner, err)
	}
	var ownerLink model.TaskRepositoryLink
	if err := db.First(&ownerLink, "id = ?", fixture.link.ID).Error; err != nil || (ownerLink.UnlinkedAt != nil) != historical || ownerLink.TaskID == nil || *ownerLink.TaskID != owner.ID || ownerLink.EncryptedLegacyLocator != fixture.legacyLocator {
		t.Fatalf("owner link changed on conflict: %+v, %v", ownerLink, err)
	}
	var retainedOther model.TaskRepositoryLink
	if err := db.First(&retainedOther, "id = ?", otherLink.ID).Error; err != nil || retainedOther.UnlinkedAt != nil || retainedOther.TaskID == nil || *retainedOther.TaskID != other.ID {
		t.Fatalf("other link changed on conflict: %+v, %v", retainedOther, err)
	}
	var retainedPolicy model.BackupRetentionPolicy
	if err := db.First(&retainedPolicy, "id = ?", policy.ID).Error; err != nil || retainedPolicy.Status != "active" {
		t.Fatalf("policy changed on conflict: %+v, %v", retainedPolicy, err)
	}
	var encryptedAfter string
	if err := db.Table("repository_access_bindings").Select("encrypted_config").Where("id = ?", binding.ID).Scan(&encryptedAfter).Error; err != nil || encryptedBefore != encryptedAfter {
		t.Fatalf("binding changed on conflict: %v", err)
	}
	assertTaskArchiveHistoryPreserved(t, fixture)
	result, err := service.Archive(context.Background(), other.ID)
	if err != nil || !result.Archived || !result.Unlinked {
		t.Fatalf("archive non-owner: %+v, %v", result, err)
	}
	if err := db.Table("repository_access_bindings").Select("encrypted_config").Where("id = ?", binding.ID).Scan(&encryptedAfter).Error; err != nil || encryptedBefore != encryptedAfter {
		t.Fatalf("non-owner archive changed shared binding: %v", err)
	}
	result, err = service.Archive(context.Background(), fixture.task.ID)
	if err != nil || !result.Archived {
		t.Fatalf("archive owner after other task: %+v, %v", result, err)
	}
	assertTaskArchiveHistoryPreserved(t, fixture)
}
