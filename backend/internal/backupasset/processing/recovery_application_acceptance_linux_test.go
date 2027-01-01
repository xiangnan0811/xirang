//go:build linux

package processing

import (
	"bufio"
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"syscall"
	"testing"
	"time"

	"xirang/backend/internal/backupasset/processing/capabilities"
	"xirang/backend/internal/backupasset/processing/capabilityspec"
)

// The production scanner reads monotonically increasing ranges. Preserve the
// authenticated length and let the normal digest verifier reject substitutions.
type acceptanceScanStream struct {
	reader       io.Reader
	size, offset int64
}

func (s *acceptanceScanStream) Info() WorkerInputSourceInfo {
	return WorkerInputSourceInfo{Size: s.size, FingerprintStrong: true, Range: true, MaxBytesPerRequest: 1 << 20}
}
func (s *acceptanceScanStream) ReadSequential(ctx context.Context, length int64) ([]byte, error) {
	return s.ReadRange(ctx, s.offset, length)
}
func (s *acceptanceScanStream) ReadRange(ctx context.Context, offset, length int64) ([]byte, error) {
	if offset != s.offset || length <= 0 || length > s.size-offset || length > s.Info().MaxBytesPerRequest {
		return nil, ErrProtocolInvalid
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	buf := make([]byte, length)
	n, err := io.ReadFull(s.reader, buf)
	s.offset += int64(n)
	return buf[:n], err
}

// Run only in the private worker container created by the acceptance script.
// These definitions exercise the real engine, not the update or freshness gate.
func TestRecoveryApplicationAcceptanceWorker(t *testing.T) {
	if os.Getenv("XIRANG_ACCEPTANCE_WORKER") != "1" {
		t.Skip("requires the isolated recovery application worker fixture")
	}
	const jobs = "/run/xirang/asset-jobs"
	const database = "/var/lib/xirang/asset-worker-bundles/active/clamav"
	queued := os.Getenv("XIRANG_QUEUE_WORKER") == "1"
	if os.Geteuid() == 0 || (!queued && os.Geteuid() != 10000) {
		t.Fatal("expected the non-root worker identity")
	}
	devices := map[uint64]bool{}
	for _, dir := range []string{jobs, database, "/source", "/backup", "/target"} {
		var stat syscall.Stat_t
		var fs syscall.Statfs_t
		entries, err := os.ReadDir(dir)
		if err != nil || len(entries) != 0 || syscall.Lstat(dir, &stat) != nil || stat.Mode != syscall.S_IFDIR|0o700 || stat.Uid != uint32(os.Geteuid()) || syscall.Statfs(dir, &fs) != nil || fs.Type != 0x01021994 || devices[uint64(stat.Dev)] {
			t.Fatalf("requires a distinct empty private tmpfs at %s", dir)
		}
		devices[uint64(stat.Dev)] = true
	}
	const marker = "XIRANG_CLAM_SMOKE_MARKER_20260722"
	signature := []byte(fmt.Sprintf("XirangSmoke.Marker:0:*:%x\n", marker))
	if err := os.WriteFile(filepath.Join(database, "fixture.ndb"), signature, 0o400); err != nil {
		t.Fatal(err)
	}
	runner, err := capabilities.NewRunner(capabilities.RunnerConfig{WorkspaceRoot: jobs, StdoutLimit: 65536, StderrLimit: 65536, GracePeriod: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	fingerprint := fmt.Sprintf("%x", sha256.Sum256(signature))
	set, err := NewProductionWorkerCapabilitySetWithOptions(ProductionWorkerCapabilityOptions{
		BundleFingerprints: CapabilityBundleFingerprints{capabilityspec.CapabilityMalwareScan: {fingerprint}},
		ToolRunner:         runner, MalwareBundleFingerprint: fingerprint,
		AvailableCapabilities: map[string]bool{capabilityspec.CapabilityMalwareScan: true},
	})
	if err != nil || len(set.capabilities) != 1 {
		t.Fatalf("scan capability unavailable: %v", err)
	}
	if queued {
		client, err := NewWorkerClient(WorkerClientConfig{LocalSocketPath: "/worker.sock", RequestTimeout: 90 * time.Second})
		if err != nil {
			t.Fatal(err)
		}
		worker, err := NewWorkerRunner(client, set, WorkerRunnerConfig{InstanceID: os.Getenv("XIRANG_QUEUE_ID"), IdentityRevision: 1, InteractiveSlots: 1, HeartbeatInterval: 2 * time.Second, PullBackoff: time.Second, GracePeriod: 5 * time.Second})
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := signal.NotifyContext(t.Context(), syscall.SIGTERM)
		defer cancel()
		if err := worker.Run(ctx); err != nil {
			t.Fatal(err)
		}
		return
	}
	for _, scanner := range set.capabilities {
		if count := os.Getenv("XIRANG_SCAN_FILES"); count != "" {
			n, err := strconv.Atoi(count)
			if err != nil || n < 1 || n > 99 {
				t.Fatal("invalid scan count")
			}
			stream := bufio.NewReader(os.Stdin)
			profile, ok := capabilityspec.Lookup(capabilityspec.CapabilityMalwareScan, capabilityspec.ProfileSignatureScanV1, false)
			if !ok {
				t.Fatal("scan profile missing")
			}
			for i := 0; i < n; i++ {
				var size int64
				var digest string
				if _, err := fmt.Fscanf(stream, "%d %s\n", &size, &digest); err != nil || size < 0 || size > profile.Limits.MaxInputBytes || len(digest) != 64 {
					t.Fatalf("scan frame %d invalid: size=%d header error=%v", i, size, err)
				}
				artifacts, err := scanner.Execute(t.Context(), WorkerCapabilityJob{EntryFingerprint: digest, Parameters: validWorkDescriptor().Parameters, Input: &acceptanceScanStream{reader: stream, size: size}})
				if err != nil || len(artifacts) != 1 {
					t.Fatalf("scan frame %d: %v", i, err)
				}
				payload, err := io.ReadAll(artifacts[0].Content)
				if err != nil {
					t.Fatal(err)
				}
				result, err := DecodeCanonicalMalwareResult(payload)
				if err != nil || result.Result != capabilityspec.ScanNoFinding || result.ScannedBytes != size || result.Completeness != capabilityspec.CoverageComplete || result.SignatureBundleFingerprint != fingerprint {
					t.Fatalf("scan frame %d incomplete or blocked", i)
				}
			}
			if _, err := stream.ReadByte(); err != io.EOF {
				t.Fatal("unexpected trailing input")
			}
			t.Logf("authenticated files scanned=%d", n)
		}
		for _, tc := range []struct {
			name, data string
			want       capabilityspec.ScanState
		}{
			{"clean", "services:\n  web:\n    image: nginx:1.29-alpine\n", capabilityspec.ScanNoFinding},
			{"finding", marker + "\n", capabilityspec.ScanFinding},
			{"changed_input", "changed", ""},
		} {
			t.Run(tc.name, func(t *testing.T) {
				input := []byte(tc.data)
				digest := sha256.Sum256(input)
				if tc.want == "" {
					digest[0] ^= 1
				}
				artifacts, err := scanner.Execute(t.Context(), WorkerCapabilityJob{
					EntryFingerprint: fmt.Sprintf("%x", digest), Parameters: validWorkDescriptor().Parameters,
					Input: &workerCapabilityMemoryInput{content: input, info: WorkerInputSourceInfo{Size: int64(len(input)), FingerprintStrong: true, Sequential: true, Range: true, MaxBytesPerRequest: 16 << 20}},
				})
				if tc.want == "" {
					if err == nil || len(artifacts) != 0 {
						t.Fatal("changed bytes were given a scan receipt")
					}
					return
				}
				if err != nil || len(artifacts) != 1 {
					t.Fatalf("worker scan: %v", err)
				}
				data, err := io.ReadAll(artifacts[0].Content)
				if err != nil {
					t.Fatal(err)
				}
				result, err := DecodeCanonicalMalwareResult(data)
				if err != nil || result.Result != tc.want || result.ScannedBytes != int64(len(input)) || result.Completeness != capabilityspec.CoverageComplete || result.SignatureBundleFingerprint != fingerprint {
					t.Fatalf("unexpected scan receipt: %s, %v", result.Result, err)
				}
			})
		}
	}
}
