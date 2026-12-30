//go:build linux

package provider

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"xirang/backend/internal/backupasset"
)

func TestRsyncRootIdentitySchemeSurvivesMountIDChange(t *testing.T) {
	marker := strings.Repeat("a", 64)
	first := rsyncManagedTree{rootDevice: 11, rootInode: 12, rootMountID: 13}
	remounted := first
	remounted.rootMountID++
	if first.identityDigest(marker) == remounted.identityDigest(marker) {
		t.Fatal("legacy identity did not bind mount ID")
	}
	if first.durableIdentityDigest(marker) != remounted.durableIdentityDigest(marker) {
		t.Fatal("durable identity changed with mount ID")
	}
	for _, changed := range []rsyncManagedTree{{rootDevice: 99, rootInode: 12}, {rootDevice: 11, rootInode: 99}} {
		if first.durableIdentityDigest(marker) == changed.durableIdentityDigest(marker) {
			t.Fatal("durable identity ignored device or inode")
		}
	}
	if first.durableIdentityDigest(marker) == first.durableIdentityDigest(strings.Repeat("b", 64)) {
		t.Fatal("durable identity ignored marker")
	}
}

func TestComposedRootCheckUsesBoundIdentityWithoutRepair(t *testing.T) {
	for _, scheme := range []RsyncRootIdentityScheme{"", RsyncRootIdentityDurableV1} {
		fixture := newPublishedRsyncTreeFixtureWithScheme(t, scheme)
		ctx := context.Background()
		check := func(attempt RsyncTreeAttemptV1) error {
			return CheckComposedPublicationRoot(ctx, fixture.root, attempt)
		}
		if err := check(fixture.attempt); err != nil {
			t.Fatalf("original root rejected: %v", err)
		}
		tree, err := openRsyncManagedTreeReadOnly(fixture.root)
		if err != nil {
			t.Fatal(err)
		}
		if err := tree.Close(); err != nil {
			t.Fatal(err)
		}
		attempt := fixture.attempt
		tree.rootMountID++
		if scheme == "" {
			attempt.ManagedRootIdentityDigest = tree.identityDigest(attempt.RepositoryMarkerDigest)
			if err := check(attempt); !errors.Is(err, backupasset.ErrConflict) {
				t.Fatalf("legacy mount drift accepted: %v", err)
			}
		} else {
			attempt.ManagedRootIdentityDigest = tree.durableIdentityDigest(attempt.RepositoryMarkerDigest)
			if err := check(attempt); err != nil {
				t.Fatalf("durable root rejected mount-only change: %v", err)
			}
			tree.rootDevice++
			attempt.ManagedRootIdentityDigest = tree.durableIdentityDigest(attempt.RepositoryMarkerDigest)
			if err := check(attempt); !errors.Is(err, backupasset.ErrConflict) {
				t.Fatalf("durable root accepted device drift: %v", err)
			}
		}
		staging := filepath.Join(fixture.root, "staging")
		if err := os.Remove(staging); err != nil {
			t.Fatal(err)
		}
		if err := check(fixture.attempt); !errors.Is(err, os.ErrNotExist) || strings.Contains(err.Error(), fixture.root) {
			t.Fatalf("missing control directory was not safely rejected: %v", err)
		}
		if _, err := os.Stat(staging); !os.IsNotExist(err) {
			t.Fatalf("read-only check recreated staging: %v", err)
		}
	}
}

func TestRsyncDurableRootProtectsReadReconcilePrepareAndDeletion(t *testing.T) {
	fixture := newPublishedRsyncTreeFixtureWithScheme(t, RsyncRootIdentityDurableV1)
	ctx := context.Background()
	if _, err := NewRsyncCommittedPointRuntimeAccess(ctx, rsyncCommittedPointRequestForTest(fixture)); err != nil {
		t.Fatalf("genuine root read: %v", err)
	}
	if _, err := fixture.strategy.Reconcile(ctx, fixture.request()); err != nil {
		t.Fatalf("genuine root reconciliation: %v", err)
	}
	deleter, err := NewRsyncPointDeleter(nil)
	if err != nil {
		t.Fatal(err)
	}
	access := RsyncPointDeletionAccess{ManagedRoot: fixture.root, MarkerKey: fixture.input.MarkerKey, Attempt: fixture.attempt, CommitMarkerDigest: fixture.commit.CommitMarkerDigest, SourceFingerprint: fixture.commit.SourceFingerprint}
	request := DeletePointRequest{Snapshot: ReadSnapshot{RepositoryID: fixture.attempt.RepositoryID, CapabilityRevision: 1, SourceRevision: fixture.commit.SourceFingerprint, Access: AccessBinding{Provider: backupasset.ProviderRsync, RepositoryID: fixture.attempt.RepositoryID, Locator: fixture.root, AdapterData: access}}, Point: PointLocator{Native: fixture.attempt.FinalComponent}, ExpectedSourceRevision: fixture.commit.SourceFingerprint, OperationID: strings.Repeat("e", 32)}

	original := fixture.root + "-original"
	if err := os.Rename(fixture.root, original); err != nil {
		t.Fatal(err)
	}
	copyRsyncTestTree(t, original, fixture.root)
	if _, err := NewRsyncCommittedPointRuntimeAccess(ctx, rsyncCommittedPointRequestForTest(fixture)); !errors.Is(err, backupasset.ErrConflict) {
		t.Fatalf("copied root read error = %v", err)
	}
	if _, err := fixture.strategy.Reconcile(ctx, fixture.request()); !errors.Is(err, backupasset.ErrConflict) {
		t.Fatalf("copied root reconcile error = %v", err)
	}
	prepare := PublicationPrepareRequest{Attempt: NewRsyncTreePublicationAttempt(fixture.attempt), RsyncTreeInput: &fixture.input}
	if _, err := fixture.strategy.Prepare(ctx, prepare); !errors.Is(err, backupasset.ErrConflict) {
		t.Fatalf("copied root prepare error = %v", err)
	}
	for _, absent := range []bool{false, true} {
		if absent {
			if err := os.RemoveAll(filepath.Join(fixture.root, "points", fixture.attempt.FinalComponent)); err != nil {
				t.Fatal(err)
			}
		}
		result, err := deleter.DeletePoint(ctx, request)
		if !errors.Is(err, ErrDeletePointIdentityConflict) || result.ReceiptDigest != "" {
			t.Fatalf("copied root deletion absent=%v: result=%+v error=%v", absent, result, err)
		}
	}
	if err := os.RemoveAll(fixture.root); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(fixture.root, 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.strategy.Prepare(ctx, prepare); err == nil {
		t.Fatal("empty substitute root accepted")
	}
	if _, err := deleter.DeletePoint(ctx, request); err == nil {
		t.Fatal("empty substitute root deletion accepted")
	}
	entries, err := os.ReadDir(fixture.root)
	if err != nil || len(entries) != 0 {
		t.Fatalf("operations changed substitute root: %v %v", entries, err)
	}
	if err := os.Remove(fixture.root); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(original, fixture.root); err != nil {
		t.Fatal(err)
	}
	result, err := deleter.DeletePoint(ctx, request)
	if err != nil || result.Outcome != DeletePointDeleted || result.ReceiptDigest == "" {
		t.Fatalf("genuine root deletion: %+v %v", result, err)
	}
	result, err = deleter.DeletePoint(ctx, request)
	if err != nil || result.Outcome != DeletePointAlreadyAbsent || result.ReceiptDigest == "" {
		t.Fatalf("genuine root absence: %+v %v", result, err)
	}
}

func copyRsyncTestTree(t *testing.T, source, destination string) {
	t.Helper()
	err := filepath.WalkDir(source, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(source, path)
		if err != nil {
			return err
		}
		target := filepath.Join(destination, rel)
		if entry.IsDir() {
			return os.Mkdir(target, 0700)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		return os.WriteFile(target, data, 0600)
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestRsyncRootIdentitySelectorCodec(t *testing.T) {
	attempt := rsyncTreeAttemptForMarkerTest()
	legacy, err := EncodePublicationAttempt(NewRsyncTreePublicationAttempt(attempt))
	if err != nil || strings.Contains(legacy, "root_identity_scheme") {
		t.Fatalf("legacy attempt encoding changed: %q %v", legacy, err)
	}
	key := []byte("FAKE_RSYNC_TREE_MARKER_KEY_32_BYTES")
	legacyMarker, err := encodeRsyncTreeAttemptMarkerV1(attempt, key)
	if err != nil || strings.Contains(string(legacyMarker), "root_identity_scheme") {
		t.Fatalf("legacy marker encoding changed: %s %v", legacyMarker, err)
	}
	attempt.RootIdentityScheme = RsyncRootIdentityDurableV1
	encoded, err := EncodePublicationAttempt(NewRsyncTreePublicationAttempt(attempt))
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := DecodeRsyncTreeAttemptV1(encoded)
	if err != nil || decoded != attempt {
		t.Fatalf("durable attempt round trip: %+v %v", decoded, err)
	}
	marker, err := encodeRsyncTreeAttemptMarkerV1(attempt, key)
	if err != nil {
		t.Fatal(err)
	}
	decoded, err = decodeRsyncTreeAttemptMarkerV1(marker, key)
	if err != nil || decoded != attempt {
		t.Fatalf("durable marker round trip: %+v %v", decoded, err)
	}
	tampered := strings.Replace(string(marker), `"root_identity_scheme":"durable_v1"`, `"root_identity_scheme":""`, 1)
	if _, err := decodeRsyncTreeAttemptMarkerV1([]byte(tampered), key); !errors.Is(err, backupasset.ErrConflict) {
		t.Fatalf("tampered selector marker error = %v", err)
	}
	unknownEncoded := strings.Replace(encoded, `"root_identity_scheme":"durable_v1"`, `"root_identity_scheme":"unknown"`, 1)
	if _, err := DecodeRsyncTreeAttemptV1(unknownEncoded); err == nil {
		t.Fatal("unknown encoded selector accepted")
	}
	attempt.RootIdentityScheme = "unknown"
	if err := attempt.Validate(); err == nil {
		t.Fatal("unknown scheme accepted")
	}
	attempt.RootIdentityScheme = RsyncRootIdentityDurableV1
	attempt.PublicationMode = backupasset.PublicationVersionedHardlink
	if err := attempt.Validate(); err == nil {
		t.Fatal("hardlink attempt without a parent accepted")
	}
	attempt.ParentRecoveryPointID = strings.Repeat("4", 32)
	attempt.ParentCommitDigest = strings.Repeat("5", 64)
	attempt.ParentManifestDigest = strings.Repeat("6", 64)
	marker, err = encodeRsyncTreeAttemptMarkerV1(attempt, key)
	if err != nil {
		t.Fatal(err)
	}
	if decoded, err := decodeRsyncTreeAttemptMarkerV1(marker, key); err != nil || decoded != attempt {
		t.Fatalf("durable hardlink marker round trip: %+v %v", decoded, err)
	}
}
