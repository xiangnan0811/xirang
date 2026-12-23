//go:build linux

package provider

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"xirang/backend/internal/backupasset"
)

// Construct the same signed final-point layout produced by a hardlink
// publication while keeping the test independent of the rsync command runner.
func retainedSiblingForTest(t *testing.T, parent rsyncTreeReconcileFixture) RsyncCommittedPointReadRequest {
	t.Helper()
	attempt := parent.attempt
	attempt.RecoveryPointID = strings.Repeat("7", 32)
	attempt.AttemptID = strings.Repeat("8", 32)
	attempt.FinalComponent = attempt.RecoveryPointID
	attempt.StagingComponent = attempt.RecoveryPointID + "." + attempt.AttemptID
	attempt.PublicationMode = backupasset.PublicationVersionedHardlink
	attempt.SeedFullCopy = false
	attempt.ParentRecoveryPointID = parent.attempt.RecoveryPointID
	attempt.ParentCommitDigest = parent.commit.CommitMarkerDigest
	attempt.ParentManifestDigest = parent.commit.ManifestDigest
	dir := filepath.Join(parent.root, "points", attempt.FinalComponent)
	if err := os.MkdirAll(filepath.Join(dir, "tree"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(filepath.Join(parent.root, "points", parent.attempt.FinalComponent, "tree", "file"), filepath.Join(dir, "tree", "file")); err != nil {
		t.Fatal(err)
	}
	attemptMarker, err := encodeRsyncTreeAttemptMarkerV1(attempt, parent.input.MarkerKey)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "attempt.json"), attemptMarker, 0o600); err != nil {
		t.Fatal(err)
	}
	commit := parent.commit
	commit.RecoveryPointID = attempt.RecoveryPointID
	commit.AttemptID = attempt.AttemptID
	commit.PublicationMode = attempt.PublicationMode
	commit.ParentRecoveryPointID = attempt.ParentRecoveryPointID
	commit.ParentCommitDigest = attempt.ParentCommitDigest
	commit.CommitMarkerDigest = ""
	commit, commitMarker, err := encodeRsyncTreeCommitMarkerV1(commit, parent.input.MarkerKey)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "commit.json"), commitMarker, 0o600); err != nil {
		t.Fatal(err)
	}
	request := rsyncCommittedPointRequestForTest(parent)
	request.Attempt = attempt
	request.CommitMarkerDigest = commit.CommitMarkerDigest
	request.HardlinkRepository = true
	return request
}

func TestRsyncRetainedReadCountsOnlyAuthenticatedLinks(t *testing.T) {
	for _, scenario := range []string{"retained sibling", "external link", "forged sibling marker", "incompatible sibling path"} {
		t.Run(scenario, func(t *testing.T) {
			parent := newPublishedRsyncTreeReconcileFixture(t)
			child := retainedSiblingForTest(t, parent)
			request := rsyncCommittedPointRequestForTest(parent)
			request.HardlinkRepository = true
			switch scenario {
			case "external link":
				if err := os.Link(filepath.Join(parent.root, "points", parent.attempt.FinalComponent, "tree", "file"), filepath.Join(t.TempDir(), "external")); err != nil {
					t.Fatal(err)
				}
			case "forged sibling marker":
				path := filepath.Join(parent.root, "points", child.Attempt.FinalComponent, "commit.json")
				if err := os.WriteFile(path, []byte(`{"forged":true}`), 0o600); err != nil {
					t.Fatal(err)
				}
			case "incompatible sibling path":
				dir := filepath.Join(parent.root, "points", child.Attempt.FinalComponent, "tree")
				if err := os.Rename(filepath.Join(dir, "file"), filepath.Join(dir, "different")); err != nil {
					t.Fatal(err)
				}
			}
			_, err := NewRsyncCommittedPointRuntimeAccess(context.Background(), request)
			if scenario == "retained sibling" && err != nil {
				t.Fatalf("authenticated retained sibling rejected: %v", err)
			}
			if scenario != "retained sibling" && err == nil {
				t.Fatal("unexplained or forged retained link accepted")
			}
			if scenario == "retained sibling" {
				if _, err := NewRsyncCommittedPointRuntimeAccess(context.Background(), child); err != nil {
					t.Fatalf("child with intact parent rejected: %v", err)
				}
				session, err := OpenRsyncContentSession(context.Background(), request, EntryLocator{Native: "file"})
				if err != nil {
					t.Fatalf("pinned seed content rejected: %v", err)
				}
				if err := session.Close(); err != nil {
					t.Fatal(err)
				}
				request.HardlinkRepository = false
				if _, err := NewRsyncCommittedPointRuntimeAccess(context.Background(), request); err == nil {
					t.Fatal("ordinary full-copy point accepted external hardlinks")
				}
			}
		})
	}
}

func TestRsyncRetainedReadAfterHardlinkDeletionAndRecreation(t *testing.T) {
	fixture := newPublishedRsyncTreeReconcileFixture(t)
	source := t.TempDir()
	if err := os.WriteFile(filepath.Join(source, "a"), []byte("shared payload"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(filepath.Join(source, "a"), filepath.Join(source, "b")); err != nil {
		t.Fatal(err)
	}
	fixture.input.Source = RsyncTreeCommandSource{LocalPath: source}

	seed := fixture
	seed.attempt.RecoveryPointID = strings.Repeat("1", 32)
	seed.attempt.AttemptID = strings.Repeat("2", 32)
	seed.attempt.FinalComponent = seed.attempt.RecoveryPointID
	seed.attempt.StagingComponent = seed.attempt.RecoveryPointID + "." + seed.attempt.AttemptID
	seed.commit = runRsyncTreePublicationForTest(t, seed.strategy, seed.attempt, seed.input)

	if err := os.Remove(filepath.Join(source, "b")); err != nil {
		t.Fatal(err)
	}
	successor := seed
	successor.attempt.RecoveryPointID = strings.Repeat("3", 32)
	successor.attempt.AttemptID = strings.Repeat("4", 32)
	successor.attempt.FinalComponent = successor.attempt.RecoveryPointID
	successor.attempt.StagingComponent = successor.attempt.RecoveryPointID + "." + successor.attempt.AttemptID
	successor.attempt.PublicationMode = backupasset.PublicationVersionedHardlink
	successor.attempt.ParentRecoveryPointID = seed.attempt.RecoveryPointID
	successor.attempt.ParentCommitDigest = seed.commit.CommitMarkerDigest
	successor.attempt.ParentManifestDigest = seed.commit.ManifestDigest
	successor.commit = runRsyncTreePublicationForTest(t, successor.strategy, successor.attempt, successor.input)

	// Another transfer can select the same committed seed while the first
	// successor is still verifying. Only b survives on this branch.
	if err := os.Rename(filepath.Join(source, "a"), filepath.Join(source, "b")); err != nil {
		t.Fatal(err)
	}
	branch := successor
	branch.attempt.RecoveryPointID = strings.Repeat("9", 32)
	branch.attempt.AttemptID = strings.Repeat("8", 32)
	branch.attempt.FinalComponent = branch.attempt.RecoveryPointID
	branch.attempt.StagingComponent = branch.attempt.RecoveryPointID + "." + branch.attempt.AttemptID
	branch.commit = runRsyncTreePublicationForTest(t, branch.strategy, branch.attempt, branch.input)
	if err := os.Rename(filepath.Join(source, "b"), filepath.Join(source, "a")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(source, "b"), []byte("independent payload"), 0o600); err != nil {
		t.Fatal(err)
	}
	last := successor
	last.attempt.RecoveryPointID = strings.Repeat("5", 32)
	last.attempt.AttemptID = strings.Repeat("6", 32)
	last.attempt.FinalComponent = last.attempt.RecoveryPointID
	last.attempt.StagingComponent = last.attempt.RecoveryPointID + "." + last.attempt.AttemptID
	last.attempt.ParentRecoveryPointID = successor.attempt.RecoveryPointID
	last.attempt.ParentCommitDigest = successor.commit.CommitMarkerDigest
	last.attempt.ParentManifestDigest = successor.commit.ManifestDigest
	last.commit = runRsyncTreePublicationForTest(t, last.strategy, last.attempt, last.input)

	pointPath := func(point rsyncTreeReconcileFixture, name string) string {
		return filepath.Join(point.root, "points", point.attempt.FinalComponent, "tree", name)
	}
	stat := func(path string) os.FileInfo {
		t.Helper()
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		return info
	}
	shared := stat(pointPath(seed, "a"))
	if !os.SameFile(shared, stat(pointPath(seed, "b"))) ||
		!os.SameFile(shared, stat(pointPath(successor, "a"))) ||
		!os.SameFile(shared, stat(pointPath(branch, "b"))) ||
		!os.SameFile(shared, stat(pointPath(last, "a"))) ||
		os.SameFile(shared, stat(pointPath(last, "b"))) {
		t.Fatal("publication did not preserve the expected hardlink history")
	}
	if _, err := os.Stat(pointPath(successor, "b")); !os.IsNotExist(err) {
		t.Fatalf("deleted source path is present in successor: %v", err)
	}
	if _, err := os.Stat(pointPath(branch, "a")); !os.IsNotExist(err) {
		t.Fatalf("branch unexpectedly retained a: %v", err)
	}
	for _, point := range []rsyncTreeReconcileFixture{seed, successor, branch, last} {
		request := rsyncCommittedPointRequestForTest(point)
		request.HardlinkRepository = true
		if _, err := NewRsyncCommittedPointRuntimeAccess(context.Background(), request); err != nil {
			t.Fatalf("read point %s: %v", point.attempt.RecoveryPointID, err)
		}
	}

	request := rsyncCommittedPointRequestForTest(seed)
	request.HardlinkRepository = true
	t.Run("untrusted external link", func(t *testing.T) {
		if err := os.Link(pointPath(seed, "a"), filepath.Join(t.TempDir(), "external")); err != nil {
			t.Fatal(err)
		}
		if _, err := NewRsyncCommittedPointRuntimeAccess(context.Background(), request); err == nil {
			t.Fatal("accepted an unexplained external link")
		}
	})
	t.Run("forged nonadjacent marker", func(t *testing.T) {
		markerPath := filepath.Join(last.root, "points", last.attempt.FinalComponent, "commit.json")
		if err := os.WriteFile(markerPath, []byte(`{"forged":true}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := NewRsyncCommittedPointRuntimeAccess(context.Background(), request); err == nil {
			t.Fatal("accepted a forged nonadjacent sibling marker")
		}
	})
}

func TestRsyncRetainedReadRequiresValidParentOrDeletionReceipt(t *testing.T) {
	for _, scenario := range []string{"damaged present parent", "missing parent", "wrong receipt", "matching receipt"} {
		t.Run(scenario, func(t *testing.T) {
			parent := newPublishedRsyncTreeReconcileFixture(t)
			request := retainedSiblingForTest(t, parent)
			parentDir := filepath.Join(parent.root, "points", parent.attempt.FinalComponent)
			if scenario == "damaged present parent" {
				if err := os.Remove(filepath.Join(parentDir, "commit.json")); err != nil {
					t.Fatal(err)
				}
			} else if err := os.RemoveAll(parentDir); err != nil {
				t.Fatal(err)
			}
			operationID := strings.Repeat("c", 32)
			digest, err := deletionReceiptDigest(backupasset.ProviderRsync, DeletePointDeleted, operationID, parent.attempt.FinalComponent+":"+parent.commit.CommitMarkerDigest)
			if err != nil {
				t.Fatal(err)
			}
			if scenario != "missing parent" {
				request.PurgedParent = &RsyncParentPurgeProof{OperationID: operationID, Outcome: DeletePointDeleted, ReceiptDigest: digest}
			}
			if scenario == "wrong receipt" {
				request.PurgedParent.ReceiptDigest = strings.Repeat("0", 64)
			}
			_, err = NewRsyncCommittedPointRuntimeAccess(context.Background(), request)
			if scenario == "matching receipt" && err != nil {
				t.Fatalf("valid deletion receipt rejected: %v", err)
			}
			if scenario != "matching receipt" && err == nil {
				t.Fatal("invalid parent evidence accepted")
			}
		})
	}
}
