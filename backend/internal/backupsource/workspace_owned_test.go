package backupsource

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestWorkspaceOwnershipAndReclamation(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	first, err := CreateWorkspace()
	if err != nil {
		t.Fatal(err)
	}
	firstPath := first.Path()
	if err := os.WriteFile(filepath.Join(firstPath, "live"), []byte("live"), 0600); err != nil {
		t.Fatal(err)
	}
	second, err := CreateWorkspace()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := second.Close(); err != nil {
			t.Errorf("close second workspace: %v", err)
		}
	})
	if _, err := os.Stat(filepath.Join(firstPath, "live")); err != nil {
		t.Fatalf("active workspace was reclaimed: %v", err)
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	if err := first.Close(); err != nil {
		t.Fatalf("repeated close: %v", err)
	}
	if _, err := os.Lstat(firstPath); !os.IsNotExist(err) {
		t.Fatalf("workspace survived close: %v", err)
	}
}

func TestWorkspaceReclaimsCrashedProcess(t *testing.T) {
	if os.Getenv("XIRANG_WORKSPACE_CHILD") == "1" {
		workspace, err := CreateWorkspace()
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(2)
		}
		if os.Getenv("XIRANG_WORKSPACE_PROVEN") == "1" {
			// Simulate interruption after Close recorded that all users stopped.
			if err := markWorkspaceReclaimable(workspace.lease); err != nil {
				os.Exit(2)
			}
		}
		if err := os.WriteFile(os.Getenv("XIRANG_WORKSPACE_READY"), []byte(workspace.Path()), 0600); err != nil {
			os.Exit(2)
		}
		os.Exit(0)
	}
	for _, proven := range []bool{false, true} {
		t.Run(fmt.Sprintf("joined=%t", proven), func(t *testing.T) {
			t.Setenv("TMPDIR", t.TempDir())
			ready := filepath.Join(t.TempDir(), "ready")
			cmd := exec.Command(os.Args[0], "-test.run=^TestWorkspaceReclaimsCrashedProcess$")
			cmd.Env = append(os.Environ(), "XIRANG_WORKSPACE_CHILD=1", "XIRANG_WORKSPACE_READY="+ready)
			if proven {
				cmd.Env = append(cmd.Env, "XIRANG_WORKSPACE_PROVEN=1")
			}
			if output, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("child: %v: %s", err, output)
			}
			body, err := os.ReadFile(ready)
			if err != nil {
				t.Fatal(err)
			}
			orphan := string(body)
			if err := os.Mkdir(filepath.Join(orphan, "restricted"), 0000); err != nil {
				t.Fatal(err)
			}
			workspace, err := CreateWorkspace()
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := workspace.Close(); err != nil {
					t.Errorf("close workspace: %v", err)
				}
			})
			_, err = os.Lstat(orphan)
			if proven && !os.IsNotExist(err) {
				t.Fatalf("proven abandoned workspace survived: %v", err)
			}
			if !proven && err != nil {
				t.Fatalf("unproven abandoned workspace removed: %v", err)
			}
		})
	}
}

func TestWorkspaceReclamationRefusesUnsafeObjects(t *testing.T) {
	for _, kind := range []string{"directory-symlink", "lock-symlink", "directory-file"} {
		t.Run(kind, func(t *testing.T) {
			t.Setenv("TMPDIR", t.TempDir())
			root, err := WorkspaceRoot()
			if err != nil {
				t.Fatal(err)
			}
			name := workspacePrefix + strings.Repeat("a", 32)
			target := t.TempDir()
			sentinel := filepath.Join(target, "sentinel")
			if err := os.WriteFile(sentinel, []byte("safe"), 0600); err != nil {
				t.Fatal(err)
			}
			lock := filepath.Join(root, name+".lock")
			if kind == "lock-symlink" {
				err = os.Symlink(sentinel, lock)
			} else {
				err = os.WriteFile(lock, nil, 0600)
			}
			if err != nil {
				t.Fatal(err)
			}
			switch kind {
			case "directory-symlink":
				err = os.Symlink(target, filepath.Join(root, name))
			case "directory-file":
				err = os.WriteFile(filepath.Join(root, name), nil, 0600)
			}
			if err != nil {
				t.Fatal(err)
			}
			if workspace, err := CreateWorkspace(); err == nil {
				if err := workspace.Close(); err != nil {
					t.Errorf("close unexpected workspace: %v", err)
				}
				t.Fatal("accepted unsafe owned object")
			}
			if body, err := os.ReadFile(sentinel); err != nil || string(body) != "safe" {
				t.Fatalf("modified symlink target: %q, %v", body, err)
			}
		})
	}
}

func TestWorkspaceCleanupDoesNotFollowCapturedSymlinks(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	workspace, err := CreateWorkspace()
	if err != nil {
		t.Fatal(err)
	}
	external := t.TempDir()
	if err := os.WriteFile(filepath.Join(external, "sentinel"), []byte("safe"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(external, filepath.Join(workspace.Path(), "captured-link")); err != nil {
		t.Fatal(err)
	}
	if err := workspace.Close(); err != nil {
		t.Fatal(err)
	}
	if body, err := os.ReadFile(filepath.Join(external, "sentinel")); err != nil || string(body) != "safe" {
		t.Fatalf("modified symlink target: %q, %v", body, err)
	}
}

func TestWorkspaceConcurrentCreation(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	const count = 8
	workspaces := make([]*Workspace, count)
	errs := make([]error, count)
	var wg sync.WaitGroup
	for i := range workspaces {
		wg.Add(1)
		go func() {
			defer wg.Done()
			workspaces[i], errs[i] = CreateWorkspace()
		}()
	}
	wg.Wait()
	for i, workspace := range workspaces {
		if errs[i] != nil {
			t.Fatal(errs[i])
		}
		if _, err := os.Stat(workspace.Path()); err != nil {
			t.Fatalf("active workspace %d missing: %v", i, err)
		}
	}
	for _, workspace := range workspaces {
		if err := workspace.Close(); err != nil {
			t.Fatal(err)
		}
	}
}
