package recovery

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"net"
	"path"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/backupasset/provider"
	"xirang/backend/internal/backupasset/recoverydocker"
	"xirang/backend/internal/backupasset/recoverylaunch"
	"xirang/backend/internal/backupasset/recoverytarget"
	"xirang/backend/internal/logger"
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
	DatabaseNodeID                                                uint                    `json:"-"`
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
	Management                                                    string                  `json:"-"`
}

func (GuidedDeliveryRequest) String() string           { return "GuidedDeliveryRequest{redacted}" }
func (request GuidedDeliveryRequest) GoString() string { return request.String() }

// GuidedDeliveryPermit checks both the exact request and the live source,
// node and attempt fences. Adapters must validate immediately before every
// remote dispatch; holding the value does not extend a lease.
type GuidedDeliveryPermit struct {
	request           GuidedDeliveryRequest
	validate          func(context.Context) error
	readinessEvidence *observedRecoveryAuthority
}

type guidedCheckingPermitKey struct{}
type guidedPermitEvidenceKey struct{}
type guidedReadyCompletionKey struct{}

// One opening covers only acquiring/staging a helper and the pre-run check
// for its first frame. The callback immediately before SSH exec always takes a
// fresh observation. Nothing is retained on the claim, transport or permit.
type guidedOpeningKey struct{}

type guidedOpening struct {
	observed observedRecoveryAuthority
}

func guidedOpeningContext(ctx context.Context) context.Context {
	if current, _ := ctx.Value(guidedOpeningKey{}).(*guidedOpening); current != nil {
		return ctx
	}
	return context.WithValue(ctx, guidedOpeningKey{}, new(guidedOpening))
}

func (coordinator *WorkerCoordinator) guidedPermitTx(ctx context.Context, claim RecoveryWorkerClaim, expected *GuidedDeliveryRequest, validate func(*gorm.DB, recoveryAuthorityTargetFacts, model.BackupAssetRecoveryDelivery, GuidedDeliveryRequest) error) error {
	opening, _ := ctx.Value(guidedOpeningKey{}).(*guidedOpening)
	if opening == nil {
		return coordinator.guidedEffectTx(ctx, claim, expected, validate)
	}
	observed := &opening.observed
	if !observed.observedAt.IsZero() && (observed.claim.JobID != claim.JobID || observed.claim.AttemptID != claim.AttemptID || expected == nil || observed.binding.PlanID != expected.PlanID || observed.binding.PlanBindingDigest != expected.PlanBindingDigest) {
		return ErrRecoveryWorkerFenceLost
	}
	if observed.observedAt.IsZero() || (!observed.observation.expiresAt.IsZero() && !coordinator.now().Before(observed.observation.expiresAt)) {
		return coordinator.guidedEffectTx(context.WithValue(ctx, guidedPermitEvidenceKey{}, &opening.observed), claim, expected, validate)
	}
	// Only the external observation is reused. Re-lock the plan, committed
	// source, grant, both nodes, attempt, delivery and current target proof.
	return coordinator.guidedEffectWithObservationTx(ctx, claim, expected, opening.observed, validate)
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
	FidelityLimited         *bool `json:"fidelity_limited,omitempty"`
	WholeTree               bool  `json:"whole_tree,omitempty"`
}

type GuidedLaunchEffectKind string

const (
	GuidedLaunchResolveImage    GuidedLaunchEffectKind = "resolve_image"
	GuidedLaunchCreateNetwork   GuidedLaunchEffectKind = "create_network"
	GuidedLaunchCreateContainer GuidedLaunchEffectKind = "create_container"
	GuidedLaunchConnect         GuidedLaunchEffectKind = "connect"
	GuidedLaunchStart           GuidedLaunchEffectKind = "start"
	GuidedLaunchComposeUp       GuidedLaunchEffectKind = "compose_up"
	guidedLaunchPGImport        GuidedLaunchEffectKind = "pg_import"
)

type GuidedLaunchEffect struct {
	Kind                            GuidedLaunchEffectKind
	Service                         string
	EffectID                        string
	ImageID, NetworkID, ContainerID string
	BindIdentities                  []recoverytarget.Identity
}

type GuidedLaunchEffectReceipt struct {
	PGIdentities     []string `json:"pg_identities,omitempty"`
	SplitNetwork     string   `json:"split_network,omitempty"`
	Effect           GuidedLaunchEffect
	ResourceID       string
	BindIdentities   []recoverytarget.Identity
	ProbePort        *recoverytarget.ProbePort
	ProjectName      string
	ServicesEvidence []recoverytarget.LaunchServiceEvidence
	ServiceMetadata  *recoverytarget.LaunchServiceMetadata
	Started          *bool    `json:",omitempty"`
	PGImported       []string `json:"pg_imported,omitempty"`
	PGContainers     []string `json:"pg_containers,omitempty"`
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
	split         *splitLaunch
	BeginEffect   func(context.Context, GuidedLaunchEffect) error
	RecordReceipt func(context.Context, GuidedLaunchEffectReceipt) error
	BeginChecking func(context.Context) (time.Time, error)
	CompleteReady func(context.Context, GuidedLaunchOutcome) error
	pgImports     []recoverytarget.PGImportCommand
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
func guidedDeliveryIntentDigest(plan model.BackupAssetRecoveryPlan, job model.BackupAssetRecoveryJob, destination, launchDigest string, management ...string) (string, error) {
	if !validOpaqueID(plan.ID) || !validDigest(plan.BindingDigest) || !validOpaqueID(job.ID) ||
		job.PlanID != plan.ID || job.TargetNodeID == 0 || job.TargetNodeID != plan.TargetNodeID ||
		job.TargetRootID != plan.TargetRootID || job.RootLocatorDigest != plan.RootLocatorDigest ||
		!validTargetRelativeLocator(destination) || strings.SplitN(destination, "/", 2)[0] == recoveryWorkspaceLocatorDirectory ||
		(launchDigest != "" && !validDigest(launchDigest)) {
		return "", ErrRecoveryWorkerFenceLost
	}
	mode, scope := "", ""
	if len(management) > 2 {
		return "", ErrRecoveryWorkerFenceLost
	}
	if len(management) > 0 {
		mode = management[0]
	}
	if len(management) == 2 {
		scope = management[1]
	}
	if !validGuidedManagement(mode, scope) {
		return "", ErrRecoveryWorkerFenceLost
	}
	if scope != "" {
		return framedDigest("xirang.recovery.delivery-intent.postgres.v1", plan.ID, plan.BindingDigest, job.ID,
			strconv.FormatUint(uint64(job.TargetNodeID), 10), job.TargetRootID, job.RootLocatorDigest, destination, launchDigest, mode, scope), nil
	}
	if mode == "compose" {
		return framedDigest("xirang.recovery.delivery-intent.compose.v1", plan.ID, plan.BindingDigest, job.ID,
			strconv.FormatUint(uint64(job.TargetNodeID), 10), job.TargetRootID, job.RootLocatorDigest, destination, launchDigest, mode), nil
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
	receipts, receiptErr := readGuidedReceipts(delivery)
	if receiptErr != nil {
		return delivery, false, receiptErr
	}
	if (plan.DatabaseTargetNodeID != 0) != (receipts.Split != nil) || receipts.Split != nil && receipts.Split.NodeID != plan.DatabaseTargetNodeID {
		return delivery, false, ErrRecoveryWorkerFenceLost
	}
	digest := delivery.LaunchManifestDigest
	if receipts.Management == "postgres_cluster" {
		if digest != "" {
			return delivery, false, ErrRecoveryWorkerFenceLost
		}
		digest = receipts.ClusterDigest
	}
	intent, err := guidedDeliveryIntentDigest(plan, job, delivery.EncryptedDestination, digest, receipts.Management, receipts.DatabaseScope)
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
	Split              *splitDeliveryReceipt       `json:"split,omitempty"`
	ClusterDigest      string                      `json:"cluster_digest,omitempty"`
	PGRoleBlocked      bool                        `json:"pg_role_blocked,omitempty"`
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
	Management         string                      `json:"management,omitempty"`
	DatabaseScope      string                      `json:"database_scope,omitempty"`
	Database           *GuidedLaunchEffectReceipt  `json:"database,omitempty"`
	LastCheck          *GuidedLastCheck            `json:"last_check,omitempty"`
}

func readGuidedReceipts(delivery model.BackupAssetRecoveryDelivery) (guidedReceipts, error) {
	if delivery.EncryptedExecutionReceipts == "" {
		return guidedReceipts{Version: 1, IntentDigest: delivery.IntentDigest}, nil
	}
	var receipts guidedReceipts
	if json.Unmarshal([]byte(delivery.EncryptedExecutionReceipts), &receipts) != nil ||
		receipts.Version != 1 || receipts.IntentDigest != delivery.IntentDigest ||
		!validGuidedManagement(receipts.Management, receipts.DatabaseScope) || !validGuidedDatabaseState(receipts) {
		return guidedReceipts{}, ErrRecoveryWorkerFenceLost
	}
	return receipts, nil
}

// GuidedLastCheck is a retained, read-only observation, independent of the job outcome.
type GuidedLastCheck struct {
	CheckedAt time.Time `json:"checked_at"`
	Status    string    `json:"status"`
}

type GuidedReceiptPort struct {
	HostIP        string
	HostPort      uint16
	ContainerPort uint16
}

type GuidedReceiptMount struct {
	Source string
	Target string
}

type GuidedReceiptService struct {
	Name        string
	ContainerID string
	Image       string
	Restart     string
	Ports       []GuidedReceiptPort
	Mounts      []GuidedReceiptMount
}

type GuidedReceiptFacts struct {
	DatabaseTargetNodeID                               uint
	DatabaseAbsoluteDestination, DatabasePhase         string
	DatabaseFilesPublished, DatabaseConnectionVerified bool
	DatabaseContainerIDs                               []string
	DatabaseReason                                     string
	Published                                          bool
	DatabaseStatus                                     string
	FidelityLimited                                    bool
	AppStarted                                         *bool
	Management                                         string
	LastCheck                                          *GuidedLastCheck
	ProjectName                                        string
	Services                                           []GuidedReceiptService
}

// GuidedReceiptSummary exposes only facts confirmed by durable receipts.
func GuidedReceiptSummary(delivery model.BackupAssetRecoveryDelivery) *GuidedReceiptFacts {
	receipts, err := readGuidedReceipts(delivery)
	if err != nil {
		return nil
	}
	facts := &GuidedReceiptFacts{Management: receipts.Management}
	if facts.Management == "" {
		facts.Management = "engine"
	}
	facts.Published = receipts.Publication != nil && delivery.PublishedAt != nil && validDigest(delivery.PublicationEvidenceDigest)
	facts.FidelityLimited = facts.Published && receipts.Publication.FidelityLimited != nil && *receipts.Publication.FidelityLimited
	facts.DatabaseStatus = guidedDatabaseStatus(delivery, receipts, facts.Published)
	if s := receipts.Split; s != nil {
		facts.DatabaseTargetNodeID, facts.DatabaseAbsoluteDestination = s.NodeID, s.Directory
		facts.DatabasePhase = receipts.databasePhase(delivery)
		facts.DatabaseConnectionVerified = s.Verified
		facts.DatabaseFilesPublished = s.Publication != nil
		// Missing evidence limits fidelity only once that side is published.
		// Migration separately requires full proof from both destinations.
		facts.FidelityLimited = facts.Published && !splitFullFidelity(receipts.Publication) ||
			facts.DatabaseFilesPublished && !splitFullFidelity(s.Publication)
	}
	if facts.DatabaseStatus == "imported" {
		// Several logical databases can share one isolated instance. Expose
		// each confirmed identity once, in receipt order.
		for _, id := range receipts.Database.PGContainers {
			if !slices.Contains(facts.DatabaseContainerIDs, id) {
				facts.DatabaseContainerIDs = append(facts.DatabaseContainerIDs, id)
			}
		}
	}
	if receipts.PGRoleBlocked && delivery.Phase == "failed" {
		facts.DatabaseReason = "pg_role_blocked"
	}
	// A historical phase alone cannot establish that a legacy service started.
	// Preserve the worker's historical settlement rules while exposing only
	// explicitly confirmed startup in the read model.
	readEvidence := delivery
	readEvidence.Phase = ""
	facts.AppStarted, facts.Services, facts.ProjectName = guidedStartedFacts(readEvidence, receipts)
	if receipts.Split != nil && (delivery.Phase == "failed" || delivery.Phase == "unknown") && len(receipts.Effects) == 0 && (receipts.PendingEffect == nil || receipts.PendingEffect.Kind != GuidedLaunchComposeUp) {
		facts.AppStarted = new(false)
	}
	if delivery.Phase == "succeeded" && facts.AppStarted == nil {
		// The completed execution still establishes the recorded identities,
		// even though its old receipts do not establish each start result.
		_, facts.Services, facts.ProjectName = guidedStartedFacts(delivery, receipts)
	}
	if receipts.LastCheck != nil && !receipts.LastCheck.CheckedAt.IsZero() {
		switch receipts.LastCheck.Status {
		case "ready", "not_ready", "unknown":
			value := *receipts.LastCheck
			facts.LastCheck = &value
		}
	}
	return facts
}

// Startup is an aggregate fact: a receipt for one service cannot confirm an
// entire project. Legacy receipts had no status, so only durable checking or
// successful completion proves that the old launcher passed all starts.
func guidedStartedFacts(delivery model.BackupAssetRecoveryDelivery, receipts guidedReceipts) (*bool, []GuidedReceiptService, string) {
	legacyStarted := delivery.Phase == "checking" || delivery.Phase == "succeeded"
	for _, receipt := range receipts.Effects {
		if receipt.Effect.Kind != GuidedLaunchComposeUp || receipts.PendingEffect != nil || !validGuidedComposeReceipt(receipt, delivery.JobID) {
			continue
		}
		all, failed := true, false
		var services []GuidedReceiptService
		for _, service := range receipt.ServicesEvidence {
			started := service.Started != nil && *service.Started || service.Started == nil && legacyStarted
			if service.Started != nil && !*service.Started {
				failed = true
			}
			if !started {
				all = false
				continue
			}
			services = append(services, guidedReceiptService(service.Service, service.ContainerID, service.Metadata))
		}
		if failed {
			result := false
			return &result, services, receipt.ProjectName
		}
		if all {
			result := true
			return &result, services, receipt.ProjectName
		}
		return nil, services, receipt.ProjectName
	}
	created := make(map[string]string)
	started := make(map[string]bool)
	invalid, failed, unknown := false, false, false
	var services []GuidedReceiptService
	for index, receipt := range receipts.Effects {
		if receipt.Effect.Kind == GuidedLaunchCreateContainer {
			if !guidedLaunchServiceValid(receipt.Effect.Service) || !validDigest(receipt.ResourceID) || created[receipt.Effect.Service] != "" {
				invalid = true
				continue
			}
			created[receipt.Effect.Service] = receipt.ResourceID
		}
		if receipt.Effect.Kind != GuidedLaunchStart {
			continue
		}
		name := receipt.Effect.Service
		if !guidedLaunchServiceValid(name) || !validGuidedEffect(receipt.Effect) || !validDigest(receipt.ResourceID) ||
			receipt.ResourceID != receipt.Effect.ContainerID || !guidedEffectHasLineage(receipt.Effect, receipts.Effects[:index]) || started[name] {
			invalid = true
			continue
		}
		if receipt.Started != nil && !*receipt.Started {
			failed = true
			continue
		}
		if receipt.Started == nil && !legacyStarted {
			unknown = true
			continue
		}
		started[name] = true
		var metadata *recoverytarget.LaunchServiceMetadata
		for _, prior := range receipts.Effects[:index] {
			if prior.Effect.Kind == GuidedLaunchCreateContainer && prior.Effect.Service == name && prior.ResourceID == receipt.ResourceID {
				metadata = prior.ServiceMetadata
				break
			}
		}
		services = append(services, guidedReceiptService(name, receipt.ResourceID, metadata))
	}
	if failed {
		result := false
		return &result, services, ""
	}
	if !invalid && !unknown && len(created) > 0 && len(started) == len(created) {
		result := true
		return &result, services, ""
	}
	return nil, services, ""
}

func guidedAllServicesStarted(delivery model.BackupAssetRecoveryDelivery, receipts guidedReceipts) bool {
	started, _, _ := guidedStartedFacts(delivery, receipts)
	return started != nil && *started
}

func guidedReceiptService(name, id string, metadata *recoverytarget.LaunchServiceMetadata) GuidedReceiptService {
	service := GuidedReceiptService{Name: name, ContainerID: id}
	if !validGuidedServiceMetadata(metadata) || metadata == nil {
		return service
	}
	service.Image, service.Restart = metadata.Image, metadata.Restart
	for _, port := range metadata.Ports {
		service.Ports = append(service.Ports, GuidedReceiptPort{HostIP: port.HostIP, HostPort: port.HostPort, ContainerPort: port.ContainerPort})
	}
	for _, mount := range metadata.Mounts {
		service.Mounts = append(service.Mounts, GuidedReceiptMount{Source: mount.Source, Target: mount.Target})
	}
	return service
}

func validGuidedServiceMetadata(metadata *recoverytarget.LaunchServiceMetadata) bool {
	if metadata == nil {
		return true
	}
	if !recoverydocker.ValidImageReference(metadata.Image) || metadata.Ports == nil || len(metadata.Ports) > 256 || metadata.Mounts == nil {
		return false
	}
	switch metadata.Restart {
	case "", "no", "always", "unless-stopped", "on-failure":
	default:
		return false
	}
	for _, port := range metadata.Ports {
		if port.HostPort == 0 || port.ContainerPort == 0 || (port.Protocol != "tcp" && port.Protocol != "udp") || (port.HostIP != "" && net.ParseIP(port.HostIP) == nil) {
			return false
		}
	}
	for _, mount := range metadata.Mounts {
		if !validTargetRelativeLocator(mount.Source) || !path.IsAbs(mount.Target) || path.Clean(mount.Target) != mount.Target || strings.ContainsAny(mount.Source+mount.Target, "\x00\r\n") {
			return false
		}
	}
	return true
}

// GuidedReceiptDispatchUnknown reports whether encrypted delivery evidence
// contains a dispatched effect without its confirming receipt.
func GuidedReceiptDispatchUnknown(delivery model.BackupAssetRecoveryDelivery) (bool, bool) {
	receipts, err := readGuidedReceipts(delivery)
	if err != nil {
		return false, false
	}
	if receipts.Split != nil && receipts.Split.Pending != "" {
		return true, true
	}
	if delivery.Phase == "failed" {
		// Before explicit refusal settlement a failed PG flow could still
		// have an outstanding import or start. No safe replay is possible.
		return receipts.DatabaseScope != "" && receipts.PendingEffect != nil, true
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
	receipts, err := readGuidedReceipts(delivery)
	if err != nil {
		return GuidedDeliveryRequest{}, err
	}
	management := receipts.Management
	if management == "" {
		management = "engine"
	}
	request := GuidedDeliveryRequest{
		JobID: job.ID, AttemptID: claim.AttemptID, NodeLeaseID: claim.NodeLeaseID, WorkerID: claim.WorkerID,
		DatabaseNodeID: plan.DatabaseTargetNodeID,
		PlanID:         plan.ID, PlanBindingDigest: plan.BindingDigest,
		AttemptFence: claim.AttemptFence, NodeFence: claim.NodeFence, TransitionRevision: claim.TransitionRevision,
		NodeID: job.TargetNodeID, RootID: job.TargetRootID, RootRevision: plan.RootRevision,
		RequiredBytes: uint64(plan.EstimatedBytes),
		NodeRevision:  plan.TargetBaseRevision, CredentialRevision: plan.CredentialScopeRevision,
		RootLocatorDigest: job.RootLocatorDigest, RootLocator: plan.EncryptedTargetRootLocator,
		Destination: delivery.EncryptedDestination, Parent: parent, Name: path.Base(delivery.EncryptedDestination),
		IntentDigest: delivery.IntentDigest, LaunchManifestDigest: delivery.LaunchManifestDigest, Management: management,
	}
	if management == "postgres_cluster" {
		request.LaunchManifestDigest = receipts.ClusterDigest
	}
	if receipts.Split != nil {
		s, err := readSplitTarget(ctx, tx, plan.ID, plan.DatabaseTargetNodeID)
		if err != nil || receipts.Split.TargetDigest != s.digest() || s.ManifestDigest != request.LaunchManifestDigest || s.Y.Directory != receipts.Split.Directory {
			return GuidedDeliveryRequest{}, ErrRecoveryWorkerFenceLost
		}
		request.RequiredBytes = s.X.Bytes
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
	err = coordinator.guidedEffectWithObservationTx(ctx, claim, expected, observed, effect)
	if err == nil {
		if evidence, ok := ctx.Value(guidedPermitEvidenceKey{}).(*observedRecoveryAuthority); ok && evidence != nil {
			*evidence = observed
		}
	}
	return err
}

func (coordinator *WorkerCoordinator) guidedEffectWithObservationTx(ctx context.Context, claim RecoveryWorkerClaim, expected *GuidedDeliveryRequest, observed observedRecoveryAuthority, effect func(*gorm.DB, recoveryAuthorityTargetFacts, model.BackupAssetRecoveryDelivery, GuidedDeliveryRequest) error) error {
	return coordinator.recoveryAuthorityEffectTx(ctx, observed, func(tx *gorm.DB) error {
		var facts recoveryAuthorityTargetFacts
		if _, err := coordinator.loadOrdinarySourceDeclarationSnapshotTx(ctx, tx, claim, &facts); err != nil {
			return err
		}
		if facts.node.DatabaseNodeID != facts.plan.DatabaseTargetNodeID || BindSplitPlan(ctx, tx, facts.plan) != nil {
			return ErrRecoveryWorkerFenceLost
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

func (coordinator *WorkerCoordinator) validateDeliveryEntry(ctx context.Context, permit GuidedDeliveryPermit, request GuidedDeliveryRequest) (context.Context, error) {
	// Only the concrete transport uses the worker's entry observation for
	// staging. Other delivery ports keep their original validation contract.
	if _, ok := coordinator.guidedDelivery.(*guidedTransport); ok {
		ctx = guidedOpeningContext(ctx)
	}
	return ctx, permit.Validate(ctx, request)
}

func (coordinator *WorkerCoordinator) guidedPermit(claim RecoveryWorkerClaim, request GuidedDeliveryRequest, stage string) GuidedDeliveryPermit {
	var readinessEvidence observedRecoveryAuthority
	return GuidedDeliveryPermit{request: request, readinessEvidence: &readinessEvidence, validate: func(ctx context.Context) error {
		if checking, _ := ctx.Value(guidedCheckingPermitKey{}).(bool); stage == "launch" && checking {
			ctx = context.WithValue(ctx, guidedPermitEvidenceKey{}, &readinessEvidence)
		}
		return coordinator.guidedPermitTx(ctx, claim, &request, func(_ *gorm.DB, _ recoveryAuthorityTargetFacts, delivery model.BackupAssetRecoveryDelivery, _ GuidedDeliveryRequest) error {
			if checking, _ := ctx.Value(guidedCheckingPermitKey{}).(bool); checking && (stage != "launch" || delivery.Phase != "checking") {
				return ErrRecoveryWorkerFenceLost
			}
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
				if receipts.Split != nil && receipts.Split.Pending != "" && (receipts.Split.Pending != "pg_verify" || receipts.Split.ClaimDigest != digest) {
					return ErrRecoveryWorkerFenceLost
				}
				if request.Management == "postgres_cluster" {
					if delivery.Phase == "published" && receipts.Database == nil && (receipts.PendingEffect == nil || receipts.EffectClaimDigest == digest) {
						return nil
					}
					return ErrRecoveryWorkerFenceLost
				}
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
			observed, attemptID := registry.SnapshotWithAttempt(before.JobID)
			expectedAttempt, settlement := ctx.Value(guidedSettlementAttemptKey{}).(string)
			if observed != nil && attemptID != "" && (!settlement || attemptID == expectedAttempt) {
				var count int64
				if err := tx.WithContext(ctx).Model(&model.BackupAssetRecoveryAttempt{}).
					Where("id = ? AND job_id = ? AND state IN ?", attemptID, before.JobID, []string{string(AttemptStateClaimed), string(AttemptStateRunning)}).Count(&count).Error; err != nil {
					return err
				}
				if count == 1 {
					progress = observed
				}
			}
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
	var directories []*provider.RestoreFidelity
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
		if source := entry.composed; source != nil {
			if err := setGuidedFidelity(&item, source.Mode, source.UID, source.GID, source.MtimeNS, source.HardlinkGroup); err != nil {
				return nil, err
			}
			item.SealedConfig = source.SealedConfig
		} else if meta := entry.entry.Fidelity; meta != nil && !materialized.snapshot.composed {
			if meta.WholeDirectories != nil {
				if directories != nil {
					return nil, ErrRecoverySourceChanged
				}
				directories = meta.WholeDirectories
			}
			if meta.Path != name || setGuidedFidelity(&item, &meta.Mode, &meta.UID, &meta.GID, &meta.MtimeNS, meta.HardlinkGroup) != nil {
				return nil, ErrRecoverySourceChanged
			}
			for parent := meta.Parent; parent != nil; parent = parent.Parent {
				if parent.Path != path.Dir(meta.Path) || parent.Path == "." {
					return nil, ErrRecoverySourceChanged
				}
				if previous, exists := items[parent.Path]; exists && previous.Type != "directory" {
					return nil, ErrRecoveryWorkerFenceLost
				}
				dir := recoverytarget.Item{Path: parent.Path, Type: "directory"}
				if err := setGuidedFidelity(&dir, &parent.Mode, &parent.UID, &parent.GID, &parent.MtimeNS, ""); err != nil {
					return nil, err
				}
				items[parent.Path] = dir
				meta = parent
			}
		}
		if previous, exists := items[name]; exists && (previous.Type != "directory" || item.Type != "directory") {
			return nil, ErrRecoveryWorkerFenceLost
		}
		items[name] = item
		for parent := path.Dir(name); parent != "."; parent = path.Dir(parent) {
			if previous, exists := items[parent]; exists {
				if previous.Type != "directory" {
					return nil, ErrRecoveryWorkerFenceLost
				}
				continue
			}
			items[parent] = recoverytarget.Item{Path: parent, Type: "directory"}
		}
	}
	// Parent directories of files were already written by the transfer. Only
	// the authenticated empty branches need creation in the private payload.
	for _, meta := range directories {
		if meta == nil || !validTargetRelativeLocator(meta.Path) {
			return nil, ErrRecoverySourceChanged
		}
		if prior, exists := items[meta.Path]; exists {
			if prior.Type != "directory" || prior.CreateDirectory {
				return nil, ErrRecoverySourceChanged
			}
			continue
		}
		dir := recoverytarget.Item{Path: meta.Path, Type: "directory", CreateDirectory: true}
		if err := setGuidedFidelity(&dir, &meta.Mode, &meta.UID, &meta.GID, &meta.MtimeNS, ""); err != nil {
			return nil, err
		}
		items[meta.Path] = dir
	}
	manifest := make([]recoverytarget.Item, 0, len(items))
	for _, item := range items {
		manifest = append(manifest, item)
	}
	sort.Slice(manifest, func(i, j int) bool { return manifest[i].Path < manifest[j].Path })
	if err := markGuidedGenerated(manifest, materialized); err != nil {
		return nil, err
	}
	if !recoverytarget.ValidFidelity(manifest) {
		return nil, ErrRecoverySourceChanged
	}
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
	if errors.Is(err, ErrGuidedPGRoleBlocked) {
		return "pg_role_blocked", false
	}
	var failure GuidedDeliveryFailure
	var pointer *GuidedDeliveryFailure
	found := errors.As(err, &failure)
	if !found && errors.As(err, &pointer) && pointer != nil {
		failure, found = *pointer, true
	}
	if found {
		switch failure.Code {
		case "conflict", "source_drift", "unavailable", "invalid_request", "launch_failed", "readiness_timeout", "readiness_failed", "insufficient_space":
			return failure.Code, false
		}
	}
	return "dispatch_unknown", true
}

func (coordinator *WorkerCoordinator) failGuidedDelivery(ctx context.Context, claim RecoveryWorkerClaim, request GuidedDeliveryRequest, code string, unknown bool) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(recoveryWorkerContext(ctx)), recoveryUnresolvedProjectionTimeout)
	defer cancel()
	return coordinator.settleGuidedJob(ctx, claim.JobID, &claim, &request, code, unknown, false, nil)
}

// SettleGuidedExecutionFailure closes a still-owned armed guided attempt after
// its executor returns an error, without issuing any remote operation.
func (coordinator *WorkerCoordinator) SettleGuidedExecutionFailure(ctx context.Context, claim RecoveryWorkerClaim) error {
	if coordinator == nil || coordinator.db == nil || coordinator.now == nil || !validRecoveryWorkerClaim(claim) {
		return ErrInvalidRecoveryWorker
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(recoveryWorkerContext(ctx)), recoveryUnresolvedProjectionTimeout)
	defer cancel()
	err := coordinator.settleGuidedJob(ctx, claim.JobID, &claim, nil, "unavailable", false, false, nil)
	if errors.Is(err, errRecoveryWorkerClaimConflict) {
		return nil
	}
	return err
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
	type candidate struct {
		ID       string
		Deadline time.Time
	}
	var failures []error
	var lastDeadline time.Time
	var lastID string
	// Bound each pass while allowing a broken row to be bypassed by later pages.
	for range 16 {
		var candidates []candidate
		now := coordinator.now().UTC()
		query := coordinator.db.WithContext(ctx).Table("backup_asset_recovery_jobs AS j").Select("j.id AS id, s.absolute_deadline AS deadline").
			Joins("JOIN backup_asset_recovery_deliveries AS d ON d.job_id = j.id").
			Joins("JOIN backup_asset_recovery_attempts AS a ON a.job_id = j.id AND a.state IN ?", []string{string(AttemptStateClaimed), string(AttemptStateRunning)}).
			Joins("JOIN recovery_point_leases AS s ON s.owner_id = j.id AND s.attempt_id = a.id AND s.holder_type = ?", backupasset.LeaseHolderRecoveryJob).
			Where("j.state IN ? AND s.status IN ? AND (s.absolute_deadline <= ? OR (d.phase = ? AND d.updated_at <= ?))",
				[]string{string(JobStateQueued), string(JobStateRunning)},
				[]string{string(backupasset.LeaseActive), string(backupasset.LeaseExpired)}, now, "checking", now.Add(-guidedReadinessTimeout-guidedReadinessSettlementGrace))
		if !lastDeadline.IsZero() {
			query = query.Where("s.absolute_deadline > ? OR (s.absolute_deadline = ? AND j.id > ?)", lastDeadline, lastDeadline, lastID)
		}
		if err := query.Order("s.absolute_deadline ASC, j.id ASC").Limit(coordinator.scanLimit).Scan(&candidates).Error; err != nil {
			return errors.Join(append(failures, err)...)
		}
		for _, candidate := range candidates {
			if err := coordinator.settleExpiredGuidedJob(ctx, candidate.ID); err != nil && !errors.Is(err, errRecoveryWorkerClaimConflict) {
				logger.Module("backupasset.recovery").Warn().Str("stage", "guided_settlement").Str("job_id", candidate.ID).Msg("恢复作业结算失败")
				failures = append(failures, ErrRecoveryWorkerUnavailable)
			}
		}
		if len(candidates) < coordinator.scanLimit {
			break
		}
		last := candidates[len(candidates)-1]
		lastDeadline, lastID = last.Deadline, last.ID
	}
	return errors.Join(failures...)
}

func (coordinator *WorkerCoordinator) settleExpiredGuidedJob(ctx context.Context, jobID string) error {
	return coordinator.settleGuidedJob(ctx, jobID, nil, nil, "", false, true, nil)
}

// settleGuidedJob records only restrictive durable outcomes; it never observes or mutates the remote target.
func (coordinator *WorkerCoordinator) settleGuidedJob(ctx context.Context, jobID string, claim *RecoveryWorkerClaim, request *GuidedDeliveryRequest, failureCode string, unknown, maintenance bool, effectFailure *guidedEffectFailure) error {
	var outcome JobState
	err := coordinator.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		locked := tx.WithContext(ctx).Clauses(clause.Locking{Strength: clause.LockingStrengthUpdate}).Session(&gorm.Session{})
		var reference struct{ PlanID string }
		loaded := tx.WithContext(ctx).Model(&model.BackupAssetRecoveryJob{}).Select("plan_id").Where("id = ?", jobID).Find(&reference)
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
		if source.AbsoluteDeadline.IsZero() {
			return errRecoveryWorkerClaimConflict
		}
		expired := !now.Before(source.AbsoluteDeadline.UTC())
		checkingTimeout := delivery.Phase == "checking" && !delivery.UpdatedAt.IsZero() && !now.Before(delivery.UpdatedAt.UTC().Add(guidedReadinessTimeout+guidedReadinessSettlementGrace))
		if maintenance && !expired && !checkingTimeout {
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
		if !maintenance {
			if claim == nil || job.State != string(JobStateRunning) || job.TransitionRevision != claim.TransitionRevision ||
				!source.AbsoluteDeadline.Equal(claim.AbsoluteDeadline) || !matchesCurrentRecoverySourceFence(source, claim.SourceFence, plan.RecoveryPointID, now) ||
				!matchesCurrentRecoveryNodeFence(node, *claim, job, now) || !matchesCurrentRecoveryAttemptFence(attempt, *claim, now) || !attempt.MutationArmed || expired {
				return ErrRecoveryWorkerFenceLost
			}
			bound, err := guidedRequestFor(ctx, tx, plan, job, delivery, *claim)
			if err != nil || (request != nil && bound != *request) {
				return ErrRecoveryWorkerFenceLost
			}
			if request == nil && ((receipts.PrepareDispatched && receipts.Payload == nil) ||
				(receipts.PublishDispatched && receipts.Publication == nil) || receipts.PendingEffect != nil) {
				unknown = true
			}
		}
		if pending := receipts.PendingEffect; pending != nil && (pending.Kind == guidedLaunchPGImport || pending.Kind == GuidedLaunchComposeUp) {
			if !unknown && effectFailure != nil && !effectFailure.recording && claim != nil && request != nil && sameGuidedEffect(*pending, effectFailure.effect) && receipts.EffectClaimDigest == guidedDispatchClaimDigest(*claim, *request) {
				receipts.PendingEffect, receipts.EffectClaimDigest = nil, ""
			} else {
				unknown = true
			}
		}
		// A commit reply can be lost after a successful import. Only resolve
		// that exact write, never a subsequent unknown Compose dispatch.
		if effectFailure != nil && effectFailure.recording && receipts.Database != nil && sameGuidedEffect(receipts.Database.Effect, effectFailure.effect) && receipts.PendingEffect == nil && len(receipts.Effects) == 0 {
			unknown, failureCode = false, "unavailable"
		}
		if receipts.Split != nil && receipts.Split.Pending != "" {
			unknown = true
		}
		phase, code := "failed", failureCode
		if code == "pg_role_blocked" && !unknown {
			code = "launch_failed"
			receipts.PGRoleBlocked = true
		}
		if maintenance {
			code = "readiness_timeout"
			if expired {
				code = "execution_timeout"
			}
		}
		if unknown || (maintenance && ((receipts.PrepareDispatched && receipts.Payload == nil) ||
			(receipts.PublishDispatched && receipts.Publication == nil) || receipts.PendingEffect != nil)) {
			phase, code = "unknown", "dispatch_unknown"
		}
		progressCtx := ctx
		if maintenance {
			progressCtx = context.WithValue(progressCtx, guidedProgressContextKey{}, (*guidedProgressTracker)(nil))
			progressCtx = context.WithValue(progressCtx, guidedSettlementAttemptKey{}, attempt.ID)
		}
		if err := saveGuidedDeliveryTx(progressCtx, tx, delivery, phase, receipts, delivery.PublicationEvidenceDigest, delivery.PublishedAt, code, now); err != nil {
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
		end := coordinator.now().UTC()
		if end.Before(now) {
			return ErrRecoveryWorkerFenceLost
		}
		if maintenance && !expired && !end.Before(source.AbsoluteDeadline.UTC()) {
			// Retry from the persisted state so the original deadline takes precedence.
			return errRecoveryWorkerClaimConflict
		}
		if !maintenance && (!end.Before(source.AbsoluteDeadline.UTC()) ||
			!matchesCurrentRecoverySourceFence(source, claim.SourceFence, plan.RecoveryPointID, end) ||
			!matchesCurrentRecoveryNodeFence(node, *claim, job, end) || !matchesCurrentRecoveryAttemptFence(attempt, *claim, end)) {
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
		openCtx, err := coordinator.validateDeliveryEntry(ctx, permit, request)
		if err != nil {
			return err
		}
		expected := *receipts.Payload
		expected.MarkerSHA256 = receipts.MarkerSHA256
		observed, err := coordinator.guidedDelivery.Prepare(openCtx, permit, request, *receipts.Inspection, receipts.MarkerSHA256, &expected)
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
	openCtx, err := coordinator.validateDeliveryEntry(ctx, permit, request)
	if err != nil {
		return err
	}
	inspection, err := coordinator.guidedDelivery.Inspect(openCtx, permit, request)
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
	openCtx, err = coordinator.validateDeliveryEntry(ctx, permit, request)
	if err != nil {
		return err
	}
	payload, callErr := coordinator.guidedDelivery.Prepare(openCtx, permit, request, inspection, markerSHA256, nil)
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
	if !validDigest(effect.EffectID) || (effect.Kind != GuidedLaunchComposeUp && effect.Kind != guidedLaunchPGImport && !validBoundedOpaque(effect.Service, 255)) || strings.ContainsRune(effect.Service, '\x00') {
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
	case GuidedLaunchComposeUp, guidedLaunchPGImport:
		return effect.Service == "" && effect.ImageID == "" && effect.NetworkID == "" && effect.ContainerID == ""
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

func validGuidedComposeReceipt(receipt GuidedLaunchEffectReceipt, jobID string) bool {
	if receipt.Effect.Kind != GuidedLaunchComposeUp || !validGuidedEffect(receipt.Effect) || receipt.ResourceID != "" ||
		receipt.BindIdentities != nil || receipt.ProbePort != nil || receipt.ServiceMetadata != nil || receipt.ProjectName != "xirang-"+jobID ||
		len(receipt.ServicesEvidence) == 0 || len(receipt.ServicesEvidence) > 128 {
		return false
	}
	var bridge string
	seen := make(map[string]bool, len(receipt.ServicesEvidence))
	for _, service := range receipt.ServicesEvidence {
		if receipt.SplitNetwork != "" && service.Metadata != nil && len(service.Metadata.Ports) > 0 {
			if !validDigest(service.BridgeID) || bridge != "" && bridge != service.BridgeID {
				return false
			}
			bridge = service.BridgeID
		} else if service.BridgeID != "" {
			return false
		}
		if !guidedLaunchServiceValid(service.Service) || seen[service.Service] || !guidedObjectID(service.ImageID, true) || !service.ValidRepositoryDigest() ||
			!guidedServiceNetwork(receipt.SplitNetwork, service.NetworkID) || !guidedObjectID(service.ContainerID, false) || !validGuidedProbePort(service.ProbePort) || !validGuidedServiceMetadata(service.Metadata) {
			return false
		}
		seen[service.Service] = true
	}
	return true
}

func validGuidedProbePort(port *recoverytarget.ProbePort) bool {
	return port == nil || (port.HostPort != 0 && recoverylaunch.KumaProbePort(recoverylaunch.PortBinding{HostIP: port.HostIP, HostPort: port.HostPort, ContainerPort: port.ContainerPort, Protocol: port.Protocol}))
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

func guidedLaunchCallbacks(coordinator *WorkerCoordinator, claim RecoveryWorkerClaim, request GuidedDeliveryRequest, imports []recoverytarget.PGImportCommand) GuidedLaunchCallbacks {
	return GuidedLaunchCallbacks{
		pgImports: imports,
		BeginEffect: func(ctx context.Context, effect GuidedLaunchEffect) error {
			if !validGuidedEffect(effect) || (request.Management == "postgres_cluster" && effect.Kind != guidedLaunchPGImport) ||
				(request.Management == "compose" || request.Management == "postgres_cluster") != (effect.Kind == GuidedLaunchComposeUp || effect.Kind == guidedLaunchPGImport) {
				return ErrRecoveryWorkerFenceLost
			}
			return coordinator.guidedEffectTx(ctx, claim, &request, func(tx *gorm.DB, _ recoveryAuthorityTargetFacts, delivery model.BackupAssetRecoveryDelivery, _ GuidedDeliveryRequest) error {
				receipts, err := readGuidedReceipts(delivery)
				if err != nil {
					return err
				}
				if delivery.Phase != guidedLaunchPhase(request.Management) || receipts.PendingEffect != nil || receipts.Publication == nil {
					return ErrRecoveryWorkerFenceLost
				}
				if effect.Kind == guidedLaunchPGImport && (receipts.DatabaseScope == "" || receipts.Database != nil || len(imports) == 0 || !sameGuidedEffect(effect, guidedImportEffect(request.IntentDigest, imports))) {
					return ErrRecoveryWorkerFenceLost
				}
				if receipts.Split != nil && (receipts.Split.Publication == nil || receipts.Split.Pending != "" || effect.Kind == GuidedLaunchComposeUp && !receipts.Split.Verified) {
					return ErrRecoveryWorkerFenceLost
				}
				if effect.Kind == GuidedLaunchComposeUp && receipts.DatabaseScope != "" && (receipts.Database == nil || !matchesGuidedImports(imports, receipts.Database.PGImported)) {
					return ErrRecoveryWorkerFenceLost
				}
				if (effect.Kind == GuidedLaunchComposeUp && len(receipts.Effects) != 0) || !guidedEffectHasLineage(effect, receipts.Effects) {
					return ErrRecoveryWorkerFenceLost
				}
				receipts.PendingEffect, receipts.EffectClaimDigest = &effect, guidedDispatchClaimDigest(claim, request)
				return saveGuidedDeliveryTx(ctx, tx, delivery, delivery.Phase, receipts, delivery.PublicationEvidenceDigest, delivery.PublishedAt, "", coordinator.now().UTC())
			})
		},
		RecordReceipt: func(ctx context.Context, receipt GuidedLaunchEffectReceipt) error {
			if !validGuidedEffect(receipt.Effect) || (receipt.Effect.Kind != guidedLaunchPGImport && (receipt.PGImported != nil || receipt.PGContainers != nil)) {
				return ErrRecoveryWorkerFenceLost
			}
			if receipt.Effect.Kind == GuidedLaunchComposeUp {
				if !validGuidedComposeReceipt(receipt, request.JobID) {
					return ErrRecoveryWorkerFenceLost
				}
			} else if receipt.ProjectName != "" || len(receipt.ServicesEvidence) != 0 {
				return ErrRecoveryWorkerFenceLost
			}
			if (receipt.Effect.Kind == GuidedLaunchStart) != (receipt.Started != nil) {
				return ErrRecoveryWorkerFenceLost
			}
			if receipt.Effect.Kind == GuidedLaunchCreateContainer {
				if !validGuidedBindIdentities(receipt.BindIdentities) || !validGuidedProbePort(receipt.ProbePort) || !validGuidedServiceMetadata(receipt.ServiceMetadata) {
					return ErrRecoveryWorkerFenceLost
				}
			} else if receipt.BindIdentities != nil || receipt.ProbePort != nil || receipt.ServiceMetadata != nil {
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
			case guidedLaunchPGImport:
				if receipt.ResourceID != "" || !matchesGuidedImports(imports, receipt.PGImported) || !validGuidedContainers(receipt.PGContainers, len(imports)) {
					return ErrRecoveryWorkerFenceLost
				}
			case GuidedLaunchComposeUp:
				// The complete service evidence was validated above.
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
				if delivery.Phase != guidedLaunchPhase(request.Management) || receipts.PendingEffect == nil || !sameGuidedEffect(*receipts.PendingEffect, receipt.Effect) ||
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
				if receipt.Effect.Kind == guidedLaunchPGImport {
					if receipts.Split != nil && !validGuidedContainers(receipt.PGIdentities, len(imports)) || receipts.Split == nil && receipt.PGIdentities != nil {
						return ErrRecoveryWorkerFenceLost
					}
					receipts.Database = &receipt
				} else {
					if receipt.Effect.Kind == GuidedLaunchComposeUp && receipts.Split != nil && (receipt.SplitNetwork != receipts.Split.NetworkID || !receipts.Split.Verified) {
						return ErrRecoveryWorkerFenceLost
					}
					if receipt.Effect.Kind == GuidedLaunchComposeUp && receipts.Database != nil && receipts.Split == nil && !guidedContainsDatabase(receipt, receipts.Database.PGContainers) {
						return ErrRecoveryWorkerFenceLost
					}
					receipts.Effects = append(receipts.Effects, receipt)
				}
				receipts.PendingEffect, receipts.EffectClaimDigest = nil, ""
				return saveGuidedDeliveryTx(ctx, tx, delivery, delivery.Phase, receipts, delivery.PublicationEvidenceDigest, delivery.PublishedAt, "", coordinator.now().UTC())
			})
		},
		BeginChecking: func(ctx context.Context) (time.Time, error) {
			guidedStage(ctx, "checking")
			var deadline time.Time
			err := coordinator.guidedEffectTx(ctx, claim, &request, func(tx *gorm.DB, _ recoveryAuthorityTargetFacts, delivery model.BackupAssetRecoveryDelivery, _ GuidedDeliveryRequest) error {
				receipts, err := readGuidedReceipts(delivery)
				if err != nil {
					return err
				}
				if delivery.Phase != "starting" || receipts.PendingEffect != nil {
					return ErrRecoveryWorkerFenceLost
				}
				if !guidedAllServicesStarted(delivery, receipts) {
					return ErrRecoveryWorkerFenceLost
				}
				start := coordinator.now().UTC()
				if tx.Name() == "postgres" {
					start = start.Truncate(time.Microsecond)
				}
				deadline = start.Add(guidedReadinessTimeout)
				if claim.AbsoluteDeadline.Before(deadline) {
					deadline = claim.AbsoluteDeadline
				}
				return saveGuidedDeliveryTx(ctx, tx, delivery, "checking", receipts, delivery.PublicationEvidenceDigest, delivery.PublishedAt, "", start)
			})
			return deadline, err
		},
	}
}

func guidedReadinessValid(outcome GuidedLaunchOutcome, request GuidedDeliveryRequest, receipts guidedReceipts) bool {
	if outcome.ManifestDigest != request.LaunchManifestDigest || len(outcome.Services) == 0 || receipts.PendingEffect != nil {
		return false
	}
	if !guidedAllServicesStarted(model.BackupAssetRecoveryDelivery{JobID: request.JobID, Phase: "checking"}, receipts) {
		return false
	}
	if request.Management == "compose" {
		if len(receipts.Effects) != 1 || !validGuidedComposeReceipt(receipts.Effects[0], request.JobID) || len(outcome.Services) != len(receipts.Effects[0].ServicesEvidence) {
			return false
		}
		seen := make(map[string]bool, len(outcome.Services))
		for _, service := range outcome.Services {
			if !service.Ready || seen[service.Service] {
				return false
			}
			seen[service.Service] = true
			found := false
			for _, evidence := range receipts.Effects[0].ServicesEvidence {
				if service.Service == evidence.Service && service.ContainerID == evidence.ContainerID {
					found = true
					break
				}
			}
			if !found {
				return false
			}
		}
		return true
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
	var split *splitLaunch
	if receipts.Split != nil {
		split, err = coordinator.publishSplitDatabase(ctx, claim, request, materialized, receipts)
		if err != nil {
			return err
		}
		manifest = split.allocation.Application
		if !receipts.Split.Cleaned {
			if err := coordinator.cleanupSplitWorkspace(ctx, claim, request); err != nil {
				return err
			}
		}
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
		openCtx, err := coordinator.validateDeliveryEntry(ctx, permit, request)
		if err != nil {
			return err
		}
		publication, callErr := coordinator.guidedDelivery.Publish(openCtx, permit, request, *receipts.Inspection, *receipts.Payload, manifest)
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
		for _, entry := range materialized.entriesByPlanItem {
			if entry.entry.Fidelity != nil && entry.entry.Fidelity.WholeDirectories != nil {
				publication.WholeTree = true
				break
			}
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
		importManifest := manifest
		if split != nil {
			importManifest = split.allocation.Database
		}
		imports, err := guidedDatabaseImports(materialized, importManifest, receipts.DatabaseScope)
		if err != nil {
			code := "invalid_request"
			if errors.Is(err, ErrGuidedPGRoleBlocked) {
				code = "pg_role_blocked"
			}
			if failure := coordinator.failGuidedDelivery(ctx, claim, request, code, false); failure != nil {
				return failure
			}
			return err
		}
		if request.Management == "postgres_cluster" {
			if materialized.snapshot.composed || len(materialized.entriesByPlanItem) != 1 || len(imports) != 1 || imports[0].SHA256 != receipts.ClusterDigest {
				return ErrRecoveryWorkerFenceLost
			}
			if receipts.PendingEffect != nil {
				if err := coordinator.failGuidedDelivery(ctx, claim, request, "dispatch_unknown", true); err != nil {
					return err
				}
				return ErrGuidedDeliveryUnknown
			}
			if receipts.Database != nil {
				return coordinator.completeGuidedDelivery(ctx, claim, request, materialized, evidence, nil, nil)
			}
		}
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
			if stored.Database != nil || stored.PendingEffect != nil {
				return ErrRecoveryWorkerFenceLost
			}
			return saveGuidedDeliveryTx(ctx, tx, current, guidedLaunchPhase(request.Management), stored, evidence, current.PublishedAt, "", coordinator.now().UTC())
		})
		if err != nil {
			return err
		}
		permit := coordinator.guidedPermit(claim, request, "launch")
		callbacks := guidedLaunchCallbacks(coordinator, claim, request, imports)
		callbacks.split = split
		var completionErr error
		readyReceived := false
		callbacks.CompleteReady = func(ctx context.Context, outcome GuidedLaunchOutcome) error {
			if readyReceived {
				return ErrRecoveryWorkerFenceLost
			}
			readyReceived = true
			if permit.readinessEvidence == nil || permit.readinessEvidence.claim.JobID != claim.JobID ||
				permit.readinessEvidence.claim.AttemptID != claim.AttemptID {
				completionErr = ErrRecoveryWorkerFenceLost
			} else {
				completionErr = coordinator.completeGuidedDelivery(ctx, claim, request, materialized, evidence, &outcome, permit.readinessEvidence)
			}
			return completionErr
		}
		_, callErr := coordinator.guidedDelivery.Launch(ctx, permit, request, *receipts.Inspection, *receipts.Publication, manifest, callbacks)
		if request.Management == "postgres_cluster" && ctx.Err() == nil {
			// A commit reply may have been lost. Reconcile the durable import
			// before classifying the result. Never repeat a pending dispatch.
			_, _, stored, readErr := coordinator.guidedReadState(ctx, claim)
			if readErr != nil {
				return readErr
			}
			if stored.Database != nil {
				return coordinator.completeGuidedDelivery(ctx, claim, request, materialized, evidence, nil, nil)
			}
			if callErr == nil {
				callErr = ErrGuidedDeliveryUnknown
			}
		}
		if readyReceived {
			// The remote check already answered. Let the executor settle any
			// local transaction error using the durable publication and start receipts.
			return completionErr
		}
		if callErr != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			code, unknown := guidedFailureCode(callErr)
			var effectFailure *guidedEffectFailure
			errors.As(callErr, &effectFailure)
			settleCtx, cancel := context.WithTimeout(context.WithoutCancel(recoveryWorkerContext(ctx)), recoveryUnresolvedProjectionTimeout)
			defer cancel()
			if failed := coordinator.settleGuidedJob(settleCtx, claim.JobID, &claim, &request, code, unknown, false, effectFailure); failed != nil {
				return failed
			}
			if unknown {
				return ErrGuidedDeliveryUnknown
			}
			return callErr
		}
		return ErrRecoveryWorkerFenceLost
	}
	return coordinator.completeGuidedDelivery(ctx, claim, request, materialized, evidence, nil, nil)
}

func (coordinator *WorkerCoordinator) completeGuidedDelivery(ctx context.Context, claim RecoveryWorkerClaim, request GuidedDeliveryRequest, materialized ordinarySourceMaterialization, evidence string, outcome *GuidedLaunchOutcome, observed *observedRecoveryAuthority) error {
	complete := func(tx *gorm.DB, facts recoveryAuthorityTargetFacts, delivery model.BackupAssetRecoveryDelivery, _ GuidedDeliveryRequest) error {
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
		if receipts.Split != nil && (!receipts.Split.Verified || receipts.Split.Publication == nil || receipts.Split.Pending != "" || receipts.Database == nil || outcome == nil) {
			return ErrRecoveryWorkerFenceLost
		}
		if outcome == nil {
			if delivery.Phase != "published" || receipts.PendingEffect != nil || (request.Management == "postgres_cluster" && receipts.Database == nil) || (request.Management != "postgres_cluster" && request.LaunchManifestDigest != "") {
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
	}
	var err error
	if outcome != nil && observed != nil {
		ctx = context.WithValue(ctx, guidedReadyCompletionKey{}, observed)
		err = coordinator.guidedEffectWithObservationTx(ctx, claim, &request, *observed, complete)
	} else {
		err = coordinator.guidedEffectTx(ctx, claim, &request, complete)
	}
	if err == nil {
		coordinator.observeJobOutcome(ctx, claim.JobID, JobStateSucceeded)
	}
	return err
}
