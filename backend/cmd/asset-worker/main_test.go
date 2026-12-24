package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"xirang/backend/internal/backupasset/processing"
	"xirang/backend/internal/backupasset/processing/capabilities"
	"xirang/backend/internal/backupasset/processing/capabilityspec"
)

func TestRunAssetWorkerRuntimeClosureCommandIsExactAndIsolated(t *testing.T) {
	sentinel := errors.New("writer failed")
	calls := 0
	writer := func() error {
		calls++
		return sentinel
	}
	if err := runAssetWorkerWithRuntimeClosureWriter(
		context.Background(), []string{assetWorkerRuntimeClosureCommand}, writer,
	); !errors.Is(err, sentinel) || calls != 1 {
		t.Fatalf("runtime closure command err=%v calls=%d", err, calls)
	}
	if err := runAssetWorkerWithRuntimeClosureWriter(
		context.Background(), []string{assetWorkerRuntimeClosureCommand, "extra"}, writer,
	); !errors.Is(err, errInvalidAssetWorkerConfig) || calls != 1 {
		t.Fatalf("mixed runtime closure command err=%v calls=%d", err, calls)
	}
}

func TestParseAssetWorkerOptionsRequiresExactlyOneConfiguredTransport(t *testing.T) {
	options, err := parseAssetWorkerOptions([]string{
		"--local-socket", "/run/xirang/asset-worker.sock",
		"--interactive-slots", "2", "--background-slots", "3",
		"--heartbeat-interval", "5s", "--grace-period", "20s",
	})
	if err != nil {
		t.Fatal(err)
	}
	if options.client.LocalSocketPath != "/run/xirang/asset-worker.sock" || options.client.RemoteEndpoint != "" ||
		options.runner.InteractiveSlots != 2 || options.runner.BackgroundSlots != 3 ||
		options.runner.HeartbeatInterval != 5*time.Second || options.runner.GracePeriod != 20*time.Second ||
		options.tools.WorkspaceRoot != "/run/xirang/asset-jobs" ||
		options.bundleRoot != "/var/lib/xirang/asset-worker-bundles" {
		t.Fatalf("unexpected parsed options: %+v", options)
	}
	invalid := [][]string{
		{},
		{"--local-socket", "/run/xirang/worker.sock", "--remote-endpoint", "https://127.0.0.1:9443"},
		{"--local-socket", "relative.sock"},
		{"--local-socket", "/run/xirang/worker.sock", "--workspace-root", "relative"},
		{"--local-socket", "/run/xirang/worker.sock", "positional"},
	}
	for index, args := range invalid {
		if _, err := parseAssetWorkerOptions(args); err == nil {
			t.Fatalf("invalid option set %d accepted: %v", index, args)
		}
	}
}

func TestLoadActiveBundleFingerprintAcceptsOnlyContainedImmutableTarget(t *testing.T) {
	root := t.TempDir()
	makeAssetWorkerTestTreeRemovable(t, root)
	bundles := filepath.Join(root, "bundles")
	model := []byte("model-v1")
	receiptPayload, fingerprint := makeAssetWorkerBundleReceipt(t, map[string][]byte{"model.dat": model})
	bundle := filepath.Join(bundles, fingerprint)
	if err := os.MkdirAll(bundle, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bundle, "model.dat"), model, 0o444); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(bundle, 0o555); err != nil {
		t.Fatal(err)
	}
	active := filepath.Join(root, "active")
	if err := os.Symlink(filepath.Join("bundles", fingerprint), active); err != nil {
		t.Fatal(err)
	}
	if _, err := loadActiveBundleFingerprint(root); err == nil {
		t.Fatal("active bundle without a verified stored-tree receipt accepted")
	}
	writeAssetWorkerBundleReceipt(t, bundle, receiptPayload)
	got, err := loadActiveBundleFingerprint(root)
	if err != nil || got != fingerprint {
		t.Fatalf("fingerprint=%q err=%v", got, err)
	}
	if err := os.Remove(active); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(bundle, active); err != nil {
		t.Fatal(err)
	}
	if _, err := loadActiveBundleFingerprint(root); err == nil {
		t.Fatal("absolute active target accepted")
	}
	if err := os.Remove(active); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join("bundles", "missing"), active); err != nil {
		t.Fatal(err)
	}
	if _, err := loadActiveBundleFingerprint(root); err == nil {
		t.Fatal("missing active bundle accepted")
	}
}

func TestImageSeedEvidenceRequiresPinAndExactTarget(t *testing.T) {
	root := t.TempDir()
	makeAssetWorkerTestTreeRemovable(t, root)
	bundle := filepath.Join(root, "bundles", "seed")
	model := []byte("image seed")
	receipt, fingerprint := makeAssetWorkerBundleReceipt(t, map[string][]byte{"model.dat": model})
	if err := os.MkdirAll(bundle, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bundle, "model.dat"), model, 0o444); err != nil {
		t.Fatal(err)
	}
	writeAssetWorkerBundleReceipt(t, bundle, receipt)
	active := filepath.Join(root, "active")
	if err := os.Symlink("bundles/seed", active); err != nil {
		t.Fatal(err)
	}
	pin := func() (string, error) { return fingerprint, nil }
	got, err := loadImageSeedEvidence(root, pin)
	if err != nil || got.Fingerprint != fingerprint || got.Root != bundle {
		t.Fatalf("seed evidence = %+v, %v", got, err)
	}
	if _, err := loadActiveBundleEvidence(root); err == nil {
		t.Fatal("standalone accepted image seed alias")
	}
	if _, err := loadImageSeedEvidence(root, func() (string, error) { return strings.Repeat("b", 64), nil }); err == nil {
		t.Fatal("accepted mismatched seed pin")
	}
	reads := 0
	if _, err := loadImageSeedEvidence(root, func() (string, error) {
		reads++
		if reads == 1 {
			return fingerprint, nil
		}
		return strings.Repeat("b", 64), nil
	}); err == nil {
		t.Fatal("accepted changed seed pin")
	}
	if err := os.Remove(active); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("bundles/"+fingerprint, active); err != nil {
		t.Fatal(err)
	}
	if _, err := loadImageSeedEvidence(root, pin); err == nil {
		t.Fatal("accepted content-addressed image target")
	}
}

func TestLoadActiveBundleFingerprintRejectsReceiptAndTreeTampering(t *testing.T) {
	root := t.TempDir()
	makeAssetWorkerTestTreeRemovable(t, root)
	bundles := filepath.Join(root, "bundles")
	attestation := []byte(`{"schema_version":1,"attestations":[]}`)
	receiptPayload, fingerprint := makeAssetWorkerBundleReceipt(t, map[string][]byte{"toolchain/attestations.v1.json": attestation})
	bundle := filepath.Join(bundles, fingerprint)
	if err := os.MkdirAll(filepath.Join(bundle, "toolchain"), 0o755); err != nil {
		t.Fatal(err)
	}
	attestationPath := filepath.Join(bundle, "toolchain", "attestations.v1.json")
	if err := os.WriteFile(attestationPath, attestation, 0o444); err != nil {
		t.Fatal(err)
	}
	writeAssetWorkerBundleReceipt(t, bundle, receiptPayload)
	if err := os.Chmod(filepath.Join(bundle, "toolchain"), 0o555); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(bundle, 0o555); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join("bundles", fingerprint), filepath.Join(root, "active")); err != nil {
		t.Fatal(err)
	}
	if got, err := loadActiveBundleFingerprint(root); err != nil || got != fingerprint {
		t.Fatalf("valid stored bundle fingerprint=%q err=%v", got, err)
	}
	if err := os.Chmod(attestationPath, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(attestationPath, []byte(`{"schema_version":1,"attestations":[{"platform":"linux/amd64"}]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(attestationPath, 0o444); err != nil {
		t.Fatal(err)
	}
	if _, err := loadActiveBundleFingerprint(root); err == nil {
		t.Fatal("tampered active bundle tree accepted")
	}
	receiptPath := filepath.Join(bundle, capabilities.StoredBundleReceiptPath)
	receiptPayload, err := os.ReadFile(receiptPath)
	if err != nil {
		t.Fatal(err)
	}
	receipt, err := capabilities.DecodeStoredBundleReceipt(receiptPayload)
	if err != nil {
		t.Fatal(err)
	}
	receipt.Files[0].Size = int64(len(`{"schema_version":1,"attestations":[{"platform":"linux/amd64"}]}`))
	receipt.Files[0].SHA256 = capabilities.SHA256Hex([]byte(`{"schema_version":1,"attestations":[{"platform":"linux/amd64"}]}`))
	forgedReceipt, err := json.Marshal(receipt)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(bundle, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(receiptPath, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(receiptPath, forgedReceipt, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(receiptPath, 0o444); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(bundle, 0o555); err != nil {
		t.Fatal(err)
	}
	if _, err := loadActiveBundleFingerprint(root); err == nil {
		t.Fatal("forged receipt retained an unchanged active fingerprint")
	}
}

func makeAssetWorkerBundleReceipt(t *testing.T, files map[string][]byte) ([]byte, string) {
	t.Helper()
	declarations := make([]capabilities.StoredBundleFile, 0, len(files))
	for path, content := range files {
		declarations = append(declarations, capabilities.StoredBundleFile{
			Path: path, Mode: 0o444, Size: int64(len(content)), SHA256: capabilities.SHA256Hex(content),
		})
	}
	sort.Slice(declarations, func(left, right int) bool { return declarations[left].Path < declarations[right].Path })
	receipt := capabilities.StoredBundleReceipt{
		SchemaVersion: 1, ManifestSchemaVersion: 1,
		Capabilities: []capabilities.StoredBundleCapability{{
			Capability: "image.ocr", Schema: "image.ocr.v1", Profiles: []string{"tesseract_text_v1"},
			ToolRevision: "tool-v1", ModelRevision: "model-v1", DataRevision: "data-v1",
		}},
		Files: declarations, BundleSHA256: strings.Repeat("e", 64),
	}
	fingerprint, err := capabilities.StoredBundleFingerprint(receipt)
	if err != nil {
		t.Fatal(err)
	}
	receipt.BundleFingerprint = fingerprint
	payload, err := capabilities.EncodeStoredBundleReceipt(receipt)
	if err != nil {
		t.Fatal(err)
	}
	return payload, fingerprint
}

func writeAssetWorkerBundleReceipt(t *testing.T, root string, payload []byte) {
	t.Helper()
	if err := os.Chmod(root, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, capabilities.StoredBundleReceiptPath), payload, 0o444); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(root, 0o555); err != nil {
		t.Fatal(err)
	}
}

func makeAssetWorkerTestTreeRemovable(t *testing.T, root string) {
	t.Helper()
	t.Cleanup(func() {
		_ = filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
			if err == nil {
				_ = os.Chmod(path, 0o700)
			}
			return nil
		})
	})
}

func TestNewAssetWorkerInstanceIDIsOpaqueNonSecret(t *testing.T) {
	first, err := newAssetWorkerInstanceID()
	if err != nil {
		t.Fatal(err)
	}
	second, err := newAssetWorkerInstanceID()
	if err != nil {
		t.Fatal(err)
	}
	if len(first) != 32 || len(second) != 32 || first == second {
		t.Fatalf("invalid instance IDs %q %q", first, second)
	}
	for _, value := range []string{first, second} {
		for _, character := range value {
			if character < '0' || character > '9' && character < 'a' || character > 'f' {
				t.Fatalf("instance ID is not lowercase hex: %q", value)
			}
		}
	}
}

func TestAssetWorkerBundleFingerprintsBindOptionalSecretCapability(t *testing.T) {
	fingerprint := strings.Repeat("d", 64)
	bundles := assetWorkerBundleFingerprints(fingerprint)
	if len(bundles) != len(capabilityspec.WorkerProfiles()) ||
		len(bundles[capabilityspec.CapabilitySecretClassify]) != 1 ||
		bundles[capabilityspec.CapabilitySecretClassify][0] != fingerprint {
		t.Fatalf("closed Worker bundle identities=%v", bundles)
	}
}

type bundledRefreshTool struct{}

func (bundledRefreshTool) RunInput(context.Context, capabilities.ToolInvocation, io.Reader) (capabilities.ToolResult, error) {
	return capabilities.ToolResult{}, nil
}

func TestBundledRefreshExpiresOnlyMalwareAndRecoversWithCandidate(t *testing.T) {
	seed := strings.Repeat("a", 64)
	now := time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC)
	status := capabilities.DefinitionStatus{Active: capabilities.DefinitionSet{Fingerprint: seed, DailyVersion: 1, BuiltAt: now}}
	available := make(map[string]bool)
	for _, profile := range capabilityspec.WorkerProfiles() {
		available[profile.Capability] = true
	}
	verifications := 0
	refresh := newBundledCapabilityRefresh(seed, available,
		func() (capabilities.DefinitionStatus, error) { return status, nil },
		func(capabilities.DefinitionSet, string) error { verifications++; return nil },
		func(capabilities.DefinitionSet) (processing.ProductionToolRunner, error) {
			return bundledRefreshTool{}, nil
		},
		func() time.Time { return now },
	)
	ads := func(set *processing.WorkerCapabilitySet) map[string]string {
		t.Helper()
		result := make(map[string]string)
		for _, ad := range set.Advertisements() {
			result[ad.Capability] = ad.PipelineFingerprint
		}
		return result
	}
	initial, err := refresh(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	before := ads(initial)
	if before[capabilityspec.CapabilityMalwareScan] == "" {
		t.Fatal("fresh malware capability missing")
	}
	same, err := refresh(context.Background())
	if err != nil || same != initial || verifications != 1 {
		t.Fatalf("stable generation was revalidated: %v, %d", err, verifications)
	}
	status.Candidate = capabilities.DefinitionSet{Fingerprint: strings.Repeat("b", 64), DailyVersion: 2, BuiltAt: now}
	candidate, err := refresh(context.Background())
	if err != nil || candidate == initial {
		t.Fatalf("candidate must trigger handshake: %v", err)
	}
	status.Candidate = capabilities.DefinitionSet{}
	rollback, err := refresh(context.Background())
	if err != nil || rollback == initial || rollback == candidate || ads(rollback)[capabilityspec.CapabilityMalwareScan] != before[capabilityspec.CapabilityMalwareScan] {
		t.Fatalf("rollback must handshake restored identity: %v", err)
	}
	// The worker may miss the invalid-only state before the same-identity
	// repaired candidate appears; its content must still be revalidated.
	status.ActiveInvalid = true
	status.Candidate = status.Active
	unseenInvalid, err := refresh(context.Background())
	if err != nil || unseenInvalid == rollback || verifications != 4 {
		t.Fatalf("unseen invalid state must revalidate and handshake: err=%v verifications=%d", err, verifications)
	}
	status.ActiveInvalid = false
	status.Candidate = capabilities.DefinitionSet{}
	if _, err := refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	status.ActiveInvalid = true
	invalid, err := refresh(context.Background())
	if err != nil || ads(invalid)[capabilityspec.CapabilityMalwareScan] != "" {
		t.Fatalf("invalid active scanner still advertised: %v", err)
	}
	status.Candidate = status.Active
	repaired, err := refresh(context.Background())
	if err != nil || repaired == invalid || ads(repaired)[capabilityspec.CapabilityMalwareScan] != before[capabilityspec.CapabilityMalwareScan] {
		t.Fatalf("same-identity candidate must trigger handshake: %v", err)
	}
	status.ActiveInvalid = false
	status.Candidate = capabilities.DefinitionSet{}
	confirmedRepair, err := refresh(context.Background())
	if err != nil || confirmedRepair == repaired || ads(confirmedRepair)[capabilityspec.CapabilityMalwareScan] != before[capabilityspec.CapabilityMalwareScan] {
		t.Fatalf("repair confirmation must trigger handshake: %v", err)
	}
	now = now.Add(7 * 24 * time.Hour)
	expired, err := refresh(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	afterExpiry := ads(expired)
	if afterExpiry[capabilityspec.CapabilityMalwareScan] != "" {
		t.Fatal("expired malware advertised")
	}
	for capability, fingerprint := range before {
		if capability != capabilityspec.CapabilityMalwareScan && afterExpiry[capability] != fingerprint {
			t.Fatalf("unrelated capability %s changed", capability)
		}
	}
	status.Candidate = capabilities.DefinitionSet{Fingerprint: strings.Repeat("b", 64), DailyVersion: 2, BuiltAt: now}
	recovered, err := refresh(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	afterRecovery := ads(recovered)
	if afterRecovery[capabilityspec.CapabilityMalwareScan] == "" || afterRecovery[capabilityspec.CapabilityMalwareScan] == before[capabilityspec.CapabilityMalwareScan] {
		t.Fatal("new malware identity missing")
	}
	for capability, fingerprint := range afterExpiry {
		if afterRecovery[capability] != fingerprint {
			t.Fatalf("unrelated capability %s changed after recovery", capability)
		}
	}
	status.Active, status.Candidate = status.Candidate, capabilities.DefinitionSet{}
	confirmed, err := refresh(context.Background())
	if err != nil || confirmed == recovered {
		t.Fatalf("confirmation must trigger handshake: %v", err)
	}
	if ads(confirmed)[capabilityspec.CapabilityMalwareScan] != afterRecovery[capabilityspec.CapabilityMalwareScan] {
		t.Fatal("confirmation changed malware identity")
	}
	if verifications != 6 {
		t.Fatalf("generation verifications=%d", verifications)
	}
}

func TestAssetWorkerMainBuildsVerifiedToolRunnerWithoutPrivilegedImports(t *testing.T) {
	source, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatal(err)
	}
	text := string(source)
	for _, required := range []string{
		"processing.NewWorkerClient(",
		"capabilities.NewRunner(",
		"capabilities.PreflightProductionToolchain(",
		"processing.NewProductionWorkerCapabilitySetWithOptions(",
		"productionOptions.AvailableCapabilities =",
		"productionOptions.BundleFingerprints =",
		"processing.NewWorkerRunner(",
		"signal.NotifyContext(",
		"syscall.SIGTERM",
	} {
		if !strings.Contains(text, required) {
			t.Fatalf("asset-worker main is missing %q", required)
		}
	}
	for _, forbidden := range []string{
		"NewWorkerCapabilitySet(", "noop", "tesseract", "ffmpeg", "libreoffice", "clamav",
		"backupasset/provider", "backupasset/repository", "updater", "docker", "compose",
	} {
		if strings.Contains(strings.ToLower(text), strings.ToLower(forbidden)) {
			t.Fatalf("asset-worker main crossed protocol-only boundary with %q", forbidden)
		}
	}
}

func TestAssetWorkerPreflightDiagnosticUsesOnlyClosedState(t *testing.T) {
	tests := []struct {
		name        string
		bundleReady bool
		runnerReady bool
		preflight   capabilities.ToolchainPreflight
		want        string
	}{
		{
			name: "declared file failure", bundleReady: true, runnerReady: true,
			preflight: capabilities.ToolchainPreflight{
				UngatedAvailableCount:          10,
				RuntimeClosureFailureCategory:  capabilities.RuntimeClosureFailureMetadata,
				RuntimeClosureFailureFileIndex: 147,
				AvailableCapabilities:          map[string]bool{capabilityspec.CapabilityImageOCR: false},
			},
			want: "asset-worker diagnostic stage=preflight bundle_ready=true runner_ready=true ungated_available=10 closure_ready=false closure_failure=metadata closure_file_index=147 available=0\n",
		},
		{
			name: "runner unavailable after closure check", bundleReady: true,
			preflight: capabilities.ToolchainPreflight{
				UngatedAvailableCount:          10,
				RuntimeClosureFailureCategory:  capabilities.RuntimeClosureFailureMetadata,
				RuntimeClosureFailureFileIndex: 147,
				AvailableCapabilities:          map[string]bool{capabilityspec.CapabilityImageOCR: false},
			},
			want: "asset-worker diagnostic stage=preflight bundle_ready=true runner_ready=false ungated_available=10 closure_ready=false closure_failure=metadata closure_file_index=147 available=0\n",
		},
		{
			name: "prerequisite missing", runnerReady: true,
			preflight: capabilities.ToolchainPreflight{
				RuntimeClosureReady:            true,
				RuntimeClosureFailureCategory:  capabilities.RuntimeClosureFailureMetadata,
				RuntimeClosureFailureFileIndex: 147,
			},
			want: "asset-worker diagnostic stage=preflight bundle_ready=false runner_ready=true ungated_available=0 closure_ready=false closure_failure=not_checked closure_file_index=-1 available=0\n",
		},
		{
			name: "contradictory checked state", bundleReady: true, runnerReady: true,
			preflight: capabilities.ToolchainPreflight{
				RuntimeClosureReady:            true,
				RuntimeClosureFailureCategory:  capabilities.RuntimeClosureFailureMetadata,
				RuntimeClosureFailureFileIndex: 147,
			},
			want: "asset-worker diagnostic stage=preflight bundle_ready=true runner_ready=true ungated_available=0 closure_ready=false closure_failure=evidence closure_file_index=-1 available=0\n",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			var output bytes.Buffer
			writeAssetWorkerPreflightDiagnostic(&output, test.bundleReady, test.runnerReady, test.preflight)
			if output.String() != test.want {
				t.Fatalf("preflight diagnostic=%q, want %q", output.String(), test.want)
			}
			for _, forbidden := range []string{"/", "error", "invalid invocation"} {
				if strings.Contains(output.String(), forbidden) {
					t.Fatalf("preflight diagnostic disclosed %q: %q", forbidden, output.String())
				}
			}
		})
	}
}
