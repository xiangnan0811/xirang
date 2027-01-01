package processing

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"sync"

	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/backupasset/content"
	"xirang/backend/internal/backupsource"
	"xirang/backend/internal/model"

	"gorm.io/gorm"
)

type sealedInputBinding struct {
	path, ciphertextSHA, finalSHA string
	ciphertextSize, finalSize     int64
}

// authorizeSealedInput is called under the locked durable job, never from a
// Worker-supplied path or mode. The broker independently fences the source.
func authorizeSealedInput(tx *gorm.DB, job model.BackupAssetProcessingJob, d WorkDescriptorV1) (*sealedInputBinding, error) {
	key, err := ComputeWorkKey(d)
	if err != nil || key != job.WorkKey || d.Source.RecoveryPointID != job.RecoveryPointID ||
		d.Source.EntryID != job.EntryID || d.CatalogGenerationID != job.CatalogGenerationID ||
		d.SourceFingerprint != job.SourceFingerprint || d.EntryFingerprint != job.EntryFingerprint ||
		d.SecurityPolicyRevision != job.SecurityPolicyRevision || d.ProviderCapabilityRevision != job.ProviderCapabilityRevision ||
		d.Capability != job.Capability || d.CapabilitySchema != job.CapabilitySchema ||
		d.PipelineFingerprint != job.PipelineFingerprint || d.OutputProfile != job.OutputProfile {
		return nil, ErrGrantDenied
	}
	var point model.RecoveryPoint
	result := tx.Select("id", "state", "semantics", "composed_source", "source_fingerprint").Where("id = ?", d.Source.RecoveryPointID).Limit(1).Find(&point)
	if result.Error != nil || result.RowsAffected != 1 || !point.ComposedSource || point.State != string(backupasset.RecoveryPointCommitted) ||
		point.Semantics != string(backupasset.PointXirangManifest) || point.SourceFingerprint != d.SourceFingerprint {
		return nil, ErrGrantDenied
	}
	var generation model.CatalogGeneration
	result = tx.Where("id = ? AND recovery_point_id = ? AND is_active = ? AND state = ? AND source_fingerprint = ?", d.CatalogGenerationID, d.Source.RecoveryPointID, true, "complete", d.SourceFingerprint).Limit(1).Find(&generation)
	if result.Error != nil || result.RowsAffected != 1 {
		return nil, ErrGrantDenied
	}
	var entry model.CatalogEntry
	result = tx.Select("generation_id", "recovery_point_id", "entry_id", "normalized_path", "entry_type", "size", "fingerprint", "fingerprint_strength").Where("generation_id = ? AND recovery_point_id = ? AND entry_id = ?", d.CatalogGenerationID, d.Source.RecoveryPointID, d.Source.EntryID).Limit(1).Find(&entry)
	if result.Error != nil || result.RowsAffected != 1 || entry.EntryType != string(backupasset.CatalogEntryFile) || entry.FingerprintStrength != "strong" ||
		entry.Fingerprint != d.EntryFingerprint || !lowerHex(entry.Fingerprint, 64) || entry.Size <= 0 || entry.Size > backupsource.MaxSealedConfigBytes {
		return nil, ErrGrantDenied
	}
	return &sealedInputBinding{path: entry.NormalizedPath, ciphertextSHA: entry.Fingerprint, ciphertextSize: entry.Size, finalSHA: d.FinalSHA256V1, finalSize: d.FinalSizeV1}, nil
}

// The only storage read goes through the attempt broker. Its reservation and
// close revalidate the lease and source; no plaintext is released until both
// the ciphertext and authenticated envelope have been checked.
func openSealedInput(ctx context.Context, source content.AttemptInputSession, info content.AttemptSourceInfo, binding sealedInputBinding, limits content.AttemptReadLimits, alive func() bool) (content.AttemptInputSession, error) {
	if source == nil || !info.FingerprintStrong || !info.Sequential || info.Size != binding.ciphertextSize ||
		binding.ciphertextSize <= 0 || binding.ciphertextSize > backupsource.MaxSealedConfigBytes || binding.finalSize < 0 ||
		binding.ciphertextSize > limits.MaxBytesPerRequest || binding.finalSize > limits.MaxBytesPerRequest {
		return nil, content.ErrAttemptSourceChanged
	}
	reader, err := source.OpenSequential(ctx, binding.ciphertextSize)
	if err != nil {
		return nil, err
	}
	ciphertext := make([]byte, int(binding.ciphertextSize))
	_, readErr := io.ReadFull(reader, ciphertext)
	closeErr := reader.Close()
	if readErr != nil || closeErr != nil {
		clear(ciphertext)
		return nil, errors.Join(content.ErrAttemptSourceChanged, readErr, closeErr)
	}
	sum := sha256.Sum256(ciphertext)
	if hex.EncodeToString(sum[:]) != binding.ciphertextSHA {
		clear(ciphertext)
		return nil, content.ErrAttemptSourceChanged
	}
	plain, err := backupsource.OpenSealedConfig(binding.path, ciphertext)
	clear(ciphertext)
	if err != nil {
		return nil, content.ErrAttemptSourceChanged
	}
	finalSum := sha256.Sum256(plain)
	if int64(len(plain)) != binding.finalSize || hex.EncodeToString(finalSum[:]) != binding.finalSHA {
		clear(plain)
		return nil, content.ErrAttemptSourceChanged
	}
	if err := source.Revalidate(ctx); err != nil {
		clear(plain)
		return nil, err
	}
	return &sealedInputSession{source: source, info: content.AttemptSourceInfo{Size: binding.finalSize, MediaType: info.MediaType, FingerprintStrong: true, Sequential: true}, plain: plain, alive: alive}, nil
}

type sealedInputSession struct {
	mu             sync.Mutex
	source         content.AttemptInputSession
	info           content.AttemptSourceInfo
	plain          []byte
	alive          func() bool
	opened, closed bool
}

func (s *sealedInputSession) Info() content.AttemptSourceInfo { return s.info }

func (s *sealedInputSession) OpenSequential(ctx context.Context, length int64) (content.AttemptReadHandle, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || s.opened || ctx.Err() != nil || !s.alive() || length != s.info.Size || length <= 0 {
		return nil, content.ErrAttemptSessionDenied
	}
	// Revalidate before delivering the sole read, including the current grant
	// and recovery-point fence. The read itself is served only once.
	if err := s.source.Revalidate(ctx); err != nil {
		return nil, err
	}
	if !s.alive() {
		return nil, content.ErrAttemptSessionDenied
	}
	s.opened = true
	return &sealedInputRead{session: s, ctx: ctx}, nil
}

func (s *sealedInputSession) OpenRange(context.Context, int64, int64) (content.AttemptReadHandle, error) {
	return nil, content.ErrAttemptSessionDenied
}

func (s *sealedInputSession) Revalidate(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || !s.alive() {
		return content.ErrAttemptSessionDenied
	}
	return s.source.Revalidate(ctx)
}

func (s *sealedInputSession) Close() error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	clear(s.plain)
	s.plain = nil
	s.mu.Unlock()
	return s.source.Close()
}

type sealedInputRead struct {
	session *sealedInputSession
	ctx     context.Context
	offset  int
	closed  bool
}

func (r *sealedInputRead) Read(p []byte) (int, error) {
	s := r.session
	s.mu.Lock()
	defer s.mu.Unlock()
	if r.closed || s.closed || r.ctx.Err() != nil || !s.alive() {
		clear(s.plain)
		s.plain = nil
		return 0, content.ErrAttemptSessionDenied
	}
	if r.offset == len(s.plain) {
		return 0, io.EOF
	}
	n := copy(p, s.plain[r.offset:])
	r.offset += n
	return n, nil
}

func (r *sealedInputRead) Close() error {
	s := r.session
	s.mu.Lock()
	defer s.mu.Unlock()
	r.closed = true
	clear(s.plain)
	s.plain = nil
	return nil
}
