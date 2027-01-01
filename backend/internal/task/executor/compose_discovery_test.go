package executor

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"xirang/backend/internal/backupasset/recoverylaunch"
	"xirang/backend/internal/model"
)

func TestComposeDiscoverySkipsUnselectedProject(t *testing.T) {
	root := t.TempDir()
	other := t.TempDir()
	if err := os.WriteFile(filepath.Join(other, "compose.yaml"), []byte("services: {}"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(other, filepath.Join(root, "other")); err != nil {
		t.Fatal(err)
	}
	if app, err := DiscoverCompose(context.Background(), model.Node{}, root); err != nil || app != nil {
		t.Fatal("discovered project outside selection")
	}
	if _, err := readComposeSource(context.Background(), model.Node{}, root, "other/compose.yaml"); err == nil {
		t.Fatal("read config across source boundary")
	}
}
func TestComposeDiscoveryWriterAndPublicBoundary(t *testing.T) {
	for _, image := range []string{"postgres:16", "redis:7", "mariadb:11", "pgvector/pgvector:pg17"} {
		if !excludedPauseRole(recoverylaunch.ComposeService{Image: image, SourceName: "app"}) {
			t.Fatalf("database included as app %s", image)
		}
	}
	data, err := json.Marshal(ComposeDiscovery{Ready: true, WriterIDs: []string{"private"}, ConfigPaths: []string{"private.env"}})
	if err != nil || strings.Contains(string(data), "private") {
		t.Fatal("private source metadata exposed")
	}
}
