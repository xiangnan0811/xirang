package processing

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"xirang/backend/internal/backupasset/processing/capabilityspec"
	"xirang/backend/internal/model"
)

func finalScanDescriptorForTest() WorkDescriptorV1 {
	value := validWorkDescriptor()
	value.Capability = capabilityspec.CapabilityMalwareScan
	value.CapabilitySchema = "malware.scan.v1"
	value.OutputProfile = capabilityspec.ProfileSignatureScanV1
	value.EntryFingerprint = strings.Repeat("a", 64)
	value.FinalSHA256V1 = strings.Repeat("b", 64)
	value.FinalSizeV1 = 42
	value.SecurityPolicyRevision = FinalScanPolicy(value.SecurityPolicyRevision)
	return value
}

func TestManagedImagePolicySeparatesWorkAndRetainsSourceDigest(t *testing.T) {
	d := finalScanDescriptorForTest()
	d.FinalSHA256V1, d.FinalSizeV1, d.SecurityPolicyRevision = "", 0, "policy-v1"
	base, err := ComputeWorkKey(d)
	if err != nil {
		t.Fatal(err)
	}
	d.SecurityPolicyRevision = ManagedImageScanPolicy("policy-v1")
	key, err := ComputeWorkKey(d)
	if err != nil || key == base || d.activeScanPolicy("policy-v1") != d.SecurityPolicyRevision || d.activeScanPolicy("policy-v2") == d.SecurityPolicyRevision {
		t.Fatalf("managed scan policy not isolated: %v", err)
	}
	d.EntryFingerprint = ""
	if _, err := ComputeWorkKey(d); err == nil {
		t.Fatal("accepted unverified image")
	}
	d = validWorkDescriptor()
	d.SecurityPolicyRevision = ManagedImageScanPolicy("policy-v1")
	if _, err := ComputeWorkKey(d); err == nil {
		t.Fatal("image policy accepted on unrelated capability")
	}
}

func TestFinalScanDescriptorWorkIdentity(t *testing.T) {
	legacy := validWorkDescriptor()
	key, err := ComputeWorkKey(legacy)
	if err != nil || key != "661b0ae2b1860605855614872200b67cfc088e8f1607f39c8450fb510c5ddd3f" {
		t.Fatalf("legacy key=%q err=%v", key, err)
	}
	encoded, err := json.Marshal(legacy)
	if err != nil || bytes.Contains(encoded, []byte("final_sha256_v1")) || bytes.Contains(encoded, []byte("final_size_v1")) {
		t.Fatalf("ordinary descriptor changed: %s err=%v", encoded, err)
	}
	base := finalScanDescriptorForTest()
	baseKey, err := ComputeWorkKey(base)
	if err != nil {
		t.Fatal(err)
	}
	encoded, err = json.Marshal(base)
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := DecodeWorkDescriptorV1(encoded)
	if err != nil || decoded != base {
		t.Fatalf("final descriptor=%+v err=%v", decoded, err)
	}
	wire := base
	wire.EntryFingerprint, wire.FinalSHA256V1, wire.FinalSizeV1 = wire.FinalSHA256V1, "", 0
	if err := ValidateWorkDescriptorV1(wire); err != nil {
		t.Fatalf("wire descriptor validation: %v", err)
	}
	wireJSON, err := json.Marshal(wire)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := DecodeWorkDescriptorV1(wireJSON); !errors.Is(err, ErrInvalidContract) {
		t.Fatalf("wire descriptor accepted as durable: %v", err)
	}
	for name, change := range map[string]func(*WorkDescriptorV1){
		"final digest":   func(value *WorkDescriptorV1) { value.FinalSHA256V1 = strings.Repeat("c", 64) },
		"final size":     func(value *WorkDescriptorV1) { value.FinalSizeV1++ },
		"storage digest": func(value *WorkDescriptorV1) { value.EntryFingerprint = strings.Repeat("d", 64) },
	} {
		t.Run(name, func(t *testing.T) {
			candidate := base
			change(&candidate)
			got, err := ComputeWorkKey(candidate)
			if err != nil || got == baseKey {
				t.Fatalf("key=%q base=%q err=%v", got, baseKey, err)
			}
		})
	}
	ordinary := base
	ordinary.FinalSHA256V1, ordinary.FinalSizeV1 = "", 0
	ordinary.SecurityPolicyRevision = strings.TrimSuffix(ordinary.SecurityPolicyRevision, finalScanPolicySuffix)
	ordinaryKey, err := ComputeWorkKey(ordinary)
	if err != nil || ordinaryKey == baseKey {
		t.Fatalf("ordinary scan collided with final scan: key=%q err=%v", ordinaryKey, err)
	}
	base.FinalSizeV1 = 0
	encoded, err = json.Marshal(base)
	if err != nil || bytes.Contains(encoded, []byte("final_size_v1")) {
		t.Fatalf("empty final size JSON=%s err=%v", encoded, err)
	}
	decoded, err = DecodeWorkDescriptorV1(encoded)
	if err != nil || decoded != base {
		t.Fatalf("empty final descriptor=%+v err=%v", decoded, err)
	}
}

func TestFinalScanDescriptorRejectsInvalidContracts(t *testing.T) {
	base := finalScanDescriptorForTest()
	for name, change := range map[string]func(*WorkDescriptorV1){
		"capability":                     func(value *WorkDescriptorV1) { value.Capability = capabilityspec.CapabilityTextExtract },
		"schema":                         func(value *WorkDescriptorV1) { value.CapabilitySchema = "malware.scan.v2" },
		"profile":                        func(value *WorkDescriptorV1) { value.OutputProfile = "other" },
		"storage digest":                 func(value *WorkDescriptorV1) { value.EntryFingerprint = "weak" },
		"uppercase digest":               func(value *WorkDescriptorV1) { value.FinalSHA256V1 = strings.Repeat("B", 64) },
		"negative size":                  func(value *WorkDescriptorV1) { value.FinalSizeV1 = -1 },
		"base policy":                    func(value *WorkDescriptorV1) { value.SecurityPolicyRevision = "base" },
		"empty base policy":              func(value *WorkDescriptorV1) { value.SecurityPolicyRevision = finalScanPolicySuffix },
		"blank base policy":              func(value *WorkDescriptorV1) { value.SecurityPolicyRevision = FinalScanPolicy(" ") },
		"reserved policy without digest": func(value *WorkDescriptorV1) { value.FinalSHA256V1 = ""; value.FinalSizeV1 = 0 },
		"size without digest":            func(value *WorkDescriptorV1) { value.FinalSHA256V1 = "" },
	} {
		t.Run(name, func(t *testing.T) {
			candidate := base
			change(&candidate)
			if _, err := ComputeWorkKey(candidate); !errors.Is(err, ErrInvalidContract) {
				t.Fatalf("invalid work key error=%v", err)
			}
			encoded, err := json.Marshal(candidate)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := DecodeWorkDescriptorV1(encoded); !errors.Is(err, ErrInvalidContract) {
				t.Fatalf("invalid durable descriptor accepted: %s err=%v", encoded, err)
			}
		})
	}
	ordinary, err := json.Marshal(validWorkDescriptor())
	if err != nil {
		t.Fatal(err)
	}
	for name, field := range map[string]string{
		"null digest":         `"final_sha256_v1":null,`,
		"empty digest":        `"final_sha256_v1":"",`,
		"size without digest": `"final_size_v1":0,`,
		"case variant":        `"Final_SHA256_V1":"` + strings.Repeat("b", 64) + `",`,
	} {
		t.Run(name, func(t *testing.T) {
			payload := bytes.Replace(ordinary, []byte(`{"schema_version":`), []byte(`{`+field+`"schema_version":`), 1)
			if _, err := DecodeWorkDescriptorV1(payload); !errors.Is(err, ErrInvalidContract) {
				t.Fatalf("ambiguous descriptor accepted: %s err=%v", payload, err)
			}
		})
	}
	finalJSON, err := json.Marshal(base)
	if err != nil {
		t.Fatal(err)
	}
	for name, replacement := range map[string]string{
		"null":      `"final_size_v1":null`,
		"fraction":  `"final_size_v1":42.0`,
		"duplicate": `"final_size_v1":42,"final_size_v1":42`,
	} {
		t.Run(name, func(t *testing.T) {
			payload := bytes.Replace(finalJSON, []byte(`"final_size_v1":42`), []byte(replacement), 1)
			if _, err := DecodeWorkDescriptorV1(payload); !errors.Is(err, ErrInvalidContract) {
				t.Fatalf("invalid final size accepted: %s err=%v", payload, err)
			}
		})
	}
}

func TestFinalScanSinkBindsPolicyAndScannedSize(t *testing.T) {
	for _, tc := range []struct {
		name    string
		size    int64
		scanned int64
		policy  string
		want    error
	}{
		{name: "matching bytes", size: 42, scanned: 42},
		{name: "empty input", size: 0, scanned: 0},
		{name: "different bytes", size: 42, scanned: 41, want: ErrInvalidManifest},
		{name: "changed base policy", size: 42, scanned: 42, policy: "changed", want: ErrManifestPolicyChanged},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newManifestHarness(t)
			h.moveJobToUploading(t)
			h.configureCapabilityJob(t, capabilityspec.CapabilityMalwareScan)
			var job model.BackupAssetProcessingJob
			if err := h.db.Where("id = ?", h.lease.JobID).Take(&job).Error; err != nil {
				t.Fatal(err)
			}
			var descriptor WorkDescriptorV1
			if err := json.Unmarshal(job.DescriptorCanonical, &descriptor); err != nil {
				t.Fatal(err)
			}
			descriptor.EntryFingerprint = strings.Repeat("a", 64)
			descriptor.FinalSHA256V1 = strings.Repeat("b", 64)
			descriptor.FinalSizeV1 = tc.size
			descriptor.SecurityPolicyRevision = FinalScanPolicy(descriptor.SecurityPolicyRevision)
			canonical, err := json.Marshal(descriptor)
			if err != nil {
				t.Fatal(err)
			}
			if err := h.db.Model(&model.BackupAssetProcessingJob{}).Where("id = ?", job.ID).Updates(map[string]any{
				"descriptor_canonical": canonical, "entry_fingerprint": descriptor.EntryFingerprint,
				"security_policy_revision": descriptor.SecurityPolicyRevision,
			}).Error; err != nil {
				t.Fatal(err)
			}
			if tc.policy != "" {
				h.policy.revision = tc.policy
			}
			payload, err := json.Marshal(capabilityspec.MalwareResult{
				SchemaVersion: 1, EngineFamily: "clamav", SignatureBundleFingerprint: strings.Repeat("a", 64),
				Result: capabilityspec.ScanNoFinding, ScannedBytes: tc.scanned,
				Completeness: capabilityspec.CoverageComplete, ScannedAt: "2026-07-21T02:00:00Z",
			})
			if err != nil {
				t.Fatal(err)
			}
			artifact := artifactDeclaration(0, ArtifactRoleMetadata, "application/json", payload)
			if _, err := h.sink.UploadArtifact(context.Background(), UploadArtifactRequest{
				JobID: h.lease.JobID, AttemptID: h.lease.AttemptID, WorkerID: h.lease.WorkerID,
				GrantID: h.sinkGrantID, Artifact: artifact,
			}, bytes.NewReader(payload)); err != nil {
				t.Fatal(err)
			}
			_, err = h.sink.CommitManifest(context.Background(), CommitManifestRequest{
				JobID: h.lease.JobID, AttemptID: h.lease.AttemptID, WorkerID: h.lease.WorkerID,
				GrantID: h.sinkGrantID, RecoveryPointFence: h.lease.RecoveryPointFence,
				SecurityPolicyRevision: descriptor.SecurityPolicyRevision, Artifacts: []ArtifactDeclaration{artifact},
			})
			if !errors.Is(err, tc.want) {
				t.Fatalf("commit error=%v want=%v", err, tc.want)
			}
		})
	}
}
