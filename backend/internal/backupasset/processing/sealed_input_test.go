package processing

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"strings"
	"testing"

	"xirang/backend/internal/backupasset/content"
	"xirang/backend/internal/backupasset/processing/capabilityspec"
	"xirang/backend/internal/backupsource"
	"xirang/backend/internal/model"
	"xirang/backend/internal/secure"
)

type sealedTestSource struct {
	body               []byte
	reads, validations int
	validationErr      error
	closed             bool
}

func (s *sealedTestSource) Info() content.AttemptSourceInfo {
	return content.AttemptSourceInfo{Size: int64(len(s.body)), FingerprintStrong: true, Sequential: true}
}
func (s *sealedTestSource) OpenSequential(_ context.Context, length int64) (content.AttemptReadHandle, error) {
	s.reads++
	return io.NopCloser(bytes.NewReader(s.body[:length])), nil
}
func (*sealedTestSource) OpenRange(context.Context, int64, int64) (content.AttemptReadHandle, error) {
	return nil, errors.New("unexpected range")
}
func (s *sealedTestSource) Revalidate(context.Context) error { s.validations++; return s.validationErr }
func (s *sealedTestSource) Close() error                     { s.closed = true; return nil }

func sealedTestDigest(value []byte) string {
	sum := sha256.Sum256(value)
	return hex.EncodeToString(sum[:])
}

func TestSealedInputAuthenticatesBytesAndFencesDelivery(t *testing.T) {
	t.Setenv("DATA_ENCRYPTION_KEY", "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=")
	secure.ResetForTesting()
	t.Cleanup(secure.ResetForTesting)
	plain := []byte("services:\n  application: {}\n")
	ciphertext, err := backupsource.SealConfig("app/compose.yaml", plain)
	if err != nil {
		t.Fatal(err)
	}
	binding := sealedInputBinding{path: "app/compose.yaml", ciphertextSHA: sealedTestDigest(ciphertext), ciphertextSize: int64(len(ciphertext)), finalSHA: sealedTestDigest(plain), finalSize: int64(len(plain))}
	limits := content.AttemptReadLimits{MaxBytesPerRequest: 2 << 20}
	ctx := context.Background()

	for _, tc := range []struct {
		name   string
		change func(*sealedInputBinding, *sealedTestSource)
	}{
		{"wrong ciphertext digest", func(b *sealedInputBinding, _ *sealedTestSource) { b.ciphertextSHA = strings.Repeat("a", 64) }},
		{"wrong path", func(b *sealedInputBinding, _ *sealedTestSource) { b.path = "app/other.yaml" }},
		{"wrong plaintext digest", func(b *sealedInputBinding, _ *sealedTestSource) { b.finalSHA = strings.Repeat("a", 64) }},
		{"wrong plaintext size", func(b *sealedInputBinding, _ *sealedTestSource) { b.finalSize++ }},
		{"stale source", func(_ *sealedInputBinding, s *sealedTestSource) { s.validationErr = content.ErrAttemptSourceChanged }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := binding
			source := &sealedTestSource{body: ciphertext}
			tc.change(&b, source)
			if session, err := openSealedInput(ctx, source, source.Info(), b, limits, func() bool { return true }); err == nil {
				_ = session.Close()
				t.Fatal("accepted invalid input")
			}
		})
	}

	source := &sealedTestSource{body: ciphertext}
	alive := true
	session, err := openSealedInput(ctx, source, source.Info(), binding, limits, func() bool { return alive })
	if err != nil {
		t.Fatal(err)
	}
	info := session.Info()
	if info.Size != int64(len(plain)) || !info.Sequential || info.Range || !info.FingerprintStrong {
		t.Fatalf("invalid input info: %+v", info)
	}
	if _, err := session.OpenRange(ctx, 0, 1); err == nil {
		t.Fatal("range accepted")
	}
	reader, err := session.OpenSequential(ctx, int64(len(plain)))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := session.OpenSequential(ctx, int64(len(plain))); err == nil {
		t.Fatal("replayed input accepted")
	}
	prefix := make([]byte, 3)
	if _, err := io.ReadFull(reader, prefix); err != nil || !bytes.Equal(prefix, plain[:3]) {
		t.Fatal("incorrect plaintext prefix", err)
	}
	alive = false
	if n, err := reader.Read(make([]byte, len(plain))); n != 0 || err == nil {
		t.Fatal("expired handle exposed plaintext")
	}
	if err := reader.Close(); err != nil {
		t.Fatal(err)
	}
	if err := session.Close(); err != nil {
		t.Fatal(err)
	}
	if !source.closed || source.reads != 1 || source.validations != 2 {
		t.Fatalf("unexpected source lifecycle: %+v", source)
	}
}

type sealedWorkerInput struct {
	session content.AttemptInputSession
	size    int64
}

func (s sealedWorkerInput) Info() WorkerInputSourceInfo {
	return WorkerInputSourceInfo{Size: s.size, Sequential: true, FingerprintStrong: true, MaxBytesPerRequest: 2 << 20}
}
func (s sealedWorkerInput) ReadSequential(ctx context.Context, length int64) ([]byte, error) {
	r, err := s.session.OpenSequential(ctx, length)
	if err != nil {
		return nil, err
	}
	value, err := io.ReadAll(r)
	return value, errors.Join(err, r.Close())
}
func (s sealedWorkerInput) ReadRange(context.Context, int64, int64) ([]byte, error) {
	return nil, errors.New("unexpected range")
}

func TestSealedInputMatchesProductionMalwareReader(t *testing.T) {
	t.Setenv("DATA_ENCRYPTION_KEY", "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=")
	secure.ResetForTesting()
	t.Cleanup(secure.ResetForTesting)
	for _, plain := range [][]byte{nil, []byte("plain malware scan bytes")} {
		sealed, err := backupsource.SealConfig("app/config", plain)
		if err != nil {
			t.Fatal(err)
		}
		source := &sealedTestSource{body: sealed}
		binding := sealedInputBinding{path: "app/config", ciphertextSHA: sealedTestDigest(sealed), ciphertextSize: int64(len(sealed)), finalSHA: sealedTestDigest(plain), finalSize: int64(len(plain))}
		session, err := openSealedInput(context.Background(), source, source.Info(), binding, content.AttemptReadLimits{MaxBytesPerRequest: 2 << 20}, func() bool { return true })
		if err != nil {
			t.Fatal(err)
		}
		input, err := newProductionCapabilityInputReader(context.Background(), sealedWorkerInput{session: session, size: int64(len(plain))}, 2<<20)
		if err != nil {
			t.Fatal(err)
		}
		verified, err := newMalwareVerifiedInput(input, int64(len(plain)), binding.finalSHA)
		if err != nil {
			t.Fatal(err)
		}
		got, err := io.ReadAll(verified)
		if err != nil || !bytes.Equal(got, plain) {
			t.Fatalf("malware input mismatch: %v", err)
		}
		if source.reads != 1 {
			t.Fatalf("ciphertext reads = %d", source.reads)
		}
		_ = session.Close()
	}
}

func TestAuthorizeSealedInputBindsCurrentCatalogAndWorkKey(t *testing.T) {
	h := newCoordinatorHarness(t)
	d := validWorkDescriptor()
	profile, ok := capabilityspec.Lookup(capabilityspec.CapabilityMalwareScan, capabilityspec.ProfileSignatureScanV1, false)
	if !ok {
		t.Fatal("missing malware profile")
	}
	d.Capability, d.CapabilitySchema, d.OutputProfile = profile.Capability, profile.CapabilitySchema, profile.OutputProfile
	d.Parameters = CanonicalProductionParameters(profile)
	d.EntryFingerprint = strings.Repeat("a", 64)
	d.FinalSHA256V1, d.FinalSizeV1 = strings.Repeat("b", 64), 8
	d.SecurityPolicyRevision = FinalScanPolicy(d.SecurityPolicyRevision)
	key, err := ComputeWorkKey(d)
	if err != nil {
		t.Fatal(err)
	}
	job := model.BackupAssetProcessingJob{WorkKey: key, RecoveryPointID: d.Source.RecoveryPointID, EntryID: d.Source.EntryID, CatalogGenerationID: d.CatalogGenerationID, SourceFingerprint: d.SourceFingerprint, EntryFingerprint: d.EntryFingerprint, ProviderCapabilityRevision: d.ProviderCapabilityRevision, SecurityPolicyRevision: d.SecurityPolicyRevision, Capability: d.Capability, CapabilitySchema: d.CapabilitySchema, PipelineFingerprint: d.PipelineFingerprint, OutputProfile: d.OutputProfile}
	if err := h.db.Model(&model.RecoveryPoint{}).Where("id = ?", d.Source.RecoveryPointID).Updates(map[string]any{"composed_source": true, "source_fingerprint": d.SourceFingerprint}).Error; err != nil {
		t.Fatal(err)
	}
	if err := h.db.Model(&model.CatalogEntry{}).Where("generation_id = ? AND entry_id = ?", d.CatalogGenerationID, d.Source.EntryID).Updates(map[string]any{"normalized_path": "app/config", "size": 100, "fingerprint": d.EntryFingerprint, "fingerprint_strength": "strong"}).Error; err != nil {
		t.Fatal(err)
	}
	binding, err := authorizeSealedInput(h.db, job, d)
	if err != nil || binding.path != "app/config" || binding.ciphertextSize != 100 {
		t.Fatalf("authorization failed: %v", err)
	}
	bad := job
	bad.WorkKey = strings.Repeat("0", 64)
	if _, err := authorizeSealedInput(h.db, bad, d); err == nil {
		t.Fatal("accepted changed work key")
	}
	if err := h.db.Model(&model.CatalogGeneration{}).Where("id = ?", d.CatalogGenerationID).Update("is_active", false).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := authorizeSealedInput(h.db, job, d); err == nil {
		t.Fatal("accepted stale catalog generation")
	}
}
