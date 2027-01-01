package handlers

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"xirang/backend/internal/model"
	"xirang/backend/internal/rsyncconfinement"
	"xirang/backend/internal/secure"
	"xirang/backend/internal/sshutil"

	"github.com/gin-gonic/gin"
	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
)

func TestParseComposedTaskUpdateStrictSources(t *testing.T) {
	req := taskUpdateRequest{ExpectedRevision: json.RawMessage(`"1"`), BackupSources: json.RawMessage(`{"version":1,"sources":[{"id":"db","kind":"postgres","database":"app","credential_id":5,"output":"app.sql"}]}`)}
	input, err := parseTaskUpdateRequest(req)
	if err != nil || input.BackupSourcesJSON == nil {
		t.Fatalf("valid source update: %v", err)
	}
	req.BackupSources = json.RawMessage(`{"version":1,"sources":[{"id":"db","kind":"postgres","Database":"app","credential_id":5,"output":"app.sql"}]}`)
	if _, err := parseTaskUpdateRequest(req); err == nil {
		t.Fatal("accepted noncanonical source field")
	}
}

func TestTaskResponseProjectsComposedSources(t *testing.T) {
	h := &TaskHandler{}
	entity := model.Task{ExecutorType: "composed", BackupSourcesJSON: `{"version":1,"sources":[{"id":"files","kind":"files","path":"/srv","output":"files"}]}`}
	response := h.taskResponse(context.Background(), entity)
	if response.BackupSources == nil || len(response.BackupSources.Sources) != 1 {
		t.Fatal("missing safe source projection")
	}
	body, err := json.Marshal(response)
	if err != nil {
		t.Fatal(err)
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(body, &raw); err != nil {
		t.Fatal(err)
	}
	if _, ok := raw["backup_sources_json"]; ok {
		t.Fatal("leaked internal source representation")
	}
}

func TestComposedPreflightManagedSSHKey(t *testing.T) {
	t.Setenv("DATA_ENCRYPTION_KEY", "FAKE_PREFLIGHT_KEY_FOR_TEST_ONLY")
	secure.ResetForTesting()
	t.Cleanup(secure.ResetForTesting)
	t.Setenv(rsyncconfinement.AllowedSourceRootsEnv, "")
	t.Setenv(rsyncconfinement.AllowedTargetRootsEnv, "")

	managed := newPreflightManagedCredential(t)
	type probeRequest struct {
		Kind  string `json:"kind"`
		Path  string `json:"path"`
		Probe bool   `json:"probe"`
	}
	requests := make(chan probeRequest, 1)
	server := startDockerSSHTestServer(t, func(_ string, channel ssh.Channel, _ <-chan struct{}) {
		var request probeRequest
		if err := json.NewDecoder(channel).Decode(&request); err != nil {
			writeDockerSSHResult(channel, nil, 1)
			return
		}
		requests <- request
		writeDockerSSHResult(channel, []byte("XIRANG-COMPOSED-PROBE-1\n"), 0)
	}, configurePreflightManagedKeyServer(managed.publicKey))
	t.Setenv("SSH_STRICT_HOST_KEY_CHECKING", "true")
	knownHostsPath := filepath.Join(t.TempDir(), "known_hosts")
	t.Setenv("SSH_KNOWN_HOSTS_PATH", knownHostsPath)
	knownHost := knownhosts.Line([]string{knownhosts.Normalize(server.addr)}, server.hostKey) + "\n"
	if err := os.WriteFile(knownHostsPath, []byte(knownHost), 0600); err != nil {
		t.Fatalf("write known hosts: %v", err)
	}

	db := openNodeHandlerTestDB(t)
	if err := db.AutoMigrate(&model.Node{}, &model.SSHKey{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	permitted, _ := seedPreflightManagedKeyNode(t, db, server, "composed-permitted", managed, sshutil.PurposeTaskBackup)
	otherPurpose, _ := seedPreflightManagedKeyNode(t, db, server, "composed-other-purpose", managed, sshutil.PurposeNodeMigration)
	handler := NewComposedBackupHandler(NewTaskHandler(db, nil), nil, func() (bool, error) { return true, nil })
	router := gin.New()
	router.POST("/tasks/composed/preflight", handler.Preflight)

	runPreflight := func(nodeID uint, sourceID ...uint) composedBackupPreflightResponse {
		t.Helper()
		body := fmt.Sprintf(`{"node_id":%d,"backup_sources":{"version":1,"sources":[{"id":"database","kind":"sqlite","path":"/srv/app.sqlite","output":"app.sqlite"}]}}`, nodeID)
		if len(sourceID) > 0 {
			body = fmt.Sprintf(`{"node_id":%d,"backup_sources":{"version":2,"sources":[{"node_id":%d,"id":"database","kind":"sqlite","path":"/srv/app.sqlite","output":"app.sqlite"}]}}`, nodeID, sourceID[0])
		}
		request := httptest.NewRequest(http.MethodPost, "/tasks/composed/preflight", strings.NewReader(body))
		request.Header.Set("Content-Type", "application/json")
		response := httptest.NewRecorder()
		router.ServeHTTP(response, request)
		if response.Code != http.StatusOK {
			t.Fatalf("preflight status=%d", response.Code)
		}
		if strings.Contains(response.Body.String(), "BEGIN OPENSSH PRIVATE KEY") {
			t.Fatal("preflight response contains private key material")
		}
		var envelope struct {
			Code int                             `json:"code"`
			Data composedBackupPreflightResponse `json:"data"`
		}
		if err := json.Unmarshal(response.Body.Bytes(), &envelope); err != nil {
			t.Fatalf("decode preflight response: %v", err)
		}
		if envelope.Code != http.StatusOK || len(envelope.Data.Sources) != 1 || envelope.Data.Sources[0].ID != "database" {
			t.Fatalf("unexpected preflight response: %+v", envelope)
		}
		return envelope.Data
	}

	ready := runPreflight(permitted.ID)
	if !ready.Ready || ready.Sources[0].Status != "ready" {
		t.Fatalf("permitted managed key preflight: %+v", ready)
	}
	command := waitDockerSSHCommand(t, server)
	if !strings.HasPrefix(command, "exec python3 -c ") || strings.Contains(command, "/srv/app.sqlite") || strings.Contains(command, managed.privateKey) {
		t.Fatal("unexpected SSH probe command or sensitive data in command")
	}
	select {
	case request := <-requests:
		if request.Kind != "sqlite" || request.Path != "/srv/app.sqlite" || !request.Probe {
			t.Fatalf("unexpected SSH probe request: %+v", request)
		}
	default:
		t.Fatal("SSH server did not receive probe request")
	}

	if cross := runPreflight(otherPurpose.ID, permitted.ID); !cross.Ready {
		t.Fatal("v2 used the primary node's unrelated credential")
	}
	_ = waitDockerSSHCommand(t, server)
	<-requests
	if cross := runPreflight(permitted.ID, otherPurpose.ID); cross.Ready || cross.Sources[0].Status != "blocked" {
		t.Fatal("v2 used primary node authorization for a forbidden source")
	}
	blocked := runPreflight(otherPurpose.ID)
	if blocked.Ready || blocked.Sources[0].Status != "blocked" || blocked.Sources[0].Code != "source_unavailable" {
		t.Fatalf("out-of-purpose managed key preflight: %+v", blocked)
	}
	select {
	case command := <-server.commands:
		t.Fatalf("out-of-purpose key executed command: %q", command)
	default:
	}

	if err := os.WriteFile(knownHostsPath, nil, 0600); err != nil {
		t.Fatalf("clear known hosts: %v", err)
	}
	blocked = runPreflight(permitted.ID)
	if blocked.Ready || blocked.Sources[0].Status != "blocked" || blocked.Sources[0].Code != "source_unavailable" {
		t.Fatalf("untrusted host preflight: %+v", blocked)
	}
	select {
	case command := <-server.commands:
		t.Fatalf("untrusted host executed command: %q", command)
	default:
	}
}
