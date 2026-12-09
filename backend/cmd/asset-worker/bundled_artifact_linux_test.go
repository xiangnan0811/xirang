//go:build linux

package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"io"
	"os"
	"strings"
	"testing"
	"time"

	"xirang/backend/internal/api"
	"xirang/backend/internal/backupasset/processing"
)

// A one-frame H.264 MP4; a trailing ISO BMFF free box makes it large without
// changing the video or requiring a media encoder in the test environment.
const bundledTestMP4 = "AAAAIGZ0eXBpc29tAAACAGlzb21pc28yYXZjMW1wNDEAAAMVbW9vdgAAAGxtdmhkAAAAAAAAAAAAAAAAAAAD6AAAACgAAQAAAQAAAAAAAAAAAAAAAAEAAAAAAAAAAAAAAAAAAAABAAAAAAAAAAAAAAAAAABAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAgAAAj90cmFrAAAAXHRraGQAAAADAAAAAAAAAAAAAAABAAAAAAAAACgAAAAAAAAAAAAAAAAAAAAAAAEAAAAAAAAAAAAAAAAAAAABAAAAAAAAAAAAAAAAAABAAAAAABAAAAAQAAAAAAAkZWR0cwAAABxlbHN0AAAAAAAAAAEAAAAoAAAAAAABAAAAAAG3bWRpYQAAACBtZGhkAAAAAAAAAAAAAAAAAAAyAAAAAgBVxAAAAAAALWhkbHIAAAAAAAAAAHZpZGUAAAAAAAAAAAAAAABWaWRlb0hhbmRsZXIAAAABYm1pbmYAAAAUdm1oZAAAAAEAAAAAAAAAAAAAACRkaW5mAAAAHGRyZWYAAAAAAAAAAQAAAAx1cmwgAAAAAQAAASJzdGJsAAAAvnN0c2QAAAAAAAAAAQAAAK5hdmMxAAAAAAAAAAEAAAAAAAAAAAAAAAAAAAAAABAAEABIAAAASAAAAAAAAAABFUxhdmM2My4yNC4xMDAgbGlieDI2NAAAAAAAAAAAAAAAGP//AAAANGF2Y0MBZAAK/+EAF2dkAAqs2V7ARAAAAwAEAAADAMg8SJZYAQAGaOvjyyLA/fj4AAAAABBwYXNwAAAAAQAAAAEAAAAUYnRydAAAAAAAAinoAAAAAAAAABhzdHRzAAAAAAAAAAEAAAABAAACAAAAABxzdHNjAAAAAAAAAAEAAAABAAAAAQAAAAEAAAAUc3RzegAAAAAAAALFAAAAAQAAABRzdGNvAAAAAAAAAAEAAANFAAAAYnVkdGEAAABabWV0YQAAAAAAAAAhaGRscgAAAAAAAAAAbWRpcmFwcGwAAAAAAAAAAAAAAAAtaWxzdAAAACWpdG9vAAAAHWRhdGEAAAABAAAAAExhdmY2My4xNi4xMDAAAAAIZnJlZQAAAs1tZGF0AAACrgYF//+q3EXpvebZSLeWLNgg2SPu73gyNjQgLSBjb3JlIDE2NSByMzIyMiBiMzU2MDVhIC0gSC4yNjQvTVBFRy00IEFWQyBjb2RlYyAtIENvcHlsZWZ0IDIwMDMtMjAyNSAtIGh0dHA6Ly93d3cudmlkZW9sYW4ub3JnL3gyNjQuaHRtbCAtIG9wdGlvbnM6IGNhYmFjPTEgcmVmPTMgZGVibG9jaz0xOjA6MCBhbmFseXNlPTB4MzoweDExMyBtZT1oZXggc3VibWU9NyBwc3k9MSBwc3lfcmQ9MS4wMDowLjAwIG1peGVkX3JlZj0xIG1lX3JhbmdlPTE2IGNocm9tYV9tZT0xIHRyZWxsaXM9MSA4eDhkY3Q9MSBjcW09MCBkZWFkem9uZT0yMSwxMSBmYXN0X3Bza2lwPTEgY2hyb21hX3FwX29mZnNldD0tMiB0aHJlYWRzPTEgbG9va2FoZWFkX3RocmVhZHM9MSBzbGljZWRfdGhyZWFkcz0wIG5yPTAgZGVjaW1hdGU9MSBpbnRlcmxhY2VkPTAgYmx1cmF5X2NvbXBhdD0wIGNvbnN0cmFpbmVkX2ludHJhPTAgYmZyYW1lcz0zIGJfcHlyYW1pZD0yIGJfYWRhcHQ9MSBiX2JpYXM9MCBkaXJlY3Q9MSB3ZWlnaHRiPTEgb3Blbl9nb3A9MCB3ZWlnaHRwPTIga2V5aW50PTI1MCBrZXlpbnRfbWluPTI1IHNjZW5lY3V0PTQwIGludHJhX3JlZnJlc2g9MCByY19sb29rYWhlYWQ9NDAgcmM9Y3JmIG1idHJlZT0xIGNyZj0yMy4wIHFjb21wPTAuNjAgcXBtaW49MCBxcG1heD02OSBxcHN0ZXA9NCBpcF9yYXRpbz0xLjQwIGFxPTE6MS4wMACAAAAAD2WIhAAr//72c3wKa22xgQ=="

type bundledArtifactRead struct {
	size   int64
	digest string
	err    error
}

type bundledArtifactService struct {
	api.WorkerProtocolAPI
	limit int64
	reads chan bundledArtifactRead
}

func (s *bundledArtifactService) ActivateSink(_ context.Context, _ processing.WorkerTransportIdentity, _ processing.WorkerSinkActivateRequest) (processing.WorkerSinkActivation, error) {
	return processing.WorkerSinkActivation{SchemaVersion: 1, SessionID: strings.Repeat("6", 32), ExpiresAt: time.Now().Add(time.Minute), MaxArtifacts: 1, MaxArtifactBytes: s.limit, MaxTotalBytes: s.limit, MaxInFlight: 1}, nil
}

func (s *bundledArtifactService) UploadArtifact(_ context.Context, _ processing.WorkerTransportIdentity, _ processing.WorkerUploadArtifactRequest, body io.Reader) (processing.UploadedArtifact, error) {
	digest := sha256.New()
	size, err := io.Copy(digest, body)
	s.reads <- bundledArtifactRead{size: size, digest: hex.EncodeToString(digest.Sum(nil)), err: err}
	return processing.UploadedArtifact{UploadID: strings.Repeat("7", 32), BlobID: strings.Repeat("8", 32)}, err
}

func (s *bundledArtifactService) CommitManifest(_ context.Context, _ processing.WorkerTransportIdentity, _ processing.WorkerCommitManifestRequest) (processing.WorkerCommitManifestResult, error) {
	return processing.WorkerCommitManifestResult{SchemaVersion: 1, ArtifactSetID: strings.Repeat("9", 32), ManifestDigest: strings.Repeat("a", 64)}, nil
}

func (*bundledArtifactService) RetireBundledWorker(context.Context, processing.WorkerTransportIdentity, processing.WorkerDrainRequest) error {
	return nil
}

type bundledZeroReader struct{}

func (bundledZeroReader) Read(p []byte) (int, error) { clear(p); return len(p), nil }

func bundledMP4Reader(t *testing.T, size int64) io.Reader {
	t.Helper()
	mp4, err := base64.StdEncoding.DecodeString(bundledTestMP4)
	if err != nil {
		t.Fatal(err)
	}
	freeSize := size - int64(len(mp4))
	if freeSize < 8 || freeSize > 1<<32-1 {
		t.Fatal("invalid MP4 fixture size")
	}
	header := make([]byte, 8)
	binary.BigEndian.PutUint32(header, uint32(freeSize))
	copy(header[4:], "free")
	return io.MultiReader(bytes.NewReader(mp4), bytes.NewReader(header), io.LimitReader(bundledZeroReader{}, freeSize-8))
}

func TestBundledArtifactOptionsPreserveLegacyLimits(t *testing.T) {
	bundled, err := parseAssetWorkerOptionsForTransport(nil, true)
	if err != nil {
		t.Fatal(err)
	}
	if bundled.client.ArtifactMaxBytes != 512<<20 {
		t.Fatalf("bundled limit = %d", bundled.client.ArtifactMaxBytes)
	}
	legacy, err := parseAssetWorkerOptions([]string{"--local-socket=/tmp/worker.sock"})
	if err != nil {
		t.Fatal(err)
	}
	if legacy.client.ArtifactMaxBytes != 64<<20 {
		t.Fatalf("legacy limit = %d", legacy.client.ArtifactMaxBytes)
	}
	legacy, err = parseAssetWorkerOptions([]string{"--local-socket=/tmp/worker.sock", "--artifact-max-bytes=1234"})
	if err != nil {
		t.Fatal(err)
	}
	if legacy.client.ArtifactMaxBytes != 1234 {
		t.Fatalf("legacy override = %d", legacy.client.ArtifactMaxBytes)
	}
}

func TestBundledArtifactThroughInheritedChannel(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("root is required for the production supervisor channel")
	}
	for _, tc := range []struct {
		name        string
		size, limit int64
		accepted    bool
	}{
		{"large MP4", 65 << 20, 512 << 20, true},
		{"narrow Core limit", 2 << 20, 1 << 20, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			core, worker, err := processing.NewBundledWorkerSocketpair()
			if err != nil {
				t.Fatal(err)
			}
			service := &bundledArtifactService{limit: tc.limit, reads: make(chan bundledArtifactRead, 1)}
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			done := make(chan error, 1)
			go func() {
				done <- api.ServeBundledWorker(ctx, service, api.WorkerRouterConfig{
					JSONMaxBytes: 64 << 10, ArtifactMaxBytes: tc.limit,
				}, core, api.BundledWorkerSessionHooks{})
			}()
			options, err := parseAssetWorkerOptionsForTransport(nil, true)
			if err != nil {
				t.Fatal(err)
			}
			client, err := processing.NewBundledWorkerClient(options.client, worker)
			if err != nil {
				t.Fatal(err)
			}
			defer client.CloseIdleConnections()
			jobID, attemptID, workerID, instanceID := strings.Repeat("1", 32), strings.Repeat("2", 32), strings.Repeat("3", 32), strings.Repeat("4", 32)
			sink, err := client.ActivateSink(ctx, processing.WorkerSinkActivateRequest{SchemaVersion: 1, WorkerID: workerID, InstanceID: instanceID, JobID: jobID, AttemptID: attemptID})
			if err != nil || sink.MaxArtifactBytes != tc.limit {
				t.Fatalf("activation=%+v err=%v", sink, err)
			}
			hash := sha256.New()
			if _, err := io.Copy(hash, bundledMP4Reader(t, tc.size)); err != nil {
				t.Fatal(err)
			}
			digest := hex.EncodeToString(hash.Sum(nil))
			declaration := processing.ArtifactDeclaration{Ordinal: 0, Role: processing.ArtifactRoleContent, MediaType: "video/mp4", PlaintextSize: tc.size, PlaintextDigest: digest, Completeness: processing.ArtifactComplete}
			_, uploadErr := client.UploadArtifact(ctx, processing.WorkerUploadArtifactRequest{SchemaVersion: 1, WorkerID: workerID, InstanceID: instanceID, JobID: jobID, AttemptID: attemptID, SessionID: sink.SessionID, Artifact: declaration}, bundledMP4Reader(t, tc.size))
			var received bundledArtifactRead
			select {
			case received = <-service.reads:
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			if tc.accepted {
				if uploadErr != nil || received.err != nil || received.size != tc.size || received.digest != digest {
					t.Fatalf("upload=%v receiver=%+v expected size=%d digest=%s", uploadErr, received, tc.size, digest)
				}
				_, err = client.CommitManifest(ctx, processing.WorkerCommitManifestRequest{SchemaVersion: 1, WorkerID: workerID, InstanceID: instanceID, JobID: jobID, AttemptID: attemptID, SessionID: sink.SessionID, SecurityPolicyRevision: "policy-v1", Artifacts: []processing.ArtifactDeclaration{declaration}})
				if err != nil {
					t.Fatalf("commit: %v", err)
				}
			} else if uploadErr == nil || received.err == nil || received.size > tc.limit {
				t.Fatalf("oversized upload accepted: upload=%v receiver=%+v", uploadErr, received)
			}
			client.CloseIdleConnections()
			select {
			case err := <-done:
				if err != nil {
					t.Fatal(err)
				}
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
		})
	}
}
