package recovery

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"path"
	"sort"
	"strconv"
	"strings"
	"time"

	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/backupasset/recoverytarget"
	"xirang/backend/internal/model"
	"xirang/backend/internal/secure"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const (
	guidedPayloadPrefix = "payload/"
)

// GuidedDeliveryRequest is derived by the worker from the locked executed
// plan, job, and delivery intent, never from an adapter-supplied path.
type GuidedDeliveryRequest struct {
	JobID, AttemptID, NodeLeaseID, WorkerID                       string                  `json:"-"`
	PlanID, PlanBindingDigest                                     string                  `json:"-"`
	AttemptFence, NodeFence, TransitionRevision                   uint64                  `json:"-"`
	NodeID                                                        uint                    `json:"-"`
	RequiredBytes                                                 uint64                  `json:"-"`
	NodeRevision, CredentialRevision                              string                  `json:"-"`
	RootID, RootRevision, RootLocatorDigest, RootLocator          string                  `json:"-"`
	Direct                                                        bool                    `json:"-"`
	ExpectedParent                                                recoverytarget.Identity `json:"-"`
	Destination, Parent, Name, IntentDigest, LaunchManifestDigest string                  `json:"-"`
}

func (GuidedDeliveryRequest) String() string           { return "GuidedDeliveryRequest{redacted}" }
func (request GuidedDeliveryRequest) GoString() string { return request.String() }

// GuidedDeliveryPermit checks both the exact request and the live source,
// node and attempt fences. Adapters must validate immediately before every
// remote dispatch; holding the value does not extend a lease.
type GuidedDeliveryPermit struct {
	request  GuidedDeliveryRequest
	validate func(context.Context) error
}

func (permit GuidedDeliveryPermit) Validate(ctx context.Context, request GuidedDeliveryRequest) error {
	if permit.validate == nil || permit.request != request {
		return ErrRecoveryWorkerFenceLost
	}
	return permit.validate(ctx)
}

type GuidedDeliveryInspection struct {
	Identity       recoverytarget.IdentitySet
	AvailableBytes uint64
}

type GuidedPayloadReceipt struct {
	Identity     recoverytarget.Identity
	MarkerSHA256 string `json:"-"`
}

func (GuidedPayloadReceipt) String() string           { return "GuidedPayloadReceipt{redacted}" }
func (receipt GuidedPayloadReceipt) GoString() string { return receipt.String() }

type GuidedPublicationReceipt struct {
	Identity                recoverytarget.Identity
	ItemCount, LogicalBytes uint64
}

type GuidedLaunchEffectKind string

const (
	GuidedLaunchResolveImage    GuidedLaunchEffectKind = "resolve_image"
	GuidedLaunchCreateNetwork   GuidedLaunchEffectKind = "create_network"
	GuidedLaunchCreateContainer GuidedLaunchEffectKind = "create_container"
	GuidedLaunchConnect         GuidedLaunchEffectKind = "connect"
	GuidedLaunchStart           GuidedLaunchEffectKind = "start"
)

type GuidedLaunchEffect struct {
	Kind                            GuidedLaunchEffectKind
	Service                         string
	EffectID                        string
	ImageID, NetworkID, ContainerID string
	BindIdentities                  []recoverytarget.Identity
}

type GuidedLaunchEffectReceipt struct {
	Effect         GuidedLaunchEffect
	ResourceID     string
	BindIdentities []recoverytarget.Identity
}

type GuidedServiceReadiness struct {
	Service, ContainerID string
	Ready                bool
}

type GuidedLaunchOutcome struct {
	ManifestDigest string
	Services       []GuidedServiceReadiness
}

// Each remote mutation requires a durable BeginEffect before dispatch and a
// matching RecordReceipt after it. A missing receipt is never replayed.
type GuidedLaunchCallbacks struct {
	BeginEffect   func(context.Context, GuidedLaunchEffect) error
	RecordReceipt func(context.Context, GuidedLaunchEffectReceipt) error
	BeginChecking func(context.Context) error
}

// GuidedDeliveryPort is the only external-effect seam for guided delivery.
// Implementations use the existing scoped node SSH authority, do not perform
// independent authorization, and must honor the permit at each dispatch.
type GuidedDeliveryPort interface {
	Inspect(context.Context, GuidedDeliveryPermit, GuidedDeliveryRequest) (GuidedDeliveryInspection, error)
	Prepare(context.Context, GuidedDeliveryPermit, GuidedDeliveryRequest, GuidedDeliveryInspection, string, *GuidedPayloadReceipt) (GuidedPayloadReceipt, error)
	Publish(context.Context, GuidedDeliveryPermit, GuidedDeliveryRequest, GuidedDeliveryInspection, GuidedPayloadReceipt, []recoverytarget.Item) (GuidedPublicationReceipt, error)
	Launch(context.Context, GuidedDeliveryPermit, GuidedDeliveryRequest, GuidedDeliveryInspection, GuidedPublicationReceipt, []recoverytarget.Item, GuidedLaunchCallbacks) (GuidedLaunchOutcome, error)
}

// guidedDeliveryIntentDigest binds the separate final destination to the
// immutable plan and exact job; it does not replace target locator envelopes.
func guidedDeliveryIntentDigest(plan model.BackupAssetRecoveryPlan, job model.BackupAssetRecoveryJob, destination, launchDigest string) (string, error) {
	if !validOpaqueID(plan.ID) || !validDigest(plan.BindingDigest) || !validOpaqueID(job.ID) ||
		job.PlanID != plan.ID || job.TargetNodeID == 0 || job.TargetNodeID != plan.TargetNodeID ||
		job.TargetRootID != plan.TargetRootID || job.RootLocatorDigest != plan.RootLocatorDigest ||
		!validTargetRelativeLocator(destination) || strings.SplitN(destination, "/", 2)[0] == recoveryWorkspaceLocatorDirectory ||
		(launchDigest != "" && !validDigest(launchDigest)) {
		return "", ErrRecoveryWorkerFenceLost
	}
	return framedDigest("xirang.recovery.delivery-intent.v1", plan.ID, plan.BindingDigest, job.ID,
		strconv.FormatUint(uint64(job.TargetNodeID), 10), job.TargetRootID, job.RootLocatorDigest,
		destination, launchDigest), nil
}

// loadGuidedDeliveryTx is deliberately fail-closed: absence is legitimate only
// for an ordinary plan, and a guided record is valid only for its frozen guided
// plan. Delivery rows are inserted atomically with their jobs.
func loadGuidedDeliveryTx(ctx context.Context, tx *gorm.DB, plan model.BackupAssetRecoveryPlan, job model.BackupAssetRecoveryJob) (model.BackupAssetRecoveryDelivery, bool, error) {
	var delivery model.BackupAssetRecoveryDelivery
	loaded := tx.WithContext(ctx).Clauses(clause.Locking{Strength: clause.LockingStrengthUpdate}).
		Where("job_id = ?", job.ID).Limit(1).Find(&delivery)
	if loaded.Error != nil {
		return delivery, false, loaded.Error
	}
	guided := plan.Endpoint == GuidedPlanEndpoint
	if (loaded.RowsAffected == 1) != guided {
		return delivery, false, ErrRecoveryWorkerFenceLost
	}
	if !guided {
		return delivery, false, nil
	}
	intent, err := guidedDeliveryIntentDigest(plan, job, delivery.EncryptedDestination, delivery.LaunchManifestDigest)
	workspace, workspaceErr := recoveryWorkspaceLocatorTx(ctx, tx, plan, job.ID)
	if err != nil || workspaceErr != nil || intent != delivery.IntentDigest || TargetMode(job.TargetMode) != TargetModeIsolated ||
		job.EncryptedWorkspaceRelativeLocator != workspace || delivery.Revision == 0 {
		return delivery, false, ErrRecoveryWorkerFenceLost
	}
	return delivery, true, nil
}

func guidedDeliveryExistsTx(ctx context.Context, tx *gorm.DB, jobID string) (bool, error) {
	var count int64
	err := tx.WithContext(ctx).Model(&model.BackupAssetRecoveryDelivery{}).Where("job_id = ?", jobID).Count(&count).Error
	return count == 1, err
}

// GuidedDeliveryFailure marks a proven non-dispatch or a known remote
// rejection. Unclassified errors after dispatch have unknown outcome.
type GuidedDeliveryFailure struct{ Code string }

func (failure GuidedDeliveryFailure) Error() string { return "guided delivery failed" }

var ErrGuidedDeliveryUnknown = errors.New("guided delivery outcome unknown")

type guidedReceipts struct {
	Version            int                         `json:"version"`
	IntentDigest       string                      `json:"intent_digest"`
	Inspection         *GuidedDeliveryInspection   `json:"inspection,omitempty"`
	MarkerSHA256       string                      `json:"marker_sha256,omitempty"`
	PrepareDispatched  bool                        `json:"prepare_dispatched,omitempty"`
	PrepareClaimDigest string                      `json:"prepare_claim_digest,omitempty"`
	Payload            *GuidedPayloadReceipt       `json:"payload,omitempty"`
	PublishDispatched  bool                        `json:"publish_dispatched,omitempty"`
	PublishClaimDigest string                      `json:"publish_claim_digest,omitempty"`
	Publication        *GuidedPublicationReceipt   `json:"publication,omitempty"`
	PendingEffect      *GuidedLaunchEffect         `json:"pending_effect,omitempty"`
	EffectClaimDigest  string                      `json:"effect_claim_digest,omitempty"`
	Effects            []GuidedLaunchEffectReceipt `json:"effects,omitempty"`
	Progress           *GuidedProgress             `json:"progress,omitempty"`
}

func readGuidedReceipts(delivery model.BackupAssetRecoveryDelivery) (guidedReceipts, error) {
	if delivery.EncryptedExecutionReceipts == "" {
		return guidedReceipts{Version: 1, IntentDigest: delivery.IntentDigest}, nil
	}
	var receipts guidedReceipts
	if json.Unmarshal([]byte(delivery.EncryptedExecutionReceipts), &receipts) != nil ||
		receipts.Version != 1 || receipts.IntentDigest != delivery.IntentDigest {
		return guidedReceipts{}, ErrRecoveryWorkerFenceLost
	}
	return receipts, nil
}

// GuidedReceiptDispatchUnknown reports whether encrypted delivery evidence
// contains a dispatched effect without its confirming receipt.
func GuidedReceiptDispatchUnknown(delivery model.BackupAssetRecoveryDelivery) (bool, bool) {
	receipts, err := readGuidedReceipts(delivery)
	if err != nil {
		return false, false
	}
	return (receipts.PrepareDispatched && receipts.Payload == nil) ||
		(receipts.PublishDispatched && receipts.Publication == nil) || receipts.PendingEffect != nil, true
}

func guidedIdentityValid(identity recoverytarget.Identity) bool {
	return identity.Inode != 0 && identity.MountID != 0
}

func guidedInspectionValid(inspection GuidedDeliveryInspection) bool {
	return guidedIdentityValid(inspection.Identity.Root) && guidedIdentityValid(inspection.Identity.Parent)
}

func guidedRequestFor(ctx context.Context, tx *gorm.DB, plan model.BackupAssetRecoveryPlan, job model.BackupAssetRecoveryJob, delivery model.BackupAssetRecoveryDelivery, claim RecoveryWorkerClaim) (GuidedDeliveryRequest, error) {
	target, direct, err := loadGuidedTargetTx(ctx, tx, plan)
	if err != nil || (direct && delivery.EncryptedDestination != target.EncryptedLeaf) {
		return GuidedDeliveryRequest{}, ErrRecoveryWorkerFenceLost
	}
	parent := path.Dir(delivery.EncryptedDestination)
	if parent == "." {
		parent = ""
	}
	request := GuidedDeliveryRequest{
		JobID: job.ID, AttemptID: claim.AttemptID, NodeLeaseID: claim.NodeLeaseID, WorkerID: claim.WorkerID,
		PlanID: plan.ID, PlanBindingDigest: plan.BindingDigest,
		AttemptFence: claim.AttemptFence, NodeFence: claim.NodeFence, TransitionRevision: claim.TransitionRevision,
		NodeID: job.TargetNodeID, RootID: job.TargetRootID, RootRevision: plan.RootRevision,
		RequiredBytes: uint64(plan.EstimatedBytes),
		NodeRevision:  plan.TargetBaseRevision, CredentialRevision: plan.CredentialScopeRevision,
		RootLocatorDigest: job.RootLocatorDigest, RootLocator: plan.EncryptedTargetRootLocator,
		Destination: delivery.EncryptedDestination, Parent: parent, Name: path.Base(delivery.EncryptedDestination),
		IntentDigest: delivery.IntentDigest, LaunchManifestDigest: delivery.LaunchManifestDigest,
	}
	if direct {
		request.Direct = true
		request.ExpectedParent = recoverytarget.Identity{Device: target.ParentDevice, Inode: target.ParentInode, MountID: target.ParentMountID}
	}
	return request, nil
}

// GuidedAbsoluteDestination resolves private companion evidence for an already
// owner-authorized plan. The caller must not expose the plan or companion.
func GuidedAbsoluteDestination(ctx context.Context, db *gorm.DB, plan model.BackupAssetRecoveryPlan, destination string) (string, error) {
	target, direct, err := loadGuidedTargetTx(ctx, db, plan)
	if err != nil || (direct && destination != target.EncryptedLeaf) {
		return "", ErrRecoveryTargetUnavailable
	}
	if !direct {
		return "", nil
	}
	return plan.EncryptedTargetRootLocator + "/" + target.EncryptedLeaf, nil
}

// guidedEffectTx reuses the existing authenticated plan observation and the
// exact source/node/attempt fences. External I/O is never performed here.
func (coordinator *WorkerCoordinator) guidedEffectTx(ctx context.Context, claim RecoveryWorkerClaim, expected *GuidedDeliveryRequest, effect func(*gorm.DB, recoveryAuthorityTargetFacts, model.BackupAssetRecoveryDelivery, GuidedDeliveryRequest) error) error {
	if coordinator == nil || coordinator.db == nil || coordinator.liveRevalidator == nil || !validRecoveryWorkerClaim(claim) {
		return ErrRecoveryWorkerFenceLost
	}
	ctx = recoveryWorkerContext(ctx)
	observed, err := coordinator.observeRecoveryAuthorityForJob(ctx, claim, recoveryAuthorityTargetIntent{phase: recoveryAuthorityTargetCheckpointed})
	if err != nil {
		return err
	}
	return coordinator.recoveryAuthorityEffectTx(ctx, observed, func(tx *gorm.DB) error {
		var facts recoveryAuthorityTargetFacts
		if _, err := coordinator.loadOrdinarySourceDeclarationSnapshotTx(ctx, tx, claim, &facts); err != nil {
			return err
		}
		if err := coordinator.revalidateObservedRecoveryAuthorityTx(ctx, tx, facts.plan, facts.preflight, observed); err != nil {
			return err
		}
		delivery, guided, err := loadGuidedDeliveryTx(ctx, tx, facts.plan, facts.job)
		if err != nil {
			return err
		}
		if !guided || facts.plan.EstimatedBytes < 0 || !facts.attempt.MutationArmed || !validRecoveryMarkerValidation(facts.job) ||
			(facts.job.WorkspacePhase != string(WorkspacePhaseMarkerCreated) && facts.job.WorkspacePhase != string(WorkspacePhaseWriting)) {
			return ErrRecoveryWorkerFenceLost
		}
		request, err := guidedRequestFor(ctx, tx, facts.plan, facts.job, delivery, claim)
		if err != nil {
			return err
		}
		if expected != nil && request != *expected {
			return ErrRecoveryWorkerFenceLost
		}
		if err := effect(tx, facts, delivery, request); err != nil {
			return err
		}
		now := coordinator.now().UTC()
		if now.Before(facts.sampledAt) || !facts.source.AbsoluteDeadline.Equal(claim.AbsoluteDeadline) ||
			!validRecoveryJobBinding(facts.plan, facts.job, facts.preflight, facts.grant, now, false, facts.extended && now.Before(claim.AbsoluteDeadline)) ||
			!matchesCurrentRecoverySourceFence(facts.source, claim.SourceFence, facts.plan.RecoveryPointID, now) ||
			!matchesCurrentRecoveryNodeFence(facts.node, claim, facts.job, now) ||
			!matchesCurrentRecoveryAttemptFence(facts.attempt, claim, now) || !now.Before(claim.AbsoluteDeadline) {
			return ErrRecoveryWorkerFenceLost
		}
		return nil
	})
}

func guidedDispatchClaimDigest(claim RecoveryWorkerClaim, request GuidedDeliveryRequest) string {
	return framedDigest("xirang/recovery/guided-dispatch-claim/v1", request.IntentDigest, request.JobID,
		request.AttemptID, request.NodeLeaseID, request.WorkerID, strconv.FormatUint(request.AttemptFence, 10),
		strconv.FormatUint(request.NodeFence, 10), strconv.FormatUint(request.TransitionRevision, 10),
		recoveryAuthoritySourceFenceDigest(claim.SourceFence))
}

func (coordinator *WorkerCoordinator) guidedPermit(claim RecoveryWorkerClaim, request GuidedDeliveryRequest, stage string) GuidedDeliveryPermit {
	return GuidedDeliveryPermit{request: request, validate: func(ctx context.Context) error {
		return coordinator.guidedEffectTx(ctx, claim, &request, func(_ *gorm.DB, _ recoveryAuthorityTargetFacts, delivery model.BackupAssetRecoveryDelivery, _ GuidedDeliveryRequest) error {
			receipts, err := readGuidedReceipts(delivery)
			if err != nil {
				return err
			}
			digest := guidedDispatchClaimDigest(claim, request)
			switch stage {
			case "inspect":
				if delivery.Phase == "awaiting_files" && !receipts.PrepareDispatched {
					return nil
				}
			case "prepare":
				if delivery.Phase == "awaiting_files" && receipts.PrepareDispatched && receipts.Payload == nil && receipts.PrepareClaimDigest == digest {
					return nil
				}
			case "prepare_resume":
				if delivery.Phase == "awaiting_files" && receipts.PrepareDispatched && receipts.Payload != nil {
					return nil
				}
			case "publish":
				if delivery.Phase == "publishing" && receipts.PublishDispatched && receipts.Publication == nil && receipts.PublishClaimDigest == digest {
					return nil
				}
			case "launch":
				if delivery.Phase == "starting" && receipts.PendingEffect == nil && len(receipts.Effects) == 0 {
					return nil
				}
				if delivery.Phase == "starting" && receipts.PendingEffect != nil && receipts.EffectClaimDigest == digest {
					return nil
				}
				if delivery.Phase == "checking" && receipts.PendingEffect == nil {
					return nil
				}
			}
			return ErrRecoveryWorkerFenceLost
		})
	}}
}

func saveGuidedDeliveryTx(ctx context.Context, tx *gorm.DB, before model.BackupAssetRecoveryDelivery, phase string, receipts guidedReceipts, evidence string, publishedAt *time.Time, failure string, now time.Time) error {
	progress := guidedTracker(ctx).snapshot()
	if progress == nil {
		if registry, ok := ctx.Value(guidedProgressRegistryKey{}).(*GuidedProgressRegistry); ok {
			progress = registry.Snapshot(before.JobID)
		}
	}
	if progress != nil {
		receipts.Progress = progress
	}
	encoded, err := json.Marshal(receipts)
	if err != nil {
		return err
	}
	sealed, err := secure.EncryptIfNeeded(string(encoded))
	if err != nil {
		return err
	}
	updated := tx.WithContext(ctx).Model(&model.BackupAssetRecoveryDelivery{}).
		Where("job_id = ? AND revision = ? AND phase = ? AND intent_digest = ?", before.JobID, before.Revision, before.Phase, before.IntentDigest).
		Updates(map[string]any{"phase": phase, "revision": before.Revision + 1, "encrypted_execution_receipts": sealed,
			"publication_evidence_digest": evidence, "published_at": publishedAt, "failure_code": failure, "updated_at": now})
	if updated.Error != nil {
		return updated.Error
	}
	if updated.RowsAffected != 1 {
		return ErrRecoveryWorkerFenceLost
	}
	return nil
}

func guidedManifest(materialized ordinarySourceMaterialization) ([]recoverytarget.Item, error) {
	if !materialized.snapshot.guided || len(materialized.entriesByPlanItem) != len(materialized.snapshot.declarations) {
		return nil, ErrRecoveryWorkerFenceLost
	}
	items := map[string]recoverytarget.Item{"": {Path: "", Type: "directory"}}
	for _, declaration := range materialized.snapshot.declarations {
		entry, found := materialized.entriesByPlanItem[declaration.planItemID]
		if !found || declaration.operationKind != RecoveryOperationCreate ||
			!strings.HasPrefix(declaration.targetRelativeLocator, guidedPayloadPrefix) {
			return nil, ErrRecoveryWorkerFenceLost
		}
		name := strings.TrimPrefix(declaration.targetRelativeLocator, guidedPayloadPrefix)
		if !validTargetRelativeLocator(name) {
			return nil, ErrRecoveryWorkerFenceLost
		}
		item := recoverytarget.Item{Path: name}
		switch declaration.displayClass {
		case RecoveryDisplayClassRegular:
			if declaration.expectedPostBytes < 0 || !validDigest(entry.entry.ExpectedDigest) ||
				entry.entry.ExpectedDigest != declaration.expectedPostIdentityDigest {
				return nil, ErrRecoverySourceChanged
			}
			item.Type, item.Size, item.SHA256 = "regular", uint64(declaration.expectedPostBytes), entry.entry.ExpectedDigest
		case RecoveryDisplayClassDirectory:
			if entry.structural.Kind != TargetEntryDirectory || declaration.expectedPostBytes != 0 ||
				declaration.expectedPostIdentityDigest != recoveryStructuralIdentityDigest(TargetEntryDirectory, "") {
				return nil, ErrRecoverySourceChanged
			}
			item.Type = "directory"
		case RecoveryDisplayClassLink:
			if entry.structural.Kind != TargetEntrySymlink || declaration.expectedPostBytes != 0 ||
				declaration.expectedPostIdentityDigest != recoveryStructuralIdentityDigest(TargetEntrySymlink, entry.structural.LinkTarget) {
				return nil, ErrRecoverySourceChanged
			}
			item.Type, item.LinkTarget = "symlink", entry.structural.LinkTarget
		default:
			return nil, ErrRecoveryWorkerFenceLost
		}
		if previous, exists := items[name]; exists && (previous.Type != "directory" || item.Type != "directory") {
			return nil, ErrRecoveryWorkerFenceLost
		}
		items[name] = item
		for parent := path.Dir(name); parent != "."; parent = path.Dir(parent) {
			if previous, exists := items[parent]; exists && previous.Type != "directory" {
				return nil, ErrRecoveryWorkerFenceLost
			}
			items[parent] = recoverytarget.Item{Path: parent, Type: "directory"}
		}
	}
	manifest := make([]recoverytarget.Item, 0, len(items))
	for _, item := range items {
		manifest = append(manifest, item)
	}
	sort.Slice(manifest, func(i, j int) bool { return manifest[i].Path < manifest[j].Path })
	request := materialized.snapshot.guidedRequest
	maxID := recoverytarget.Identity{Device: ^uint64(0), Inode: ^uint64(0), MountID: ^uint64(0)}
	identities := recoverytarget.IdentitySet{Root: maxID, Parent: maxID}
	frame := recoverytarget.Request{Version: recoverytarget.SchemaVersion, Operation: "publish", JobID: request.JobID,
		Root: request.RootLocator, Parent: request.Parent, Name: request.Name, Expected: &identities,
		ExpectedWorkspaceMarkerSHA256: strings.Repeat("f", 64), ExpectedPayloadIdentity: &maxID, Items: manifest}
	encoded, err := json.Marshal(frame)
	if err != nil || len(encoded) > recoverytarget.MaxFrameBytes {
		return nil, ErrRecoveryWorkerUnavailable
	}
	if request.LaunchManifestDigest != "" {
		publishSize := len(encoded)
		frame.Items = nil
		publishEnvelope, err := json.Marshal(frame)
		if err != nil {
			return nil, ErrRecoveryWorkerUnavailable
		}
		frame.Operation, frame.ExpectedWorkspaceMarkerSHA256, frame.ExpectedPayloadIdentity = "launch", "", nil
		frame.ExpectedPublishedIdentity = &maxID
		frame.Launch = &recoverytarget.LaunchCommand{Action: "check", ManifestSHA256: request.LaunchManifestDigest,
			Service: strings.Repeat("x", 255), ImageID: "sha256:" + strings.Repeat("f", 64),
			NetworkID: strings.Repeat("f", 64), ContainerID: strings.Repeat("f", 64)}
		launchEnvelope, err := json.Marshal(frame)
		if err != nil || publishSize+len(launchEnvelope)-len(publishEnvelope) > recoverytarget.MaxFrameBytes {
			return nil, ErrRecoveryWorkerUnavailable
		}
	}
	return manifest, nil
}

func validateGuidedCompletedItems(facts recoveryAuthorityTargetFacts, materialized ordinarySourceMaterialization) error {
	if len(facts.items) == 0 || len(facts.items) != len(facts.rows) || len(facts.items) != len(materialized.entriesByPlanItem) {
		return ErrRecoveryWorkerFenceLost
	}
	for i, item := range facts.items {
		row := facts.rows[i]
		if item.Outcome != "succeeded" || item.FailureCategory != "" || row.operation.Kind != RecoveryOperationCreate ||
			item.VerifiedDigest != item.ExpectedPostIdentityDigest || item.VerifiedSize != item.ExpectedPostBytes ||
			item.PlanItemID == nil || !strings.HasPrefix(row.operation.TargetRelativeLocator, guidedPayloadPrefix) {
			return ErrRecoveryWorkerFenceLost
		}
		entry, found := materialized.entriesByPlanItem[*item.PlanItemID]
		if !found || entry.declaration.jobItemID != item.ID || entry.declaration.jobItemDigest != recoveryJobItemOperationDigest(item) ||
			entry.declaration.targetRelativeLocator != row.operation.TargetRelativeLocator {
			return ErrRecoveryWorkerFenceLost
		}
	}
	return nil
}

func guidedFailureCode(err error) (string, bool) {
	var failure GuidedDeliveryFailure
	var pointer *GuidedDeliveryFailure
	found := errors.As(err, &failure)
	if !found && errors.As(err, &pointer) && pointer != nil {
		failure, found = *pointer, true
	}
	if found {
		switch failure.Code {
		case "conflict", "source_drift", "unavailable", "invalid_request", "launch_failed", "insufficient_space":
			return failure.Code, false
		}
	}
	return "dispatch_unknown", true
}

func (coordinator *WorkerCoordinator) failGuidedDelivery(ctx context.Context, claim RecoveryWorkerClaim, request GuidedDeliveryRequest, code string, unknown bool) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(recoveryWorkerContext(ctx)), recoveryUnresolvedProjectionTimeout)
	defer cancel()
	return coordinator.guidedEffectTx(ctx, claim, &request, func(tx *gorm.DB, facts recoveryAuthorityTargetFacts, delivery model.BackupAssetRecoveryDelivery, _ GuidedDeliveryRequest) error {
		receipts, err := readGuidedReceipts(delivery)
		if err != nil {
			return err
		}
		phase := "failed"
		if unknown {
			phase = "unknown"
		}
		now := coordinator.now().UTC()
		if err := saveGuidedDeliveryTx(ctx, tx, delivery, phase, receipts, delivery.PublicationEvidenceDigest, delivery.PublishedAt, code, now); err != nil {
			return err
		}
		updated := tx.WithContext(ctx).Model(&model.BackupAssetRecoveryAttempt{}).
			Where("id = ? AND job_id = ? AND owner_id = ? AND fence = ? AND state = ? AND mutation_armed = ? AND lease_expires_at > ?",
				claim.AttemptID, claim.JobID, claim.WorkerID, claim.AttemptFence, AttemptStateRunning, true, now).
			Updates(map[string]any{"state": string(AttemptStateFailed), "closed_at": now, "updated_at": now})
		if updated.Error != nil {
			return updated.Error
		}
		if updated.RowsAffected != 1 {
			return ErrRecoveryWorkerFenceLost
		}
		if err := coordinator.sourceLeases.ReleaseTx(ctx, tx, claim.SourceFence); err != nil {
			return recoveryWorkerSourceError(err)
		}
		updated = tx.WithContext(ctx).Model(&model.BackupAssetRecoveryNodeLease{}).
			Where("id = ? AND job_id = ? AND attempt_id = ? AND owner_id = ? AND fence = ? AND state = ?",
				claim.NodeLeaseID, claim.JobID, claim.AttemptID, claim.WorkerID, claim.NodeFence, "active").
			Updates(map[string]any{"state": "released", "released_at": now, "updated_at": now})
		if updated.Error != nil {
			return updated.Error
		}
		if updated.RowsAffected != 1 {
			return ErrRecoveryWorkerFenceLost
		}
		updated = tx.WithContext(ctx).Model(&model.BackupAssetRecoveryJob{}).
			Where("id = ? AND state = ? AND transition_revision = ? AND workspace_phase = ? AND target_chain_revision = ?",
				claim.JobID, JobStateRunning, claim.TransitionRevision, facts.job.WorkspacePhase, facts.job.TargetChainRevision).
			Updates(map[string]any{"state": string(JobStateNeedsAttention), "failure_category": "guided_delivery_failed",
				"workspace_phase": string(WorkspacePhaseCleanupDue), "transition_revision": claim.TransitionRevision + 1, "updated_at": now})
		if updated.Error != nil {
			return updated.Error
		}
		if updated.RowsAffected != 1 {
			return ErrRecoveryWorkerFenceLost
		}
		return nil
	})
}

// SettleExpiredGuidedJobs closes expired jobs even while all worker slots are busy.
func (coordinator *WorkerCoordinator) SettleExpiredGuidedJobs(ctx context.Context) error {
	if coordinator == nil || coordinator.db == nil || coordinator.now == nil {
		return ErrInvalidRecoveryWorker
	}
	return coordinator.settleExpiredGuidedJobs(recoveryWorkerContext(ctx))
}

// settleExpiredGuidedJobs only changes durable metadata; it never dispatches.
func (coordinator *WorkerCoordinator) settleExpiredGuidedJobs(ctx context.Context) error {
	var ids []string
	err := coordinator.db.WithContext(ctx).Table("backup_asset_recovery_jobs AS j").Select("j.id").
		Joins("JOIN backup_asset_recovery_deliveries AS d ON d.job_id = j.id").
		Joins("JOIN recovery_point_leases AS s ON s.owner_id = j.id AND s.holder_type = ?", backupasset.LeaseHolderRecoveryJob).
		Where("j.state IN ? AND s.status IN ? AND s.absolute_deadline <= ?",
			[]string{string(JobStateQueued), string(JobStateRunning)},
			[]string{string(backupasset.LeaseActive), string(backupasset.LeaseExpired)}, coordinator.now().UTC()).
		Order("s.absolute_deadline ASC, j.id ASC").Limit(coordinator.scanLimit).Pluck("j.id", &ids).Error
	if err != nil {
		return err
	}
	for _, id := range ids {
		if err := coordinator.settleExpiredGuidedJob(ctx, id); err != nil && !errors.Is(err, errRecoveryWorkerClaimConflict) {
			return err
		}
	}
	return nil
}

func (coordinator *WorkerCoordinator) settleExpiredGuidedJob(ctx context.Context, jobID string) error {
	var outcome JobState
	err := coordinator.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		locked := tx.WithContext(ctx).Clauses(clause.Locking{Strength: clause.LockingStrengthUpdate}).Session(&gorm.Session{})
		var reference struct{ PlanID string }
		loaded := locked.Model(&model.BackupAssetRecoveryJob{}).Select("plan_id").Where("id = ?", jobID).Find(&reference)
		if loaded.Error != nil {
			return loaded.Error
		}
		if loaded.RowsAffected != 1 {
			return errRecoveryWorkerClaimConflict
		}
		var plan model.BackupAssetRecoveryPlan
		loaded = locked.Where("id = ?", reference.PlanID).Find(&plan)
		if loaded.Error != nil {
			return loaded.Error
		}
		if loaded.RowsAffected != 1 || plan.Endpoint != GuidedPlanEndpoint {
			return errRecoveryWorkerClaimConflict
		}
		var job model.BackupAssetRecoveryJob
		loaded = locked.Where("id = ? AND plan_id = ?", jobID, plan.ID).Find(&job)
		if loaded.Error != nil {
			return loaded.Error
		}
		if loaded.RowsAffected != 1 || (job.State != string(JobStateQueued) && job.State != string(JobStateRunning)) ||
			job.TransitionRevision == 0 || job.TransitionRevision >= math.MaxInt64 {
			return errRecoveryWorkerClaimConflict
		}
		delivery, guided, err := loadGuidedDeliveryTx(ctx, tx, plan, job)
		if err != nil {
			return err
		}
		if !guided {
			return errRecoveryWorkerClaimConflict
		}
		receipts, err := readGuidedReceipts(delivery)
		if err != nil {
			return err
		}
		var attempt model.BackupAssetRecoveryAttempt
		loaded = locked.Where("job_id = ? AND state IN ?", job.ID,
			[]string{string(AttemptStateClaimed), string(AttemptStateRunning)}).Find(&attempt)
		if loaded.Error != nil {
			return loaded.Error
		}
		if loaded.RowsAffected != 1 || attempt.Fence == 0 {
			return errRecoveryWorkerClaimConflict
		}
		var source model.RecoveryPointLease
		loaded = locked.Where("recovery_point_id = ? AND holder_type = ? AND owner_id = ? AND attempt_id = ? AND status IN ?",
			plan.RecoveryPointID, backupasset.LeaseHolderRecoveryJob, job.ID, attempt.ID,
			[]string{string(backupasset.LeaseActive), string(backupasset.LeaseExpired)}).Find(&source)
		if loaded.Error != nil {
			return loaded.Error
		}
		if loaded.RowsAffected != 1 {
			return errRecoveryWorkerClaimConflict
		}
		var grant model.BackupAssetRecoveryGrant
		loaded = locked.Where("id = ? AND plan_id = ?", job.AuthorityGrantID, plan.ID).Find(&grant)
		if loaded.Error != nil {
			return loaded.Error
		}
		if loaded.RowsAffected != 1 {
			return errRecoveryWorkerClaimConflict
		}
		if grant.EncryptedReason == guidedAdmissionReason &&
			(grant.BindingDigest != job.AuthorityBindingDigest || grant.ConsumedAt == nil ||
				!grant.ConsumedAt.Equal(job.AuthorityConsumedAt) || !grant.ConsumedAt.Equal(job.CreatedAt) ||
				grant.BindingDigest != guidedAdmissionDeadlineDigest(plan, grant.GrantHash, source.AbsoluteDeadline)) {
			return errRecoveryWorkerClaimConflict
		}
		now := coordinator.now().UTC()
		if source.AbsoluteDeadline.IsZero() || now.Before(source.AbsoluteDeadline.UTC()) {
			return errRecoveryWorkerClaimConflict
		}
		var node model.BackupAssetRecoveryNodeLease
		loaded = locked.Where("job_id = ? AND attempt_id = ? AND state IN ?", job.ID, attempt.ID, []string{"active", "expired"}).Find(&node)
		if loaded.Error != nil {
			return loaded.Error
		}
		if loaded.RowsAffected != 1 || node.NodeID != job.TargetNodeID || node.HolderKind != "recovery_job" ||
			node.OwnerID != attempt.OwnerID || node.Fence != attempt.Fence {
			return errRecoveryWorkerClaimConflict
		}
		phase, code := "failed", "execution_timeout"
		if (receipts.PrepareDispatched && receipts.Payload == nil) ||
			(receipts.PublishDispatched && receipts.Publication == nil) || receipts.PendingEffect != nil {
			phase, code = "unknown", "dispatch_unknown"
		}
		if err := saveGuidedDeliveryTx(ctx, tx, delivery, phase, receipts, delivery.PublicationEvidenceDigest, delivery.PublishedAt, code, now); err != nil {
			return err
		}
		updated := tx.WithContext(ctx).Model(&model.BackupAssetRecoveryAttempt{}).
			Where("id = ? AND job_id = ? AND owner_id = ? AND fence = ? AND state = ?", attempt.ID, job.ID, attempt.OwnerID, attempt.Fence, attempt.State).
			Updates(map[string]any{"state": string(AttemptStateFailed), "closed_at": now, "updated_at": now})
		if updated.Error != nil {
			return updated.Error
		}
		if updated.RowsAffected != 1 {
			return errRecoveryWorkerClaimConflict
		}
		if source.Status == string(backupasset.LeaseActive) {
			updated = tx.WithContext(ctx).Model(&model.RecoveryPointLease{}).
				Where("id = ? AND recovery_point_id = ? AND holder_type = ? AND owner_id = ? AND attempt_id = ? AND fence_token = ? AND status = ?",
					source.ID, source.RecoveryPointID, source.HolderType, source.OwnerID, source.AttemptID, source.FenceToken, backupasset.LeaseActive).
				Updates(map[string]any{"status": backupasset.LeaseReleased, "released_at": now, "updated_at": now})
			if updated.Error != nil {
				return updated.Error
			}
			if updated.RowsAffected != 1 {
				return errRecoveryWorkerClaimConflict
			}
		}
		if node.State == "active" {
			updated = tx.WithContext(ctx).Model(&model.BackupAssetRecoveryNodeLease{}).
				Where("id = ? AND job_id = ? AND node_id = ? AND holder_kind = ? AND attempt_id = ? AND owner_id = ? AND fence = ? AND state = ?",
					node.ID, job.ID, node.NodeID, node.HolderKind, attempt.ID, attempt.OwnerID, attempt.Fence, "active").
				Updates(map[string]any{"state": "released", "released_at": now, "updated_at": now})
			if updated.Error != nil {
				return updated.Error
			}
			if updated.RowsAffected != 1 {
				return errRecoveryWorkerClaimConflict
			}
		}
		outcome = JobStateFailed
		workspace := job.WorkspacePhase
		if attempt.MutationArmed || WorkspacePhase(workspace) != WorkspacePhaseNone {
			outcome = JobStateNeedsAttention
			if WorkspacePhase(workspace) != WorkspacePhaseNone {
				workspace = string(WorkspacePhaseCleanupDue)
			}
		}
		if job.State == string(JobStateQueued) {
			if job.TransitionRevision >= math.MaxInt64-1 {
				return ErrRecoveryWorkerFenceLost
			}
			updated = tx.WithContext(ctx).Model(&model.BackupAssetRecoveryJob{}).
				Where("id = ? AND state = ? AND transition_revision = ?", job.ID, job.State, job.TransitionRevision).
				Updates(map[string]any{"state": string(JobStateRunning), "transition_revision": job.TransitionRevision + 1, "updated_at": now})
			if updated.Error != nil {
				return updated.Error
			}
			if updated.RowsAffected != 1 {
				return errRecoveryWorkerClaimConflict
			}
			job.State = string(JobStateRunning)
			job.TransitionRevision++
		}
		updated = tx.WithContext(ctx).Model(&model.BackupAssetRecoveryJob{}).
			Where("id = ? AND state = ? AND transition_revision = ? AND workspace_phase = ?", job.ID, job.State, job.TransitionRevision, job.WorkspacePhase).
			Updates(map[string]any{"state": string(outcome), "failure_category": "guided_delivery_failed", "workspace_phase": workspace,
				"transition_revision": job.TransitionRevision + 1, "updated_at": now})
		if updated.Error != nil {
			return updated.Error
		}
		if updated.RowsAffected != 1 {
			return errRecoveryWorkerClaimConflict
		}
		if coordinator.now().UTC().Before(now) {
			return ErrRecoveryWorkerFenceLost
		}
		return nil
	})
	if err == nil {
		coordinator.observeJobOutcome(ctx, jobID, outcome)
	}
	return err
}

func (coordinator *WorkerCoordinator) guidedReadState(ctx context.Context, claim RecoveryWorkerClaim) (GuidedDeliveryRequest, model.BackupAssetRecoveryDelivery, guidedReceipts, error) {
	var request GuidedDeliveryRequest
	var delivery model.BackupAssetRecoveryDelivery
	var receipts guidedReceipts
	err := coordinator.guidedEffectTx(ctx, claim, nil, func(_ *gorm.DB, _ recoveryAuthorityTargetFacts, current model.BackupAssetRecoveryDelivery, bound GuidedDeliveryRequest) error {
		var err error
		receipts, err = readGuidedReceipts(current)
		request, delivery = bound, current
		return err
	})
	return request, delivery, receipts, err
}

func (coordinator *WorkerCoordinator) prepareGuidedPayload(ctx context.Context, claim RecoveryWorkerClaim, markerSHA256 string) error {
	if coordinator.guidedDelivery == nil {
		return ErrRecoveryWorkerUnavailable
	}
	request, delivery, receipts, err := coordinator.guidedReadState(ctx, claim)
	if err != nil {
		return err
	}
	if delivery.Phase != "awaiting_files" {
		return ErrRecoveryWorkerFenceLost
	}
	if receipts.Payload != nil {
		if !receipts.PrepareDispatched || receipts.Inspection == nil || !guidedInspectionValid(*receipts.Inspection) ||
			!validDigest(receipts.MarkerSHA256) || !guidedIdentityValid(receipts.Payload.Identity) ||
			(markerSHA256 != "" && markerSHA256 != receipts.MarkerSHA256) {
			return ErrRecoveryWorkerFenceLost
		}
		permit := coordinator.guidedPermit(claim, request, "prepare_resume")
		if err := permit.Validate(ctx, request); err != nil {
			return err
		}
		expected := *receipts.Payload
		expected.MarkerSHA256 = receipts.MarkerSHA256
		observed, err := coordinator.guidedDelivery.Prepare(ctx, permit, request, *receipts.Inspection, receipts.MarkerSHA256, &expected)
		if err != nil {
			return err
		}
		if observed.Identity != expected.Identity {
			return ErrRecoveryTargetChanged
		}
		return nil
	}
	if receipts.PrepareDispatched {
		if err := coordinator.failGuidedDelivery(ctx, claim, request, "dispatch_unknown", true); err != nil {
			return err
		}
		return ErrGuidedDeliveryUnknown
	}
	if !validDigest(markerSHA256) {
		return ErrRecoveryWorkerFenceLost
	}
	permit := coordinator.guidedPermit(claim, request, "inspect")
	if err := permit.Validate(ctx, request); err != nil {
		return err
	}
	inspection, err := coordinator.guidedDelivery.Inspect(ctx, permit, request)
	if err != nil || !guidedInspectionValid(inspection) {
		if err == nil {
			err = GuidedDeliveryFailure{Code: "unavailable"}
		}
		code, unknown := guidedFailureCode(err)
		if unknown {
			code = "unavailable" // Inspection is read-only; there is no ambiguous mutation.
		}
		if failed := coordinator.failGuidedDelivery(ctx, claim, request, code, false); failed != nil {
			return failed
		}
		return err
	}
	if inspection.AvailableBytes < request.RequiredBytes {
		if err := coordinator.failGuidedDelivery(ctx, claim, request, "insufficient_space", false); err != nil {
			return err
		}
		return GuidedDeliveryFailure{Code: "insufficient_space"}
	}
	err = coordinator.guidedEffectTx(ctx, claim, &request, func(tx *gorm.DB, _ recoveryAuthorityTargetFacts, current model.BackupAssetRecoveryDelivery, _ GuidedDeliveryRequest) error {
		stored, err := readGuidedReceipts(current)
		if err != nil {
			return err
		}
		if current.Phase != "awaiting_files" || stored.PrepareDispatched || stored.Payload != nil {
			return ErrRecoveryWorkerFenceLost
		}
		stored.Inspection, stored.MarkerSHA256, stored.PrepareDispatched = &inspection, markerSHA256, true
		stored.PrepareClaimDigest = guidedDispatchClaimDigest(claim, request)
		return saveGuidedDeliveryTx(ctx, tx, current, current.Phase, stored, "", nil, "", coordinator.now().UTC())
	})
	if err != nil {
		return err
	}
	permit = coordinator.guidedPermit(claim, request, "prepare")
	if err := permit.Validate(ctx, request); err != nil {
		return err
	}
	payload, callErr := coordinator.guidedDelivery.Prepare(ctx, permit, request, inspection, markerSHA256, nil)
	if callErr != nil || !guidedIdentityValid(payload.Identity) {
		code, unknown := guidedFailureCode(callErr)
		if failed := coordinator.failGuidedDelivery(ctx, claim, request, code, unknown); failed != nil {
			return failed
		}
		if unknown {
			return ErrGuidedDeliveryUnknown
		}
		return callErr
	}
	payload.MarkerSHA256 = markerSHA256
	return coordinator.guidedEffectTx(ctx, claim, &request, func(tx *gorm.DB, _ recoveryAuthorityTargetFacts, current model.BackupAssetRecoveryDelivery, _ GuidedDeliveryRequest) error {
		stored, err := readGuidedReceipts(current)
		if err != nil {
			return err
		}
		if current.Phase != "awaiting_files" || !stored.PrepareDispatched || stored.Payload != nil ||
			stored.MarkerSHA256 != markerSHA256 || stored.Inspection == nil || *stored.Inspection != inspection {
			return ErrRecoveryWorkerFenceLost
		}
		stored.Payload = &payload
		return saveGuidedDeliveryTx(ctx, tx, current, current.Phase, stored, "", nil, "", coordinator.now().UTC())
	})
}

func (coordinator *WorkerCoordinator) validateGuidedItemsTx(ctx context.Context, tx *gorm.DB, facts recoveryAuthorityTargetFacts, materialized ordinarySourceMaterialization) error {
	if err := validateGuidedCompletedItems(facts, materialized); err != nil {
		return err
	}
	materials := make(map[int]backupasset.DomainKeyMaterial)
	defer func() {
		for _, material := range materials {
			clear(material.Key)
		}
	}()
	for i := range facts.items {
		if _, _, err := coordinator.validateDurableRecoveryItem(ctx, tx, facts.plan, facts.job, facts.items[i], facts.rows[i], i, materials); err != nil {
			return err
		}
	}
	return nil
}

func guidedManifestTotals(manifest []recoverytarget.Item) (uint64, uint64, error) {
	var total uint64
	for _, item := range manifest {
		if item.Type == "regular" {
			if ^uint64(0)-total < item.Size {
				return 0, 0, ErrRecoveryWorkerFenceLost
			}
			total += item.Size
		}
	}
	return uint64(len(manifest)), total, nil
}

func validGuidedEffect(effect GuidedLaunchEffect) bool {
	if !validDigest(effect.EffectID) || !validBoundedOpaque(effect.Service, 255) || strings.ContainsRune(effect.Service, '\x00') {
		return false
	}
	if effect.Kind == GuidedLaunchStart {
		if !validGuidedBindIdentities(effect.BindIdentities) {
			return false
		}
	} else if effect.BindIdentities != nil {
		return false
	}
	switch effect.Kind {
	case GuidedLaunchResolveImage, GuidedLaunchCreateNetwork:
		return effect.ImageID == "" && effect.NetworkID == "" && effect.ContainerID == ""
	case GuidedLaunchCreateContainer:
		return strings.HasPrefix(effect.ImageID, "sha256:") && validDigest(strings.TrimPrefix(effect.ImageID, "sha256:")) && validDigest(effect.NetworkID) && effect.ContainerID == ""
	case GuidedLaunchConnect:
		return effect.ImageID == "" && validDigest(effect.NetworkID) && validDigest(effect.ContainerID)
	case GuidedLaunchStart:
		return effect.ImageID == "" && effect.NetworkID == "" && validDigest(effect.ContainerID)
	default:
		return false
	}
}

func validGuidedBindIdentities(identities []recoverytarget.Identity) bool {
	if identities == nil {
		return false
	}
	for _, identity := range identities {
		if !guidedIdentityValid(identity) {
			return false
		}
	}
	return true
}

func sameGuidedBindIdentities(left, right []recoverytarget.Identity) bool {
	if left == nil || right == nil || len(left) != len(right) {
		return false
	}
	for i := range left {
		if left[i] != right[i] {
			return false
		}
	}
	return true
}

func sameGuidedEffect(left, right GuidedLaunchEffect) bool {
	return left.Kind == right.Kind && left.Service == right.Service && left.EffectID == right.EffectID &&
		left.ImageID == right.ImageID && left.NetworkID == right.NetworkID && left.ContainerID == right.ContainerID &&
		((left.BindIdentities == nil && right.BindIdentities == nil) || sameGuidedBindIdentities(left.BindIdentities, right.BindIdentities))
}

func guidedEffectHasLineage(effect GuidedLaunchEffect, receipts []GuidedLaunchEffectReceipt) bool {
	image, network, container := false, false, false
	for _, prior := range receipts {
		if prior.Effect.EffectID == effect.EffectID || (prior.Effect.Kind == effect.Kind && prior.Effect.Service == effect.Service) {
			return false
		}
		image = image || (prior.Effect.Kind == GuidedLaunchResolveImage && prior.Effect.Service == effect.Service && prior.ResourceID == effect.ImageID)
		network = network || (prior.Effect.Kind == GuidedLaunchCreateNetwork && prior.ResourceID == effect.NetworkID)
		container = container || (prior.Effect.Kind == GuidedLaunchCreateContainer && prior.Effect.Service == effect.Service && prior.ResourceID == effect.ContainerID &&
			(effect.Kind != GuidedLaunchStart || sameGuidedBindIdentities(prior.BindIdentities, effect.BindIdentities)))
	}
	switch effect.Kind {
	case GuidedLaunchCreateContainer:
		return image && network
	case GuidedLaunchConnect:
		return network && container
	case GuidedLaunchStart:
		return container
	default:
		return true
	}
}

func guidedLaunchCallbacks(coordinator *WorkerCoordinator, claim RecoveryWorkerClaim, request GuidedDeliveryRequest) GuidedLaunchCallbacks {
	return GuidedLaunchCallbacks{
		BeginEffect: func(ctx context.Context, effect GuidedLaunchEffect) error {
			if !validGuidedEffect(effect) {
				return ErrRecoveryWorkerFenceLost
			}
			return coordinator.guidedEffectTx(ctx, claim, &request, func(tx *gorm.DB, _ recoveryAuthorityTargetFacts, delivery model.BackupAssetRecoveryDelivery, _ GuidedDeliveryRequest) error {
				receipts, err := readGuidedReceipts(delivery)
				if err != nil {
					return err
				}
				if delivery.Phase != "starting" || receipts.PendingEffect != nil || receipts.Publication == nil {
					return ErrRecoveryWorkerFenceLost
				}
				if !guidedEffectHasLineage(effect, receipts.Effects) {
					return ErrRecoveryWorkerFenceLost
				}
				receipts.PendingEffect, receipts.EffectClaimDigest = &effect, guidedDispatchClaimDigest(claim, request)
				return saveGuidedDeliveryTx(ctx, tx, delivery, delivery.Phase, receipts, delivery.PublicationEvidenceDigest, delivery.PublishedAt, "", coordinator.now().UTC())
			})
		},
		RecordReceipt: func(ctx context.Context, receipt GuidedLaunchEffectReceipt) error {
			if !validGuidedEffect(receipt.Effect) {
				return ErrRecoveryWorkerFenceLost
			}
			if receipt.Effect.Kind == GuidedLaunchCreateContainer {
				if !validGuidedBindIdentities(receipt.BindIdentities) {
					return ErrRecoveryWorkerFenceLost
				}
			} else if receipt.BindIdentities != nil {
				return ErrRecoveryWorkerFenceLost
			}
			switch receipt.Effect.Kind {
			case GuidedLaunchResolveImage:
				if !strings.HasPrefix(receipt.ResourceID, "sha256:") || !validDigest(strings.TrimPrefix(receipt.ResourceID, "sha256:")) {
					return ErrRecoveryWorkerFenceLost
				}
			case GuidedLaunchCreateNetwork, GuidedLaunchCreateContainer:
				if !validDigest(receipt.ResourceID) {
					return ErrRecoveryWorkerFenceLost
				}
			case GuidedLaunchConnect, GuidedLaunchStart:
				if receipt.ResourceID != receipt.Effect.ContainerID {
					return ErrRecoveryWorkerFenceLost
				}
			}
			return coordinator.guidedEffectTx(ctx, claim, &request, func(tx *gorm.DB, _ recoveryAuthorityTargetFacts, delivery model.BackupAssetRecoveryDelivery, _ GuidedDeliveryRequest) error {
				receipts, err := readGuidedReceipts(delivery)
				if err != nil {
					return err
				}
				if delivery.Phase != "starting" || receipts.PendingEffect == nil || !sameGuidedEffect(*receipts.PendingEffect, receipt.Effect) ||
					receipts.EffectClaimDigest != guidedDispatchClaimDigest(claim, request) {
					return ErrRecoveryWorkerFenceLost
				}
				if receipt.Effect.Kind == GuidedLaunchStart {
					found := false
					for _, prior := range receipts.Effects {
						if prior.Effect.Kind == GuidedLaunchCreateContainer && prior.Effect.Service == receipt.Effect.Service && prior.ResourceID == receipt.ResourceID {
							found = true
						}
					}
					if !found {
						return ErrRecoveryWorkerFenceLost
					}
				}
				receipts.Effects = append(receipts.Effects, receipt)
				receipts.PendingEffect, receipts.EffectClaimDigest = nil, ""
				return saveGuidedDeliveryTx(ctx, tx, delivery, delivery.Phase, receipts, delivery.PublicationEvidenceDigest, delivery.PublishedAt, "", coordinator.now().UTC())
			})
		},
		BeginChecking: func(ctx context.Context) error {
			guidedStage(ctx, "checking")
			return coordinator.guidedEffectTx(ctx, claim, &request, func(tx *gorm.DB, _ recoveryAuthorityTargetFacts, delivery model.BackupAssetRecoveryDelivery, _ GuidedDeliveryRequest) error {
				receipts, err := readGuidedReceipts(delivery)
				if err != nil {
					return err
				}
				if delivery.Phase != "starting" || receipts.PendingEffect != nil {
					return ErrRecoveryWorkerFenceLost
				}
				started := false
				for _, receipt := range receipts.Effects {
					if receipt.Effect.Kind == GuidedLaunchStart {
						started = true
					}
				}
				if !started {
					return ErrRecoveryWorkerFenceLost
				}
				return saveGuidedDeliveryTx(ctx, tx, delivery, "checking", receipts, delivery.PublicationEvidenceDigest, delivery.PublishedAt, "", coordinator.now().UTC())
			})
		},
	}
}

func guidedReadinessValid(outcome GuidedLaunchOutcome, request GuidedDeliveryRequest, receipts guidedReceipts) bool {
	if outcome.ManifestDigest != request.LaunchManifestDigest || len(outcome.Services) == 0 || receipts.PendingEffect != nil {
		return false
	}
	seen := make(map[string]bool, len(outcome.Services))
	for _, service := range outcome.Services {
		if !service.Ready || seen[service.Service] {
			return false
		}
		seen[service.Service] = true
		found := false
		for _, receipt := range receipts.Effects {
			if receipt.Effect.Kind == GuidedLaunchStart && receipt.Effect.Service == service.Service && receipt.ResourceID == service.ContainerID {
				found = true
			}
		}
		if !found {
			return false
		}
	}
	for _, receipt := range receipts.Effects {
		if receipt.Effect.Kind == GuidedLaunchStart && !seen[receipt.Effect.Service] {
			return false
		}
	}
	return true
}

func guidedPublicationEvidence(request GuidedDeliveryRequest, dispatchDigest string, inspection GuidedDeliveryInspection, payload GuidedPayloadReceipt, receipt GuidedPublicationReceipt, manifest []recoverytarget.Item) (string, error) {
	if !validDigest(dispatchDigest) {
		return "", ErrRecoveryWorkerFenceLost
	}
	frame := recoverytarget.Request{Version: recoverytarget.SchemaVersion, Operation: "publish", JobID: request.JobID,
		Root: request.RootLocator, Parent: request.Parent, Name: request.Name, Expected: &inspection.Identity,
		ExpectedWorkspaceMarkerSHA256: payload.MarkerSHA256, ExpectedPayloadIdentity: &payload.Identity, Items: manifest}
	encoded, err := json.Marshal(frame)
	if err != nil || len(encoded) > recoverytarget.MaxFrameBytes {
		return "", ErrRecoveryWorkerUnavailable
	}
	result, err := json.Marshal(receipt)
	if err != nil {
		return "", err
	}
	return framedDigest("xirang/recovery/guided-publication/v1", request.IntentDigest, dispatchDigest, string(encoded), string(result)), nil
}

func (coordinator *WorkerCoordinator) finalizeGuidedDelivery(ctx context.Context, claim RecoveryWorkerClaim, materialized ordinarySourceMaterialization, manifest []recoverytarget.Item) error {
	guidedStage(ctx, "publishing")
	if coordinator.guidedDelivery == nil {
		return ErrRecoveryWorkerUnavailable
	}
	request, delivery, receipts, err := coordinator.guidedReadState(ctx, claim)
	if err != nil {
		return err
	}
	if receipts.Payload == nil || receipts.Inspection == nil || !guidedInspectionValid(*receipts.Inspection) ||
		!guidedIdentityValid(receipts.Payload.Identity) || !validDigest(receipts.MarkerSHA256) {
		return ErrRecoveryWorkerFenceLost
	}
	receipts.Payload.MarkerSHA256 = receipts.MarkerSHA256
	count, bytes, err := guidedManifestTotals(manifest)
	if err != nil {
		return err
	}
	switch delivery.Phase {
	case "awaiting_files":
		if receipts.PublishDispatched || receipts.Publication != nil {
			return ErrRecoveryWorkerFenceLost
		}
		// Encode before the durable dispatch so an oversized request has no side effect.
		if _, err := guidedPublicationEvidence(request, guidedDispatchClaimDigest(claim, request), *receipts.Inspection, *receipts.Payload, GuidedPublicationReceipt{}, manifest); err != nil {
			return err
		}
		err = coordinator.guidedEffectTx(ctx, claim, &request, func(tx *gorm.DB, facts recoveryAuthorityTargetFacts, current model.BackupAssetRecoveryDelivery, _ GuidedDeliveryRequest) error {
			if err := coordinator.validateGuidedItemsTx(ctx, tx, facts, materialized); err != nil {
				return err
			}
			stored, err := readGuidedReceipts(current)
			if err != nil {
				return err
			}
			if current.Phase != "awaiting_files" || stored.PublishDispatched || stored.Payload == nil || stored.Inspection == nil ||
				*stored.Inspection != *receipts.Inspection || stored.Payload.Identity != receipts.Payload.Identity || stored.MarkerSHA256 != receipts.MarkerSHA256 {
				return ErrRecoveryWorkerFenceLost
			}
			stored.PublishDispatched = true
			stored.PublishClaimDigest = guidedDispatchClaimDigest(claim, request)
			return saveGuidedDeliveryTx(ctx, tx, current, "publishing", stored, "", nil, "", coordinator.now().UTC())
		})
		if err != nil {
			return err
		}
		permit := coordinator.guidedPermit(claim, request, "publish")
		if err := permit.Validate(ctx, request); err != nil {
			return err
		}
		publication, callErr := coordinator.guidedDelivery.Publish(ctx, permit, request, *receipts.Inspection, *receipts.Payload, manifest)
		if callErr != nil || publication.Identity != receipts.Payload.Identity || publication.ItemCount != count || publication.LogicalBytes != bytes {
			code, unknown := guidedFailureCode(callErr)
			if failed := coordinator.failGuidedDelivery(ctx, claim, request, code, unknown); failed != nil {
				return failed
			}
			if unknown {
				return ErrGuidedDeliveryUnknown
			}
			return callErr
		}
		evidence, err := guidedPublicationEvidence(request, guidedDispatchClaimDigest(claim, request), *receipts.Inspection, *receipts.Payload, publication, manifest)
		if err != nil {
			return err
		}
		err = coordinator.guidedEffectTx(ctx, claim, &request, func(tx *gorm.DB, facts recoveryAuthorityTargetFacts, current model.BackupAssetRecoveryDelivery, _ GuidedDeliveryRequest) error {
			if err := coordinator.validateGuidedItemsTx(ctx, tx, facts, materialized); err != nil {
				return err
			}
			stored, err := readGuidedReceipts(current)
			if err != nil {
				return err
			}
			if current.Phase != "publishing" || !stored.PublishDispatched || stored.Publication != nil || stored.PublishClaimDigest != guidedDispatchClaimDigest(claim, request) {
				return ErrRecoveryWorkerFenceLost
			}
			stored.Publication = &publication
			now := coordinator.now().UTC()
			return saveGuidedDeliveryTx(ctx, tx, current, "published", stored, evidence, &now, "", now)
		})
		if err != nil {
			return err
		}
		request, delivery, receipts, err = coordinator.guidedReadState(ctx, claim)
		if err != nil {
			return err
		}
	case "publishing", "starting", "checking":
		if err := coordinator.failGuidedDelivery(ctx, claim, request, "dispatch_unknown", true); err != nil {
			return err
		}
		return ErrGuidedDeliveryUnknown
	}
	if delivery.Phase != "published" || receipts.Publication == nil || receipts.Payload == nil || receipts.Inspection == nil ||
		delivery.PublishedAt == nil || !validDigest(delivery.PublicationEvidenceDigest) {
		return ErrRecoveryWorkerFenceLost
	}
	receipts.Payload.MarkerSHA256 = receipts.MarkerSHA256
	evidence, err := guidedPublicationEvidence(request, receipts.PublishClaimDigest, *receipts.Inspection, *receipts.Payload, *receipts.Publication, manifest)
	if err != nil || evidence != delivery.PublicationEvidenceDigest || receipts.Publication.Identity != receipts.Payload.Identity ||
		receipts.Publication.ItemCount != count || receipts.Publication.LogicalBytes != bytes {
		return ErrRecoveryWorkerFenceLost
	}
	if request.LaunchManifestDigest != "" {
		guidedStage(ctx, "starting")
		err = coordinator.guidedEffectTx(ctx, claim, &request, func(tx *gorm.DB, facts recoveryAuthorityTargetFacts, current model.BackupAssetRecoveryDelivery, _ GuidedDeliveryRequest) error {
			if err := coordinator.validateGuidedItemsTx(ctx, tx, facts, materialized); err != nil {
				return err
			}
			stored, err := readGuidedReceipts(current)
			if err != nil {
				return err
			}
			if current.Phase != "published" || stored.Publication == nil || current.PublicationEvidenceDigest != evidence {
				return ErrRecoveryWorkerFenceLost
			}
			return saveGuidedDeliveryTx(ctx, tx, current, "starting", stored, evidence, current.PublishedAt, "", coordinator.now().UTC())
		})
		if err != nil {
			return err
		}
		permit := coordinator.guidedPermit(claim, request, "launch")
		outcome, callErr := coordinator.guidedDelivery.Launch(ctx, permit, request, *receipts.Inspection, *receipts.Publication, manifest, guidedLaunchCallbacks(coordinator, claim, request))
		if callErr != nil {
			code, unknown := guidedFailureCode(callErr)
			if failed := coordinator.failGuidedDelivery(ctx, claim, request, code, unknown); failed != nil {
				return failed
			}
			if unknown {
				return ErrGuidedDeliveryUnknown
			}
			return callErr
		}
		_, current, currentReceipts, readErr := coordinator.guidedReadState(ctx, claim)
		if readErr != nil {
			return readErr
		}
		if current.Phase != "checking" || !guidedReadinessValid(outcome, request, currentReceipts) {
			if err := coordinator.failGuidedDelivery(ctx, claim, request, "launch_failed", false); err != nil {
				return err
			}
			return GuidedDeliveryFailure{Code: "launch_failed"}
		}
		return coordinator.completeGuidedDelivery(ctx, claim, request, materialized, evidence, &outcome)
	}
	return coordinator.completeGuidedDelivery(ctx, claim, request, materialized, evidence, nil)
}

func (coordinator *WorkerCoordinator) completeGuidedDelivery(ctx context.Context, claim RecoveryWorkerClaim, request GuidedDeliveryRequest, materialized ordinarySourceMaterialization, evidence string, outcome *GuidedLaunchOutcome) error {
	err := coordinator.guidedEffectTx(ctx, claim, &request, func(tx *gorm.DB, facts recoveryAuthorityTargetFacts, delivery model.BackupAssetRecoveryDelivery, _ GuidedDeliveryRequest) error {
		if err := coordinator.validateGuidedItemsTx(ctx, tx, facts, materialized); err != nil {
			return err
		}
		receipts, err := readGuidedReceipts(delivery)
		if err != nil {
			return err
		}
		if delivery.PublicationEvidenceDigest != evidence || delivery.PublishedAt == nil || receipts.Publication == nil {
			return ErrRecoveryWorkerFenceLost
		}
		if outcome == nil {
			if delivery.Phase != "published" || request.LaunchManifestDigest != "" {
				return ErrRecoveryWorkerFenceLost
			}
		} else if delivery.Phase != "checking" || !guidedReadinessValid(*outcome, request, receipts) {
			return ErrRecoveryWorkerFenceLost
		}
		now := coordinator.now().UTC()
		if err := saveGuidedDeliveryTx(ctx, tx, delivery, "succeeded", receipts, evidence, delivery.PublishedAt, "", now); err != nil {
			return err
		}
		return coordinator.completeOrdinaryRecoveryJobTx(ctx, tx, claim, facts.job, facts.job.TargetChainRevision, now)
	})
	if err == nil {
		coordinator.observeJobOutcome(ctx, claim.JobID, JobStateSucceeded)
	}
	return err
}
