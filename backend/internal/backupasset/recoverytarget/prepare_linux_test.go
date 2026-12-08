//go:build linux

package recoverytarget

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

func TestPrepareCreatesPrivateStageAndOnlyAcknowledgedResume(t *testing.T) {
	f := newUnpreparedFixture(t)
	r := f.prepareRequest(t)
	prepared := serveRequest(t, r)
	if prepared.Outcome != Prepared || prepared.PayloadIdentity == nil {
		t.Fatalf("prepare: %+v", prepared)
	}
	st, err := os.Stat(f.payload)
	if err != nil || !st.IsDir() || st.Mode().Perm() != 0o700 {
		t.Fatalf("stage mode: %v, %v", st, err)
	}
	if _, err := os.Lstat(filepath.Join(f.parent, "restored")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("unexpected destination: %v", err)
	}
	if got := Execute(r); got.Outcome != Conflict {
		t.Fatalf("unacknowledged collision: %+v", got)
	}
	if err := os.WriteFile(filepath.Join(f.payload, "transferred"), []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	r.ExpectedPayloadIdentity = prepared.PayloadIdentity
	resumed := serveRequest(t, r)
	if resumed.Outcome != Prepared || resumed.PayloadIdentity == nil || *resumed.PayloadIdentity != *prepared.PayloadIdentity {
		t.Fatalf("resume: %+v", resumed)
	}
	if data, err := os.ReadFile(filepath.Join(f.payload, "transferred")); err != nil || string(data) != "keep" {
		t.Fatalf("resume changed data: %q, %v", data, err)
	}
	if err := os.Chmod(f.payload, 0o755); err != nil {
		t.Fatal(err)
	}
	if got := Execute(r); got.Outcome != SourceDrift {
		t.Fatalf("nonprivate resume: %+v", got)
	}
	if err := os.Chmod(f.payload, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(f.payload, f.payload+"-original"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(f.payload, 0o700); err != nil {
		t.Fatal(err)
	}
	if got := Execute(r); got.Outcome != SourceDrift {
		t.Fatalf("replaced stage: %+v", got)
	}
}

func TestPrepareUnderRestrictiveUmask(t *testing.T) {
	f := newUnpreparedFixture(t)
	r := f.prepareRequest(t)
	old := unix.Umask(0o777)
	defer unix.Umask(old)
	if got := Execute(r); got.Outcome != Prepared {
		t.Fatalf("prepare: %+v", got)
	}
	st, err := os.Stat(f.payload)
	if err != nil || st.Mode().Perm() != 0o700 {
		t.Fatalf("private payload: %v, %v", st, err)
	}
}

func TestPrepareRejectsUnsafeMarkerBeforeWriting(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*testing.T, fixture, *Request)
	}{
		{"digest mismatch", func(t *testing.T, f fixture, r *Request) { r.ExpectedWorkspaceMarkerSHA256 = strings.Repeat("0", 64) }},
		{"changed marker", func(t *testing.T, f fixture, r *Request) {
			if err := os.WriteFile(filepath.Join(f.jobDir, workspaceMarker), []byte("changed"), 0o600); err != nil {
				t.Fatal(err)
			}
		}},
		{"nonprivate marker", func(t *testing.T, f fixture, r *Request) {
			if err := os.Chmod(filepath.Join(f.jobDir, workspaceMarker), 0o644); err != nil {
				t.Fatal(err)
			}
		}},
		{"hardlinked marker", func(t *testing.T, f fixture, r *Request) {
			if err := os.Link(filepath.Join(f.jobDir, workspaceMarker), filepath.Join(f.root, "other")); err != nil {
				t.Fatal(err)
			}
		}},
		{"symlink marker", func(t *testing.T, f fixture, r *Request) {
			p := filepath.Join(f.jobDir, workspaceMarker)
			if err := os.Rename(p, p+"-original"); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(workspaceMarker+"-original", p); err != nil {
				t.Fatal(err)
			}
		}},
		{"oversized marker", func(t *testing.T, f fixture, r *Request) {
			if err := os.WriteFile(filepath.Join(f.jobDir, workspaceMarker), bytes.Repeat([]byte("x"), workspaceMarkerMaxBytes+1), 0o600); err != nil {
				t.Fatal(err)
			}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newUnpreparedFixture(t)
			r := f.prepareRequest(t)
			tc.mutate(t, f, &r)
			if got := Execute(r); got.Outcome != SourceDrift {
				t.Fatalf("prepare: %+v", got)
			}
			if _, err := os.Lstat(f.payload); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("payload created: %v", err)
			}
			if _, err := os.Lstat(filepath.Join(f.parent, "restored")); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("destination created: %v", err)
			}
		})
	}
}

func TestPrepareRejectsCollisionAndStaleParent(t *testing.T) {
	t.Run("preexisting stage", func(t *testing.T) {
		f := newUnpreparedFixture(t)
		r := f.prepareRequest(t)
		if err := os.Mkdir(f.payload, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(f.payload, "keep"), []byte("original"), 0o600); err != nil {
			t.Fatal(err)
		}
		if got := Execute(r); got.Outcome != Conflict {
			t.Fatalf("prepare: %+v", got)
		}
		if content, err := os.ReadFile(filepath.Join(f.payload, "keep")); err != nil || string(content) != "original" {
			t.Fatalf("original %q, %v", content, err)
		}
	})
	t.Run("changed parent", func(t *testing.T) {
		f := newUnpreparedFixture(t)
		r := f.prepareRequest(t)
		if err := os.Rename(f.parent, f.parent+"-original"); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(f.parent, 0o700); err != nil {
			t.Fatal(err)
		}
		if got := Execute(r); got.Outcome != Unavailable {
			t.Fatalf("prepare: %+v", got)
		}
		if _, err := os.Lstat(f.payload); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("payload created: %v", err)
		}
	})
	t.Run("target is stage", func(t *testing.T) {
		f := newUnpreparedFixture(t)
		r := f.inspect
		r.Parent = "jobs/" + job
		r.Name = "payload"
		if ValidateRequest(r) {
			t.Fatal("stage accepted as final destination")
		}
		if got := Execute(r); got.Outcome != InvalidRequest {
			t.Fatalf("inspect: %+v", got)
		}
		if _, err := os.Lstat(f.payload); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("payload created: %v", err)
		}
	})
}

func TestPrepareUncertainEffectsAreNotAcknowledged(t *testing.T) {
	for _, mode := range []string{"mkdir response", "sync failure", "marker changed after mkdir"} {
		t.Run(mode, func(t *testing.T) {
			f := newUnpreparedFixture(t)
			r := f.prepareRequest(t)
			op := operations{
				mkdir: func(fd int, name string, perm uint32) error {
					if err := unix.Mkdirat(fd, name, perm); err != nil {
						return err
					}
					if mode == "mkdir response" {
						return unix.EIO
					}
					if mode == "marker changed after mkdir" {
						if err := os.WriteFile(filepath.Join(f.jobDir, workspaceMarker), []byte("changed"), 0o600); err != nil {
							t.Fatal(err)
						}
					}
					return nil
				},
				sync: func(fd int) error {
					if mode == "sync failure" {
						return unix.EIO
					}
					return unix.Fsync(fd)
				},
			}
			if got := execute(r, op); got.Outcome != Unknown || got.PayloadIdentity != nil {
				t.Fatalf("prepare: %+v", got)
			}
			if _, err := os.Stat(f.payload); err != nil {
				t.Fatal(err)
			}
			if mode != "marker changed after mkdir" {
				if got := Execute(r); got.Outcome != Conflict {
					t.Fatalf("replay: %+v", got)
				}
			}
		})
	}
}

func TestPublishBindsMarkerAndPreparedPayload(t *testing.T) {
	t.Run("marker changed", func(t *testing.T) {
		f := newFixture(t)
		r := f.publishRequest(t)
		if err := os.WriteFile(filepath.Join(f.jobDir, workspaceMarker), []byte("changed"), 0o600); err != nil {
			t.Fatal(err)
		}
		if got := Execute(r); got.Outcome != SourceDrift {
			t.Fatalf("publish: %+v", got)
		}
		if _, err := os.Lstat(filepath.Join(f.parent, "restored")); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("destination created: %v", err)
		}
	})
	t.Run("payload replaced", func(t *testing.T) {
		f := newFixture(t)
		r := f.publishRequest(t)
		if err := os.Rename(f.payload, f.payload+"-original"); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(f.payload, 0o700); err != nil {
			t.Fatal(err)
		}
		if got := Execute(r); got.Outcome != SourceDrift {
			t.Fatalf("publish: %+v", got)
		}
		if _, err := os.Lstat(filepath.Join(f.parent, "restored")); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("destination created: %v", err)
		}
	})
	t.Run("marker changed during verification", func(t *testing.T) {
		f := newFixture(t)
		r := f.publishRequest(t)
		changed := false
		op := operations{rename: unix.Renameat2, sync: func(fd int) error {
			if !changed {
				changed = true
				if err := os.WriteFile(filepath.Join(f.jobDir, workspaceMarker), []byte("changed"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			return unix.Fsync(fd)
		}}
		if got := execute(r, op); got.Outcome != Unavailable {
			t.Fatalf("publish: %+v", got)
		}
		if _, err := os.Lstat(filepath.Join(f.parent, "restored")); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("destination created: %v", err)
		}
	})
	t.Run("marker changed after rename", func(t *testing.T) {
		f := newFixture(t)
		r := f.publishRequest(t)
		renamed := false
		op := operations{
			rename: func(old int, source string, target int, name string, flags uint) error {
				if err := unix.Renameat2(old, source, target, name, flags); err != nil {
					return err
				}
				renamed = true
				return nil
			},
			sync: func(fd int) error {
				if renamed {
					renamed = false
					if err := os.WriteFile(filepath.Join(f.jobDir, workspaceMarker), []byte("changed"), 0o600); err != nil {
						t.Fatal(err)
					}
				}
				return unix.Fsync(fd)
			},
		}
		if got := execute(r, op); got.Outcome != Unknown {
			t.Fatalf("publish: %+v", got)
		}
		if _, err := os.Stat(filepath.Join(f.parent, "restored")); err != nil {
			t.Fatal(err)
		}
	})
}

func TestPrepareAndPublishRejectIncompleteWireFrames(t *testing.T) {
	f := newFixture(t)
	prepare := f.prepareRequest(t)
	publish := f.publishRequest(t)
	cases := []struct {
		name    string
		request Request
		mutate  func(map[string]json.RawMessage)
	}{
		{"prepare missing marker", prepare, func(raw map[string]json.RawMessage) { delete(raw, "expected_workspace_marker_sha256") }},
		{"publish missing marker", publish, func(raw map[string]json.RawMessage) { delete(raw, "expected_workspace_marker_sha256") }},
		{"publish missing payload identity", publish, func(raw map[string]json.RawMessage) { delete(raw, "expected_payload_identity") }},
		{"prepare null payload identity", prepare, func(raw map[string]json.RawMessage) { raw["expected_payload_identity"] = json.RawMessage("null") }},
		{"prepare unexpected items", prepare, func(raw map[string]json.RawMessage) { raw["items"] = json.RawMessage("[]") }},
		{"inspect unexpected marker", f.inspect, func(raw map[string]json.RawMessage) {
			raw["expected_workspace_marker_sha256"] = json.RawMessage(`"` + f.markerSHA + `"`)
		}},
		{"payload identity extra field", publish, func(raw map[string]json.RawMessage) {
			raw["expected_payload_identity"] = json.RawMessage(`{"device":1,"inode":2,"mount_id":3,"extra":4}`)
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			frame, err := json.Marshal(tc.request)
			if err != nil {
				t.Fatal(err)
			}
			var raw map[string]json.RawMessage
			if err := json.Unmarshal(frame, &raw); err != nil {
				t.Fatal(err)
			}
			tc.mutate(raw)
			bad, err := json.Marshal(raw)
			if err != nil {
				t.Fatal(err)
			}
			var output bytes.Buffer
			if err := Serve(bytes.NewReader(bad), &output); err != nil {
				t.Fatal(err)
			}
			var result Response
			if err := json.Unmarshal(output.Bytes(), &result); err != nil || result.Outcome != InvalidRequest {
				t.Fatalf("frame: %s, %v", output.String(), err)
			}
		})
	}
}
