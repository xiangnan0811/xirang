//go:build linux

package executor

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"xirang/backend/internal/backupsource"
	"xirang/backend/internal/model"
	"xirang/backend/internal/secure"
)

func TestComposedPauseRequiresSelection(t *testing.T) {
	t.Setenv("RSYNC_ALLOWED_SOURCE_PREFIXES", "")
	t.Setenv("RSYNC_ALLOWED_TARGET_PREFIXES", "")
	root := t.TempDir()
	cfg := backupsource.Config{Version: 2, Sources: []backupsource.Source{{ID: "files", Kind: backupsource.KindFiles, NodeID: 1, Path: root, Output: "files", PauseWriters: true}}}
	resolve := func(context.Context, uint) (model.Node, error) { return model.Node{ID: 1}, nil }
	for _, targets := range [][]string{nil, {strings.Repeat("b", 64)}} {
		cfg.Sources[0].PauseTargets = targets
		raw, err := backupsource.Encode(cfg)
		if err != nil {
			t.Fatal(err)
		}
		entity := model.Task{NodeID: 1, BackupSourcesJSON: raw}
		probes := ProbeComposedSourcesWithNodes(t.Context(), entity, nil, resolve)
		if len(probes) != 1 || probes[0].Status != "blocked" || probes[0].Code != "application_incomplete" {
			t.Fatal("preflight accepted unconfirmed target")
		}
		capture, err := PrepareComposedBackupWithNodes(t.Context(), entity, nil, nil, nil, resolve)
		if capture != nil {
			_ = capture.Close()
			t.Fatal("unconfirmed pause produced a complete point")
		}
		if err == nil {
			t.Fatal("unconfirmed target accepted")
		}
	}
}
func TestComposedV2CaptureAndDrift(t *testing.T) {
	t.Setenv("RSYNC_ALLOWED_SOURCE_PREFIXES", "")
	t.Setenv("RSYNC_ALLOWED_TARGET_PREFIXES", "")
	root := t.TempDir()
	database := filepath.Join(root, "state")
	db, err := sql.Open("sqlite3", database)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := db.Close(); err != nil {
			t.Errorf("close database: %v", err)
		}
	}()
	if _, err = db.Exec("PRAGMA journal_mode=WAL; CREATE TABLE event(id INTEGER); INSERT INTO event VALUES(42)"); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "attachment")
	if err = os.WriteFile(path, []byte("original"), 0400); err != nil {
		t.Fatal(err)
	}
	if err = os.Link(path, filepath.Join(root, "alias")); err != nil {
		t.Fatal(err)
	}
	other := t.TempDir()
	if err = os.WriteFile(filepath.Join(other, "record"), []byte("second"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := validateApplicationDatabases(t.Context(), root); err == nil {
		t.Fatal("raw SQLite directory accepted as an application snapshot")
	}
	cfg := backupsource.Config{Version: 2, Sources: []backupsource.Source{
		{ID: "db", NodeID: 2, Kind: "sqlite", Path: database, Output: "app/state"},
		{ID: "app", NodeID: 2, Kind: "files", Path: root, Output: "app"},
		{ID: "third", NodeID: 3, Kind: "files", Path: other, Output: "extra"},
	}}
	misplaced := cfg.Sources[0]
	misplaced.Output = "outside.db"
	if validApplicationSnapshots(cfg.Sources[1], []backupsource.Source{misplaced}) {
		t.Fatal("misplaced application database accepted")
	}
	misplaced.NodeID = 3
	if !validApplicationSnapshots(cfg.Sources[1], []backupsource.Source{misplaced}) {
		t.Fatal("another node changed the project's SQLite mapping")
	}
	raw, err := backupsource.Encode(cfg)
	if err != nil {
		t.Fatal(err)
	}
	task := model.Task{NodeID: 1, Node: model.Node{ID: 1, Host: "unused.invalid"}, BackupSourcesJSON: raw}
	run := func(resolve ComposedNodeResolver) (*ComposedBackupCapture, error) {
		return PrepareComposedBackupWithNodes(t.Context(), task, nil, nil, nil, resolve)
	}
	resolve := func(_ context.Context, id uint) (model.Node, error) { return model.Node{ID: id}, nil }
	capture, err := run(resolve)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := capture.Close(); err != nil {
			t.Errorf("close capture: %v", err)
		}
	}()
	evidence, ok := capture.NamespaceEvidence()
	if !ok || len(evidence.Operands) != 6 || evidence.Operands[0].NodeID != 2 || evidence.Operands[1].NodeID != 3 || evidence.Operands[2].SourceID != "db" {
		t.Fatal("missing independent namespace proof")
	}
	inventory, err := os.ReadFile(filepath.Join(capture.Path(), backupsource.InventoryPath))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(inventory, []byte("node_id")) || bytes.Contains(inventory, []byte(root)) {
		t.Fatal("private source leaked")
	}
	var inv backupsource.Inventory
	if err = json.Unmarshal(inventory, &inv); err != nil {
		t.Fatal(err)
	}
	if inv.Version != 2 || len(inv.Sources) != 3 {
		t.Fatal("incomplete source inventory")
	}
	for _, s := range inv.Sources {
		if !s.Verified || s.StartedAt == nil || s.StartedAt.After(s.CapturedAt) {
			t.Fatal("invalid capture window")
		}
	}
	if err := validateApplicationDatabases(t.Context(), other); err != nil {
		t.Fatal(err)
	}
	files := inv.Sources[0].Fidelity
	if len(files) != 3 || files[1].Mode != 0400 || files[1].HardlinkGroup == "" || files[1].HardlinkGroup != files[2].HardlinkGroup {
		t.Fatalf("wrong original metadata: %+v", files)
	}
	snapshot, err := sql.Open("sqlite3", "file:"+filepath.Join(capture.Path(), "app/state")+"?mode=ro&immutable=1")
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := snapshot.Close(); err != nil {
			t.Errorf("close snapshot: %v", err)
		}
	}()
	var id int
	if err = snapshot.QueryRow("SELECT id FROM event").Scan(&id); err != nil || id != 42 {
		t.Fatalf("lost WAL data: %d %v", id, err)
	}
	for _, scenario := range []string{"missing", "different", "archived", "revoked", "changed"} {
		t.Run(scenario, func(t *testing.T) {
			calls := 0
			reader := func(ctx context.Context, id uint) (model.Node, error) {
				if id == 3 {
					calls++
					switch scenario {
					case "missing":
						return model.Node{}, errors.New("not found")
					case "different":
						return model.Node{ID: 4}, nil
					case "archived":
						return model.Node{ID: id, Archived: true}, nil
					case "revoked":
						if calls > 1 {
							return model.Node{}, errors.New("revoked")
						}
					case "changed":
						if calls == 2 {
							if err := os.WriteFile(filepath.Join(root, "new"), []byte("new"), 0600); err != nil {
								t.Fatal(err)
							}
						}
					}
				}
				return resolve(ctx, id)
			}
			if result, err := run(reader); err == nil || result != nil {
				if result != nil {
					_ = result.Close()
				}
				t.Fatalf("published %s source", scenario)
			}
		})
	}
}

func TestComposedV2SealProject(t *testing.T) {
	t.Setenv("DATA_ENCRYPTION_KEY", "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=")
	secure.ResetForTesting()
	t.Cleanup(secure.ResetForTesting)
	root := t.TempDir()
	item := backupsource.InventoryItem{Output: "app"}
	for _, name := range []string{"compose.yaml", ".env", "service.env", "alias"} {
		if err := os.WriteFile(filepath.Join(root, name), []byte("private-value"), 0600); err != nil {
			t.Fatal(err)
		}
		meta := backupsource.FileMetadata{Path: "app/" + name}
		if name == "service.env" || name == "alias" {
			meta.HardlinkGroup = "test"
		}
		item.Fidelity = append(item.Fidelity, meta)
	}
	if err := sealComposedConfigs(root, &item, []string{"compose.yaml", "service.env"}); err != nil {
		t.Fatal(err)
	}
	if len(item.SealedConfigs) != 4 {
		t.Fatal("unprotected config alias")
	}
	for _, key := range item.SealedConfigs {
		data, err := os.ReadFile(filepath.Join(root, filepath.Base(key)))
		if err != nil || bytes.Contains(data, []byte("private-value")) {
			t.Fatal("plaintext config")
		}
		raw, err := backupsource.OpenConfig(key, data)
		if err != nil || string(raw) != "private-value" {
			t.Fatal("sealed config unreadable")
		}
	}
	if err := os.Symlink(".env", filepath.Join(root, "env-link")); err != nil {
		t.Fatal(err)
	}
	if sealComposedConfigs(root, &item, []string{"env-link"}) == nil {
		t.Fatal("followed config symlink")
	}
}

func TestComposedV2WriterRollback(t *testing.T) {
	root := t.TempDir()
	t.Setenv("PATH", root+":"+os.Getenv("PATH"))
	t.Setenv("WRITER_STATE", root)
	// An isolated executable fixture exercises the real lease supervisor without
	// granting any access to a Docker socket or real containers.
	script := `#!/bin/sh
set -eu
[ "$1" = "--host" ] && [ "$2" = "unix:///var/run/docker.sock" ] || exit 1
shift 2
case "$1" in
inspect) id=$6; paused=false; if [ -f "$WRITER_STATE/$id" ]; then paused=true; fi; echo "$id true $paused initial";;
pause) touch "$WRITER_STATE/$2";;
unpause) rm "$WRITER_STATE/$2";;
*) exit 1;;
esac
`
	if err := os.WriteFile(filepath.Join(root, "docker"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	first, other := strings.Repeat("a", 64), strings.Repeat("b", 64)
	if err := os.WriteFile(filepath.Join(root, other), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := pauseComposedWriters(t.Context(), model.Node{}, []string{first, other}); err == nil {
		t.Fatal("interrupted already paused writer")
	}
	if _, err := os.Stat(filepath.Join(root, first)); !os.IsNotExist(err) {
		t.Fatal("writer not resumed on partial failure")
	}
	if _, err := os.Stat(filepath.Join(root, other)); err != nil {
		t.Fatal("resumed an unrelated pause")
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	release, err := pauseComposedWriters(ctx, model.Node{}, []string{first})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = os.Stat(filepath.Join(root, first)); err != nil {
		t.Fatal("writer not paused")
	}
	cancel()
	if err = release(); err != nil {
		t.Fatal(err)
	}
	if _, err = os.Stat(filepath.Join(root, first)); !os.IsNotExist(err) {
		t.Fatal("writer not resumed on cancellation")
	}
	leaseCtx, stop := context.WithTimeout(t.Context(), 10*time.Second)
	defer stop()
	cmd, cleanup, err := composedPython(leaseCtx, model.Node{}, composedWriterSupervisor)
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err = cmd.Start(); err != nil {
		t.Fatal(err)
	}
	if err = json.NewEncoder(in).Encode([]string{first}); err != nil {
		t.Fatal(err)
	}
	var frame [1]byte
	if _, err = io.ReadFull(out, frame[:]); err != nil || frame[0] != 'P' {
		t.Fatal("writer lease not established")
	}
	if err = in.Close(); err != nil {
		t.Fatal(err)
	}
	if err = cmd.Wait(); err == nil || leaseCtx.Err() != nil {
		t.Fatal("unexpected lease end")
	}
	if _, err = os.Stat(filepath.Join(root, first)); !os.IsNotExist(err) {
		t.Fatal("lost transport left writer paused")
	}
}
