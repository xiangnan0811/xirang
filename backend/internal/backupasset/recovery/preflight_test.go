package recovery

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"os"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/model"
	"xirang/backend/internal/secure"
	"xirang/backend/internal/settings"

	"gorm.io/gorm"
)

type readOnlyPreflightTargetFake struct {
	facts          TargetRootProbeFacts
	probeCalls     int
	onProbe        func()
	err            error
	onProbeContext func(context.Context) error
}

func (fake *readOnlyPreflightTargetFake) ProbeRoot(ctx context.Context, _ TargetPreflightPermit, _ TargetProbeRequest) (TargetRootProbeFacts, error) {
	fake.probeCalls++
	if fake.onProbe != nil {
		fake.onProbe()
	}
	if fake.onProbeContext != nil {
		if err := fake.onProbeContext(ctx); err != nil {
			return TargetRootProbeFacts{}, err
		}
	}
	return fake.facts, fake.err
}

func (*readOnlyPreflightTargetFake) CreateOwnedJobDir(context.Context, TargetWritePermit, CreateOwnedJobDirRequest) (OwnedJobDir, error) {
	panic("read-only preflight called CreateOwnedJobDir")
}

func (*readOnlyPreflightTargetFake) Lstat(context.Context, TargetVerifyPermit, TargetLstatRequest) (TargetLstatResult, error) {
	panic("read-only preflight called Lstat")
}

func (*readOnlyPreflightTargetFake) CreateDirectory(context.Context, TargetWritePermit, CreateTargetDirectoryRequest) error {
	panic("read-only preflight called CreateDirectory")
}

func (*readOnlyPreflightTargetFake) WriteAtomic(context.Context, TargetWritePermit, TargetWriteAtomicRequest) (TargetWriteResult, error) {
	panic("read-only preflight called WriteAtomic")
}

func (*readOnlyPreflightTargetFake) FinalizeOverwrite(
	context.Context,
	TargetFinalizeOverwritePermit,
	TargetFinalizeOverwriteRequest,
) (TargetWriteResult, error) {
	panic("read-only preflight called FinalizeOverwrite")
}

func (*readOnlyPreflightTargetFake) Delete(
	context.Context,
	TargetDeletePermit,
	TargetDeleteRequest,
) (TargetWriteResult, error) {
	panic("read-only preflight called Delete")
}

func (*readOnlyPreflightTargetFake) Verify(
	context.Context,
	TargetVerifyPermit,
	TargetObjectRef,
	TargetVerifyExpectation,
) (TargetVerifyObservation, error) {
	panic("read-only preflight called Verify")
}

func (*readOnlyPreflightTargetFake) ValidateOwnedJobDir(
	context.Context,
	TargetCleanupPermit,
	ValidateOwnedJobDirRequest,
) (OwnedJobDirValidation, error) {
	panic("read-only preflight called ValidateOwnedJobDir")
}

func (*readOnlyPreflightTargetFake) RemoveOwnedJobDir(
	context.Context,
	TargetCleanupPermit,
	RemoveOwnedJobDirRequest,
) (OwnedJobDirRemoval, error) {
	panic("read-only preflight called RemoveOwnedJobDir")
}

func (*readOnlyPreflightTargetFake) ValidateOwnedJobDirRemoved(
	context.Context,
	TargetCleanupPermit,
	RemoveOwnedJobDirRequest,
) (OwnedJobDirRemovalValidation, error) {
	panic("read-only preflight called ValidateOwnedJobDirRemoved")
}

func (*readOnlyPreflightTargetFake) OpenOwnedResult(context.Context, TargetResultReadPermit, OpenOwnedResultRequest) (io.ReadCloser, error) {
	panic("read-only preflight called OpenOwnedResult")
}

var _ TargetPort = (*readOnlyPreflightTargetFake)(nil)

type preflightExternalEvidenceFake struct {
	evidence     PreflightExternalEvidence
	issue        bool
	observeCalls int
	requests     []PreflightExternalEvidenceRequest
	onObserve    func()
}

func (fake *preflightExternalEvidenceFake) ObservePreflightEvidence(
	_ context.Context,
	request PreflightExternalEvidenceRequest,
) (PreflightExternalEvidence, error) {
	fake.observeCalls++
	fake.requests = append(fake.requests, request)
	if fake.onObserve != nil {
		fake.onObserve()
	}
	if fake.issue {
		return issuePreflightExternalEvidenceForTest(request, fake.evidence), nil
	}
	return fake.evidence, nil
}

func (*preflightExternalEvidenceFake) RevalidatePreflightEvidenceTx(
	context.Context, *gorm.DB, PreflightExternalEvidenceRequest, PreflightExternalEvidence,
) error {
	return ErrRecoveryPreflightConflict
}

func issuePreflightExternalEvidenceForTest(
	request PreflightExternalEvidenceRequest,
	evidence PreflightExternalEvidence,
) PreflightExternalEvidence {
	evidence.proof = &preflightExternalEvidenceProof{
		requestDigest: preflightExternalEvidenceRequestDigest(request),
	}
	evidence.proof.bindingDigest = preflightExternalEvidenceProofDigest(evidence)
	return evidence
}

type preflightExternalEvidenceAuthorityFake struct {
	observation     PreflightExternalEvidenceObservation
	err             error
	calls           int
	requests        []PreflightExternalEvidenceRequest
	onObserve       func()
	afterObserve    func()
	prepare         func(PreflightExternalEvidenceRequest)
	delegate        RecoveryPreflightExternalEvidenceAuthority
	onRevalidate    func()
	afterRevalidate func()
	revalidateCalls int
}

func (fake *preflightExternalEvidenceAuthorityFake) ObserveRecoveryPreflightEvidence(
	ctx context.Context,
	request PreflightExternalEvidenceRequest,
) (PreflightExternalEvidenceObservation, error) {
	fake.calls++
	fake.requests = append(fake.requests, request)
	if fake.onObserve != nil {
		fake.onObserve()
	}
	if fake.prepare != nil {
		fake.prepare(request)
	}
	if fake.delegate != nil {
		observation, err := fake.delegate.ObserveRecoveryPreflightEvidence(ctx, request)
		if err == nil && fake.afterObserve != nil {
			fake.afterObserve()
		}
		return observation, err
	}
	return fake.observation, fake.err
}

func (fake *preflightExternalEvidenceAuthorityFake) RevalidateRecoveryPreflightEvidenceTx(
	ctx context.Context,
	tx *gorm.DB,
	request PreflightExternalEvidenceRequest,
	observation RecoveryAuthorityObservation,
) error {
	fake.revalidateCalls++
	if fake.onRevalidate != nil {
		fake.onRevalidate()
	}
	if fake.delegate == nil {
		return ErrTargetPreflightUnavailable
	}
	err := fake.delegate.RevalidateRecoveryPreflightEvidenceTx(ctx, tx, request, observation)
	if fake.afterRevalidate != nil {
		fake.afterRevalidate()
	}
	return err
}

// preparePreflightRsyncSourceFixture freezes the fixture's source after selecting
// the managed Rsync provider required by the real eligibility authority.
func preparePreflightRsyncSourceFixture(t *testing.T, base *planServiceTestFixture) {
	t.Helper()
	if err := base.db.Model(&model.BackupRepository{}).Where("id = ?", base.source.repositoryID).
		Updates(map[string]any{"provider_kind": string(backupasset.ProviderRsync),
			"version_mode":       string(backupasset.VersionHardlinkTree),
			"immutability_level": string(backupasset.ImmutabilityXirangManaged)}).Error; err != nil {
		t.Fatal(err)
	}
	if err := base.db.Model(&model.RecoveryPoint{}).Where("id = ?", base.source.recoveryPointID).
		Updates(map[string]any{"semantics": string(backupasset.PointXirangManifest),
			"immutability_level": string(backupasset.ImmutabilityXirangManaged)}).Error; err != nil {
		t.Fatal(err)
	}
	validator, err := NewSourceValidator(base.db)
	if err != nil {
		t.Fatal(err)
	}
	selection, err := validator.FreezeSelection(context.Background(), SourceSelectionRequest{
		RepositoryID: base.source.repositoryID, RecoveryPointID: base.source.recoveryPointID,
		CatalogGenerationID: base.source.catalogGenerationID, AssetRefs: []backupasset.AssetRef{base.source.directoryRef},
		MaxItems: len(base.source.fileRefs),
	})
	if err != nil {
		t.Fatal(err)
	}
	base.request.Selection = selection
	base.request.Plan.Binding.SelectionDigest = selection.SelectionDigest
	base.request.Plan.Binding.SourceRevisionDigest = selection.SourceRevisionDigest
	base.request.Plan.Binding.SourceRevision = selection.SourceRevision
	// The existing eligibility source fixture authenticates its namespace at this time.
	base.now = time.Date(2026, 8, 15, 8, 0, 0, 0, time.UTC)
	base.request.Plan.PreflightExpiresAt = base.now.Add(time.Hour)
	base.service.now = func() time.Time { return base.now }
}

func newPreflightSealedAuthorityForTest(
	t *testing.T, db *gorm.DB, plan model.BackupAssetRecoveryPlan, now func() time.Time, targetRevision string,
) (*preflightExternalEvidenceAuthorityFake, *recoveryEligibilityHarness) {
	t.Helper()
	harness := newRecoveryEligibilityHarnessOnDB(t, db)
	request := PreflightExternalEvidenceRequest{
		PlanID: plan.ID, PlanBindingDigest: plan.BindingDigest, PlanTransitionRevision: plan.TransitionRevision,
		SourceRevisionDigest: plan.SourceRevisionDigest, CapabilityRevision: plan.CapabilityRevision,
		PolicyRevision: plan.SecurityPolicyRevision, FindingSetDigest: plan.SecurityFindingSetDigest,
		TargetRootRevision: plan.RootRevision, TargetFilesystemRevision: plan.FilesystemRevision,
		TargetRevision: targetRevision, RequiredBytes: plan.EstimatedBytes, RequiredInodes: plan.EstimatedItems,
	}
	binding, err := loadRecoveryEligibilityPreflightBinding(context.Background(), db, request)
	if err != nil {
		t.Fatalf("load fixture authority binding: %v", err)
	}
	harness.binding = binding
	harness.source.binding = binding
	harness.source.namespaceCaptured.sourceRef = binding.SourceRef
	harness.source.namespaceDurable.(*lateRecoverySourceNamespaceDurable).current = harness.source.namespaceCaptured
	harness.security.current.PolicyRevision = binding.SecurityPolicyRevision
	harness.security.current.FindingSetDigest = binding.SecurityFindingSetDigest
	harness.security.current.Disposition = SecurityFindingDispositionBlocked
	harness.security.current.ObservedAt = now()
	harness.root.current.NodeID = binding.TargetNodeID
	harness.root.current.RootID = binding.TargetRootID
	harness.root.current.LocatorDigest = binding.RootLocatorDigest
	harness.root.current.NodeRevision = binding.PreflightNodeRevision
	harness.root.current.CredentialRevision = binding.CredentialScopeRevision
	harness.target.current.NodeRevision = binding.PreflightNodeRevision
	harness.target.current.CredentialRevision = binding.CredentialScopeRevision
	harness.target.current.RootRevision = binding.RootRevision
	harness.target.current.FilesystemRevision = binding.FilesystemRevision
	harness.target.current.TargetRevision = targetRevision
	harness.target.current.ObservedAt = now()
	harness.target.current.ExpiresAt = plan.PreflightExpiresAt.Add(time.Minute)
	harness.target.current.FreeBytes = binding.RequiredBytes + 1000
	harness.target.current.FreeInodes = binding.RequiredInodes + 100
	harness.authority.now = now
	fake := &preflightExternalEvidenceAuthorityFake{delegate: harness.authority}
	fake.prepare = func(request PreflightExternalEvidenceRequest) {
		harness.target.current.TargetRevision = request.TargetRevision
	}
	return fake, harness
}

func TestRecoveryPreflightExternalEvidenceAdapterIssuesOnlyObservedEvidence(t *testing.T) {
	harness := newRecoveryEligibilityHarness(t)
	now := harness.now
	sealed, err := harness.authority.ObserveRecoveryAuthority(context.Background(), harness.binding)
	if err != nil {
		t.Fatalf("observe fixture authority: %v", err)
	}
	request := PreflightExternalEvidenceRequest{
		PlanID: harness.binding.PlanID, PlanBindingDigest: harness.binding.PlanBindingDigest,
		PlanTransitionRevision: harness.binding.PlanTransitionRevision,
		SourceRevisionDigest:   harness.binding.SourceRevisionDigest, CapabilityRevision: harness.binding.CapabilityRevision,
		PolicyRevision: harness.binding.SecurityPolicyRevision, FindingSetDigest: harness.binding.SecurityFindingSetDigest,
		TargetRootRevision: harness.binding.RootRevision, TargetFilesystemRevision: harness.binding.FilesystemRevision,
		TargetRevision: harness.binding.PreflightTargetRevision,
		RequiredBytes:  harness.binding.RequiredBytes, RequiredInodes: harness.binding.RequiredInodes,
	}
	observation, err := recoveryEligibilityPreflightProjection(request, sealed)
	if err != nil {
		t.Fatalf("project fixture authority: %v", err)
	}

	if _, err := NewRecoveryPreflightExternalEvidenceAdapter(nil); !errors.Is(err, ErrTargetPreflightUnavailable) {
		t.Fatalf("nil authority error = %v, want ErrTargetPreflightUnavailable", err)
	}
	for _, product := range []reflect.Type{
		reflect.TypeOf(PreflightExternalEvidenceRequest{}),
		reflect.TypeOf(PreflightExternalEvidenceObservation{}),
	} {
		for index := 0; index < product.NumField(); index++ {
			name := product.Field(index).Name
			if strings.Contains(name, "Locator") || strings.Contains(name, "Credential") || strings.Contains(name, "Command") {
				t.Fatalf("external evidence product %s carries private field %q", product.Name(), name)
			}
		}
	}

	authority := &preflightExternalEvidenceAuthorityFake{observation: observation}
	adapter, err := NewRecoveryPreflightExternalEvidenceAdapter(authority)
	if err != nil {
		t.Fatalf("NewRecoveryPreflightExternalEvidenceAdapter() error = %v", err)
	}
	evidence, err := adapter.ObservePreflightEvidence(context.Background(), request)
	if err != nil {
		t.Fatalf("ObservePreflightEvidence() error = %v", err)
	}
	if authority.calls != 1 || len(authority.requests) != 1 || authority.requests[0] != request {
		t.Fatalf("authority calls/requests = %d/%#v, want one exact scalar request", authority.calls, authority.requests)
	}
	if err := evidence.ValidateFor(now, request); err != nil {
		t.Fatalf("production evidence ValidateFor() error = %v", err)
	}
	if evidence.proof == nil || !evidence.proof.production {
		t.Fatal("production adapter did not issue a production-bound private proof")
	}

	bindingSubstitutions := []struct {
		name   string
		mutate func(*PreflightExternalEvidenceObservation)
	}{
		{name: "plan", mutate: func(value *PreflightExternalEvidenceObservation) { value.PlanID = strings.Repeat("8", 32) }},
		{name: "plan binding", mutate: func(value *PreflightExternalEvidenceObservation) { value.PlanBindingDigest = strings.Repeat("8", 64) }},
		{name: "plan revision", mutate: func(value *PreflightExternalEvidenceObservation) { value.PlanTransitionRevision++ }},
		{name: "source revision", mutate: func(value *PreflightExternalEvidenceObservation) {
			value.SourceRevisionDigest = strings.Repeat("8", 64)
		}},
		{name: "capability revision", mutate: func(value *PreflightExternalEvidenceObservation) {
			value.CapabilityRevision = "capability-revision-substituted"
		}},
		{name: "policy revision", mutate: func(value *PreflightExternalEvidenceObservation) {
			value.PolicyRevision = "policy-revision-substituted"
		}},
		{name: "finding set", mutate: func(value *PreflightExternalEvidenceObservation) { value.FindingSetDigest = strings.Repeat("9", 64) }},
		{name: "target root", mutate: func(value *PreflightExternalEvidenceObservation) {
			value.TargetRootRevision = "root-revision-substituted"
		}},
		{name: "target filesystem", mutate: func(value *PreflightExternalEvidenceObservation) {
			value.TargetFilesystemRevision = "filesystem-revision-substituted"
		}},
		{name: "target", mutate: func(value *PreflightExternalEvidenceObservation) {
			value.TargetRevision = "target-revision-substituted"
		}},
		{name: "required bytes", mutate: func(value *PreflightExternalEvidenceObservation) { value.RequiredBytes++ }},
		{name: "required inodes", mutate: func(value *PreflightExternalEvidenceObservation) { value.RequiredInodes++ }},
		{name: "observation time", mutate: func(value *PreflightExternalEvidenceObservation) {
			value.ObservedAt = value.ObservedAt.Add(time.Second)
		}},
		{name: "observation expiry", mutate: func(value *PreflightExternalEvidenceObservation) {
			value.ObservationExpiresAt = value.ObservationExpiresAt.Add(time.Second)
		}},
		{name: "unsealed observation", mutate: func(value *PreflightExternalEvidenceObservation) { value.authority = RecoveryAuthorityObservation{} }},
		{name: "outer authority time rewrite", mutate: func(value *PreflightExternalEvidenceObservation) {
			value.ObservationExpiresAt = value.ObservationExpiresAt.Add(time.Second)
			value.authority.expiresAt = value.ObservationExpiresAt
		}},
		{name: "sealed target time rewrite", mutate: func(value *PreflightExternalEvidenceObservation) {
			value.ObservationExpiresAt = value.ObservationExpiresAt.Add(time.Second)
			value.authority.expiresAt = value.ObservationExpiresAt
			value.authority.binding.target.ExpiresAt = value.ObservationExpiresAt
		}},
		{name: "scalar source access", mutate: func(value *PreflightExternalEvidenceObservation) { value.SourceAccessible = false }},
		{name: "scalar reservation", mutate: func(value *PreflightExternalEvidenceObservation) { value.ReservedBytes++ }},
	}
	for _, testCase := range bindingSubstitutions {
		t.Run(testCase.name, func(t *testing.T) {
			candidate := observation
			testCase.mutate(&candidate)
			candidateAuthority := &preflightExternalEvidenceAuthorityFake{observation: candidate}
			candidateAdapter, candidateErr := NewRecoveryPreflightExternalEvidenceAdapter(candidateAuthority)
			if candidateErr != nil {
				t.Fatalf("constructor error = %v", candidateErr)
			}
			if _, candidateErr = candidateAdapter.ObservePreflightEvidence(context.Background(), request); !errors.Is(candidateErr, ErrRecoveryPreflightConflict) {
				t.Fatalf("substituted observation error = %v, want ErrRecoveryPreflightConflict", candidateErr)
			}
		})
	}

	tamperCases := []struct {
		name   string
		mutate func(*PreflightExternalEvidence)
	}{
		{name: "source access", mutate: func(value *PreflightExternalEvidence) { value.SourceAccessible = !value.SourceAccessible }},
		{name: "finding disposition", mutate: func(value *PreflightExternalEvidence) { value.FindingDisposition = SecurityFindingDispositionBlocked }},
		{name: "xirang overlap", mutate: func(value *PreflightExternalEvidence) { value.OverlapsXirangRoot = !value.OverlapsXirangRoot }},
		{name: "source overlap", mutate: func(value *PreflightExternalEvidence) { value.OverlapsSourceRoot = !value.OverlapsSourceRoot }},
		{name: "reserved bytes", mutate: func(value *PreflightExternalEvidence) { value.ReservedBytes++ }},
		{name: "reserved inodes", mutate: func(value *PreflightExternalEvidence) { value.ReservedInodes++ }},
	}
	for _, testCase := range tamperCases {
		t.Run("tamper "+testCase.name, func(t *testing.T) {
			candidate := evidence
			testCase.mutate(&candidate)
			if err := candidate.ValidateFor(now, request); !errors.Is(err, ErrInvalidTargetPreflight) {
				t.Fatalf("tampered production evidence error = %v, want ErrInvalidTargetPreflight", err)
			}
		})
	}
	for _, mutate := range []func(*PreflightExternalEvidence){
		func(value *PreflightExternalEvidence) {
			value.ObservationExpiresAt = value.ObservationExpiresAt.Add(time.Second)
		},
		func(value *PreflightExternalEvidence) { value.ObservedAt = value.ObservedAt.Add(-time.Second) },
	} {
		candidate := clonePreflightExternalEvidence(evidence)
		mutate(&candidate)
		candidate.proof.bindingDigest = preflightExternalEvidenceProofDigest(candidate)
		if err := candidate.ValidateFor(now, request); !errors.Is(err, ErrInvalidTargetPreflight) {
			t.Fatalf("retimestamped and rehashed evidence error = %v", err)
		}
	}
	oldProof := clonePreflightExternalEvidence(evidence)
	oldProof.proof.bindingDigest = framedDigest(
		"xirang/recovery/preflight-external-evidence-proof/v1",
		oldProof.proof.requestDigest, strconv.FormatBool(oldProof.proof.production),
		oldProof.ObservedAt.UTC().Format(time.RFC3339Nano), oldProof.ObservationExpiresAt.UTC().Format(time.RFC3339Nano),
		oldProof.SourceRevisionDigest, oldProof.CapabilityRevision, oldProof.PolicyRevision,
		oldProof.FindingSetDigest, string(oldProof.FindingDisposition), strconv.FormatBool(oldProof.SourceAccessible),
		strconv.FormatBool(oldProof.OverlapsXirangRoot), strconv.FormatBool(oldProof.OverlapsSourceRoot),
		strconv.FormatInt(oldProof.ReservedBytes, 10), strconv.FormatInt(oldProof.ReservedInodes, 10),
	)
	if err := oldProof.ValidateFor(now, request); !errors.Is(err, ErrInvalidTargetPreflight) {
		t.Fatalf("v1 preflight proof error=%v, want invalid", err)
	}
	oldSeal := clonePreflightExternalEvidence(evidence)
	oldAuthorityProof := *oldSeal.proof.authority.proof
	oldAuthorityProof.bindingDigest = strings.Repeat("f", 64)
	oldSeal.proof.authority.proof = &oldAuthorityProof
	oldSeal.proof.bindingDigest = preflightExternalEvidenceProofDigest(oldSeal)
	if err := oldSeal.ValidateFor(now, request); !errors.Is(err, ErrInvalidTargetPreflight) {
		t.Fatalf("rebound obsolete authority proof error=%v, want invalid", err)
	}

	testIssued := issuePreflightExternalEvidenceForTest(request, evidence)
	if testIssued.proof == nil || testIssued.proof.production {
		t.Fatal("test evidence unexpectedly carries production authority")
	}
	privateFailure := "recognizable-private-provider-repository-failure"
	failingAdapter, err := NewRecoveryPreflightExternalEvidenceAdapter(
		&preflightExternalEvidenceAuthorityFake{observation: observation, err: errors.New(privateFailure)},
	)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = failingAdapter.ObservePreflightEvidence(context.Background(), request); !errors.Is(err, ErrTargetPreflightUnavailable) || strings.Contains(err.Error(), privateFailure) {
		t.Fatalf("private authority error = %v, want sanitized unavailable", err)
	}
	conflictAdapter, err := NewRecoveryPreflightExternalEvidenceAdapter(
		&preflightExternalEvidenceAuthorityFake{err: ErrRecoveryPreflightConflict},
	)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conflictAdapter.ObservePreflightEvidence(context.Background(), request); !errors.Is(err, ErrRecoveryPreflightConflict) {
		t.Fatalf("authority conflict was not preserved: %v", err)
	}
}

func TestTargetPreflightEvaluatorRequiresIndependentExternalEvidence(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	input, targetFacts, externalFacts := validTargetPreflightInput(t, now)
	target := &readOnlyPreflightTargetFake{facts: targetFacts}

	if _, err := NewTargetPreflightEvaluator(target, nil, func() time.Time { return now }); !errors.Is(err, ErrInvalidTargetPreflight) {
		t.Fatalf("nil external-evidence port error = %v, want ErrInvalidTargetPreflight", err)
	}
	if _, err := NewTargetPreflightEvaluator(target, &preflightExternalEvidenceFake{}, nil); !errors.Is(err, ErrInvalidTargetPreflight) {
		t.Fatalf("nil evaluator clock error = %v, want ErrInvalidTargetPreflight", err)
	}
	targetType := reflect.TypeOf(TargetRootProbeFacts{})
	for _, forbidden := range []string{
		"SourceRevisionDigest", "CapabilityRevision", "PolicyRevision", "FindingSetDigest",
		"FindingDisposition", "SourceAccessible", "OverlapsXirangRoot", "OverlapsSourceRoot",
		"ReservedBytes", "ReservedInodes",
	} {
		if _, found := targetType.FieldByName(forbidden); found {
			t.Fatalf("target-owned facts can forge external field %q", forbidden)
		}
	}

	unproved := &preflightExternalEvidenceFake{evidence: externalFacts}
	evaluator, err := NewTargetPreflightEvaluator(target, unproved, func() time.Time { return now })
	if err != nil {
		t.Fatalf("construct evaluator with unproved fake: %v", err)
	}
	if _, err := evaluator.Evaluate(context.Background(), now, input); !errors.Is(err, ErrInvalidTargetPreflight) {
		t.Fatalf("unproved external evidence error = %v, want ErrInvalidTargetPreflight", err)
	}

	external := &preflightExternalEvidenceFake{evidence: externalFacts, issue: true}
	evaluator, err = NewTargetPreflightEvaluator(target, external, func() time.Time { return now })
	if err != nil {
		t.Fatalf("construct evaluator with independent evidence: %v", err)
	}
	result, err := evaluator.Evaluate(context.Background(), now, input)
	if err != nil {
		t.Fatalf("evaluate independently proved evidence: %v", err)
	}
	if !result.Eligible || external.observeCalls != 1 || len(external.requests) != 1 {
		t.Fatalf("independent evidence result=%#v calls=%d requests=%d", result, external.observeCalls, len(external.requests))
	}

	request := external.requests[0]
	proved := issuePreflightExternalEvidenceForTest(request, externalFacts)
	mutations := []struct {
		name   string
		mutate func(*PreflightExternalEvidence)
	}{
		{name: "request proof", mutate: func(value *PreflightExternalEvidence) {
			value.proof.requestDigest = strings.Repeat("9", sha256DigestLength)
		}},
		{name: "result proof", mutate: func(value *PreflightExternalEvidence) {
			value.proof.bindingDigest = strings.Repeat("9", sha256DigestLength)
		}},
		{name: "source revision", mutate: func(value *PreflightExternalEvidence) {
			value.SourceRevisionDigest = strings.Repeat("9", sha256DigestLength)
		}},
		{name: "policy revision", mutate: func(value *PreflightExternalEvidence) {
			value.PolicyRevision = "policy-revision-substituted"
		}},
		{name: "reserve", mutate: func(value *PreflightExternalEvidence) { value.ReservedBytes++ }},
	}
	for _, testCase := range mutations {
		t.Run(testCase.name, func(t *testing.T) {
			mutated := proved
			proof := *proved.proof
			mutated.proof = &proof
			testCase.mutate(&mutated)
			if err := mutated.ValidateFor(now, request); !errors.Is(err, ErrInvalidTargetPreflight) {
				t.Fatalf("substituted evidence error = %v, want ErrInvalidTargetPreflight", err)
			}
		})
	}
}

func TestPreflightServicePersistsCanonicalEncryptedSnapshotAndCandidate(t *testing.T) {
	fixture := newPreflightPersistenceFixture(t)
	audit := &recoveryAPIAuditSpy{err: errors.New("FAKE_PREFLIGHT_AUDIT_FAILURE_FOR_TEST_ONLY")}
	fixture.service.audit = audit

	result, err := fixture.service.EvaluateAndPersist(context.Background(), fixture.request)
	if err != nil {
		t.Fatalf("EvaluateAndPersist() error = %v", err)
	}
	if !result.Persisted || result.PlanID != fixture.planID || result.PlanTransitionRevision != 2 {
		t.Fatalf("persistence result = %#v", result)
	}
	if fixture.target.probeCalls != 1 {
		t.Fatalf("read-only target probe calls = %d, want 1", fixture.target.probeCalls)
	}

	var plan model.BackupAssetRecoveryPlan
	if err := fixture.db.Where("id = ?", fixture.planID).Take(&plan).Error; err != nil {
		t.Fatal(err)
	}
	if PlanState(plan.State) != PlanStatePreflightReady || plan.TransitionRevision != 2 {
		t.Fatalf("persisted plan state/revision = %s/%d", plan.State, plan.TransitionRevision)
	}

	var preflight model.BackupAssetRecoveryPreflight
	if err := fixture.db.Where("plan_id = ?", fixture.planID).Take(&preflight).Error; err != nil {
		t.Fatal(err)
	}
	if preflight.EncryptedOperationRows != fixture.encodedOperations ||
		preflight.OperationSetDigest != fixture.operations.OperationSetDigest ||
		preflight.DeleteSetDigest != fixture.operations.DeleteSetDigest ||
		preflight.EstimatedItems != fixture.operations.Impact.EstimatedItems ||
		preflight.EstimatedBytes != fixture.operations.Impact.EstimatedBytes {
		t.Fatalf("persisted operation product = %#v", preflight)
	}
	if fixture.security.OverrideCandidate == nil ||
		preflight.SecurityOverrideCandidateDigest != fixture.security.OverrideCandidate.BindingDigest ||
		preflight.SecurityOverrideCategories != string(SecurityFindingMalware) {
		t.Fatalf("persisted override candidate = %#v", preflight)
	}

	var rawCiphertext string
	if err := fixture.db.Raw(
		"SELECT encrypted_operation_rows FROM backup_asset_recovery_preflights WHERE id = ?",
		preflight.ID,
	).Scan(&rawCiphertext).Error; err != nil {
		t.Fatal(err)
	}
	if rawCiphertext == fixture.encodedOperations || !secure.IsEncrypted(rawCiphertext) ||
		strings.Contains(rawCiphertext, fixture.operations.Rows[0].TargetPathDigest) {
		t.Fatalf("operation snapshot was not encrypted at rest: %q", rawCiphertext)
	}
	if len(audit.events) != 1 || audit.events[0].Action != backupasset.AuditActionRecoveryPreflight ||
		audit.events[0].Actor.UserID != fixture.request.RequesterID ||
		audit.events[0].ItemCount != fixture.operations.Impact.EstimatedItems ||
		audit.events[0].ByteCount != fixture.operations.Impact.EstimatedBytes ||
		audit.events[0].Fields[backupasset.AuditFieldStage] != "persist" {
		t.Fatalf("preflight audit=%+v", audit.events)
	}
}

func TestPreflightFailureStagesPreserveIdentityAndRedactCauses(t *testing.T) {
	for _, tc := range []struct {
		name, stage, reason string
		inject              func(*preflightPersistenceFixture, error)
	}{
		{"target probe", "target_probe", "unavailable", func(f *preflightPersistenceFixture, err error) { f.target.err = err }},
		{"source open", "external_source", "source_open", func(f *preflightPersistenceFixture, err error) { f.harness.source.observeErr = err }},
		{"source revalidation", "external_source", "source_revalidation", func(f *preflightPersistenceFixture, err error) { f.harness.source.pinnedRevalidateErr = err }},
		{"external security", "external_security", "unavailable", func(f *preflightPersistenceFixture, _ error) { f.harness.security.current.Complete = false }},
		{"external target", "external_target", "unavailable", func(f *preflightPersistenceFixture, _ error) { f.harness.target.current.Complete = false }},
		{"commit", "commit", "database", func(f *preflightPersistenceFixture, err error) {
			if registerErr := f.db.Callback().Create().Before("gorm:create").Register("test_preflight_failure", func(tx *gorm.DB) {
				if tx.Statement.Table == (model.BackupAssetRecoveryPreflight{}).TableName() {
					_ = tx.AddError(err)
				}
			}); registerErr != nil {
				t.Fatal(registerErr)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture := newPreflightPersistenceFixture(t)
			tc.inject(fixture, errors.New("SECRET_CANARY"))
			_, err := fixture.service.EvaluateAndPersist(context.Background(), fixture.request)
			stage, reason := PreflightFailureDetail(err)
			if !errors.Is(err, ErrTargetPreflightUnavailable) || stage != tc.stage || reason != tc.reason || strings.Contains(err.Error(), "SECRET_CANARY") {
				t.Fatalf("failure=%v stage=%q reason=%q", err, stage, reason)
			}
			assertPreflightPersistenceWriteSet(t, fixture, 0, PlanStateDraft, 1)
		})
	}
}

func TestPreflightFailureDeadlineAndCancellation(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
	}{
		{"deadline", context.DeadlineExceeded},
		{"canceled", context.Canceled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture := newPreflightPersistenceFixture(t)
			fixture.target.err = tc.err
			_, err := fixture.service.EvaluateAndPersist(context.Background(), fixture.request)
			stage, reason := PreflightFailureDetail(err)
			if !errors.Is(err, tc.err) || stage != "target_probe" || reason != tc.name {
				t.Fatalf("failure=%v stage=%q reason=%q", err, stage, reason)
			}
		})
	}
}

func TestPreflightSharedFilesystemConflictKeepsDiagnosticThroughMapping(t *testing.T) {
	fixture := newPreflightPersistenceFixture(t)
	h := fixture.harness
	snapshot := recoverySourceNamespaceSnapshot{
		sourceRef: h.binding.SourceRef, producingTaskID: 23, composedSource: true,
		pointRevision: 3, producingTaskRunID: 99,
		namespaceEnvelope: `{"version":1,"repository_id":"r","recovery_point_id":"p","task_id":23,"task_run_id":99,"tagged_attempt":"attempt","fence_digest":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","evidence":{"operands":[{"kind":"files","path":"/source","filesystem_ids":[11]}]}}`,
		namespaceDigest:   "source-evidence-digest", repositoryBindingRevision: h.source.current.RepositoryBindingRevision,
		provenanceRevision: h.source.current.ProvenanceRevision,
	}
	h.source.namespaceCaptured = snapshot
	h.source.namespaceDurable = &lateRecoverySourceNamespaceDurable{current: snapshot}
	h.target.current.targetFilesystemID = 11
	_, err := fixture.service.EvaluateAndPersist(context.Background(), fixture.request)
	stage, reason := PreflightFailureDetail(err)
	if !errors.Is(err, ErrRecoveryPreflightConflict) || stage != "external_source_overlap" || reason != "shared_filesystem" {
		t.Fatalf("error=%v stage=%q reason=%q", err, stage, reason)
	}
	assertPreflightPersistenceWriteSet(t, fixture, 0, PlanStateDraft, 1)
}

func TestPreflightExternalBindingRevisionConflictDiagnostics(t *testing.T) {
	fixture := newPreflightPersistenceFixture(t)
	fixture.target.onProbe = func() {
		if err := fixture.db.Model(&model.BackupAssetRecoveryPlan{}).Where("id = ?", fixture.planID).
			Update("transition_revision", 2).Error; err != nil {
			t.Fatal(err)
		}
	}
	_, err := fixture.service.EvaluateAndPersist(context.Background(), fixture.request)
	stage, reason := PreflightFailureDetail(err)
	if !errors.Is(err, ErrRecoveryPreflightConflict) || stage != "external_binding" || reason != "plan_state" {
		t.Fatalf("error=%v stage=%q reason=%q", err, stage, reason)
	}
	assertPreflightPersistenceWriteSet(t, fixture, 0, PlanStateDraft, 2)
}

func TestPreflightParentCancellationRemainsCancellation(t *testing.T) {
	fixture := newPreflightPersistenceFixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	fixture.target.onProbeContext = func(ctx context.Context) error {
		cancel()
		return ctx.Err()
	}
	_, err := fixture.service.EvaluateAndPersist(ctx, fixture.request)
	stage, reason := PreflightFailureDetail(err)
	if !errors.Is(err, context.Canceled) || stage != "target_probe" || reason != "canceled" {
		t.Fatalf("error=%v stage=%q reason=%q", err, stage, reason)
	}
	assertPreflightPersistenceWriteSet(t, fixture, 0, PlanStateDraft, 1)
}

func TestPreflightPersistedPlanBudgetAndParentDeadline(t *testing.T) {
	for _, tc := range []struct {
		name           string
		parentDeadline bool
		commit         bool
		want           error
		stage, reason  string
	}{
		{"probe plan expiry", false, false, ErrRecoveryPreflightConflict, "target_probe", "plan_expired"},
		{"probe parent deadline", true, false, context.DeadlineExceeded, "target_probe", "deadline"},
		{"commit plan expiry", false, true, ErrRecoveryPreflightConflict, "commit", "plan_expired"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture := newPreflightPersistenceFixture(t)
			expires := fixture.now.Add(250 * time.Millisecond)
			if tc.parentDeadline {
				expires = fixture.now.Add(time.Second)
			}
			if err := fixture.db.Model(&model.BackupAssetRecoveryPlan{}).Where("id = ?", fixture.planID).
				Update("preflight_expires_at", expires).Error; err != nil {
				t.Fatal(err)
			}
			fixture.request.Input.Permit.ExpiresAt = expires
			if tc.commit {
				// A canceled SQLite transaction can discard its connection; keep a
				// second connection open so the shared in-memory fixture survives.
				sqlDB, err := fixture.db.DB()
				if err != nil {
					t.Fatal(err)
				}
				anchor, err := sqlDB.Conn(context.Background())
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = anchor.Close() })
				if err := fixture.db.Callback().Create().Before("gorm:create").Register("test_plan_budget", func(tx *gorm.DB) {
					if tx.Statement.Table == (model.BackupAssetRecoveryPreflight{}).TableName() {
						<-tx.Statement.Context.Done()
						_ = tx.AddError(tx.Statement.Context.Err())
					}
				}); err != nil {
					t.Fatal(err)
				}
			} else {
				fixture.target.onProbeContext = func(ctx context.Context) error {
					<-ctx.Done()
					return ctx.Err()
				}
			}
			ctx := context.Background()
			if tc.parentDeadline {
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeout(ctx, 15*time.Millisecond)
				defer cancel()
			}
			_, err := fixture.service.EvaluateAndPersist(ctx, fixture.request)
			stage, reason := PreflightFailureDetail(err)
			if !errors.Is(err, tc.want) || stage != tc.stage || reason != tc.reason {
				t.Fatalf("error=%v stage=%q reason=%q", err, stage, reason)
			}
			assertPreflightPersistenceWriteSet(t, fixture, 0, PlanStateDraft, 1)
		})
	}
}

// preflightCommitBudgetPool keeps the statement and transaction contexts
// observable and can delay acknowledgement after the database has committed.
type preflightCommitBudgetPool struct {
	gorm.ConnPool
	loseAck bool
}

func (pool *preflightCommitBudgetPool) BeginTx(ctx context.Context, options *sql.TxOptions) (gorm.ConnPool, error) {
	var conn gorm.ConnPool
	var err error
	if beginner, ok := pool.ConnPool.(gorm.ConnPoolBeginner); ok {
		conn, err = beginner.BeginTx(ctx, options)
	} else {
		conn, err = pool.ConnPool.(gorm.TxBeginner).BeginTx(ctx, options)
	}
	if err != nil {
		return nil, err
	}
	return &preflightCommitBudgetTx{ConnPool: conn, committer: conn.(gorm.TxCommitter), beginCtx: ctx, loseAck: pool.loseAck}, nil
}

type preflightCommitBudgetTx struct {
	gorm.ConnPool
	committer    gorm.TxCommitter
	beginCtx     context.Context
	statementCtx context.Context
	loseAck      bool
}

func (tx *preflightCommitBudgetTx) Commit() error {
	if err := tx.committer.Commit(); err != nil {
		return err
	}
	if tx.statementCtx != nil {
		<-tx.statementCtx.Done()
		if tx.loseAck {
			return errors.New("committed preflight acknowledgement lost")
		}
	}
	return nil
}

func (tx *preflightCommitBudgetTx) Rollback() error { return tx.committer.Rollback() }

func TestPreflightCommitAcknowledgementOutlivesPlanBudget(t *testing.T) {
	for _, loseAck := range []bool{false, true} {
		name := "acknowledged"
		if loseAck {
			name = "acknowledgement lost"
		}
		t.Run(name, func(t *testing.T) {
			fixture := newPreflightPersistenceFixture(t)
			expires := fixture.now.Add(250 * time.Millisecond)
			if err := fixture.db.Model(&model.BackupAssetRecoveryPlan{}).Where("id = ?", fixture.planID).
				Update("preflight_expires_at", expires).Error; err != nil {
				t.Fatal(err)
			}
			fixture.request.Input.Permit.ExpiresAt = expires
			parent, cancel := context.WithCancel(context.Background())
			defer cancel()
			pool, statementPool := fixture.db.ConnPool, fixture.db.Statement.ConnPool
			fixture.db.ConnPool = &preflightCommitBudgetPool{ConnPool: pool, loseAck: loseAck}
			fixture.db.Statement.ConnPool = fixture.db.ConnPool
			t.Cleanup(func() { fixture.db.ConnPool, fixture.db.Statement.ConnPool = pool, statementPool })
			armed := false
			if err := fixture.db.Callback().Create().Before("gorm:create").Register("test_commit_budget_context", func(db *gorm.DB) {
				if db.Statement.Table != (model.BackupAssetRecoveryPreflight{}).TableName() {
					return
				}
				tx, ok := db.Statement.ConnPool.(*preflightCommitBudgetTx)
				if !ok {
					t.Fatal("preflight insert did not use the wrapped transaction")
				}
				if tx.beginCtx.Done() != parent.Done() || db.Statement.Context.Done() == parent.Done() {
					t.Fatal("transaction must use parent context and statement must use plan context")
				}
				tx.statementCtx = db.Statement.Context
				armed = true
			}); err != nil {
				t.Fatal(err)
			}
			result, err := fixture.service.EvaluateAndPersist(parent, fixture.request)
			if !armed {
				t.Fatalf("preflight transaction did not reach insert: %v", err)
			}
			if loseAck {
				stage, reason := PreflightFailureDetail(err)
				if !errors.Is(err, ErrTargetPreflightUnavailable) || errors.Is(err, ErrRecoveryPreflightConflict) || stage != "commit" || reason != "database" {
					t.Fatalf("lost acknowledgement error=%v stage=%q reason=%q", err, stage, reason)
				}
			} else if err != nil || !result.Persisted {
				t.Fatalf("acknowledged commit result=%#v error=%v", result, err)
			}
			assertPreflightPersistenceWriteSet(t, fixture, 1, PlanStatePreflightReady, 2)
		})
	}
}

func TestPreflightServicePersistsDistinctCurrentTargetRevisionAfterExactProductMatch(t *testing.T) {
	fixture := newPreflightPersistenceFixture(t)
	distinctTargetRevision := "sftpt1:current-target-v2"
	fixture.request.Input.Frozen.TargetRevision = distinctTargetRevision
	fixture.target.facts.TargetRevision = distinctTargetRevision

	result, err := fixture.service.EvaluateAndPersist(context.Background(), fixture.request)
	if err != nil {
		t.Fatalf("EvaluateAndPersist(distinct target revision) error=%v", err)
	}
	if !result.Persisted || result.Evaluation.Snapshot.TargetRevision != distinctTargetRevision {
		t.Fatalf("result=%#v, want persisted current target revision", result)
	}
	var persisted model.BackupAssetRecoveryPreflight
	if err := fixture.db.Where("plan_id = ?", fixture.planID).Take(&persisted).Error; err != nil {
		t.Fatal(err)
	}
	if persisted.TargetRevision != distinctTargetRevision {
		t.Fatalf("persisted target revision=%q, want %q", persisted.TargetRevision, distinctTargetRevision)
	}
}

func TestRecoveryPreflightPolicyOwnsExpiryAndRejectsInvalidBounds(t *testing.T) {
	fixture := newPreflightPersistenceFixture(t)
	for _, policy := range []PreflightPolicy{{}, {TTL: recoveryPreflightMaxTTL + time.Second}} {
		service, err := NewPreflightService(PreflightServiceDependencies{
			DB: fixture.db, Now: func() time.Time { return fixture.now },
			Evaluator: fixture.service.evaluator, Policy: policy,
		})
		if service != nil || !errors.Is(err, ErrTargetPreflightUnavailable) {
			t.Fatalf("policy=%+v service=%v error=%v, want unavailable", policy, service, err)
		}
	}
	if service, err := NewPreflightService(PreflightServiceDependencies{
		DB: fixture.db, Evaluator: fixture.service.evaluator, Policy: PreflightPolicy{TTL: time.Hour},
	}); service != nil || !errors.Is(err, ErrTargetPreflightUnavailable) {
		t.Fatalf("nil service clock service=%v error=%v", service, err)
	}

	fixture.request.Input.SnapshotTTL = time.Minute
	result, err := fixture.service.EvaluateAndPersist(context.Background(), fixture.request)
	if err != nil || !result.Persisted {
		t.Fatalf("policy-owned preflight result=%+v error=%v", result, err)
	}
	if !result.Evaluation.Snapshot.ExpiresAt.Equal(fixture.now.Add(time.Hour)) {
		t.Fatalf("snapshot expiry=%s, want policy expiry %s", result.Evaluation.Snapshot.ExpiresAt, fixture.now.Add(time.Hour))
	}
}

func TestRecoveryPreflightPolicyUsesDurablePlanExpiryAcrossAdvancingClock(t *testing.T) {
	fixture := newPreflightPersistenceFixture(t)
	var plan model.BackupAssetRecoveryPlan
	if err := fixture.db.Where("id = ?", fixture.planID).Take(&plan).Error; err != nil {
		t.Fatal(err)
	}

	advancedNow := fixture.now.Add(5 * time.Minute)
	fixture.service.now = func() time.Time { return advancedNow }
	fixture.service.evaluator.now = fixture.service.now
	fixture.request.Input.SnapshotTTL = 24 * time.Hour

	result, err := fixture.service.EvaluateAndPersist(context.Background(), fixture.request)
	if err != nil || !result.Persisted {
		t.Fatalf("advancing-clock preflight result=%+v error=%v", result, err)
	}
	if !result.Evaluation.Snapshot.ExpiresAt.UTC().Equal(plan.PreflightExpiresAt.UTC()) {
		t.Fatalf(
			"snapshot expiry=%s, want durable plan expiry %s",
			result.Evaluation.Snapshot.ExpiresAt,
			plan.PreflightExpiresAt,
		)
	}
}

func TestRecoveryPreflightPersistsPlanDeadlineWithShortObservationFreshness(t *testing.T) {
	fixture := newPreflightPersistenceFixture(t)
	freshUntil := fixture.now.Add(30 * time.Second)
	fixture.harness.target.current.ExpiresAt = freshUntil
	result, err := fixture.service.EvaluateAndPersist(context.Background(), fixture.request)
	if err != nil || !result.Persisted {
		t.Fatalf("persist short freshness result=%+v err=%v", result, err)
	}
	var plan model.BackupAssetRecoveryPlan
	var preflight model.BackupAssetRecoveryPreflight
	if err := fixture.db.Where("id = ?", fixture.planID).Take(&plan).Error; err != nil {
		t.Fatal(err)
	}
	if err := fixture.db.Where("plan_id = ?", fixture.planID).Take(&preflight).Error; err != nil {
		t.Fatal(err)
	}
	if !freshUntil.Before(preflight.ExpiresAt) || !preflight.ExpiresAt.Equal(plan.PreflightExpiresAt) ||
		!result.Evaluation.Snapshot.ExpiresAt.Equal(plan.PreflightExpiresAt) ||
		!result.Evaluation.Snapshot.ObservedAt.Equal(fixture.now) || !preflight.CreatedAt.Equal(fixture.now) {
		t.Fatalf("freshness=%s snapshot=%s row=%s plan=%s created=%s", freshUntil,
			result.Evaluation.Snapshot.ExpiresAt, preflight.ExpiresAt, plan.PreflightExpiresAt, preflight.CreatedAt)
	}
	if fixture.authority.revalidateCalls != 1 {
		t.Fatalf("transaction revalidations=%d, want 1", fixture.authority.revalidateCalls)
	}
}

func TestRecoveryPreflightAdapterRevalidatesOnlyExactSealedEvidence(t *testing.T) {
	fixture := newPreflightPersistenceFixture(t)
	var plan model.BackupAssetRecoveryPlan
	if err := fixture.db.Where("id = ?", fixture.planID).Take(&plan).Error; err != nil {
		t.Fatal(err)
	}
	request := PreflightExternalEvidenceRequest{
		PlanID: plan.ID, PlanBindingDigest: plan.BindingDigest, PlanTransitionRevision: plan.TransitionRevision,
		SourceRevisionDigest: plan.SourceRevisionDigest, CapabilityRevision: plan.CapabilityRevision,
		PolicyRevision: plan.SecurityPolicyRevision, FindingSetDigest: plan.SecurityFindingSetDigest,
		TargetRootRevision: plan.RootRevision, TargetFilesystemRevision: plan.FilesystemRevision,
		TargetRevision: fixture.request.Input.Frozen.TargetRevision,
		RequiredBytes:  plan.EstimatedBytes, RequiredInodes: plan.EstimatedItems,
	}
	port := fixture.service.evaluator.externalEvidence
	evidence, err := port.ObservePreflightEvidence(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	err = fixture.db.Transaction(func(tx *gorm.DB) error {
		replaced := request
		replaced.TargetRevision = "substituted-target-revision"
		if err := port.RevalidatePreflightEvidenceTx(context.Background(), tx, replaced, evidence); !errors.Is(err, ErrRecoveryPreflightConflict) {
			t.Fatalf("substituted request error=%v", err)
		}
		retimed := clonePreflightExternalEvidence(evidence)
		retimed.ObservationExpiresAt = retimed.ObservationExpiresAt.Add(time.Second)
		retimed.proof.bindingDigest = preflightExternalEvidenceProofDigest(retimed)
		if err := port.RevalidatePreflightEvidenceTx(context.Background(), tx, request, retimed); !errors.Is(err, ErrRecoveryPreflightConflict) {
			t.Fatalf("retimed proof error=%v", err)
		}
		if fixture.authority.revalidateCalls != 0 {
			t.Fatalf("invalid evidence reached authority %d times", fixture.authority.revalidateCalls)
		}
		return port.RevalidatePreflightEvidenceTx(context.Background(), tx, request, evidence)
	})
	if err != nil || fixture.authority.revalidateCalls != 1 {
		t.Fatalf("exact sealed authority revalidation err=%v calls=%d", err, fixture.authority.revalidateCalls)
	}
}

func TestRecoveryPreflightRejectsShorterTargetLifetime(t *testing.T) {
	fixture := newPreflightPersistenceFixture(t)
	fixture.target.facts.ExpiresAt = fixture.now.Add(time.Minute)
	_, err := fixture.service.EvaluateAndPersist(context.Background(), fixture.request)
	if !errors.Is(err, ErrRecoveryPreflightConflict) {
		t.Fatalf("short target lifetime error=%v, want conflict", err)
	}
	assertPreflightPersistenceWriteSet(t, fixture, 0, PlanStateDraft, 1)
}

func TestRecoveryPreflightRejectsAuthorityDriftInsideCommitTransaction(t *testing.T) {
	for _, testCase := range []struct {
		name   string
		mutate func(*recoveryEligibilityHarness)
	}{
		{name: "source", mutate: func(h *recoveryEligibilityHarness) { h.source.current.SourceAccessIdentity = "changed" }},
		{name: "source namespace", mutate: func(h *recoveryEligibilityHarness) {
			h.source.namespaceDurable.(*lateRecoverySourceNamespaceDurable).current.taskRevision = "changed"
		}},
		{name: "credential", mutate: func(h *recoveryEligibilityHarness) { h.root.current.CredentialRevision = "changed" }},
		{name: "root", mutate: func(h *recoveryEligibilityHarness) { h.root.current.AuthorityRevision = "changed" }},
		{name: "security", mutate: func(h *recoveryEligibilityHarness) { h.security.current.PolicyRevision = "changed" }},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			fixture := newPreflightPersistenceFixture(t)
			fixture.authority.onRevalidate = func() { testCase.mutate(fixture.harness) }
			_, err := fixture.service.EvaluateAndPersist(context.Background(), fixture.request)
			if !errors.Is(err, ErrRecoveryPreflightConflict) || fixture.authority.revalidateCalls != 1 {
				t.Fatalf("drift error=%v revalidations=%d", err, fixture.authority.revalidateCalls)
			}
			assertPreflightPersistenceWriteSet(t, fixture, 0, PlanStateDraft, 1)
		})
	}
}

func TestRecoveryPreflightRejectsBindingReplacementAfterSealedObservation(t *testing.T) {
	fixture := newPreflightPersistenceFixture(t)
	fixture.authority.afterObserve = func() {
		if err := fixture.db.Model(&model.BackupAssetRecoveryPlan{}).Where("id = ?", fixture.planID).
			UpdateColumn("security_override_binding_digest", strings.Repeat("9", 64)).Error; err != nil {
			t.Fatalf("replace persisted authority binding: %v", err)
		}
	}
	_, err := fixture.service.EvaluateAndPersist(context.Background(), fixture.request)
	if !errors.Is(err, ErrRecoveryPreflightConflict) || fixture.authority.revalidateCalls != 1 {
		t.Fatalf("binding replacement error=%v revalidations=%d", err, fixture.authority.revalidateCalls)
	}
	assertPreflightPersistenceWriteSet(t, fixture, 0, PlanStateDraft, 1)
	var plan model.BackupAssetRecoveryPlan
	if err := fixture.db.Where("id = ?", fixture.planID).Take(&plan).Error; err != nil {
		t.Fatal(err)
	}
	if plan.SecurityOverrideBindingDigest != strings.Repeat("9", 64) {
		t.Fatalf("externally changed binding was unexpectedly reverted")
	}
}

func TestRecoveryPreflightRejectsClockChangesAfterAuthorityAndWrites(t *testing.T) {
	for _, testCase := range []struct {
		name   string
		stage  string
		offset time.Duration
	}{
		{name: "freshness equals during authority", stage: "inside", offset: 30 * time.Second},
		{name: "deadline equals during authority", stage: "inside", offset: time.Hour},
		{name: "freshness equals after authority", stage: "authority", offset: 30 * time.Second},
		{name: "deadline equals after authority", stage: "authority", offset: time.Hour},
		{name: "clock rolls back after authority", stage: "authority", offset: -time.Nanosecond},
		{name: "freshness equals after writes", stage: "write", offset: 30 * time.Second},
		{name: "deadline equals after writes", stage: "write", offset: time.Hour},
		{name: "clock rolls back after writes", stage: "write", offset: -time.Nanosecond},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			fixture := newPreflightPersistenceFixture(t)
			current := fixture.now
			clock := func() time.Time { return current }
			fixture.service.now = clock
			fixture.service.evaluator.now = clock
			fixture.harness.authority.now = clock
			fixture.harness.target.current.ExpiresAt = fixture.now.Add(30 * time.Second)
			if testCase.offset == time.Hour {
				fixture.harness.target.current.ExpiresAt = fixture.now.Add(2 * time.Hour)
			}
			injected := false
			advance := func() { injected = true; current = fixture.now.Add(testCase.offset) }
			switch testCase.stage {
			case "inside":
				fixture.authority.onRevalidate = advance
			case "authority":
				fixture.authority.afterRevalidate = advance
			default:
				callbackName := "preflight:final-clock:" + t.Name()
				if err := fixture.db.Callback().Update().After("gorm:update").Register(callbackName, func(tx *gorm.DB) {
					if tx.Statement.Table == (model.BackupAssetRecoveryPlan{}).TableName() && !injected {
						advance()
					}
				}); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = fixture.db.Callback().Update().Remove(callbackName) })
			}
			_, err := fixture.service.EvaluateAndPersist(context.Background(), fixture.request)
			if !injected || !errors.Is(err, ErrRecoveryPreflightConflict) {
				t.Fatalf("boundary injected=%t err=%v", injected, err)
			}
			assertPreflightPersistenceWriteSet(t, fixture, 0, PlanStateDraft, 1)
		})
	}
}

func TestRecoveryPreflightRejectsExpiryReachedDuringExternalObservation(t *testing.T) {
	fixture := newPreflightPersistenceFixture(t)
	var plan model.BackupAssetRecoveryPlan
	if err := fixture.db.Where("id = ?", fixture.planID).Take(&plan).Error; err != nil {
		t.Fatal(err)
	}

	current := fixture.now
	fixture.service.now = func() time.Time { return current }
	fixture.service.evaluator.now = fixture.service.now
	fixture.authority.onObserve = func() {
		current = plan.PreflightExpiresAt.UTC().Add(time.Second)
	}

	_, err := fixture.service.EvaluateAndPersist(context.Background(), fixture.request)
	if !errors.Is(err, ErrRecoveryPreflightConflict) {
		t.Fatalf("observation-crossed expiry error=%v, want ErrRecoveryPreflightConflict", err)
	}
	assertPreflightPersistenceWriteSet(t, fixture, 0, PlanStateDraft, 1)
}

func TestRecoveryPreflightRejectsExpiryReachedWhileAcquiringCommitLock(t *testing.T) {
	fixture := newPreflightPersistenceFixture(t)
	var plan model.BackupAssetRecoveryPlan
	if err := fixture.db.Where("id = ?", fixture.planID).Take(&plan).Error; err != nil {
		t.Fatal(err)
	}

	current := fixture.now
	fixture.service.now = func() time.Time { return current }
	fixture.service.evaluator.now = fixture.service.now
	callbackName := "task8:preflight-commit-lock-clock:" + t.Name()
	advanced := false
	if err := fixture.db.Callback().Query().Before("gorm:query").Register(callbackName, func(tx *gorm.DB) {
		if _, locking := tx.Statement.Clauses["FOR"]; locking && !advanced && fixture.harness.source.revalidateCalls > 0 {
			advanced = true
			current = plan.PreflightExpiresAt.UTC().Add(time.Second)
		}
	}); err != nil {
		t.Fatalf("register commit-lock clock callback: %v", err)
	}
	t.Cleanup(func() { _ = fixture.db.Callback().Query().Remove(callbackName) })

	_, err := fixture.service.EvaluateAndPersist(context.Background(), fixture.request)
	if !advanced {
		t.Fatal("commit-lock query did not advance the injected clock")
	}
	if !errors.Is(err, ErrRecoveryPreflightConflict) {
		t.Fatalf("commit-lock-crossed expiry error=%v, want ErrRecoveryPreflightConflict", err)
	}
	assertPreflightPersistenceWriteSet(t, fixture, 0, PlanStateDraft, 1)
}

func TestPreflightServiceComposesIndependentEvidenceBeforeLock(t *testing.T) {
	t.Run("production evidence precedes lock and remains bound", func(t *testing.T) {
		fixture := newPreflightPersistenceFixture(t)
		events := make([]string, 0, 3)
		fixture.target.onProbe = func() { events = append(events, "target") }
		fixture.authority.onObserve = func() { events = append(events, "external") }
		fixture.authority.onRevalidate = func() { events = append(events, "revalidate") }

		callbackName := "task7:r32-preflight-lock-order:" + t.Name()
		lockObserved := false
		if err := fixture.db.Callback().Query().Before("gorm:query").Register(callbackName, func(tx *gorm.DB) {
			if _, locking := tx.Statement.Clauses["FOR"]; locking && !lockObserved && fixture.harness.source.revalidateCalls > 0 {
				lockObserved = true
				events = append(events, "lock")
			}
		}); err != nil {
			t.Fatalf("register lock-order callback: %v", err)
		}
		t.Cleanup(func() { _ = fixture.db.Callback().Query().Remove(callbackName) })

		result, err := fixture.service.EvaluateAndPersist(context.Background(), fixture.request)
		if err != nil {
			t.Fatalf("EvaluateAndPersist() error = %v", err)
		}
		if !result.Persisted || !reflect.DeepEqual(events, []string{"target", "external", "lock", "revalidate"}) {
			t.Fatalf("result/events = %#v/%v, want persisted observation followed by authority revalidation", result, events)
		}
		if fixture.authority.calls != 1 || len(fixture.authority.requests) != 1 {
			t.Fatalf("authority calls/requests = %d/%d, want one", fixture.authority.calls, len(fixture.authority.requests))
		}
		var plan model.BackupAssetRecoveryPlan
		if err := fixture.db.Where("id = ?", fixture.planID).Take(&plan).Error; err != nil {
			t.Fatal(err)
		}
		observed := fixture.authority.requests[0]
		if observed.PlanID != plan.ID || observed.PlanBindingDigest != plan.BindingDigest ||
			observed.PlanTransitionRevision+1 != plan.TransitionRevision ||
			observed.SourceRevisionDigest != plan.SourceRevisionDigest ||
			observed.CapabilityRevision != plan.CapabilityRevision ||
			observed.PolicyRevision != plan.SecurityPolicyRevision ||
			observed.FindingSetDigest != plan.SecurityFindingSetDigest {
			t.Fatalf("production evidence request was not bound to committed plan: request=%#v plan=%#v", observed, plan)
		}
	})

	t.Run("test issuer cannot persist", func(t *testing.T) {
		fixture := newPreflightPersistenceFixture(t)
		testIssuer := &preflightExternalEvidenceFake{issue: true, evidence: fixture.externalEvidence}
		evaluator, err := NewTargetPreflightEvaluator(fixture.target, testIssuer, fixture.service.now)
		if err != nil {
			t.Fatal(err)
		}
		fixture.service.evaluator = evaluator

		_, err = fixture.service.EvaluateAndPersist(context.Background(), fixture.request)
		if !errors.Is(err, ErrInvalidTargetPreflight) {
			t.Fatalf("EvaluateAndPersist(test proof) error = %v, want ErrInvalidTargetPreflight", err)
		}
		assertPreflightPersistenceWriteSet(t, fixture, 0, PlanStateDraft, 1)
	})
}

func TestPreflightServiceRejectsDriftTamperAndRollsBackWrites(t *testing.T) {
	t.Run("operation tamper", func(t *testing.T) {
		fixture := newPreflightPersistenceFixture(t)
		fixture.request.Input.Operations.Rows[0].EstimatedBytes++

		_, err := fixture.service.EvaluateAndPersist(context.Background(), fixture.request)
		if !errors.Is(err, ErrInvalidTargetPreflight) {
			t.Fatalf("EvaluateAndPersist(tampered operations) error = %v", err)
		}
		if fixture.target.probeCalls != 0 {
			t.Fatalf("target probes after local tamper = %d, want 0", fixture.target.probeCalls)
		}
		assertPreflightPersistenceWriteSet(t, fixture, 0, PlanStateDraft, 1)
	})

	t.Run("plan drift after observation", func(t *testing.T) {
		fixture := newPreflightPersistenceFixture(t)
		fixture.target.onProbe = func() {
			if err := fixture.db.Model(&model.BackupAssetRecoveryPlan{}).
				Where("id = ? AND state = ? AND transition_revision = ?", fixture.planID, PlanStateDraft, 1).
				Updates(map[string]any{"transition_revision": uint64(2), "updated_at": fixture.now.Add(time.Second)}).Error; err != nil {
				t.Fatalf("inject plan drift: %v", err)
			}
		}

		_, err := fixture.service.EvaluateAndPersist(context.Background(), fixture.request)
		if !errors.Is(err, ErrRecoveryPreflightConflict) {
			t.Fatalf("EvaluateAndPersist(plan drift) error = %v", err)
		}
		assertPreflightPersistenceWriteSet(t, fixture, 0, PlanStateDraft, 2)
	})

	t.Run("plan CAS failure rolls back snapshot", func(t *testing.T) {
		fixture := newPreflightPersistenceFixture(t)
		if err := fixture.db.Exec(`CREATE TRIGGER recovery_preflight_test_reject_plan_cas
			BEFORE UPDATE OF state ON backup_asset_recovery_plans
			WHEN NEW.state = 'preflight_ready'
			BEGIN
				SELECT RAISE(ABORT, 'injected recovery preflight CAS failure');
			END`).Error; err != nil {
			t.Fatal(err)
		}

		_, err := fixture.service.EvaluateAndPersist(context.Background(), fixture.request)
		if !errors.Is(err, ErrTargetPreflightUnavailable) {
			t.Fatalf("EvaluateAndPersist(CAS failure) error = %v", err)
		}
		assertPreflightPersistenceWriteSet(t, fixture, 0, PlanStateDraft, 1)
	})
}

type preflightPersistenceFixture struct {
	db                *gorm.DB
	service           *PreflightService
	target            *readOnlyPreflightTargetFake
	authority         *preflightExternalEvidenceAuthorityFake
	harness           *recoveryEligibilityHarness
	request           PreflightPersistenceRequest
	planID            string
	now               time.Time
	operations        RecoveryOperationProducts
	encodedOperations string
	security          PreflightSecurityDecision
	externalEvidence  PreflightExternalEvidence
}

func newPreflightPersistenceFixture(t *testing.T) *preflightPersistenceFixture {
	t.Helper()
	base := newPlanServiceTestFixture(t, false)
	preparePreflightRsyncSourceFixture(t, &base)
	ensureRecoveryPlanRollbackTables(t, base.db)

	operations, encodedOperations := mustAuthorizationReceiptOperationSnapshot(
		t,
		base.request.Selection.AssetRefs,
		nil,
		false,
		base.request.Plan.Binding.Target.RootID,
		base.request.Plan.Binding.Target.RootLocatorDigest,
	)
	security, err := NewPreflightSecurityDecision(PreflightSecurityDecisionInput{
		FindingSetDigest:      strings.Repeat("3", 64),
		PolicyRevision:        "security-policy-revision-1",
		Findings:              []SecurityFinding{{Category: SecurityFindingMalware}},
		OverridableCategories: []SecurityFindingCategory{SecurityFindingMalware},
	})
	if err != nil {
		t.Fatal(err)
	}
	base.request.Plan.Binding.OperationSetDigest = operations.OperationSetDigest
	base.request.Plan.Binding.DeleteSetDigest = operations.DeleteSetDigest
	base.request.Plan.Binding.SecurityDecision = security.Decision
	base.request.EstimatedItems = operations.Impact.EstimatedItems
	base.request.EstimatedBytes = operations.Impact.EstimatedBytes
	created, err := base.service.CreatePlan(context.Background(), base.request)
	if err != nil {
		t.Fatalf("CreatePlan() error = %v", err)
	}

	var plan model.BackupAssetRecoveryPlan
	if err := base.db.Where("id = ?", created.PlanID).Take(&plan).Error; err != nil {
		t.Fatal(err)
	}
	input := TargetPreflightInput{
		SnapshotID:       strings.Repeat("8", 32),
		SnapshotRevision: plan.PreflightRevision,
		SnapshotTTL:      plan.PreflightExpiresAt.Sub(base.now),
		Node: NodeEligibilityFacts{
			NodeID: plan.TargetNodeID, Registered: true, Online: true, Authorized: true,
			CredentialPurpose: TargetPurposePreflight, NodeRevision: plan.TargetBaseRevision,
		},
		Permit: TargetObservationPermit{
			SchemaVersion: 1, NodeID: plan.TargetNodeID, Purpose: TargetPurposePreflight,
			RootID: plan.TargetRootID, RootLocatorDigest: plan.RootLocatorDigest,
			TargetPathDigest: plan.PathDigest, RootRevision: plan.RootRevision,
			ExpiresAt: plan.PreflightExpiresAt,
		},
		ProbeRequest: TargetProbeRequest{
			Object: TargetObjectRef{
				RootID: plan.TargetRootID, RootLocatorDigest: plan.RootLocatorDigest,
				TargetPathDigest: plan.PathDigest, PrivateRelativeLocator: plan.EncryptedTargetRelativePath,
			},
			SourceRevisionDigest: plan.SourceRevisionDigest,
			CapabilityRevision:   plan.CapabilityRevision,
			PolicyRevision:       plan.SecurityPolicyRevision,
			RequiredBytes:        plan.EstimatedBytes,
			RequiredInodes:       plan.EstimatedItems,
		},
		Frozen: FrozenPreflightRevisions{
			NodeRevision: plan.TargetBaseRevision, SourceRevisionDigest: plan.SourceRevisionDigest,
			TargetRevision: plan.TargetBaseRevision, CapabilityRevision: plan.CapabilityRevision,
			PolicyRevision: plan.SecurityPolicyRevision, FindingSetDigest: plan.SecurityFindingSetDigest,
		},
		TargetMode: TargetMode(plan.TargetMode), ConflictPolicy: ConflictPolicy(plan.ConflictPolicy),
		Operations: operations, Security: security,
	}
	target := &readOnlyPreflightTargetFake{facts: TargetRootProbeFacts{
		ObservedAt: base.now, ExpiresAt: plan.PreflightExpiresAt.Add(time.Minute),
		RootRevision: plan.RootRevision, FilesystemRevision: plan.FilesystemRevision,
		TargetRevision: plan.TargetBaseRevision, CredentialRevision: plan.CredentialScopeRevision,
		RequiredToolsAvailable: true, RootReal: true, RootCanonical: true,
		DeviceValid: true, MountValid: true, OwnerValid: true, ModeValid: true,
		FreeBytes: plan.EstimatedBytes + 1_000, FreeInodes: plan.EstimatedItems + 100,
	}}
	externalEvidence := PreflightExternalEvidence{
		ObservedAt: base.now, ObservationExpiresAt: plan.PreflightExpiresAt.Add(time.Minute),
		SourceRevisionDigest: plan.SourceRevisionDigest, CapabilityRevision: plan.CapabilityRevision,
		PolicyRevision: plan.SecurityPolicyRevision, FindingSetDigest: plan.SecurityFindingSetDigest,
		FindingDisposition: SecurityFindingDispositionBlocked, SourceAccessible: true,
	}
	authority, harness := newPreflightSealedAuthorityForTest(t, base.db, plan, func() time.Time { return base.now }, plan.TargetBaseRevision)
	external, err := NewRecoveryPreflightExternalEvidenceAdapter(authority)
	if err != nil {
		t.Fatal(err)
	}
	evaluator, err := NewTargetPreflightEvaluator(target, external, func() time.Time { return base.now })
	if err != nil {
		t.Fatal(err)
	}
	service, err := NewPreflightService(PreflightServiceDependencies{
		DB: base.db, Now: func() time.Time { return base.now }, Evaluator: evaluator,
		Policy: PreflightPolicy{TTL: time.Hour},
	})
	if err != nil {
		t.Fatal(err)
	}
	return &preflightPersistenceFixture{
		db: base.db, service: service, target: target, authority: authority, harness: harness,
		request: PreflightPersistenceRequest{
			RequesterID: base.request.RequesterID, PlanID: created.PlanID,
			ExpectedPlanRevision: 1, Input: input,
		},
		planID: created.PlanID, now: base.now, operations: operations,
		encodedOperations: encodedOperations, security: security, externalEvidence: externalEvidence,
	}
}

func assertPreflightPersistenceWriteSet(
	t *testing.T,
	fixture *preflightPersistenceFixture,
	wantPreflights int64,
	wantState PlanState,
	wantRevision uint64,
) {
	t.Helper()
	var preflights int64
	if err := fixture.db.Model(&model.BackupAssetRecoveryPreflight{}).
		Where("plan_id = ?", fixture.planID).Count(&preflights).Error; err != nil {
		t.Fatal(err)
	}
	if preflights != wantPreflights {
		t.Fatalf("preflight rows = %d, want %d", preflights, wantPreflights)
	}
	var plan model.BackupAssetRecoveryPlan
	if err := fixture.db.Where("id = ?", fixture.planID).Take(&plan).Error; err != nil {
		t.Fatal(err)
	}
	if PlanState(plan.State) != wantState || plan.TransitionRevision != wantRevision {
		t.Fatalf("plan state/revision = %s/%d, want %s/%d", plan.State, plan.TransitionRevision, wantState, wantRevision)
	}
}

func TestTargetPreflightIsReadOnlyAndUsesEligibilityPolicyA(t *testing.T) {
	now := time.Now().UTC()
	input, targetFacts, externalFacts := validTargetPreflightInput(t, now)
	fake := &readOnlyPreflightTargetFake{facts: targetFacts}
	external := &preflightExternalEvidenceFake{evidence: externalFacts, issue: true}
	evaluator, err := NewTargetPreflightEvaluator(fake, external, func() time.Time { return now })
	if err != nil {
		t.Fatalf("NewTargetPreflightEvaluator() error = %v", err)
	}

	result, err := evaluator.Evaluate(context.Background(), now, input)
	if err != nil {
		t.Fatalf("Evaluate() error = %v", err)
	}
	if !result.Eligible || result.Preferred || len(result.Reasons) != 0 {
		t.Fatalf("non-producing eligible node result = %#v", result)
	}
	if fake.probeCalls != 1 {
		t.Fatalf("ProbeRoot calls = %d, want 1", fake.probeCalls)
	}
	if result.Snapshot.NodeID != input.Node.NodeID || result.Snapshot.SchemaVersion != 1 ||
		result.Snapshot.RootID != input.ProbeRequest.Object.RootID ||
		result.Snapshot.RootLocatorDigest != input.ProbeRequest.Object.RootLocatorDigest ||
		result.Snapshot.PathDigest != input.ProbeRequest.Object.TargetPathDigest ||
		result.Snapshot.OperationSetDigest != input.Operations.OperationSetDigest ||
		result.Snapshot.DeleteSetDigest != input.Operations.DeleteSetDigest {
		t.Fatalf("snapshot binding incomplete: %#v", result.Snapshot)
	}
	if err := result.Snapshot.ValidateAt(now); err != nil {
		t.Fatalf("snapshot ValidateAt(now) error = %v", err)
	}
	if err := result.Snapshot.ValidateAt(result.Snapshot.ExpiresAt); !errors.Is(err, ErrRecoveryPreflightConflict) {
		t.Fatalf("snapshot expiry equality error = %v, want conflict", err)
	}

	encoded, err := json.Marshal(result)
	if err != nil {
		t.Fatalf("marshal result: %v", err)
	}
	for _, forbidden := range []string{
		input.ProbeRequest.Object.PrivateRelativeLocator,
		input.ProbeRequest.Object.RootLocatorDigest,
		input.ProbeRequest.Object.TargetPathDigest,
		"recognizable-command-output",
	} {
		if strings.Contains(string(encoded), forbidden) {
			t.Fatalf("preflight result leaked %q: %s", forbidden, encoded)
		}
	}

	input.Node.ProducingNode = true
	fake.facts = targetFacts
	preferred, err := evaluator.Evaluate(context.Background(), now, input)
	if err != nil || !preferred.Eligible || !preferred.Preferred {
		t.Fatalf("eligible producing node result = %#v error = %v", preferred, err)
	}
}

func TestTargetPreflightRejectsTargetSubstitutionBeforeProbe(t *testing.T) {
	now := time.Now().UTC()
	base, targetFacts, externalFacts := validTargetPreflightInput(t, now)

	tests := []struct {
		name   string
		mutate func(*TargetPreflightInput)
	}{
		{name: "permit root id", mutate: func(input *TargetPreflightInput) { input.Permit.RootID = "root-b" }},
		{name: "permit root locator digest", mutate: func(input *TargetPreflightInput) {
			input.Permit.RootLocatorDigest = strings.Repeat("9", sha256DigestLength)
		}},
		{name: "permit path digest", mutate: func(input *TargetPreflightInput) {
			input.Permit.TargetPathDigest = strings.Repeat("9", sha256DigestLength)
		}},
		{name: "request root id", mutate: func(input *TargetPreflightInput) {
			input.ProbeRequest.Object.RootID = "root-b"
			input.ProbeRequest.Object.TargetPathDigest = mustTargetPathDigest(
				t, input.ProbeRequest.Object.RootID, input.ProbeRequest.Object.RootLocatorDigest,
				input.ProbeRequest.Object.PrivateRelativeLocator,
			)
		}},
		{name: "request root locator digest", mutate: func(input *TargetPreflightInput) {
			input.ProbeRequest.Object.RootLocatorDigest = strings.Repeat("9", sha256DigestLength)
			input.ProbeRequest.Object.TargetPathDigest = mustTargetPathDigest(
				t, input.ProbeRequest.Object.RootID, input.ProbeRequest.Object.RootLocatorDigest,
				input.ProbeRequest.Object.PrivateRelativeLocator,
			)
		}},
		{name: "request relative path", mutate: func(input *TargetPreflightInput) {
			input.ProbeRequest.Object.PrivateRelativeLocator = "recognizable-private-relative-locator-b"
			input.ProbeRequest.Object.TargetPathDigest = mustTargetPathDigest(
				t, input.ProbeRequest.Object.RootID, input.ProbeRequest.Object.RootLocatorDigest,
				input.ProbeRequest.Object.PrivateRelativeLocator,
			)
		}},
	}

	for _, testCase := range tests {
		t.Run(testCase.name, func(t *testing.T) {
			input := cloneTargetPreflightInput(base)
			testCase.mutate(&input)
			fake := &readOnlyPreflightTargetFake{facts: targetFacts}
			external := &preflightExternalEvidenceFake{evidence: externalFacts, issue: true}
			evaluator, err := NewTargetPreflightEvaluator(fake, external, func() time.Time { return now })
			if err != nil {
				t.Fatalf("NewTargetPreflightEvaluator() error = %v", err)
			}
			_, err = evaluator.Evaluate(context.Background(), now, input)
			if !errors.Is(err, ErrRecoveryPreflightConflict) {
				t.Fatalf("Evaluate() error = %v, want ErrRecoveryPreflightConflict", err)
			}
			if fake.probeCalls != 0 {
				t.Fatalf("ProbeRoot calls = %d, want zero before target-binding rejection", fake.probeCalls)
			}
		})
	}
}

func TestTargetPreflightClosedRejectionMatrix(t *testing.T) {
	now := time.Now().UTC()
	base, baseTargetFacts, baseExternalFacts := validTargetPreflightInput(t, now)

	tests := []struct {
		name   string
		mutate func(*TargetPreflightInput, *TargetRootProbeFacts, *PreflightExternalEvidence)
		want   TargetPreflightReason
	}{
		{name: "unregistered", mutate: func(input *TargetPreflightInput, _ *TargetRootProbeFacts, _ *PreflightExternalEvidence) {
			input.Node.Registered = false
		}, want: TargetPreflightNodeUnregistered},
		{name: "archived", mutate: func(input *TargetPreflightInput, _ *TargetRootProbeFacts, _ *PreflightExternalEvidence) {
			input.Node.Archived = true
		}, want: TargetPreflightNodeArchived},
		{name: "offline", mutate: func(input *TargetPreflightInput, _ *TargetRootProbeFacts, _ *PreflightExternalEvidence) {
			input.Node.Online = false
		}, want: TargetPreflightNodeOffline},
		{name: "unauthorized", mutate: func(input *TargetPreflightInput, _ *TargetRootProbeFacts, _ *PreflightExternalEvidence) {
			input.Node.Authorized = false
		}, want: TargetPreflightNodeUnauthorized},
		{name: "wrong credential purpose", mutate: func(input *TargetPreflightInput, _ *TargetRootProbeFacts, _ *PreflightExternalEvidence) {
			input.Node.CredentialPurpose = TargetPurposeWrite
		}, want: TargetPreflightCredentialPurpose},
		{name: "missing tool", mutate: func(_ *TargetPreflightInput, facts *TargetRootProbeFacts, _ *PreflightExternalEvidence) {
			facts.RequiredToolsAvailable = false
		}, want: TargetPreflightToolUnavailable},
		{name: "source inaccessible", mutate: func(_ *TargetPreflightInput, _ *TargetRootProbeFacts, facts *PreflightExternalEvidence) {
			facts.SourceAccessible = false
		}, want: TargetPreflightSourceUnavailable},
		{name: "root not real", mutate: func(_ *TargetPreflightInput, facts *TargetRootProbeFacts, _ *PreflightExternalEvidence) {
			facts.RootReal = false
		}, want: TargetPreflightRootNotReal},
		{name: "root noncanonical", mutate: func(_ *TargetPreflightInput, facts *TargetRootProbeFacts, _ *PreflightExternalEvidence) {
			facts.RootCanonical = false
		}, want: TargetPreflightRootNoncanonical},
		{name: "device invalid", mutate: func(_ *TargetPreflightInput, facts *TargetRootProbeFacts, _ *PreflightExternalEvidence) {
			facts.DeviceValid = false
		}, want: TargetPreflightDeviceInvalid},
		{name: "mount invalid", mutate: func(_ *TargetPreflightInput, facts *TargetRootProbeFacts, _ *PreflightExternalEvidence) {
			facts.MountValid = false
		}, want: TargetPreflightMountInvalid},
		{name: "owner invalid", mutate: func(_ *TargetPreflightInput, facts *TargetRootProbeFacts, _ *PreflightExternalEvidence) {
			facts.OwnerValid = false
		}, want: TargetPreflightOwnerInvalid},
		{name: "mode invalid", mutate: func(_ *TargetPreflightInput, facts *TargetRootProbeFacts, _ *PreflightExternalEvidence) {
			facts.ModeValid = false
		}, want: TargetPreflightModeInvalid},
		{name: "symlink component", mutate: func(_ *TargetPreflightInput, facts *TargetRootProbeFacts, _ *PreflightExternalEvidence) {
			facts.HasSymlinkComponent = true
		}, want: TargetPreflightSymlinkComponent},
		{name: "xirang overlap", mutate: func(_ *TargetPreflightInput, _ *TargetRootProbeFacts, facts *PreflightExternalEvidence) {
			facts.OverlapsXirangRoot = true
		}, want: TargetPreflightXirangOverlap},
		{name: "source overlap", mutate: func(_ *TargetPreflightInput, _ *TargetRootProbeFacts, facts *PreflightExternalEvidence) {
			facts.OverlapsSourceRoot = true
		}, want: TargetPreflightSourceOverlap},
		{name: "insufficient bytes after reserve", mutate: func(_ *TargetPreflightInput, facts *TargetRootProbeFacts, _ *PreflightExternalEvidence) {
			facts.FreeBytes = 149
		}, want: TargetPreflightInsufficientBytes},
		{name: "insufficient inodes after reserve", mutate: func(_ *TargetPreflightInput, facts *TargetRootProbeFacts, _ *PreflightExternalEvidence) {
			facts.FreeInodes = 10
		}, want: TargetPreflightInsufficientInodes},
		{name: "active writer", mutate: func(input *TargetPreflightInput, _ *TargetRootProbeFacts, _ *PreflightExternalEvidence) {
			input.Node.ActiveWriter = true
		}, want: TargetPreflightActiveWriter},
		{name: "security finding", mutate: func(input *TargetPreflightInput, _ *TargetRootProbeFacts, facts *PreflightExternalEvidence) {
			decision, decisionErr := NewPreflightSecurityDecision(PreflightSecurityDecisionInput{
				FindingSetDigest: input.Frozen.FindingSetDigest, PolicyRevision: input.Frozen.PolicyRevision,
				Findings: []SecurityFinding{{Category: SecurityFindingMalware}},
			})
			if decisionErr != nil {
				panic(decisionErr)
			}
			input.Security = decision
			facts.FindingDisposition = SecurityFindingDispositionBlocked
		}, want: TargetPreflightSecurityBlocked},
	}

	for _, testCase := range tests {
		t.Run(testCase.name, func(t *testing.T) {
			input := cloneTargetPreflightInput(base)
			targetFacts := baseTargetFacts
			externalFacts := baseExternalFacts
			testCase.mutate(&input, &targetFacts, &externalFacts)
			fake := &readOnlyPreflightTargetFake{facts: targetFacts}
			external := &preflightExternalEvidenceFake{evidence: externalFacts, issue: true}
			evaluator, err := NewTargetPreflightEvaluator(fake, external, func() time.Time { return now })
			if err != nil {
				t.Fatalf("constructor error = %v", err)
			}
			result, err := evaluator.Evaluate(context.Background(), now, input)
			if err != nil {
				t.Fatalf("Evaluate() error = %v", err)
			}
			if result.Eligible || !containsTargetPreflightReason(result.Reasons, testCase.want) {
				t.Fatalf("result = %#v, want ineligible reason %q", result, testCase.want)
			}
			if result.Preferred {
				t.Fatalf("ineligible node was preferred: %#v", result)
			}
		})
	}
}

func TestObservedPreflightConflictUsesInPlaceLeafOnly(t *testing.T) {
	now := time.Now().UTC()
	input, target, external := validTargetPreflightInput(t, now)
	target.TargetExists = true
	for _, testCase := range []struct {
		name         string
		mode         TargetMode
		policy       ConflictPolicy
		wantConflict bool
	}{
		{name: "isolated", mode: TargetModeIsolated, policy: ConflictFailOnConflict},
		{name: "in place fail", mode: TargetModeInPlace, policy: ConflictFailOnConflict, wantConflict: true},
		{name: "in place mirror", mode: TargetModeInPlace, policy: ConflictExactMirror},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			input.TargetMode, input.ConflictPolicy = testCase.mode, testCase.policy
			got := containsTargetPreflightReason(observedPreflightReasons(input, target, external), TargetPreflightTargetConflict)
			if got != testCase.wantConflict {
				t.Fatalf("target conflict=%t, want %t", got, testCase.wantConflict)
			}
		})
	}
}

func TestTargetPreflightCompositeEvidenceMatrix(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	baseInput, baseTarget, baseExternal := validTargetPreflightInput(t, now)
	type matrixCase struct {
		name           string
		mutateInput    func(*TargetPreflightInput)
		mutateTarget   func(*TargetRootProbeFacts)
		mutateEvidence func(*PreflightExternalEvidence)
		wantReason     TargetPreflightReason
	}
	cases := []matrixCase{
		{name: "source inaccessible", mutateEvidence: func(value *PreflightExternalEvidence) {
			value.SourceAccessible = false
		}, wantReason: TargetPreflightSourceUnavailable},
		{name: "protected root overlap", mutateEvidence: func(value *PreflightExternalEvidence) {
			value.OverlapsXirangRoot = true
		}, wantReason: TargetPreflightXirangOverlap},
		{name: "source root overlap", mutateEvidence: func(value *PreflightExternalEvidence) {
			value.OverlapsSourceRoot = true
		}, wantReason: TargetPreflightSourceOverlap},
		{name: "reserved bytes", mutateEvidence: func(value *PreflightExternalEvidence) {
			value.ReservedBytes = baseTarget.FreeBytes - baseInput.ProbeRequest.RequiredBytes + 1
		}, wantReason: TargetPreflightInsufficientBytes},
		{name: "reserved inodes", mutateEvidence: func(value *PreflightExternalEvidence) {
			value.ReservedInodes = baseTarget.FreeInodes - baseInput.ProbeRequest.RequiredInodes + 1
		}, wantReason: TargetPreflightInsufficientInodes},
		{name: "target tool fact", mutateTarget: func(value *TargetRootProbeFacts) {
			value.RequiredToolsAvailable = false
		}, wantReason: TargetPreflightToolUnavailable},
		{name: "target canonical fact", mutateTarget: func(value *TargetRootProbeFacts) {
			value.RootCanonical = false
		}, wantReason: TargetPreflightRootNoncanonical},
		{name: "security disposition", mutateInput: func(value *TargetPreflightInput) {
			decision, err := NewPreflightSecurityDecision(PreflightSecurityDecisionInput{
				FindingSetDigest: value.Frozen.FindingSetDigest,
				PolicyRevision:   value.Frozen.PolicyRevision,
				Findings:         []SecurityFinding{{Category: SecurityFindingMalware}},
			})
			if err != nil {
				panic(err)
			}
			value.Security = decision
		}, mutateEvidence: func(value *PreflightExternalEvidence) {
			value.FindingDisposition = SecurityFindingDispositionBlocked
		}, wantReason: TargetPreflightSecurityBlocked},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			input := cloneTargetPreflightInput(baseInput)
			targetFacts := baseTarget
			externalFacts := baseExternal
			if testCase.mutateInput != nil {
				testCase.mutateInput(&input)
			}
			if testCase.mutateTarget != nil {
				testCase.mutateTarget(&targetFacts)
			}
			if testCase.mutateEvidence != nil {
				testCase.mutateEvidence(&externalFacts)
			}
			target := &readOnlyPreflightTargetFake{facts: targetFacts}
			external := &preflightExternalEvidenceFake{evidence: externalFacts, issue: true}
			evaluator, err := NewTargetPreflightEvaluator(target, external, func() time.Time { return now })
			if err != nil {
				t.Fatal(err)
			}
			result, err := evaluator.Evaluate(context.Background(), now, input)
			if err != nil {
				t.Fatalf("Evaluate() error = %v", err)
			}
			if result.Eligible || !reflect.DeepEqual(result.Reasons, []TargetPreflightReason{testCase.wantReason}) {
				t.Fatalf("composite result = %#v, want only %q", result, testCase.wantReason)
			}
		})
	}

	t.Run("snapshot intersects observations and preserves bindings", func(t *testing.T) {
		input := cloneTargetPreflightInput(baseInput)
		targetFacts := baseTarget
		externalFacts := baseExternal
		targetFacts.ObservedAt = now.Add(-2 * time.Minute)
		targetFacts.ExpiresAt = now.Add(4 * time.Minute)
		externalFacts.ObservedAt = now.Add(-time.Minute)
		externalFacts.ObservationExpiresAt = now.Add(3 * time.Minute)
		target := &readOnlyPreflightTargetFake{facts: targetFacts}
		external := &preflightExternalEvidenceFake{evidence: externalFacts, issue: true}
		evaluator, err := NewTargetPreflightEvaluator(target, external, func() time.Time { return now })
		if err != nil {
			t.Fatal(err)
		}
		result, err := evaluator.Evaluate(context.Background(), now, input)
		if err != nil {
			t.Fatal(err)
		}
		snapshot := result.Snapshot
		if !result.Eligible || !snapshot.ObservedAt.Equal(externalFacts.ObservedAt) ||
			!snapshot.ExpiresAt.Equal(targetFacts.ExpiresAt) ||
			snapshot.NodeRevision != input.Frozen.NodeRevision ||
			snapshot.SourceRevisionDigest != input.Frozen.SourceRevisionDigest ||
			snapshot.TargetRevision != targetFacts.TargetRevision ||
			snapshot.RootRevision != targetFacts.RootRevision ||
			snapshot.FilesystemRevision != targetFacts.FilesystemRevision ||
			snapshot.CredentialRevision != targetFacts.CredentialRevision ||
			snapshot.CapabilityRevision != externalFacts.CapabilityRevision ||
			snapshot.PolicyRevision != externalFacts.PolicyRevision ||
			snapshot.FindingSetDigest != externalFacts.FindingSetDigest {
			t.Fatalf("composite snapshot = %#v", snapshot)
		}
	})

	t.Run("persistence admits only security-only rejection", func(t *testing.T) {
		ineligible := newPreflightPersistenceFixture(t)
		ineligible.target.facts.RequiredToolsAvailable = false
		result, err := ineligible.service.EvaluateAndPersist(context.Background(), ineligible.request)
		if err != nil {
			t.Fatalf("persist target-ineligible observation: %v", err)
		}
		if result.Persisted || !reflect.DeepEqual(result.Evaluation.Reasons, []TargetPreflightReason{TargetPreflightToolUnavailable, TargetPreflightSecurityBlocked}) {
			t.Fatalf("target-ineligible persistence result = %#v", result)
		}
		assertPreflightPersistenceWriteSet(t, ineligible, 0, PlanStateDraft, 1)

		securityOnly := newPreflightPersistenceFixture(t)
		result, err = securityOnly.service.EvaluateAndPersist(context.Background(), securityOnly.request)
		if err != nil {
			t.Fatalf("persist security-only observation: %v", err)
		}
		if !result.Persisted || !reflect.DeepEqual(result.Evaluation.Reasons, []TargetPreflightReason{TargetPreflightSecurityBlocked}) {
			t.Fatalf("security-only persistence result = %#v", result)
		}
		assertPreflightPersistenceWriteSet(t, securityOnly, 1, PlanStatePreflightReady, 2)
	})
}

func TestTargetPreflightRejectsBlockedFindingsRewrittenAsRehashedClean(t *testing.T) {
	now := time.Now().UTC()
	input, targetFacts, externalFacts := validTargetPreflightInput(t, now)
	blocked, err := NewPreflightSecurityDecision(PreflightSecurityDecisionInput{
		FindingSetDigest: input.Frozen.FindingSetDigest,
		PolicyRevision:   input.Frozen.PolicyRevision,
		Findings:         []SecurityFinding{{Category: SecurityFindingSuspicious}},
	})
	if err != nil {
		t.Fatalf("NewPreflightSecurityDecision() error = %v", err)
	}
	input.Security = blocked
	externalFacts.FindingDisposition = SecurityFindingDispositionBlocked

	input.Security.Decision.Kind = SecurityDecisionAllowClean
	input.Security.FindingCount = 0
	input.Security.OverrideCandidate = nil
	input.Security.Decision.DecisionDigest = framedDigest(
		securityDecisionDigestDomain,
		string(input.Security.Decision.Kind),
		input.Security.Decision.FindingSetDigest,
		input.Security.Decision.PolicyRevision,
		strconv.Itoa(input.Security.FindingCount),
	)

	fake := &readOnlyPreflightTargetFake{facts: targetFacts}
	external := &preflightExternalEvidenceFake{evidence: externalFacts, issue: true}
	evaluator, err := NewTargetPreflightEvaluator(fake, external, func() time.Time { return now })
	if err != nil {
		t.Fatalf("NewTargetPreflightEvaluator() error = %v", err)
	}
	_, err = evaluator.Evaluate(context.Background(), now, input)
	if !errors.Is(err, ErrInvalidTargetPreflight) {
		t.Fatalf("Evaluate(rehashed blocked-to-clean rewrite) error = %v, want ErrInvalidTargetPreflight", err)
	}
	if fake.probeCalls != 1 {
		t.Fatalf("authoritative finding probe calls = %d, want 1", fake.probeCalls)
	}
}

func TestTargetPreflightExpiryAndRevisionDriftFailClosed(t *testing.T) {
	now := time.Now().UTC()
	base, baseTargetFacts, baseExternalFacts := validTargetPreflightInput(t, now)

	tests := []struct {
		name   string
		mutate func(*TargetPreflightInput, *TargetRootProbeFacts, *PreflightExternalEvidence)
	}{
		{name: "target probe expired at equality", mutate: func(_ *TargetPreflightInput, facts *TargetRootProbeFacts, _ *PreflightExternalEvidence) {
			facts.ExpiresAt = now
		}},
		{name: "external evidence expired at equality", mutate: func(_ *TargetPreflightInput, _ *TargetRootProbeFacts, facts *PreflightExternalEvidence) {
			facts.ObservationExpiresAt = now
		}},
		{name: "permit expired at equality", mutate: func(input *TargetPreflightInput, _ *TargetRootProbeFacts, _ *PreflightExternalEvidence) {
			input.Permit.ExpiresAt = now
		}},
		{name: "node revision drift", mutate: func(input *TargetPreflightInput, _ *TargetRootProbeFacts, _ *PreflightExternalEvidence) {
			input.Node.NodeRevision = "node-revision-drift"
		}},
		{name: "source revision drift", mutate: func(_ *TargetPreflightInput, _ *TargetRootProbeFacts, facts *PreflightExternalEvidence) {
			facts.SourceRevisionDigest = strings.Repeat("b", sha256DigestLength)
		}},
		{name: "target revision drift", mutate: func(_ *TargetPreflightInput, facts *TargetRootProbeFacts, _ *PreflightExternalEvidence) {
			facts.TargetRevision = "target-revision-drift"
		}},
		{name: "capability revision drift", mutate: func(_ *TargetPreflightInput, _ *TargetRootProbeFacts, facts *PreflightExternalEvidence) {
			facts.CapabilityRevision = "capability-revision-drift"
		}},
		{name: "policy revision drift", mutate: func(_ *TargetPreflightInput, _ *TargetRootProbeFacts, facts *PreflightExternalEvidence) {
			facts.PolicyRevision = "policy-revision-drift"
		}},
		{name: "finding revision drift", mutate: func(_ *TargetPreflightInput, _ *TargetRootProbeFacts, facts *PreflightExternalEvidence) {
			facts.FindingSetDigest = strings.Repeat("c", sha256DigestLength)
		}},
	}

	for _, testCase := range tests {
		t.Run(testCase.name, func(t *testing.T) {
			input := cloneTargetPreflightInput(base)
			targetFacts := baseTargetFacts
			externalFacts := baseExternalFacts
			testCase.mutate(&input, &targetFacts, &externalFacts)
			fake := &readOnlyPreflightTargetFake{facts: targetFacts}
			external := &preflightExternalEvidenceFake{evidence: externalFacts, issue: true}
			evaluator, err := NewTargetPreflightEvaluator(fake, external, func() time.Time { return now })
			if err != nil {
				t.Fatalf("constructor error = %v", err)
			}
			_, err = evaluator.Evaluate(context.Background(), now, input)
			if !errors.Is(err, ErrRecoveryPreflightConflict) {
				t.Fatalf("Evaluate() error = %v, want ErrRecoveryPreflightConflict", err)
			}
			if fake.probeCalls > 1 {
				t.Fatalf("preflight auto-refreshed after drift: calls=%d", fake.probeCalls)
			}
		})
	}
}

func TestTargetPreflightFixtureEnumeratesClosedMatrix(t *testing.T) {
	encoded, err := os.ReadFile("testdata/target_preflight.json")
	if err != nil {
		t.Fatalf("read target preflight fixture: %v", err)
	}
	var fixture struct {
		SchemaVersion int                     `json:"schema_version"`
		Reasons       []TargetPreflightReason `json:"reasons"`
	}
	if err := json.Unmarshal(encoded, &fixture); err != nil {
		t.Fatalf("decode target preflight fixture: %v", err)
	}
	want := []TargetPreflightReason{
		TargetPreflightNodeUnregistered, TargetPreflightNodeArchived, TargetPreflightNodeOffline,
		TargetPreflightNodeUnauthorized, TargetPreflightCredentialPurpose, TargetPreflightToolUnavailable,
		TargetPreflightSourceUnavailable, TargetPreflightRootNotReal, TargetPreflightRootNoncanonical,
		TargetPreflightDeviceInvalid, TargetPreflightMountInvalid, TargetPreflightOwnerInvalid,
		TargetPreflightModeInvalid, TargetPreflightSymlinkComponent, TargetPreflightXirangOverlap,
		TargetPreflightSourceOverlap, TargetPreflightInsufficientBytes, TargetPreflightInsufficientInodes,
		TargetPreflightActiveWriter, TargetPreflightTargetConflict, TargetPreflightSecurityBlocked,
	}
	if fixture.SchemaVersion != 1 || len(fixture.Reasons) != len(want) {
		t.Fatalf("fixture = %#v, want schema 1 and %d reasons", fixture, len(want))
	}
	seen := make(map[TargetPreflightReason]struct{}, len(fixture.Reasons))
	for _, reason := range fixture.Reasons {
		if _, duplicate := seen[reason]; duplicate {
			t.Fatalf("duplicate fixture reason %q", reason)
		}
		seen[reason] = struct{}{}
	}
	for _, reason := range want {
		if _, ok := seen[reason]; !ok {
			t.Fatalf("fixture missing closed reason %q", reason)
		}
	}
}

func validTargetPreflightInput(
	t *testing.T,
	now time.Time,
) (TargetPreflightInput, TargetRootProbeFacts, PreflightExternalEvidence) {
	t.Helper()
	digest := func(character string) string { return strings.Repeat(character, sha256DigestLength) }
	rootLocator := "/srv/FAKE_PREFLIGHT_ROOT_FOR_TEST_ONLY"
	rootLocatorDigest, err := settings.RecoveryTargetRootLocatorDigest(7, "root-a", rootLocator)
	if err != nil {
		t.Fatalf("root locator digest fixture: %v", err)
	}
	relativeLocator := "recognizable-private-relative-locator"
	pathDigest := mustTargetPathDigest(t, "root-a", rootLocatorDigest, relativeLocator)
	pointID := strings.Repeat("1", 32)
	itemLocator := "items/item-0000"
	semanticTargetDigest, err := SemanticTargetDigest(
		TargetModeIsolated, "root-a", rootLocatorDigest, itemLocator,
	)
	if err != nil {
		t.Fatalf("semantic target fixture: %v", err)
	}
	operations, err := NewOperationProducts(RecoveryOperationProductsInput{
		TargetMode: TargetModeIsolated, ConflictPolicy: ConflictFailOnConflict,
		Limits: RecoveryOperationLimits{MaxRows: 4, MaxItems: 4, MaxBytes: 1_000, MaxImpactRows: 4},
		Operations: []RecoveryOperation{{
			Kind: RecoveryOperationCreate, TargetPathDigest: digest("2"),
			TargetRelativeLocator: itemLocator, SemanticTargetDigest: semanticTargetDigest,
			ExpectedPrior: ExpectedTargetIdentity{Kind: ExpectedTargetAbsent},
			ExpectedPostIdentityDigest: framedDigest(
				"xirang/recovery/test-expected-post/v1", pointID, digest("3"),
			),
			ExpectedPostBytes: 100, ExpectedPriorBytes: -1,
			Source: RecoveryOperationSource{Kind: RecoveryOperationSourceAssetRef, AssetRef: &backupasset.AssetRef{
				RecoveryPointID: pointID, EntryID: digest("3"),
			}},
			DisplayClass: RecoveryDisplayClassRegular, EstimatedBytes: 100,
		}},
	})
	if err != nil {
		t.Fatalf("operation fixture: %v", err)
	}
	security, err := NewPreflightSecurityDecision(PreflightSecurityDecisionInput{
		FindingSetDigest: digest("4"), PolicyRevision: "policy-revision-1",
	})
	if err != nil {
		t.Fatalf("security fixture: %v", err)
	}
	frozen := FrozenPreflightRevisions{
		NodeRevision: "node-revision-1", SourceRevisionDigest: digest("5"),
		TargetRevision: "target-revision-1", CapabilityRevision: "capability-revision-1",
		PolicyRevision: "policy-revision-1", FindingSetDigest: digest("4"),
	}
	input := TargetPreflightInput{
		SnapshotID: strings.Repeat("6", 32), SnapshotRevision: "snapshot-revision-1", SnapshotTTL: 5 * time.Minute,
		Node: NodeEligibilityFacts{
			NodeID: 7, Registered: true, Online: true, Authorized: true,
			CredentialPurpose: TargetPurposePreflight, NodeRevision: frozen.NodeRevision,
		},
		Permit: TargetObservationPermit{
			SchemaVersion: 1, NodeID: 7, Purpose: TargetPurposePreflight,
			RootID: "root-a", RootLocatorDigest: rootLocatorDigest, TargetPathDigest: pathDigest,
			RootRevision: "root-revision-1", ExpiresAt: now.Add(10 * time.Minute),
		},
		ProbeRequest: TargetProbeRequest{
			Object: TargetObjectRef{
				RootID: "root-a", RootLocatorDigest: rootLocatorDigest, TargetPathDigest: pathDigest,
				PrivateRelativeLocator: relativeLocator,
			},
			SourceRevisionDigest: frozen.SourceRevisionDigest,
			CapabilityRevision:   frozen.CapabilityRevision, PolicyRevision: frozen.PolicyRevision,
			RequiredBytes: 100, RequiredInodes: 1,
		},
		Frozen: frozen, TargetMode: TargetModeIsolated, ConflictPolicy: ConflictFailOnConflict,
		Operations: operations, Security: security,
	}
	binding := recoveryTargetPreflightSessionBinding{
		planID: strings.Repeat("7", 32), planBindingDigest: digest("7"),
		planTransitionRevision: 1, targetMode: TargetModeIsolated,
		nodeID: 7, nodeRevision: frozen.NodeRevision, credentialRevision: "credential-revision-1",
		rootID: "root-a", rootLocator: rootLocator, rootLocatorDigest: rootLocatorDigest,
		rootRevision: "root-revision-1", filesystemRevision: "filesystem-revision-1",
		targetPathDigest: pathDigest, privateRelativeLocator: relativeLocator,
		targetRevision: frozen.TargetRevision, preflightRevision: input.SnapshotRevision,
	}
	binding.bindingDigest = binding.digest()
	input.targetPermit = issueTargetPreflightPermit(input.Permit, binding, input.ProbeRequest)
	if err := input.targetPermit.ValidateRequestAt(now, input.Permit, input.ProbeRequest); err != nil {
		t.Fatalf("sealed target preflight fixture: %v", err)
	}
	targetFacts := TargetRootProbeFacts{
		ObservedAt: now, ExpiresAt: now.Add(10 * time.Minute),
		RootRevision: "root-revision-1", FilesystemRevision: "filesystem-revision-1",
		TargetRevision: frozen.TargetRevision, CredentialRevision: "credential-revision-1",
		RequiredToolsAvailable: true, RootReal: true, RootCanonical: true,
		DeviceValid: true, MountValid: true, OwnerValid: true, ModeValid: true,
		FreeBytes: 1_000, FreeInodes: 100,
	}
	externalFacts := PreflightExternalEvidence{
		ObservedAt: now, ObservationExpiresAt: now.Add(10 * time.Minute),
		SourceRevisionDigest: frozen.SourceRevisionDigest, CapabilityRevision: frozen.CapabilityRevision,
		PolicyRevision: frozen.PolicyRevision, FindingSetDigest: frozen.FindingSetDigest,
		FindingDisposition: SecurityFindingDispositionClean, SourceAccessible: true,
		ReservedBytes: 50, ReservedInodes: 10,
	}
	return input, targetFacts, externalFacts
}

func cloneTargetPreflightInput(input TargetPreflightInput) TargetPreflightInput {
	clone := input
	clone.Operations.Rows = make([]RecoveryOperation, len(input.Operations.Rows))
	for index, operation := range input.Operations.Rows {
		clone.Operations.Rows[index] = cloneRecoveryOperation(operation)
	}
	clone.Operations.Impact.Rows = append([]RecoveryImpactRow(nil), input.Operations.Impact.Rows...)
	if input.Security.OverrideCandidate != nil {
		candidate := *input.Security.OverrideCandidate
		candidate.Categories = append([]SecurityFindingCategory(nil), input.Security.OverrideCandidate.Categories...)
		clone.Security.OverrideCandidate = &candidate
	}
	return clone
}

func containsTargetPreflightReason(reasons []TargetPreflightReason, want TargetPreflightReason) bool {
	for _, reason := range reasons {
		if reason == want {
			return true
		}
	}
	return false
}

func TestTargetPreflightClockFollowsBothObservations(t *testing.T) {
	start := time.Date(2026, 10, 31, 12, 0, 0, 0, time.UTC)
	type clockCase struct {
		postProbe        time.Time
		completed        time.Time
		targetObserved   time.Time
		externalObserved time.Time
		targetExpiry     time.Time
		permitExpiry     time.Time
		externalExpiry   time.Time
		ttl              time.Duration
	}
	tests := []struct {
		name          string
		mutate        func(*clockCase)
		wantErr       error
		externalCalls int
		wantExpiry    time.Time
	}{
		{name: "advancing", externalCalls: 1, wantExpiry: start.Add(5 * time.Minute)},
		{name: "equal clock and observation", mutate: func(c *clockCase) {
			c.postProbe, c.completed, c.targetObserved, c.externalObserved = start, start, start, start
		}, externalCalls: 1, wantExpiry: start.Add(5 * time.Minute)},
		{name: "observations equal advancing clocks", mutate: func(c *clockCase) {
			c.targetObserved, c.externalObserved = c.postProbe, c.completed
		}, externalCalls: 1, wantExpiry: start.Add(5 * time.Minute)},
		{name: "target expiry is minimum", mutate: func(c *clockCase) { c.targetExpiry = start.Add(7 * time.Second) }, externalCalls: 1, wantExpiry: start.Add(7 * time.Second)},
		{name: "permit expiry is minimum", mutate: func(c *clockCase) { c.permitExpiry = start.Add(7 * time.Second) }, externalCalls: 1, wantExpiry: start.Add(7 * time.Second)},
		{name: "external freshness does not shorten snapshot", mutate: func(c *clockCase) { c.externalExpiry = start.Add(7 * time.Second) }, externalCalls: 1, wantExpiry: start.Add(5 * time.Minute)},
		{name: "budget expiry is minimum", mutate: func(c *clockCase) { c.ttl = 7 * time.Second }, externalCalls: 1, wantExpiry: start.Add(7 * time.Second)},
		{name: "zero post probe clock", mutate: func(c *clockCase) { c.postProbe = time.Time{} }, wantErr: ErrRecoveryPreflightConflict},
		{name: "backward post probe clock", mutate: func(c *clockCase) { c.postProbe = start.Add(-time.Nanosecond) }, wantErr: ErrRecoveryPreflightConflict},
		{name: "future target observation", mutate: func(c *clockCase) { c.targetObserved = c.postProbe.Add(time.Nanosecond) }, wantErr: ErrInvalidTargetPreflight},
		{name: "zero target observation", mutate: func(c *clockCase) { c.targetObserved = time.Time{} }, wantErr: ErrInvalidTargetPreflight},
		{name: "target expires during probe", mutate: func(c *clockCase) { c.targetExpiry = c.postProbe }, wantErr: ErrRecoveryPreflightConflict},
		{name: "permit expires during probe", mutate: func(c *clockCase) { c.permitExpiry = c.postProbe }, wantErr: ErrRecoveryPreflightConflict},
		{name: "budget expires during probe", mutate: func(c *clockCase) { c.ttl = c.postProbe.Sub(start) }, wantErr: ErrRecoveryPreflightConflict},
		{name: "zero completion clock", mutate: func(c *clockCase) { c.completed = time.Time{} }, wantErr: ErrRecoveryPreflightConflict, externalCalls: 1},
		{name: "backward completion clock", mutate: func(c *clockCase) { c.completed = c.postProbe.Add(-time.Nanosecond) }, wantErr: ErrRecoveryPreflightConflict, externalCalls: 1},
		{name: "target expires during external observation", mutate: func(c *clockCase) { c.targetExpiry = c.completed }, wantErr: ErrRecoveryPreflightConflict, externalCalls: 1},
		{name: "permit expires during external observation", mutate: func(c *clockCase) { c.permitExpiry = c.completed }, wantErr: ErrRecoveryPreflightConflict, externalCalls: 1},
		{name: "budget expires during external observation", mutate: func(c *clockCase) { c.ttl = c.completed.Sub(start) }, wantErr: ErrRecoveryPreflightConflict, externalCalls: 1},
		{name: "external evidence expires at completion", mutate: func(c *clockCase) { c.externalExpiry = c.completed }, wantErr: ErrRecoveryPreflightConflict, externalCalls: 1},
		{name: "future external observation", mutate: func(c *clockCase) { c.externalObserved = c.completed.Add(time.Nanosecond) }, wantErr: ErrInvalidTargetPreflight, externalCalls: 1},
		{name: "zero external observation", mutate: func(c *clockCase) { c.externalObserved = time.Time{} }, wantErr: ErrInvalidTargetPreflight, externalCalls: 1},
	}
	for _, testCase := range tests {
		t.Run(testCase.name, func(t *testing.T) {
			c := clockCase{
				postProbe: start.Add(2 * time.Second), completed: start.Add(4 * time.Second),
				targetObserved: start.Add(time.Second), externalObserved: start.Add(3 * time.Second),
				targetExpiry: start.Add(10 * time.Minute), permitExpiry: start.Add(10 * time.Minute),
				externalExpiry: start.Add(10 * time.Minute), ttl: 5 * time.Minute,
			}
			if testCase.mutate != nil {
				testCase.mutate(&c)
			}
			input, targetFacts, externalFacts := validTargetPreflightInput(t, start)
			input.SnapshotTTL = c.ttl
			input.Permit.ExpiresAt = c.permitExpiry
			input.targetPermit = issueTargetPreflightPermit(input.Permit, input.targetPermit.proof.sessionBinding, input.ProbeRequest)
			targetFacts.ObservedAt, targetFacts.ExpiresAt = c.targetObserved, c.targetExpiry
			externalFacts.ObservedAt, externalFacts.ObservationExpiresAt = c.externalObserved, c.externalExpiry
			current := start
			target := &readOnlyPreflightTargetFake{facts: targetFacts, onProbe: func() { current = c.postProbe }}
			external := &preflightExternalEvidenceFake{evidence: externalFacts, issue: true, onObserve: func() { current = c.completed }}
			evaluator, err := NewTargetPreflightEvaluator(target, external, func() time.Time { return current })
			if err != nil {
				t.Fatal(err)
			}
			result, err := evaluator.Evaluate(context.Background(), start, input)
			if !errors.Is(err, testCase.wantErr) {
				t.Fatalf("Evaluate error=%v, want %v", err, testCase.wantErr)
			}
			if target.probeCalls != 1 || external.observeCalls != testCase.externalCalls {
				t.Fatalf("probe calls=%d external calls=%d, want 1/%d", target.probeCalls, external.observeCalls, testCase.externalCalls)
			}
			if testCase.wantErr == nil && (!result.Eligible || !result.completedAt.Equal(c.completed) ||
				!result.Snapshot.ObservedAt.Equal(c.externalObserved) || !result.Snapshot.ExpiresAt.Equal(testCase.wantExpiry)) {
				t.Fatalf("advancing preflight result=%+v completed=%s expiry=%s", result, result.completedAt, testCase.wantExpiry)
			}
		})
	}
}

func TestPreflightServiceUsesCompletionClockAndFrozenDeadline(t *testing.T) {
	fixture := newPreflightPersistenceFixture(t)
	current := fixture.now
	fixture.service.now = func() time.Time { return current }
	fixture.service.evaluator.now = fixture.service.now
	fixture.target.onProbe = func() {
		current = fixture.now.Add(2 * time.Second)
		fixture.target.facts.ObservedAt = current
	}
	fixture.authority.onObserve = func() {
		current = fixture.now.Add(4 * time.Second)
		fixture.harness.target.current.ObservedAt = current
		fixture.harness.authority.now = func() time.Time { return current }
	}
	var plan model.BackupAssetRecoveryPlan
	if err := fixture.db.Where("id = ?", fixture.planID).Take(&plan).Error; err != nil {
		t.Fatal(err)
	}
	result, err := fixture.service.EvaluateAndPersist(context.Background(), fixture.request)
	if err != nil || !result.Persisted || !result.Evaluation.completedAt.Equal(current) ||
		!result.Evaluation.Snapshot.ObservedAt.Equal(current) || !result.Evaluation.Snapshot.ExpiresAt.Equal(plan.PreflightExpiresAt) {
		t.Fatalf("advancing observations result=%+v current=%s err=%v", result, current, err)
	}
	assertPreflightPersistenceWriteSet(t, fixture, 1, PlanStatePreflightReady, 2)
}

func TestPreflightServiceRejectsClockRollbackAndExpiryBeforeCommit(t *testing.T) {
	for _, testCase := range []struct {
		name            string
		commitOffset    time.Duration
		transactionStep time.Duration
		targetExpiry    time.Duration
		commitZero      bool
		transactionZero bool
		wantSuccess     bool
	}{
		{name: "commit equals completion", commitOffset: 4 * time.Second, transactionStep: 4 * time.Second, wantSuccess: true},
		{name: "zero commit clock", commitZero: true},
		{name: "zero transaction clock", commitOffset: 5 * time.Second, transactionZero: true},
		{name: "commit rolls back after completion", commitOffset: 3 * time.Second},
		{name: "snapshot expires at commit", commitOffset: 5 * time.Second, targetExpiry: 5 * time.Second},
		{name: "plan expires at commit", commitOffset: time.Hour},
		{name: "transaction rolls back after commit", commitOffset: 5 * time.Second, transactionStep: 4 * time.Second},
		{name: "plan expires before transaction", commitOffset: 5 * time.Second, transactionStep: time.Hour},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			fixture := newPreflightPersistenceFixture(t)
			if testCase.targetExpiry > 0 {
				fixture.target.facts.ExpiresAt = fixture.now.Add(testCase.targetExpiry)
			}
			samples := []time.Time{
				fixture.now, fixture.now.Add(2 * time.Second), fixture.now.Add(4 * time.Second),
				fixture.now.Add(testCase.commitOffset), fixture.now.Add(testCase.transactionStep),
			}
			if testCase.commitZero {
				samples[3] = time.Time{}
			}
			if testCase.transactionZero {
				samples[4] = time.Time{}
			}
			index := 0
			clock := func() time.Time {
				if index >= len(samples) {
					return samples[len(samples)-1]
				}
				value := samples[index]
				index++
				return value
			}
			fixture.service.now = clock
			fixture.service.evaluator.now = clock
			result, err := fixture.service.EvaluateAndPersist(context.Background(), fixture.request)
			if testCase.wantSuccess {
				if err != nil || !result.Persisted {
					t.Fatalf("equal completion result=%+v error=%v", result, err)
				}
				assertPreflightPersistenceWriteSet(t, fixture, 1, PlanStatePreflightReady, 2)
				return
			}
			if !errors.Is(err, ErrRecoveryPreflightConflict) {
				t.Fatalf("commit boundary result=%+v error=%v", result, err)
			}
			assertPreflightPersistenceWriteSet(t, fixture, 0, PlanStateDraft, 1)
		})
	}
}
