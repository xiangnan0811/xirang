package runtime

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/backupasset/content"
	"xirang/backend/internal/backupasset/processing"
	"xirang/backend/internal/backupasset/processing/capabilityspec"
	"xirang/backend/internal/model"
)

func TestPNGOnlyAcceptsCurrentWitnessedScan(t *testing.T) {
	now := time.Date(2026, 7, 21, 2, 0, 0, 0, time.UTC)
	asset := content.AuthorizedAsset{Ref: backupasset.AssetRef{RecoveryPointID: strings.Repeat("1", 32), EntryID: strings.Repeat("2", 64)},
		CatalogGenerationID: strings.Repeat("3", 32), Provider: backupasset.ProviderRsync, MutableRsync: true,
		ProviderCapabilityRevision: 7, SourceFingerprint: "generation", FingerprintStrength: "none", Size: 277456}
	source := pngIdentity(asset, sha256.Sum256([]byte("observed PNG")))
	db := openProcessingRuntimeTestDB(t)
	bundle := strings.Repeat("a", 64)
	pipeline := seedProcessingRuntimeMalwareEvidence(t, db, now, asset, bundle)
	reader := &processingRuntimeMalwareEvidenceReaderFake{}
	r := &managedProcessingRuntime{db: db, now: func() time.Time { return now }, malwareEvidence: reader}
	r.ready.Store(true)
	g := newPNGPreviewGate(r)
	scan := &pngJob{id: strings.Repeat("d", 32), source: source, capability: capabilityspec.CapabilityMalwareScan, pipeline: pipeline, expires: now.Add(time.Minute)}
	check := func(src pngSource, want capabilityspec.ScanState) {
		t.Helper()
		state, id, err := g.lookup(t.Context(), asset, src, "", "")
		if err != nil || state.ScanStatus != want || state.ThumbnailReady || id != "" {
			t.Fatalf("scan state %+v, err %v, want %s", state, err, want)
		}
	}
	check(source, capabilityspec.ScanNotScanned)
	g.jobs[scan.id] = scan
	scan.attempt = strings.Repeat("8", 32)
	check(source, capabilityspec.ScanNotScanned)
	scan.attempt = strings.Repeat("2", 32)
	for _, result := range []capabilityspec.ScanState{capabilityspec.ScanNoFinding, capabilityspec.ScanFinding} {
		var err error
		reader.payload, err = json.Marshal(processingRuntimeMalwareResult(now, bundle, result, capabilityspec.CoverageComplete, asset.Size))
		if err != nil {
			t.Fatal(err)
		}
		check(source, result)
	}
	changed := source
	changed.Digest[0] ^= 1
	check(changed, capabilityspec.ScanNotScanned)
	scan.pipeline = "retired"
	check(source, capabilityspec.ScanNotScanned)
}

type pngRangeFixture struct {
	content.AttemptInputSession
	body     []byte
	closeErr error
}

func (p pngRangeFixture) Info() content.AttemptSourceInfo {
	return content.AttemptSourceInfo{Size: int64(len(p.body)), Range: true, Sequential: true}
}
func (p pngRangeFixture) OpenRange(_ context.Context, start, n int64) (content.AttemptReadHandle, error) {
	return pngFixtureRead{bytes.NewReader(p.body[start : start+n]), p.closeErr}, nil
}

type pngFixtureRead struct {
	*bytes.Reader
	err error
}

func (p pngFixtureRead) Close() error { return p.err }

func TestPNGInputBindsBothAttemptsToNativeBytes(t *testing.T) {
	original := []byte("\x89PNG\r\n\x1a\noriginal")
	const attempt = "attempt"
	for _, capability := range []string{capabilityspec.CapabilityMalwareScan, capabilityspec.CapabilityImageThumbnail} {
		for _, scenario := range []string{"complete", "replace", "partial", "close_failure", "expired", "out_of_order"} {
			t.Run(capability+"/"+scenario, func(t *testing.T) {
				now := time.Unix(100, 0)
				gate := newPNGPreviewGate(&managedProcessingRuntime{now: func() time.Time { return now }})
				job := &pngJob{id: "work", source: pngSource{Size: int64(len(original)), Digest: sha256.Sum256(original)}, capability: capability, expires: now.Add(time.Minute)}
				gate.jobs[job.id] = job
				raw := pngRangeFixture{body: bytes.Clone(original)}
				if scenario == "close_failure" {
					raw.closeErr = io.ErrClosedPipe
				}
				bound, err := gate.bindInput(job.id, attempt, raw)
				if err != nil {
					t.Fatal(err)
				}
				if (bound.Info().MediaType == "image/png") != (capability == capabilityspec.CapabilityImageThumbnail) || raw.Info().MediaType != "" {
					t.Fatal("effective type escaped thumbnail input")
				}
				if _, err := bound.OpenSequential(t.Context(), int64(len(original))); !errors.Is(err, content.ErrAttemptSessionDenied) {
					t.Fatal("sequential fallback allowed")
				}
				if scenario == "out_of_order" {
					if _, err := bound.OpenRange(t.Context(), 1, 1); !errors.Is(err, content.ErrAttemptSessionDenied) {
						t.Fatal("gap accepted")
					}
					return
				}
				read := func(start, n int64) error {
					h, e := bound.OpenRange(t.Context(), start, n)
					if e != nil {
						return e
					}
					if _, e := bound.OpenRange(t.Context(), start, n); !errors.Is(e, content.ErrAttemptSessionDenied) {
						t.Fatal("parallel overlap accepted")
					}
					if scenario == "partial" {
						n--
					}
					if _, e = io.CopyN(io.Discard, h, n); e != nil {
						t.Fatal(e)
					}
					return h.Close()
				}
				err = read(0, 8)
				if job.attempt != "" {
					t.Fatal("prefix counted as complete input")
				}
				if scenario == "replace" {
					raw.body[8] ^= 1
				}
				if scenario == "expired" {
					now = job.expires
				}
				if err == nil {
					err = read(8, int64(len(original))-8)
				}
				if scenario == "complete" {
					if err != nil || job.attempt != attempt {
						t.Fatalf("missing input receipt: %v", err)
					}
				} else if !errors.Is(err, content.ErrAttemptSourceChanged) || job.attempt != "" {
					t.Fatalf("unverified input was accepted: %v", err)
				}
			})
		}
	}
}

func TestPNGScanContinuationCannotBeReplayedAfterCancel(t *testing.T) {
	now := time.Now().UTC()
	r := &managedProcessingRuntime{db: openProcessingRuntimeTestDB(t), now: func() time.Time { return now }}
	initializeRebuildTestCoordinator(t, r)
	g := newPNGPreviewGate(r)
	profile, _ := capabilityspec.Lookup(capabilityspec.CapabilityImageThumbnail, capabilityspec.ProfileRasterThumbnailV1, false)
	d := processing.WorkDescriptorV1{SchemaVersion: 1, Source: backupasset.AssetRef{RecoveryPointID: strings.Repeat("1", 32), EntryID: strings.Repeat("2", 64)}, CatalogGenerationID: strings.Repeat("3", 32), SourceFingerprint: "observed", ProviderCapabilityRevision: 1, Capability: profile.Capability, CapabilitySchema: profile.CapabilitySchema, OutputProfile: profile.OutputProfile, PipelineFingerprint: strings.Repeat("a", 64), SecurityPolicyRevision: processingSecurityPolicyRevision, Parameters: processing.CanonicalProductionParameters(profile)}
	seedProcessingRuntimeCatalogSource(t, r.db, d)
	worker := strings.Repeat("9", 32)
	for _, row := range []any{
		&model.RecoveryPoint{ID: d.Source.RecoveryPointID, RepositoryID: strings.Repeat("f", 32), Semantics: "mutable_head", State: "observed", CreatedAt: now, UpdatedAt: now},
		&model.BackupAssetWorkerIdentity{ID: worker, TrustState: "active", HealthState: "ready", InteractiveSlots: 1, LastSeenAt: now},
		&model.BackupAssetWorkerCapability{ID: strings.Repeat("8", 32), WorkerID: worker, Capability: d.Capability, CapabilitySchema: d.CapabilitySchema, PipelineFingerprint: d.PipelineFingerprint, OutputProfile: d.OutputProfile, HealthState: "ready", LimitsCanonical: []byte{1}},
	} {
		if err := r.db.Create(row).Error; err != nil {
			t.Fatal(err)
		}
	}
	src := pngSource{Ref: d.Source, Generation: d.CatalogGenerationID, Fingerprint: d.SourceFingerprint, Revision: 1, Size: 32}
	actor := content.DeliveryActor{UserID: 1}
	session := content.DeliverySession{JTI: "current"}
	g.jobs["scan"] = &pngJob{id: "scan", source: src, expires: now.Add(time.Minute)}
	g.interests["receipt"] = pngInterest{"scan", session.JTI, actor.UserID}
	req := processing.WorkRequest{Descriptor: d, Interest: processing.InterestRequest{OwnerKind: processing.InterestWorkspace, OwnerKey: "workspace:png:current", PriorityClass: processing.PriorityInteractive, Priority: 1000}}
	work, err := g.admit(t.Context(), actor, session, req, src, "receipt", "scan")
	if err != nil {
		t.Fatal(err)
	}
	if err = r.coordinator.RemoveInterest(t.Context(), work.JobID, req.Interest.OwnerKind, req.Interest.OwnerKey, processing.InterestRemovedCanceled); err != nil {
		t.Fatal(err)
	}
	if _, err = g.admit(t.Context(), actor, session, req, src, "receipt", "scan"); !errors.Is(err, processing.ErrProcessingHandleNotFound) {
		t.Fatalf("replay after cancel: %v", err)
	}
	var total int64
	if err = r.db.Model(&model.BackupAssetProcessingJob{}).Count(&total).Error; err != nil || total != 1 {
		t.Fatalf("jobs=%d err=%v", total, err)
	}
}

func TestPNGInterestIsolationAndRestart(t *testing.T) {
	now := time.Unix(100, 0)
	r := &managedProcessingRuntime{now: func() time.Time { return now }}
	g := newPNGPreviewGate(r)
	a := content.AuthorizedAsset{Size: 277456, CatalogGenerationID: "generation"}
	actor := content.DeliveryActor{UserID: 1}
	s := content.DeliverySession{JTI: "first"}
	j := &pngJob{id: "scan", expires: now.Add(time.Minute), source: pngIdentity(a, sha256.Sum256([]byte("a")))}
	g.jobs[j.id] = j
	g.interests["one"] = pngInterest{j.id, s.JTI, actor.UserID}
	g.interests["two"] = pngInterest{j.id, "second", 2}
	verify := func(g *pngPreviewGate, s content.DeliverySession, asset content.AuthorizedAsset) error {
		return g.VerifyInterest(t.Context(), actor, s, asset, "one", j.id)
	}
	changed := a
	changed.CatalogGenerationID = "replacement"
	for _, err := range []error{verify(newPNGPreviewGate(r), s, a), verify(g, content.DeliverySession{JTI: "stale"}, a), verify(g, s, changed)} {
		if !errors.Is(err, processing.ErrProcessingHandleNotFound) {
			t.Fatalf("stale proof accepted: %v", err)
		}
	}
	if err := g.Cancel(t.Context(), actor, s, a, "one", j.id); err != nil {
		t.Fatal(err)
	}
	if verify(g, s, a) == nil || g.interests["two"].jobID != j.id {
		t.Fatal("cancel leaked into shared interest")
	}
	now = j.expires
	if err := g.VerifyInterest(t.Context(), content.DeliveryActor{UserID: 2}, content.DeliverySession{JTI: "second"}, a, "two", j.id); !errors.Is(err, processing.ErrProcessingHandleNotFound) {
		t.Fatal("expired scan reusable")
	}
}
