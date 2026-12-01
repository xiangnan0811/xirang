package handlers

import (
	"context"
	"encoding/json"
	"testing"

	"xirang/backend/internal/model"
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
