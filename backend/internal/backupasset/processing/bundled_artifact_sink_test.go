package processing

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"io"
	"testing"
	"time"

	"xirang/backend/internal/backupasset/processing/capabilityspec"
	"xirang/backend/internal/model"
)

// One-frame MP4 padded with an ISO BMFF free box. The media remains playable.
const largeSinkMP4 = "AAAAHGZ0eXBpc29tAAACAGlzb21pc28ybXA0MQAAA0Ftb292AAAAbG12aGQAAAAAAAAAAAAAAAAAAAPoAAAAKAABAAABAAAAAAAAAAAAAAAAAQAAAAAAAAAAAAAAAAAAAAEAAAAAAAAAAAAAAAAAAEAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAACAAACa3RyYWsAAABcdGtoZAAAAAMAAAAAAAAAAAAAAAEAAAAAAAAAKAAAAAAAAAAAAAAAAAAAAAAAAQAAAAAAAAAAAAAAAAAAAAEAAAAAAAAAAAAAAAAAAEAAAAAAEAAAABAAAAAAACRlZHRzAAAAHGVsc3QAAAAAAAAAAQAAACgAAAAAAAEAAAAAAeNtZGlhAAAAIG1kaGQAAAAAAAAAAAAAAAAAADIAAAACAFXEAAAAAAAtaGRscgAAAAAAAAAAdmlkZQAAAAAAAAAAAAAAAFZpZGVvSGFuZGxlcgAAAAGObWluZgAAABR2bWhkAAAAAQAAAAAAAAAAAAAAJGRpbmYAAAAcZHJlZgAAAAAAAAABAAAADHVybCAAAAABAAABTnN0YmwAAADqc3RzZAAAAAAAAAABAAAA2m1wNHYAAAAAAAAAAQAAAAAAAAAAAAAAAAAAAAAAEAAQAEgAAABIAAAAAAAAAAETTGF2YzYzLjI0LjEwMCBtcGVnNAAAAAAAAAAAAAAAAAAY//8AAABgZXNkcwAAAAADgICATwABAASAgIBBIBEAAAAAAw1AAAAOEAWAgIAvAAABsAEAAAG1iRMAAAEAAAABIADEjYgAzQCEAhRjAAABskxhdmM2My4yNC4xMDAGgICAAQIAAAAQcGFzcAAAAAEAAAABAAAAFGJ0cnQAAAAAAAMNQAAADhAAAAAYc3R0cwAAAAAAAAABAAAAAQAAAgAAAAAcc3RzYwAAAAAAAAABAAAAAQAAAAEAAAABAAAAFHN0c3oAAAAAAAAAEgAAAAEAAAAUc3RjbwAAAAAAAAABAAADbQAAAGJ1ZHRhAAAAWm1ldGEAAAAAAAAAIWhkbHIAAAAAAAAAAG1kaXJhcHBsAAAAAAAAAAAAAAAALWlsc3QAAAAlqXRvbwAAAB1kYXRhAAAAAQAAAABMYXZmNjMuMTYuMTAwAAAACGZyZWUAAAAabWRhdAAAAbMAEAcAAAG2EGBRgj237w=="

type largeSinkZeros struct{}

func (largeSinkZeros) Read(p []byte) (int, error) {
	clear(p)
	return len(p), nil
}

type largeSinkCountingWriter struct {
	writer io.Writer
	size   int64
}

func (w *largeSinkCountingWriter) Write(p []byte) (int, error) {
	n, err := w.writer.Write(p)
	w.size += int64(n)
	return n, err
}

func largeSinkMP4Reader(t *testing.T, size int64) io.Reader {
	t.Helper()
	video, err := base64.StdEncoding.DecodeString(largeSinkMP4)
	if err != nil {
		t.Fatal(err)
	}
	freeSize := size - int64(len(video))
	if freeSize < 8 || freeSize > 1<<32-1 {
		t.Fatal("invalid MP4 fixture size")
	}
	var header [8]byte
	binary.BigEndian.PutUint32(header[:4], uint32(freeSize))
	copy(header[4:], "free")
	return io.MultiReader(bytes.NewReader(video), bytes.NewReader(header[:]), io.LimitReader(largeSinkZeros{}, freeSize-8))
}

func TestBundledLargeArtifactSinkGrantCommitReadback(t *testing.T) {
	const size = int64(65 << 20)
	ctx := context.Background()
	h := newManifestHarness(t)
	h.moveJobToUploading(t)
	h.configureCapabilityJob(t, capabilityspec.CapabilityMediaTranscode)
	h.store.config.BlobMaxBytes = 512 << 20
	h.store.config.GlobalMaxBytes = 1 << 30
	h.sink.config = ArtifactSinkConfig{MaxArtifacts: 8, MaxArtifactBytes: 512 << 20, MaxTotalBytes: 1 << 30}

	hash := sha256.New()
	if _, err := io.Copy(hash, largeSinkMP4Reader(t, size)); err != nil {
		t.Fatal(err)
	}
	digest := hex.EncodeToString(hash.Sum(nil))
	video := ArtifactDeclaration{
		Ordinal: 0, Role: ArtifactRoleContent, MediaType: "video/mp4", PlaintextSize: size,
		PlaintextDigest: digest, Completeness: ArtifactPartial,
		CoverageCanonical: []byte(`{"schema_version":1,"kind":"all"}`),
	}
	request := UploadArtifactRequest{
		JobID: h.lease.JobID, AttemptID: h.lease.AttemptID, WorkerID: h.lease.WorkerID,
		GrantID: h.sinkGrantID, Artifact: video,
	}
	// The harness's activated one-MiB grant must reject the larger declaration.
	if _, err := h.sink.UploadArtifact(ctx, request, bytes.NewReader(nil)); !errors.Is(err, ErrDerivedQuotaExceeded) {
		t.Fatalf("narrow grant accepted oversized declaration: %v", err)
	}

	grants, err := NewGrantService(h.db, h.coordinator.leaseService, h.clock.Now, GrantConfig{
		TTL:         30 * time.Second,
		InputLimits: GrantLimits{MaxRequests: 8, MaxBytesPerRequest: 1 << 20, MaxCumulativeBytes: 4 << 20, MaxInFlight: 2},
		SinkLimits:  GrantLimits{MaxRequests: 8, MaxBytesPerRequest: 512 << 20, MaxCumulativeBytes: 1 << 30, MaxInFlight: 2},
	})
	if err != nil {
		t.Fatal(err)
	}
	material, err := grants.IssueAttemptGrants(ctx, IssueGrantsRequest{
		JobID: h.lease.JobID, AttemptID: h.lease.AttemptID, WorkerID: h.lease.WorkerID, RecoveryPointFence: h.lease.RecoveryPointFence,
	})
	if err != nil {
		t.Fatal(err)
	}
	activated, err := grants.Activate(ctx, ActivateGrantRequest{
		GrantID: material.Sink.GrantID, Kind: GrantSink, JobID: h.lease.JobID,
		AttemptID: h.lease.AttemptID, WorkerID: h.lease.WorkerID, Secret: material.Sink.Secret,
	})
	if err != nil || activated.Limits.MaxBytesPerRequest != 512<<20 {
		t.Fatalf("activate sink grant=%+v err=%v", activated, err)
	}
	h.sink.grants = grants
	request.GrantID = activated.SessionID
	uploaded, err := h.sink.UploadArtifact(ctx, request, largeSinkMP4Reader(t, size))
	if err != nil {
		t.Fatalf("upload large MP4: %v", err)
	}
	metadata := []byte(`{"schema_version":1,"coverage":"partial","duration_millis":40}`)
	metadataDeclaration := artifactDeclaration(1, ArtifactRoleMetadata, "application/json", metadata)
	metadataDeclaration.Completeness = ArtifactPartial
	request.Artifact = metadataDeclaration
	if _, err := h.sink.UploadArtifact(ctx, request, bytes.NewReader(metadata)); err != nil {
		t.Fatalf("upload media metadata: %v", err)
	}
	committed, err := h.sink.CommitManifest(ctx, CommitManifestRequest{
		JobID: h.lease.JobID, AttemptID: h.lease.AttemptID, WorkerID: h.lease.WorkerID,
		GrantID: activated.SessionID, RecoveryPointFence: h.lease.RecoveryPointFence,
		SecurityPolicyRevision: validWorkDescriptor().SecurityPolicyRevision,
		Artifacts:              []ArtifactDeclaration{video, metadataDeclaration},
	})
	if err != nil {
		t.Fatalf("commit media manifest: %v", err)
	}
	var artifact model.BackupAssetDerivedArtifact
	if err := h.db.Where("artifact_set_id = ? AND ordinal = ?", committed.ArtifactSetID, 0).First(&artifact).Error; err != nil {
		t.Fatal(err)
	}
	if artifact.BlobID != uploaded.BlobID || artifact.PlaintextSize != size || artifact.PlaintextDigest != digest {
		t.Fatalf("committed artifact=%+v uploaded blob=%s", artifact, uploaded.BlobID)
	}
	readHash := sha256.New()
	readback := &largeSinkCountingWriter{writer: readHash}
	if err := h.store.readBlob(ctx, artifact.BlobID, readback); err != nil {
		t.Fatalf("read committed blob: %v", err)
	}
	if got := hex.EncodeToString(readHash.Sum(nil)); readback.size != size || got != digest {
		t.Fatalf("committed blob size=%d digest=%s want size=%d digest=%s", readback.size, got, size, digest)
	}
}
