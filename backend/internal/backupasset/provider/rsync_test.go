package provider

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/fileaccess"
)

func TestRsyncProbeIdentityIsStableAndTaskScoped(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("strict local provider access is Linux-only")
	}
	root := rsyncTreeForTest(t)
	adapter := newRsyncAdapterForTest(t)
	binding := rsyncBindingForTest(root)
	first, err := adapter.Probe(context.Background(), binding, testOperationLimits())
	if err != nil {
		t.Fatal(err)
	}
	second, err := adapter.Probe(context.Background(), binding, testOperationLimits())
	if err != nil || first.RepositoryIdentity != second.RepositoryIdentity {
		t.Fatalf("identity unstable first=%q second=%q err=%v", first.RepositoryIdentity, second.RepositoryIdentity, err)
	}
	other := binding
	other.TaskID++
	otherObservation, err := adapter.Probe(context.Background(), other, testOperationLimits())
	if err != nil || otherObservation.RepositoryIdentity == first.RepositoryIdentity {
		t.Fatalf("task-scoped identity merged: %+v err=%v", otherObservation, err)
	}
	if first.IdentityClass != IdentityTaskScopedEndpoint || first.VersionMode != backupasset.VersionMutableHead || !first.Capabilities.OpenRange || first.SourceRevision == "" {
		t.Fatalf("unexpected Rsync observation: %+v", first)
	}
	if strings.Contains(first.RepositoryIdentity, root) {
		t.Fatalf("raw root leaked in identity: %q", first.RepositoryIdentity)
	}
}

func TestRsyncExposesOneMutablePointAndBoundedEntries(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("strict local provider access is Linux-only")
	}
	root := rsyncTreeForTest(t)
	adapter := newRsyncAdapterForTest(t)
	binding := rsyncBindingForTest(root)
	observation, err := adapter.Probe(context.Background(), binding, testOperationLimits())
	if err != nil {
		t.Fatal(err)
	}
	snapshot := rsyncSnapshotForTest(binding, observation)
	points, err := adapter.ListPoints(context.Background(), snapshot, PageRequest{Limit: 10})
	if err != nil || len(points.Items) != 1 || points.Items[0].Semantics != backupasset.PointMutableHead || points.NextCursor != "" {
		t.Fatalf("points=%+v err=%v", points, err)
	}
	entries, err := adapter.ListEntries(context.Background(), snapshot, points.Items[0].Locator, EntryLocator{}, PageRequest{Limit: 10})
	if err != nil || len(entries.Items) != 2 || entries.Items[0].Name != "dir" || entries.Items[1].Name != "file.txt" {
		t.Fatalf("entries=%+v err=%v", entries, err)
	}
	stat, err := adapter.StatEntry(context.Background(), snapshot, points.Items[0].Locator, entries.Items[1].Locator)
	if err != nil || stat.Size != int64(len("0123456789")) {
		t.Fatalf("stat=%+v err=%v", stat, err)
	}
}

func TestRsyncListEntriesRejectsCursorAfterNestedDirectoryChanges(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("strict local provider access is Linux-only")
	}
	root := rsyncTreeForTest(t)
	adapter := newRsyncAdapterForTest(t)
	binding := rsyncBindingForTest(root)
	observation, err := adapter.Probe(context.Background(), binding, testOperationLimits())
	if err != nil {
		t.Fatal(err)
	}
	directory := filepath.Join(root, "dir")
	for _, name := range []string{"a", "c"} {
		if err := os.WriteFile(filepath.Join(directory, name), []byte(name), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	snapshot := rsyncSnapshotForTest(binding, observation)
	point := rsyncPointLocator(observation.SourceRevision)
	page, err := adapter.ListEntries(context.Background(), snapshot, point, EntryLocator{Native: "dir"}, PageRequest{Limit: 1})
	if err != nil || page.NextCursor == "" {
		t.Fatalf("first page=%+v err=%v", page, err)
	}
	if err := os.WriteFile(filepath.Join(directory, "b"), []byte("b"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := adapter.ListEntries(context.Background(), snapshot, point, EntryLocator{Native: "dir"}, PageRequest{Limit: 1, Cursor: page.NextCursor}); !errors.Is(err, ErrStaleCursor) {
		t.Fatalf("changed nested listing cursor error=%v", err)
	}
}

func TestRsyncSequentialAndRangeRespectLimitsAndProof(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("strict local provider access is Linux-only")
	}
	root := rsyncTreeForTest(t)
	adapter := newRsyncAdapterForTest(t)
	binding := rsyncBindingForTest(root)
	observation, err := adapter.Probe(context.Background(), binding, testOperationLimits())
	if err != nil {
		t.Fatal(err)
	}
	snapshot := rsyncSnapshotForTest(binding, observation)
	point := rsyncPointLocator(observation.SourceRevision)
	entry := EntryLocator{Native: "file.txt"}
	if _, _, err := adapter.OpenSequential(context.Background(), snapshot, point, entry, ReadRequest{}); err == nil {
		t.Fatal("unbounded sequential read accepted")
	}
	handle, _, err := adapter.OpenSequential(context.Background(), snapshot, point, entry, ReadRequest{MaxBytes: 10})
	if err != nil {
		t.Fatal(err)
	}
	value, err := io.ReadAll(handle)
	if err != nil || string(value) != "0123456789" || handle.Close() != nil {
		t.Fatalf("sequential value=%q read=%v", value, err)
	}
	rangeHandle, _, err := adapter.OpenRange(context.Background(), snapshot, point, entry, ByteRange{Offset: 2, Length: 4})
	if err != nil {
		t.Fatal(err)
	}
	value, err = io.ReadAll(rangeHandle)
	if err != nil || string(value) != "2345" || rangeHandle.Close() != nil {
		t.Fatalf("range value=%q read=%v", value, err)
	}

	unproven := snapshot
	runtimeAccess := unproven.Access.AdapterData.(RsyncRuntimeAccess)
	runtimeAccess.RangeProven = false
	unproven.Access.AdapterData = runtimeAccess
	if _, _, err := adapter.OpenRange(context.Background(), unproven, point, entry, ByteRange{Offset: 0, Length: 1}); !errors.Is(err, backupasset.ErrCapabilityUnavailable) {
		t.Fatalf("unproven Range error=%v", err)
	}

	limited, _, err := adapter.OpenSequential(context.Background(), snapshot, point, entry, ReadRequest{MaxBytes: 3})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadAll(limited); !errors.Is(err, backupasset.ErrCapabilityUnavailable) {
		t.Fatalf("limit read error=%v", err)
	}
	if err := limited.Close(); !errors.Is(err, backupasset.ErrCapabilityUnavailable) {
		t.Fatalf("limit close error=%v", err)
	}
}

func TestRsyncRejectsChangedSourceAndSymlinkOpen(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("strict local provider access is Linux-only")
	}
	root := rsyncTreeForTest(t)
	if err := os.Symlink("file.txt", filepath.Join(root, "link")); err != nil {
		t.Fatal(err)
	}
	adapter := newRsyncAdapterForTest(t)
	binding := rsyncBindingForTest(root)
	observation, err := adapter.Probe(context.Background(), binding, testOperationLimits())
	if err != nil {
		t.Fatal(err)
	}
	snapshot := rsyncSnapshotForTest(binding, observation)
	point := rsyncPointLocator(observation.SourceRevision)
	if _, _, err := adapter.OpenSequential(context.Background(), snapshot, point, EntryLocator{Native: "link"}, ReadRequest{MaxBytes: 10}); err == nil {
		t.Fatal("symlink opened")
	}
	if err := os.WriteFile(filepath.Join(root, "new-file"), []byte("change"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := adapter.ListEntries(context.Background(), snapshot, point, EntryLocator{}, PageRequest{Limit: 10}); !errors.Is(err, backupasset.ErrCapabilityUnavailable) {
		t.Fatalf("changed source error=%v", err)
	}
}

func TestRsyncCommittedPointReaderReadsOnlyExactPublishedTree(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("strict local provider access is Linux-only")
	}
	fixture := newPublishedRsyncTreeReconcileFixture(t)
	access, err := NewRsyncCommittedPointRuntimeAccess(context.Background(), RsyncCommittedPointReadRequest{
		ManagedRoot: fixture.root, MarkerKey: fixture.input.MarkerKey, Attempt: fixture.attempt,
		CommitMarkerDigest: fixture.commit.CommitMarkerDigest, SourceFingerprint: fixture.commit.SourceFingerprint,
		ChildFenceDigest: fixture.commit.ChildFenceDigest, ManifestDigest: fixture.commit.ManifestDigest,
		ManifestEntryCount: fixture.commit.ManifestEntryCount, LogicalBytes: fixture.commit.LogicalBytes,
		CapturedAt: fixture.commit.ProviderCommittedAt, Semantics: backupasset.PointXirangManifest, ManifestLimits: fixture.input.ManifestLimits,
	})
	if err != nil {
		t.Fatal(err)
	}
	if access.Root.Path != filepath.Join(fixture.root, "points", fixture.attempt.RecoveryPointID, "tree") {
		t.Fatalf("committed reader root=%q, want exact point tree", access.Root.Path)
	}
	adapter := newRsyncCommittedPointAdapterForTest(t)
	binding := AccessBinding{
		Provider: backupasset.ProviderRsync, RepositoryID: fixture.attempt.RepositoryID, TaskID: fixture.attempt.TaskID, NodeID: 9,
		IdentitySalt: bytes.Repeat([]byte{0x42}, IdentitySaltBytes), AdapterData: access,
	}
	snapshot := ReadSnapshot{RepositoryID: binding.RepositoryID, CapabilityRevision: 1, SourceRevision: access.SourceRevision, Access: binding}
	points, err := adapter.ListPoints(context.Background(), snapshot, PageRequest{Limit: 10})
	if err != nil || len(points.Items) != 1 || points.Items[0].Semantics != backupasset.PointXirangManifest {
		t.Fatalf("committed points=%+v err=%v", points, err)
	}
	entries, err := adapter.ListEntries(context.Background(), snapshot, points.Items[0].Locator, EntryLocator{}, PageRequest{Limit: 10})
	if err != nil || len(entries.Items) != 1 || entries.Items[0].Name != "file" {
		t.Fatalf("committed point entries=%+v err=%v", entries, err)
	}
}

func TestRsyncCommittedPointReaderRejectsSourceFingerprintSubstitution(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("strict local provider access is Linux-only")
	}
	fixture := newPublishedRsyncTreeReconcileFixture(t)
	request := rsyncCommittedPointRequestForTest(fixture)
	request.SourceFingerprint = strings.Repeat("9", 64)

	if _, err := NewRsyncCommittedPointRuntimeAccess(context.Background(), request); !errors.Is(err, backupasset.ErrConflict) {
		t.Fatalf("substituted committed source fingerprint error=%v, want conflict", err)
	}
}

func TestRsyncCommittedSourceCapturedAtPrecision(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("strict local provider access is Linux-only")
	}
	fixture := newPublishedRsyncTreeReconcileFixture(t)
	unsigned := fixture.commit
	unsigned.ProviderCommittedAt = unsigned.ProviderCommittedAt.Add(999999876 * time.Nanosecond)
	unsigned.CommitMarkerDigest = ""
	signed, marker, err := encodeRsyncTreeCommitMarkerV1(unsigned, fixture.input.MarkerKey)
	if err != nil {
		t.Fatal(err)
	}
	fixture.commit = signed
	markerPath := filepath.Join(fixture.root, "points", fixture.attempt.RecoveryPointID, "commit.json")
	if err := os.WriteFile(markerPath, marker, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name      string
		capture   time.Time
		precision time.Duration
		want      error
	}{
		{name: "exact", capture: signed.ProviderCommittedAt},
		{name: "exact one nanosecond drift", capture: signed.ProviderCommittedAt.Add(-time.Nanosecond), want: backupasset.ErrConflict},
		{name: "postgres projection", capture: signed.ProviderCommittedAt.Truncate(time.Microsecond), precision: time.Microsecond},
		{name: "postgres stored microsecond drift", capture: signed.ProviderCommittedAt.Truncate(time.Microsecond).Add(time.Microsecond), precision: time.Microsecond, want: backupasset.ErrConflict},
		{name: "postgres unaligned expected", capture: signed.ProviderCommittedAt, precision: time.Microsecond, want: backupasset.ErrInvalidState},
		{name: "unsupported precision", capture: signed.ProviderCommittedAt, precision: time.Millisecond, want: backupasset.ErrInvalidState},
		{name: "nanosecond precision is unsupported", capture: signed.ProviderCommittedAt, precision: time.Nanosecond, want: backupasset.ErrInvalidState},
		{name: "negative precision is unsupported", capture: signed.ProviderCommittedAt, precision: -time.Microsecond, want: backupasset.ErrInvalidState},
	} {
		t.Run(test.name, func(t *testing.T) {
			request := rsyncCommittedPointRequestForTest(fixture)
			request.CapturedAt, request.CapturedAtPrecision = test.capture, test.precision
			access, err := NewRsyncCommittedPointRuntimeAccess(context.Background(), request)
			if test.want == nil {
				if err != nil || !access.request.Attempt.PointDeadlineAt.Equal(fixture.attempt.PointDeadlineAt) {
					t.Fatalf("capture request error=%v or signed deadline changed", err)
				}
			} else if !errors.Is(err, test.want) {
				t.Fatalf("capture request error=%v, want %v", err, test.want)
			}
		})
	}
	t.Run("different authenticated marker", func(t *testing.T) {
		other := signed
		other.ProviderCommittedAt = other.ProviderCommittedAt.Add(time.Nanosecond)
		other.CommitMarkerDigest = ""
		_, replacement, err := encodeRsyncTreeCommitMarkerV1(other, fixture.input.MarkerKey)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(markerPath, replacement, 0o600); err != nil {
			t.Fatal(err)
		}
		request := rsyncCommittedPointRequestForTest(fixture)
		request.CapturedAt, request.CapturedAtPrecision = signed.ProviderCommittedAt.Truncate(time.Microsecond), time.Microsecond
		if _, err := NewRsyncCommittedPointRuntimeAccess(context.Background(), request); !errors.Is(err, backupasset.ErrConflict) {
			t.Fatalf("different signed marker error=%v, want conflict", err)
		}
	})
	t.Run("altered signed bytes", func(t *testing.T) {
		tampered := bytes.Replace(marker, []byte(signed.SourceFingerprint), []byte(strings.Repeat("9", 64)), 1)
		if bytes.Equal(tampered, marker) {
			t.Fatal("marker fixture did not change")
		}
		if err := os.WriteFile(markerPath, tampered, 0o600); err != nil {
			t.Fatal(err)
		}
		request := rsyncCommittedPointRequestForTest(fixture)
		request.CapturedAt, request.CapturedAtPrecision = signed.ProviderCommittedAt.Truncate(time.Microsecond), time.Microsecond
		if _, err := NewRsyncCommittedPointRuntimeAccess(context.Background(), request); !errors.Is(err, backupasset.ErrConflict) {
			t.Fatalf("tampered signed marker error=%v, want conflict", err)
		}
	})
}

func TestRsyncCommittedPointReaderRejectsMutatedRuntimeSourceRevision(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("strict local provider access is Linux-only")
	}
	adapter, snapshot, _ := rsyncCommittedPointReaderForTest(t)
	runtimeAccess := snapshot.Access.AdapterData.(RsyncCommittedPointRuntimeAccess)
	runtimeAccess.SourceRevision = strings.Repeat("9", 64)
	snapshot.SourceRevision = runtimeAccess.SourceRevision
	snapshot.Access.AdapterData = runtimeAccess

	if points, err := adapter.ListPoints(context.Background(), snapshot, PageRequest{Limit: 10}); !errors.Is(err, backupasset.ErrInvalidState) {
		t.Fatalf("mutated committed runtime source revision published points=%+v err=%v, want invalid state", points, err)
	}
}

func TestRsyncCommittedCatalogProofRejectsMutatedRuntimeSourceRevision(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("strict local provider access is Linux-only")
	}
	fixture := newPublishedRsyncTreeReconcileFixture(t)
	adapter, snapshot, point := rsyncCommittedPointReaderForFixture(t, fixture)
	runtimeAccess := snapshot.Access.AdapterData.(RsyncCommittedPointRuntimeAccess)
	runtimeAccess.SourceRevision = strings.Repeat("9", 64)
	snapshot.SourceRevision = runtimeAccess.SourceRevision
	snapshot.Access.AdapterData = runtimeAccess
	request := CatalogReadRequest{
		Provider: backupasset.ProviderRsync, RecoveryPointID: fixture.attempt.RecoveryPointID,
		Snapshot: snapshot, Point: point, Mode: CatalogProofPublicationManifest,
		Manifest: CatalogManifestProof{
			ManifestID: strings.Repeat("d", 32), Revision: 1, DigestAlgorithm: "sha256",
			Digest: fixture.commit.ManifestDigest, EntryCount: int64(fixture.commit.ManifestEntryCount),
			Completeness: backupasset.ManifestComplete, SourceRevision: snapshot.SourceRevision,
		},
		MaxItems: 100,
	}

	if proof, err := adapter.ProveCatalogManifest(context.Background(), request); !errors.Is(err, ErrCatalogProtocol) {
		t.Fatalf("mutated committed runtime source revision published proof=%+v err=%v, want Catalog protocol error", proof, err)
	}
}

func TestRsyncCommittedCatalogRevalidatesExactManifestAtFinalize(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("strict local provider access is Linux-only")
	}
	fixture := newPublishedRsyncTreeReconcileFixture(t)
	adapter, snapshot, point := rsyncCommittedPointReaderForFixture(t, fixture)
	request := CatalogReadRequest{
		Provider: backupasset.ProviderRsync, RecoveryPointID: fixture.attempt.RecoveryPointID,
		Snapshot: snapshot, Point: point, Mode: CatalogProofPublicationManifest,
		Manifest: CatalogManifestProof{
			ManifestID: strings.Repeat("d", 32), Revision: 1, DigestAlgorithm: "sha256",
			Digest: fixture.commit.ManifestDigest, EntryCount: int64(fixture.commit.ManifestEntryCount),
			Completeness: backupasset.ManifestComplete, SourceRevision: snapshot.SourceRevision,
		},
		MaxItems: 100,
	}
	session, err := adapter.OpenCatalogRead(context.Background(), request)
	if err != nil {
		t.Fatalf("open committed Catalog: %v", err)
	}
	defer func() { _ = session.Close() }()
	page, err := session.ListCanonical(context.Background(), PageRequest{Limit: 100})
	if err != nil || len(page.Items) != int(fixture.commit.ManifestEntryCount) || page.NextCursor != "" {
		t.Fatalf("Catalog page=%+v err=%v", page, err)
	}
	sum := sha256.Sum256([]byte("versioned payload"))
	for _, record := range page.Items {
		if record.Fingerprint != hex.EncodeToString(sum[:]) || record.FingerprintStrength != "strong" {
			t.Fatalf("committed-tree record=%+v, want payload SHA-256 with strong strength", record)
		}
	}
	proof, err := session.Finalize(context.Background())
	if err != nil || proof.Manifest != request.Manifest || !proof.Catalog.Complete {
		t.Fatalf("Catalog proof=%+v err=%v", proof, err)
	}

	changed, changedSnapshot, changedPoint := rsyncCommittedPointReaderForFixture(t, fixture)
	changedRequest := request
	changedRequest.Snapshot = changedSnapshot
	changedRequest.Point = changedPoint
	changedSession, err := changed.OpenCatalogRead(context.Background(), changedRequest)
	if err != nil {
		t.Fatalf("open Catalog before source mutation: %v", err)
	}
	defer func() { _ = changedSession.Close() }()
	if _, err := changedSession.ListCanonical(context.Background(), PageRequest{Limit: 100}); err != nil {
		t.Fatalf("enumerate Catalog before source mutation: %v", err)
	}
	if err := os.WriteFile(filepath.Join(changedSnapshot.Access.AdapterData.(RsyncCommittedPointRuntimeAccess).Root.Path, "late"), []byte("changed"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := changedSession.Finalize(context.Background()); !errors.Is(err, backupasset.ErrConflict) {
		t.Fatalf("mutated committed Catalog proof error=%v", err)
	}
}

func TestRsyncCommittedSourceRangeUsesPublishedTree(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("strict local provider access is Linux-only")
	}
	adapter, snapshot, point := rsyncCommittedPointReaderForTest(t)
	for _, test := range []struct {
		name       string
		rangeValue ByteRange
		want       string
	}{
		{name: "middle", rangeValue: ByteRange{Offset: 3, Length: 5}, want: "sione"},
		{name: "end", rangeValue: ByteRange{Offset: 13, Length: 4}, want: "load"},
	} {
		t.Run(test.name, func(t *testing.T) {
			handle, _, err := adapter.OpenRange(context.Background(), snapshot, point, EntryLocator{Native: "file"}, test.rangeValue)
			if err != nil {
				t.Fatal(err)
			}
			reporter, ok := handle.(ProviderByteReporter)
			if !ok || reporter.ProviderBytes() != 0 {
				t.Fatal("committed range did not expose an initially empty byte counter")
			}
			got, readErr := io.ReadAll(handle)
			closeErr := handle.Close()
			if readErr != nil || closeErr != nil || string(got) != test.want {
				t.Fatalf("range bytes=%q read=%v close=%v, want %q", got, readErr, closeErr, test.want)
			}
			if got := reporter.ProviderBytes(); got != int64(len(test.want)) {
				t.Fatalf("provider bytes after close=%d, want %d", got, len(test.want))
			}
		})
	}
}

func TestRsyncCommittedCatalogDigestProjectionAndDrift(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("strict local provider access is Linux-only")
	}
	fixture := newPublishedRsyncTreeReconcileFixture(t)
	source := t.TempDir()
	if err := os.Mkdir(filepath.Join(source, "nested"), 0o700); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{"ordinary": "ordinary contents", "empty": "", "nested/child": "nested contents"} {
		if err := os.WriteFile(filepath.Join(source, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink("ordinary", filepath.Join(source, "link")); err != nil {
		t.Fatal(err)
	}
	fixture.attempt.RecoveryPointID = strings.Repeat("e", 32)
	fixture.attempt.AttemptID = strings.Repeat("f", 32)
	fixture.attempt.StagingComponent = fixture.attempt.RecoveryPointID + "." + fixture.attempt.AttemptID
	fixture.attempt.FinalComponent = fixture.attempt.RecoveryPointID
	fixture.input.Source = RsyncTreeCommandSource{LocalPath: source}
	fixture.commit = runRsyncTreePublicationForTest(t, fixture.strategy, fixture.attempt, fixture.input)
	adapter, snapshot, point := rsyncCommittedPointReaderForFixture(t, fixture)
	request := rsyncCatalogRequestForTest(fixture, snapshot, point)
	readPages := func(limit int) ([]CatalogRecord, CatalogReadProof) {
		t.Helper()
		session, err := adapter.OpenCatalogRead(context.Background(), request)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = session.Close() }()
		var records []CatalogRecord
		cursor := ""
		for {
			page, err := session.ListCanonical(context.Background(), PageRequest{Limit: limit, Cursor: cursor})
			if err != nil {
				t.Fatal(err)
			}
			records = append(records, page.Items...)
			if page.NextCursor == "" {
				break
			}
			cursor = page.NextCursor
		}
		proof, err := session.Finalize(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		return records, proof
	}
	records, pagedProof := readPages(1)
	_, wholeProof := readPages(100)
	if pagedProof != wholeProof || pagedProof.Catalog.EntryCount != 5 || !pagedProof.Catalog.Complete {
		t.Fatalf("paged proof=%+v whole proof=%+v", pagedProof, wholeProof)
	}
	wantFiles := map[string]string{"ordinary": "ordinary contents", "empty": "", "nested/child": "nested contents"}
	for _, record := range records {
		body, isFile := wantFiles[record.NormalizedPath]
		if isFile {
			sum := sha256.Sum256([]byte(body))
			if record.Type != backupasset.CatalogEntryFile || record.FingerprintStrength != "strong" || record.Fingerprint != hex.EncodeToString(sum[:]) {
				t.Fatalf("file record=%+v", record)
			}
			delete(wantFiles, record.NormalizedPath)
		} else if record.FingerprintStrength != "none" || record.Fingerprint != "" ||
			(record.Type != backupasset.CatalogEntryDirectory && record.Type != backupasset.CatalogEntrySymlink) {
			t.Fatalf("non-file record=%+v", record)
		}
	}
	if len(wantFiles) != 0 {
		t.Fatalf("missing file records: %v", wantFiles)
	}
	session, err := adapter.OpenCatalogRead(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = session.Close() }()
	if _, err := session.ListCanonical(context.Background(), PageRequest{Limit: 100}); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(snapshot.Access.AdapterData.(RsyncCommittedPointRuntimeAccess).Root.Path, "ordinary")
	stat, err := os.Stat(file)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte("different content"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(file, stat.ModTime(), stat.ModTime()); err != nil {
		t.Fatal(err)
	}
	if _, err := session.Finalize(context.Background()); !errors.Is(err, backupasset.ErrConflict) {
		t.Fatalf("same-size content mutation Finalize error=%v, want conflict", err)
	}
	if _, err := NewRsyncCommittedPointRuntimeAccess(context.Background(), rsyncCommittedPointRequestForTest(fixture)); !errors.Is(err, backupasset.ErrConflict) {
		t.Fatalf("same-size content mutation open error=%v, want conflict", err)
	}
}

func TestRsyncCommittedCatalogRejectsManifestAndMarkerDrift(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("strict local provider access is Linux-only")
	}
	t.Run("manifest", func(t *testing.T) {
		fixture := newPublishedRsyncTreeReconcileFixture(t)
		adapter, snapshot, point := rsyncCommittedPointReaderForFixture(t, fixture)
		request := rsyncCatalogRequestForTest(fixture, snapshot, point)
		request.Manifest.Digest = strings.Repeat("0", 64)
		session, err := adapter.OpenCatalogRead(context.Background(), request)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = session.Close() }()
		if _, err := session.ListCanonical(context.Background(), PageRequest{Limit: 100}); err != nil {
			t.Fatal(err)
		}
		if _, err := session.Finalize(context.Background()); !errors.Is(err, ErrCatalogProofMismatch) {
			t.Fatalf("substituted manifest error=%v, want proof mismatch", err)
		}
	})
	t.Run("marker", func(t *testing.T) {
		fixture := newPublishedRsyncTreeReconcileFixture(t)
		adapter, snapshot, point := rsyncCommittedPointReaderForFixture(t, fixture)
		session, err := adapter.OpenCatalogRead(context.Background(), rsyncCatalogRequestForTest(fixture, snapshot, point))
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = session.Close() }()
		if _, err := session.ListCanonical(context.Background(), PageRequest{Limit: 100}); err != nil {
			t.Fatal(err)
		}
		marker := filepath.Join(fixture.root, "points", fixture.attempt.RecoveryPointID, "commit.json")
		if err := os.WriteFile(marker, []byte(`{}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := session.Finalize(context.Background()); err == nil {
			t.Fatal("Catalog finalized after its authenticated commit marker changed")
		}
	})
}

func TestRsyncCommittedCatalogRejectsUnboundManifestEntries(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("strict local provider access is Linux-only")
	}
	fixture := newPublishedRsyncTreeReconcileFixture(t)
	for _, test := range []struct {
		name   string
		mutate func(*rsyncTreeManifestEntry)
	}{
		{name: "path", mutate: func(entry *rsyncTreeManifestEntry) { entry.RelativePath = "other" }},
		{name: "kind", mutate: func(entry *rsyncTreeManifestEntry) { entry.Kind = rsyncTreeManifestDirectory }},
		{name: "size", mutate: func(entry *rsyncTreeManifestEntry) { entry.Size++ }},
		{name: "overflow", mutate: func(entry *rsyncTreeManifestEntry) { entry.Size = ^uint64(0) }},
		{name: "mtime", mutate: func(entry *rsyncTreeManifestEntry) { entry.ModTimeNS++ }},
		{name: "digest", mutate: func(entry *rsyncTreeManifestEntry) { entry.ContentDigest = strings.Repeat("A", 64) }},
	} {
		t.Run(test.name, func(t *testing.T) {
			adapter, snapshot, point := rsyncCommittedPointReaderForFixture(t, fixture)
			access := snapshot.Access.AdapterData.(RsyncCommittedPointRuntimeAccess)
			access.manifestEntries = append([]rsyncTreeManifestEntry(nil), access.manifestEntries...)
			test.mutate(&access.manifestEntries[0])
			snapshot.Access.AdapterData = access
			session, err := adapter.OpenCatalogRead(context.Background(), rsyncCatalogRequestForTest(fixture, snapshot, point))
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = session.Close() }()
			if _, err := session.ListCanonical(context.Background(), PageRequest{Limit: 100}); !errors.Is(err, ErrCatalogProofMismatch) {
				t.Fatalf("unbound manifest entry error=%v, want proof mismatch", err)
			}
		})
	}
}

func TestRsyncCommittedCatalogRejectsBindingSubstitution(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("strict local provider access is Linux-only")
	}
	fixture := newPublishedRsyncTreeReconcileFixture(t)
	for _, test := range []struct {
		name   string
		mutate func(*CatalogReadRequest)
		want   error
	}{
		{name: "point", mutate: func(request *CatalogReadRequest) { request.RecoveryPointID = strings.Repeat("e", 32) }, want: ErrCatalogProtocol},
		{name: "locator", mutate: func(request *CatalogReadRequest) { request.Point.Native = "committed:other" }, want: ErrCatalogProtocol},
		{name: "capability revision", mutate: func(request *CatalogReadRequest) { request.Snapshot.CapabilityRevision = 0 }, want: ErrCatalogProtocol},
		{name: "manifest count", mutate: func(request *CatalogReadRequest) { request.Manifest.EntryCount++ }, want: ErrCatalogProofMismatch},
		{name: "root", mutate: func(request *CatalogReadRequest) {
			access := request.Snapshot.Access.AdapterData.(RsyncCommittedPointRuntimeAccess)
			access.Root.Path = t.TempDir()
			request.Snapshot.Access.AdapterData = access
		}, want: ErrCatalogProtocol},
		{name: "tree", mutate: func(request *CatalogReadRequest) {
			access := request.Snapshot.Access.AdapterData.(RsyncCommittedPointRuntimeAccess)
			access.Tree = fileaccess.NewLocalTree()
			request.Snapshot.Access.AdapterData = access
		}, want: ErrCatalogProtocol},
	} {
		t.Run(test.name, func(t *testing.T) {
			adapter, snapshot, point := rsyncCommittedPointReaderForFixture(t, fixture)
			request := rsyncCatalogRequestForTest(fixture, snapshot, point)
			test.mutate(&request)
			session, err := adapter.OpenCatalogRead(context.Background(), request)
			if session != nil {
				_ = session.Close()
			}
			if !errors.Is(err, test.want) {
				t.Fatalf("substituted %s error=%v, want %v", test.name, err, test.want)
			}
		})
	}
}

func TestRsyncCommittedSourceRangeRejectsCloseTimeDrift(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("strict local provider access is Linux-only")
	}
	adapter, snapshot, point := rsyncCommittedPointReaderForTest(t)
	handle, _, err := adapter.OpenRange(context.Background(), snapshot, point, EntryLocator{Native: "file"}, ByteRange{Offset: 3, Length: 5})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadAll(handle); err != nil {
		t.Fatal(err)
	}
	root := snapshot.Access.AdapterData.(RsyncCommittedPointRuntimeAccess).Root.Path
	if err := os.WriteFile(filepath.Join(root, "file"), []byte("changed payload!!"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := handle.Close(); err == nil {
		t.Fatal("range close accepted drift in the authenticated tree")
	}
}

func rsyncCatalogRequestForTest(fixture rsyncTreeReconcileFixture, snapshot ReadSnapshot, point PointLocator) CatalogReadRequest {
	return CatalogReadRequest{
		Provider: backupasset.ProviderRsync, RecoveryPointID: fixture.attempt.RecoveryPointID,
		Snapshot: snapshot, Point: point, Mode: CatalogProofPublicationManifest,
		Manifest: CatalogManifestProof{
			ManifestID: strings.Repeat("d", 32), Revision: 1, DigestAlgorithm: "sha256", Digest: fixture.commit.ManifestDigest,
			EntryCount: int64(fixture.commit.ManifestEntryCount), Completeness: backupasset.ManifestComplete, SourceRevision: snapshot.SourceRevision,
		}, MaxItems: 100,
	}
}

func TestRsyncCommittedPointReaderRejectsMalformedPointIdentity(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("strict local provider access is Linux-only")
	}
	fixture := newPublishedRsyncTreeReconcileFixture(t)
	request := rsyncCommittedPointRequestForTest(fixture)
	request.Attempt.RecoveryPointID = "../not-a-point"
	if _, err := NewRsyncCommittedPointRuntimeAccess(context.Background(), request); !errors.Is(err, backupasset.ErrInvalidState) {
		t.Fatalf("malformed committed point identity error=%v, want invalid state", err)
	}
}

func TestRsyncCommittedPointReaderRejectsTraversalLocator(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("strict local provider access is Linux-only")
	}
	adapter, snapshot, point := rsyncCommittedPointReaderForTest(t)
	if _, err := adapter.ListEntries(context.Background(), snapshot, point, EntryLocator{Native: "../tree"}, PageRequest{Limit: 10}); !errors.Is(err, backupasset.ErrInvalidState) {
		t.Fatalf("traversal entry locator error=%v, want invalid state", err)
	}
}

func TestRsyncCommittedPointReaderRejectsMarkerMismatch(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("strict local provider access is Linux-only")
	}
	fixture := newPublishedRsyncTreeReconcileFixture(t)
	adapter, snapshot, point := rsyncCommittedPointReaderForFixture(t, fixture)
	if err := os.WriteFile(filepath.Join(fixture.root, "repository.json"), []byte(`{"layout_version":1,"repository":"replaced"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := adapter.ListEntries(context.Background(), snapshot, point, EntryLocator{}, PageRequest{Limit: 10}); !errors.Is(err, backupasset.ErrCapabilityUnavailable) {
		t.Fatalf("marker mismatch read error=%v, want capability unavailable", err)
	}
}

func TestRsyncCommittedPointReaderRejectsFinalTreeSymlink(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("strict local provider access is Linux-only")
	}
	fixture := newPublishedRsyncTreeReconcileFixture(t)
	adapter, snapshot, point := rsyncCommittedPointReaderForFixture(t, fixture)
	treePath := filepath.Join(fixture.root, "points", fixture.attempt.RecoveryPointID, "tree")
	if err := os.Rename(treePath, treePath+"-original"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(t.TempDir(), treePath); err != nil {
		t.Fatal(err)
	}
	if _, err := adapter.ListEntries(context.Background(), snapshot, point, EntryLocator{}, PageRequest{Limit: 10}); !errors.Is(err, backupasset.ErrCapabilityUnavailable) {
		t.Fatalf("symlinked final tree read error=%v, want capability unavailable", err)
	}
}

func TestRsyncCommittedPointReaderRejectsManagedRootReplacement(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("strict local provider access is Linux-only")
	}
	fixture := newPublishedRsyncTreeReconcileFixture(t)
	adapter, snapshot, point := rsyncCommittedPointReaderForFixture(t, fixture)
	if err := os.Rename(fixture.root, fixture.root+"-replaced"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(fixture.root, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fixture.root, "repository.json"), fixture.marker, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := adapter.ListEntries(context.Background(), snapshot, point, EntryLocator{}, PageRequest{Limit: 10}); !errors.Is(err, backupasset.ErrCapabilityUnavailable) {
		t.Fatalf("managed root replacement read error=%v, want capability unavailable", err)
	}
}

func TestRsyncPackageCannotReachTaskExecutor(t *testing.T) {
	source, err := os.ReadFile("rsync.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range []string{"task/executor", "RsyncExecutor", "EnsureLocalTargetReady", "mkdir", "write-check", "restore"} {
		if bytes.Contains(source, []byte(forbidden)) {
			t.Fatalf("Rsync reader source contains forbidden dependency %q", forbidden)
		}
	}
}

func rsyncTreeForTest(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "file.txt"), []byte("0123456789"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(root, "dir"), 0o700); err != nil {
		t.Fatal(err)
	}
	return root
}

func newRsyncAdapterForTest(t *testing.T) *RsyncAdapter {
	t.Helper()
	now := time.Date(2026, 7, 13, 7, 0, 0, 0, time.UTC)
	material := backupasset.DomainKeyMaterial{Version: 1, Domain: backupasset.KeyDomainCursorSigning, Key: []byte("FAKE_CURSOR_SIGNING_KEY_FOR_TEST_ONLY")}
	keys := staticCursorKeys{active: material, versions: map[int]backupasset.DomainKeyMaterial{1: material}}
	adapter, err := NewRsyncAdapter(NewCursorCodec(keys, func() time.Time { return now }, time.Hour), testOperationLimits(), 100, func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	return adapter
}

func newRsyncCommittedPointAdapterForTest(t *testing.T) *RsyncCommittedPointAdapter {
	t.Helper()
	now := time.Date(2026, 7, 15, 11, 0, 0, 0, time.UTC)
	material := backupasset.DomainKeyMaterial{Version: 1, Domain: backupasset.KeyDomainCursorSigning, Key: []byte("FAKE_CURSOR_SIGNING_KEY_FOR_TEST_ONLY")}
	keys := staticCursorKeys{active: material, versions: map[int]backupasset.DomainKeyMaterial{1: material}}
	adapter, err := NewRsyncCommittedPointAdapter(NewCursorCodec(keys, func() time.Time { return now }, time.Hour), testOperationLimits(), 100)
	if err != nil {
		t.Fatal(err)
	}
	return adapter
}

func rsyncCommittedPointRequestForTest(fixture rsyncTreeReconcileFixture) RsyncCommittedPointReadRequest {
	return RsyncCommittedPointReadRequest{
		ManagedRoot: fixture.root, MarkerKey: fixture.input.MarkerKey, Attempt: fixture.attempt,
		CommitMarkerDigest: fixture.commit.CommitMarkerDigest, SourceFingerprint: fixture.commit.SourceFingerprint,
		ChildFenceDigest: fixture.commit.ChildFenceDigest, ManifestDigest: fixture.commit.ManifestDigest,
		ManifestEntryCount: fixture.commit.ManifestEntryCount, LogicalBytes: fixture.commit.LogicalBytes,
		CapturedAt: fixture.commit.ProviderCommittedAt, Semantics: backupasset.PointXirangManifest, ManifestLimits: fixture.input.ManifestLimits,
	}
}

func rsyncCommittedPointReaderForTest(t *testing.T) (*RsyncCommittedPointAdapter, ReadSnapshot, PointLocator) {
	t.Helper()
	return rsyncCommittedPointReaderForFixture(t, newPublishedRsyncTreeReconcileFixture(t))
}

func rsyncCommittedPointReaderForFixture(t *testing.T, fixture rsyncTreeReconcileFixture) (*RsyncCommittedPointAdapter, ReadSnapshot, PointLocator) {
	t.Helper()
	request := rsyncCommittedPointRequestForTest(fixture)
	access, err := NewRsyncCommittedPointRuntimeAccess(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	if access.SourceRevision != request.SourceFingerprint {
		t.Fatalf("committed runtime source revision=%q, want authenticated source fingerprint %q", access.SourceRevision, request.SourceFingerprint)
	}
	adapter := newRsyncCommittedPointAdapterForTest(t)
	binding := AccessBinding{
		Provider: backupasset.ProviderRsync, RepositoryID: fixture.attempt.RepositoryID, TaskID: fixture.attempt.TaskID, NodeID: 9,
		IdentitySalt: bytes.Repeat([]byte{0x42}, IdentitySaltBytes), AdapterData: access,
	}
	snapshot := ReadSnapshot{RepositoryID: binding.RepositoryID, CapabilityRevision: 1, SourceRevision: access.SourceRevision, Access: binding}
	return adapter, snapshot, rsyncCommittedPointLocator(access.request)
}

func rsyncBindingForTest(root string) AccessBinding {
	return AccessBinding{
		Provider: backupasset.ProviderRsync, RepositoryID: strings.Repeat("2", 32), TaskID: 7, NodeID: 9,
		IdentitySalt: bytes.Repeat([]byte{0x42}, IdentitySaltBytes), EndpointFacts: []string{"local", "filesystem"},
		AdapterData: RsyncRuntimeAccess{Tree: fileaccess.NewLocalTree(), Root: fileaccess.Root{Path: root}},
	}
}

func rsyncSnapshotForTest(binding AccessBinding, observation RepositoryObservation) ReadSnapshot {
	runtimeAccess := binding.AdapterData.(RsyncRuntimeAccess)
	runtimeAccess.RangeProven = observation.Capabilities.OpenRange
	binding.AdapterData = runtimeAccess
	return ReadSnapshot{RepositoryID: binding.RepositoryID, CapabilityRevision: 1, SourceRevision: observation.SourceRevision, Access: binding}
}
