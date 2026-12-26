package handlers

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/backupasset/provider"
	"xirang/backend/internal/backupasset/repository/bindingcodec"
	"xirang/backend/internal/model"
	"xirang/backend/internal/secure"

	"github.com/gin-gonic/gin"
)

func TestTaskDeleteSharedResticBindingOwnerConflict(t *testing.T) {
	t.Setenv("DATA_ENCRYPTION_KEY", "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=")
	secure.ResetForTesting()
	t.Cleanup(secure.ResetForTesting)
	db := openTaskHandlerTestDB(t)
	if err := db.AutoMigrate(&model.Node{}, &model.Task{}, &model.BackupRepository{}, &model.TaskRepositoryLink{}, &model.RepositoryAccessBinding{}); err != nil {
		t.Fatal(err)
	}
	node := model.Node{Name: "node", Host: "host", Username: "root", AuthType: "key", BackupDir: "node"}
	if err := db.Create(&node).Error; err != nil {
		t.Fatal(err)
	}
	owner := model.Task{Name: "owner", NodeID: node.ID, ExecutorType: "restic", Status: "pending", Enabled: true}
	other := model.Task{Name: "other", NodeID: node.ID, ExecutorType: "restic", Status: "pending", Enabled: true}
	if err := db.Create(&owner).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&other).Error; err != nil {
		t.Fatal(err)
	}
	repo := model.BackupRepository{ID: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", ProviderKind: "restic", DisplayName: "repo", VersionMode: "native_snapshot", Status: "online", ImmutabilityLevel: "backend_versioned"}
	if err := db.Create(&repo).Error; err != nil {
		t.Fatal(err)
	}
	for i, id := range []uint{owner.ID, other.ID} {
		link := model.TaskRepositoryLink{ID: fmt.Sprintf("%032d", i+1), TaskID: &id, RepositoryID: repo.ID, PublicationMode: "native_snapshot", LinkedAt: time.Now()}
		if err := db.Create(&link).Error; err != nil {
			t.Fatal(err)
		}
	}
	doc := bindingcodec.Document{Version: bindingcodec.Version, Provider: backupasset.ProviderRestic, IdentityClass: provider.IdentityNativeRepository,
		TaskID: owner.ID, NodeID: node.ID, IdentitySalt: strings.Repeat("07", provider.IdentitySaltBytes), Locator: "repo", Secret: "secret",
		EndpointFacts: []string{"task:1", "node:1"}, NativeRepositoryID: strings.Repeat("a", 64), AdapterRevision: "test:v1"}
	payload, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	binding := model.RepositoryAccessBinding{ID: "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb", RepositoryID: repo.ID, BindingKind: "task_derived_v1", EncryptedConfig: string(payload), ConfigFingerprint: "fingerprint", Status: "active"}
	if err := db.Create(&binding).Error; err != nil {
		t.Fatal(err)
	}
	router := gin.New()
	router.DELETE("/tasks/:id", NewTaskHandler(db, nil).Delete)
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, httptest.NewRequest(http.MethodDelete, fmt.Sprintf("/tasks/%d", owner.ID), nil))
	if recorder.Code != http.StatusConflict || !strings.Contains(recorder.Body.String(), "其他活动任务") || !strings.Contains(recorder.Body.String(), "暂停此任务") || strings.Contains(recorder.Body.String(), "secret") {
		t.Fatalf("unexpected response: status=%d body=%s", recorder.Code, recorder.Body.String())
	}
}
