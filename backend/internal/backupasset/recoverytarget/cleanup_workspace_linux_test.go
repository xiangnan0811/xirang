//go:build linux

package recoverytarget

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

func cleanupFixture(t *testing.T, payload bool) (Request, string) {
	t.Helper()
	root := filepath.Join(t.TempDir(), "target")
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	create := directWorkspaceRequest(t, root)
	if got := serveRequest(t, create); got.Outcome != Ready {
		t.Fatalf("create: %+v", got)
	}
	sum := sha256.Sum256(create.WorkspaceMarker)
	req := Request{Version: SchemaVersion, Operation: "cleanup_workspace", JobID: create.JobID, Root: root, Name: create.Name, DirectParent: create.DirectParent, ExpectedWorkspaceMarkerSHA256: hex.EncodeToString(sum[:])}
	jobPath := filepath.Join(root, ".xirang-guided-jobs", req.JobID)
	if payload {
		inspect := Request{Version: SchemaVersion, Operation: "inspect", JobID: req.JobID, Root: root, Name: req.Name, DirectParent: req.DirectParent}
		observed := serveRequest(t, inspect)
		if observed.Outcome != Ready || observed.Identity == nil {
			t.Fatalf("inspect: %+v", observed)
		}
		prepare := inspect
		prepare.Operation = "prepare"
		prepare.Expected = observed.Identity
		prepare.ExpectedWorkspaceMarkerSHA256 = req.ExpectedWorkspaceMarkerSHA256
		prepared := serveRequest(t, prepare)
		if prepared.Outcome != Prepared || prepared.PayloadIdentity == nil {
			t.Fatalf("prepare: %+v", prepared)
		}
		req.ExpectedPayloadIdentity = prepared.PayloadIdentity
	}
	return req, jobPath
}

func TestCleanupWorkspaceRemovesOnlyPinnedPayload(t *testing.T) {
	req, jobPath := cleanupFixture(t, true)
	payload := filepath.Join(jobPath, "payload")
	outside := filepath.Join(req.Root, "outside")
	if err := os.WriteFile(outside, []byte("preserve"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(payload, "nested"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(payload, "nested", "data"), []byte("data"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(payload, "link")); err != nil {
		t.Fatal(err)
	}
	if got := serveRequest(t, req); got.Outcome != Ready {
		t.Fatalf("cleanup: %+v", got)
	}
	if _, err := os.Lstat(jobPath); !os.IsNotExist(err) {
		t.Fatalf("workspace remains: %v", err)
	}
	if data, err := os.ReadFile(outside); err != nil || string(data) != "preserve" {
		t.Fatalf("outside changed: %q %v", data, err)
	}
	if got := serveRequest(t, req); got.Outcome != Ready {
		t.Fatalf("repeat: %+v", got)
	}
}

func TestCleanupWorkspaceRejectsUnprovenState(t *testing.T) {
	for _, tc := range []struct {
		name  string
		alter func(*testing.T, *Request, string)
	}{
		{"marker", func(t *testing.T, r *Request, _ string) { r.ExpectedWorkspaceMarkerSHA256 = strings.Repeat("f", 64) }},
		{"marker replaced", func(t *testing.T, _ *Request, job string) {
			if err := os.WriteFile(filepath.Join(job, workspaceMarker), []byte("different"), 0600); err != nil {
				t.Fatal(err)
			}
		}},
		{"payload receipt absent", func(t *testing.T, r *Request, _ string) { r.ExpectedPayloadIdentity = nil }},
		{"payload identity changed", func(t *testing.T, r *Request, _ string) {
			id := *r.ExpectedPayloadIdentity
			id.Inode++
			r.ExpectedPayloadIdentity = &id
		}},
		{"unknown job entry", func(t *testing.T, _ *Request, job string) {
			if err := os.WriteFile(filepath.Join(job, "unexpected"), []byte("keep"), 0600); err != nil {
				t.Fatal(err)
			}
		}},
		{"unknown payload type", func(t *testing.T, _ *Request, job string) {
			if err := unix.Mkfifo(filepath.Join(job, "payload", "unexpected"), 0600); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req, jobPath := cleanupFixture(t, true)
			if err := os.WriteFile(filepath.Join(jobPath, "payload", "keep"), []byte("keep"), 0600); err != nil {
				t.Fatal(err)
			}
			tc.alter(t, &req, jobPath)
			if got := serveRequest(t, req); got.Outcome == Ready {
				t.Fatalf("accepted unproven state: %+v", got)
			}
			if data, err := os.ReadFile(filepath.Join(jobPath, "payload", "keep")); err != nil || string(data) != "keep" {
				t.Fatalf("payload changed: %q %v", data, err)
			}
			if _, err := os.Stat(filepath.Join(jobPath, workspaceMarker)); err != nil {
				t.Fatalf("marker removed: %v", err)
			}
		})
	}
}

func TestCleanupWorkspaceRejectsNonprivateDirectories(t *testing.T) {
	for _, tc := range []struct {
		name      string
		configure func(*testing.T, string)
	}{
		{"group writable payload", func(t *testing.T, payload string) {
			if err := os.Chmod(payload, 0770); err != nil {
				t.Fatal(err)
			}
		}},
		{"other writable payload", func(t *testing.T, payload string) {
			if err := os.Chmod(payload, 0702); err != nil {
				t.Fatal(err)
			}
		}},
		{"group writable nested directory", func(t *testing.T, payload string) {
			if err := os.Chmod(filepath.Join(payload, "nested"), 0770); err != nil {
				t.Fatal(err)
			}
		}},
		{"other writable nested directory", func(t *testing.T, payload string) {
			if err := os.Chmod(filepath.Join(payload, "nested"), 0702); err != nil {
				t.Fatal(err)
			}
		}},
		{"other owner payload", func(t *testing.T, payload string) {
			if os.Geteuid() != 0 {
				t.Skip("changing owner requires root")
			}
			if err := os.Chown(payload, 1, -1); err != nil {
				t.Skipf("cannot change owner: %v", err)
			}
		}},
		{"other owner nested directory", func(t *testing.T, payload string) {
			if os.Geteuid() != 0 {
				t.Skip("changing owner requires root")
			}
			if err := os.Chown(filepath.Join(payload, "nested"), 1, -1); err != nil {
				t.Skipf("cannot change owner: %v", err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req, jobPath := cleanupFixture(t, true)
			payload := filepath.Join(jobPath, "payload")
			nested := filepath.Join(payload, "nested")
			if err := os.Mkdir(nested, 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(nested, "keep"), []byte("keep"), 0600); err != nil {
				t.Fatal(err)
			}
			tc.configure(t, payload)
			if got := serveRequest(t, req); got.Outcome != SourceDrift {
				t.Fatalf("nonprivate directory: %+v", got)
			}
			if _, err := os.Lstat(filepath.Join(nested, "keep")); err != nil {
				t.Fatalf("payload changed: %v", err)
			}
			if _, err := os.Lstat(filepath.Join(jobPath, workspaceMarker)); err != nil {
				t.Fatalf("marker removed: %v", err)
			}
		})
	}
}

func TestCleanupWorkspaceRejectsReplacedParent(t *testing.T) {
	req, jobPath := cleanupFixture(t, true)
	if err := os.Rename(req.Root, req.Root+"-old"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(req.Root, 0700); err != nil {
		t.Fatal(err)
	}
	if got := serveRequest(t, req); got.Outcome == Ready {
		t.Fatalf("accepted replaced parent: %+v", got)
	}
	if _, err := os.Stat(strings.Replace(jobPath, req.Root, req.Root+"-old", 1)); err != nil {
		t.Fatalf("old workspace changed: %v", err)
	}
}

func TestCleanupWorkspaceRejectsReplacedPayload(t *testing.T) {
	req, jobPath := cleanupFixture(t, true)
	payload := filepath.Join(jobPath, "payload")
	moved := filepath.Join(req.Root, "saved-payload")
	if err := os.Rename(payload, moved); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(payload, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(payload, "keep"), []byte("replacement"), 0600); err != nil {
		t.Fatal(err)
	}
	if got := serveRequest(t, req); got.Outcome == Ready {
		t.Fatalf("accepted replaced payload: %+v", got)
	}
	if data, err := os.ReadFile(filepath.Join(payload, "keep")); err != nil || string(data) != "replacement" {
		t.Fatalf("replacement changed: %q %v", data, err)
	}
	if _, err := os.Stat(moved); err != nil {
		t.Fatalf("original payload changed: %v", err)
	}
}

func TestCleanupWorkspacePreservesPublishedLeaf(t *testing.T) {
	req, jobPath := cleanupFixture(t, true)
	payload := filepath.Join(jobPath, "payload")
	if err := os.WriteFile(filepath.Join(payload, "data"), []byte("published"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(payload, filepath.Join(req.Root, req.Name)); err != nil {
		t.Fatal(err)
	}
	if got := serveRequest(t, req); got.Outcome != Ready {
		t.Fatalf("cleanup after publish: %+v", got)
	}
	if data, err := os.ReadFile(filepath.Join(req.Root, req.Name, "data")); err != nil || string(data) != "published" {
		t.Fatalf("published data changed: %q %v", data, err)
	}
}

func TestCleanupWorkspaceFrame(t *testing.T) {
	req, _ := cleanupFixture(t, false)
	frame, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name  string
		alter func(map[string]json.RawMessage)
	}{
		{"missing direct parent", func(m map[string]json.RawMessage) { delete(m, "direct_parent") }},
		{"missing marker", func(m map[string]json.RawMessage) { delete(m, "expected_workspace_marker_sha256") }},
		{"incomplete payload identity", func(m map[string]json.RawMessage) { m["expected_payload_identity"] = json.RawMessage(`{"inode":2}`) }},
		{"extra field", func(m map[string]json.RawMessage) { m["pg_containers"] = json.RawMessage(`[]`) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var copy map[string]json.RawMessage
			if err := json.Unmarshal(frame, &copy); err != nil {
				t.Fatal(err)
			}
			tc.alter(copy)
			data, err := json.Marshal(copy)
			if err != nil {
				t.Fatal(err)
			}
			if _, ok := decodeRequest(data); ok {
				t.Fatal("accepted invalid cleanup frame")
			}
		})
	}
}
