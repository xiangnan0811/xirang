package executor

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"xirang/backend/internal/backupsource"
	"xirang/backend/internal/model"
	"xirang/backend/internal/rsyncconfinement"
)

func TestComposedSQLiteHeadersAcrossSelections(t *testing.T) {
	for _, rel := range []string{"db", "state.weird", ".xirang-volumes/data/state", ".xirang-volumes/data/.xirang-images/state"} {
		t.Run(rel, func(t *testing.T) {
			root := t.TempDir()
			name := filepath.Join(root, rel)
			if err := os.MkdirAll(filepath.Dir(name), 0700); err != nil {
				t.Fatal(err)
			}
			db, err := sql.Open("sqlite3", name)
			if err != nil {
				t.Fatal(err)
			}
			defer func() {
				if err := db.Close(); err != nil {
					t.Errorf("close database: %v", err)
				}
			}()
			if _, err := db.Exec("PRAGMA journal_mode=WAL; CREATE TABLE live(value TEXT); INSERT INTO live VALUES ('entry')"); err != nil {
				t.Fatal(err)
			}
			if err := validateApplicationDatabases(t.Context(), root); err == nil || !strings.Contains(err.Error(), "SQLite") {
				t.Fatal("ordinary file path bypassed snapshot requirement")
			}
			if !strings.HasPrefix(rel, ".") {
				raw, err := backupsource.Encode(backupsource.Config{Version: 2, Sources: []backupsource.Source{{ID: "data", Kind: "files", NodeID: 1, Path: root, Output: "data"}}})
				if err != nil {
					t.Fatal(err)
				}
				result, err := PrepareComposedBackupWithNodes(t.Context(), model.Task{NodeID: 1, BackupSourcesJSON: raw}, nil, nil, nil, func(context.Context, uint) (model.Node, error) { return model.Node{ID: 1}, nil })
				if result != nil {
					_ = result.Close()
					t.Fatal("raw SQLite accepted as files")
				}
				if err == nil || !strings.Contains(err.Error(), "SQLite") {
					t.Fatalf("unexpected refusal: %v", err)
				}
			}
		})
	}
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, ".xirang-images"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".xirang-images", "layer.tar"), []byte("SQLite format 3\x00"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "tiny"), []byte("SQL"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := validateApplicationDatabases(t.Context(), root); err != nil {
		t.Fatal(err)
	}
}

func TestComposedMetadataRecheck(t *testing.T) {
	for _, scenario := range []string{"mode", "link", "config_alias", "volume_link", "volume_mode", "volume_config_alias"} {
		t.Run(scenario, func(t *testing.T) {
			root := t.TempDir()
			live := root
			output := "app"
			if strings.HasPrefix(scenario, "volume_") {
				live = t.TempDir()
				output += "/.xirang-volumes/data"
			}
			name := "document"
			if strings.Contains(scenario, "alias") {
				name = ".env"
			}
			file := filepath.Join(live, name)
			alias := filepath.Join(live, "alias")
			if err := os.WriteFile(file, []byte("stable content"), 0644); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(file, 0644); err != nil {
				t.Fatal(err)
			}
			if err := os.Link(file, alias); err != nil {
				t.Fatal(err)
			}
			src := backupsource.Source{ID: "data", Kind: "files", NodeID: 1, Path: live, Output: output}
			workspace := t.TempDir()
			staged := filepath.Join(workspace, "tree", src.Output)
			if err := os.MkdirAll(filepath.Dir(staged), 0700); err != nil {
				t.Fatal(err)
			}
			if err := captureComposedFiles(t.Context(), model.Task{}, rsyncconfinement.Policy{}, src, staged, workspace, nil); err != nil {
				t.Fatal(err)
			}
			expected, err := sourceFileMetadata(t.Context(), model.Node{}, src, staged)
			if err != nil {
				t.Fatal(err)
			}
			if err := verifySourceMetadata(t.Context(), model.Node{}, src, staged, expected); err != nil {
				t.Fatal(err)
			}
			if strings.HasSuffix(scenario, "mode") {
				if err := os.Chmod(file, 0600); err != nil {
					t.Fatal(err)
				}
			} else {
				parentInfo, err := os.Stat(live)
				if err != nil {
					t.Fatal(err)
				}
				info, err := os.Stat(alias)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.Remove(alias); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(alias, []byte("stable content"), 0644); err != nil {
					t.Fatal(err)
				}
				if err := os.Chmod(alias, info.Mode()); err != nil {
					t.Fatal(err)
				}
				if err := os.Chtimes(alias, info.ModTime(), info.ModTime()); err != nil {
					t.Fatal(err)
				}
				if err := os.Chtimes(live, parentInfo.ModTime(), parentInfo.ModTime()); err != nil {
					t.Fatal(err)
				}
			}
			if err := verifyComposedFiles(t.Context(), model.Task{}, rsyncconfinement.Policy{}, src, staged); err != nil {
				t.Fatalf("content unexpectedly changed: %v", err)
			}
			if err := verifySourceMetadata(t.Context(), model.Node{}, src, staged, expected); err == nil {
				t.Fatal("metadata-only drift accepted")
			}
		})
	}
}

func TestComposedVerifiedPGBindExclusion(t *testing.T) {
	root := t.TempDir()
	src := backupsource.Source{ID: "app", Path: root, Kind: "files", Output: "app"}
	for _, rel := range []string{"nested/pgdata/global/pg_control", "nested/pgdata/PG_VERSION", "other/pgdata/keep", "nested/data/keep"} {
		p := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("data"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	app := &ComposeDiscovery{projects: map[string]composeProject{"nested": {PGDataBindPaths: []string{"pgdata"}}}}
	for _, known := range []bool{true, false} {
		workspace := t.TempDir()
		staged := filepath.Join(workspace, "tree")
		scoped := src
		if known {
			scoped = excludeVerifiedPGData(src, verifiedPGDataPaths(app))
		}
		if err := captureComposedFiles(t.Context(), model.Task{}, rsyncconfinement.Policy{}, scoped, staged, workspace, nil); err != nil {
			t.Fatal(err)
		}
		if err := verifyComposedFiles(t.Context(), model.Task{}, rsyncconfinement.Policy{}, scoped, staged); err != nil {
			t.Fatal(err)
		}
		if err := validateApplicationDatabases(t.Context(), staged); (err == nil) != known {
			t.Fatal("physical PG directory improperly classified")
		}
		rows, err := sourceFileMetadata(t.Context(), model.Node{}, scoped, staged)
		if err != nil {
			t.Fatal(err)
		}
		if err := verifySourceMetadata(t.Context(), model.Node{}, scoped, staged, rows); err != nil {
			t.Fatal(err)
		}
		for _, row := range rows {
			if known && strings.HasPrefix(row.Path, "app/nested/pgdata") {
				t.Fatal("physical directory included in verified metadata")
			}
		}
		for _, rel := range []string{"other/pgdata/keep", "nested/data/keep"} {
			if _, err := os.Stat(filepath.Join(staged, rel)); err != nil {
				t.Fatal("unrelated bind excluded")
			}
		}
	}
}

func TestComposedCombinedSealingBudget(t *testing.T) {
	projects := map[string]*ComposeDiscovery{"a": {sealBytes: backupsource.MaxSealedTotalBytes - 1}, "b": {sealBytes: 1}}
	if composeSealBudgetExceeded(projects) {
		t.Fatal("exact budget blocked")
	}
	projects["b"].sealBytes++
	if !composeSealBudgetExceeded(projects) {
		t.Fatal("combined over-limit plan accepted")
	}
}
