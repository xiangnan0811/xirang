package recovery

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"path"
	"reflect"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/backupasset/recoverydocker"
	"xirang/backend/internal/backupasset/recoveryhelpertransport"
	"xirang/backend/internal/backupasset/recoverylaunch"
	"xirang/backend/internal/backupasset/recoverytarget"
	"xirang/backend/internal/model"
	"xirang/backend/internal/secure"
	"xirang/backend/internal/settings"
	"xirang/backend/internal/sshutil"
	"xirang/backend/internal/util"
)

// GuidedLaunchPreview is a target observation; absent optional values are unknown.
type GuidedLaunchPreview struct {
	ApplicationBridgeServices *[]string                   `json:"application_bridge_services,omitempty"`
	ApplicationPorts          *[]recoverylaunch.SplitPort `json:"application_ports,omitempty"`
	ImagesBundled             *bool                       `json:"images_bundled,omitempty"`
	PlatformCompatible        *bool                       `json:"platform_compatible,omitempty"`
	SchemaVersion             int                         `json:"schema_version"`
	ComposeAvailable          bool                        `json:"compose_available"`
	PortsAvailable            *bool                       `json:"ports_available,omitempty"`
	ImagesCached              *bool                       `json:"images_cached,omitempty"`
	AvailableBytes            *uint64                     `json:"available_bytes,omitempty"`
	BatchFilesystem           string                      `json:"-"`
	BatchAvailable            uint64                      `json:"-"`
	DatabaseFilesystem        string                      `json:"-"`
	DatabaseAvailable         uint64                      `json:"-"`
	Services                  []string                    `json:"services,omitempty"`
}

type GuidedCheck struct {
	SchemaVersion int       `json:"schema_version"`
	CheckedAt     time.Time `json:"checked_at"`
	Status        string    `json:"status"`
}

type guidedObservationSnapshot struct {
	plan      model.BackupAssetRecoveryPlan
	preflight model.BackupAssetRecoveryPreflight
	job       model.BackupAssetRecoveryJob
	delivery  model.BackupAssetRecoveryDelivery
	receipts  guidedReceipts
	binding   recoveryTargetSessionBinding
	root      settings.RecoveryTargetRootResolution
	sampledAt time.Time
}

// guidedPreviewPreflightTx validates the exact persisted preflight and source
// on each side of the remote observation, without extending its deadline.
func guidedPreviewPreflightTx(ctx context.Context, tx *gorm.DB, plan model.BackupAssetRecoveryPlan, now time.Time) (model.BackupAssetRecoveryPreflight, error) {
	var preflights []model.BackupAssetRecoveryPreflight
	if PlanState(plan.State) != PlanStatePreflightReady || plan.TransitionRevision < 2 || now.IsZero() {
		return model.BackupAssetRecoveryPreflight{}, ErrRecoveryAPIConflict
	}
	result := tx.WithContext(ctx).Clauses(clause.Locking{Strength: clause.LockingStrengthUpdate}).Where("plan_id = ?", plan.ID).Limit(2).Find(&preflights)
	if result.Error != nil {
		return model.BackupAssetRecoveryPreflight{}, result.Error
	}
	if len(preflights) != 1 || validateAuthorizationPreflightBindings(plan, preflights[0], now.UTC()) != nil {
		return model.BackupAssetRecoveryPreflight{}, ErrRecoveryAPIConflict
	}
	validator, err := NewSourceValidator(tx)
	if err != nil {
		return model.BackupAssetRecoveryPreflight{}, ErrRecoveryAPIUnavailable
	}
	if err := validator.RevalidatePlanTx(ctx, tx, plan); err != nil {
		return model.BackupAssetRecoveryPreflight{}, ErrRecoveryAPIConflict
	}
	return preflights[0], nil
}

func guidedObservationNow(target TargetPort) time.Time {
	if concrete, ok := target.(*recoverySFTPTarget); ok && concrete != nil && concrete.now != nil {
		return concrete.now().UTC()
	}
	return time.Now().UTC()
}

// guidedObservationLoad revalidates the owner, frozen target, current root and
// current credentials. It does not authorize any remote mutation.
func guidedObservationLoad(ctx context.Context, tx *gorm.DB, target TargetPort, requester uint, planID, jobID string) (guidedObservationSnapshot, error) {
	var snapshot guidedObservationSnapshot
	var job model.BackupAssetRecoveryJob
	if requester == 0 || (jobID != "" && !validOpaqueID(jobID)) || (planID != "" && !validOpaqueID(planID)) {
		return snapshot, backupasset.ErrNotFound
	}
	if jobID != "" {
		result := tx.WithContext(ctx).Select("id", "plan_id").Where("id = ?", jobID).Limit(1).Find(&job)
		if result.Error != nil {
			return snapshot, result.Error
		}
		if result.RowsAffected != 1 {
			return snapshot, backupasset.ErrNotFound
		}
		planID = job.PlanID
	}
	var plan model.BackupAssetRecoveryPlan
	result := tx.WithContext(ctx).Clauses(clause.Locking{Strength: clause.LockingStrengthUpdate}).Where("id = ? AND requester_id = ? AND endpoint = ?", planID, requester, GuidedPlanEndpoint).Limit(1).Find(&plan)
	if result.Error != nil {
		return snapshot, result.Error
	}
	if result.RowsAffected != 1 {
		return snapshot, backupasset.ErrNotFound
	}
	if TargetMode(plan.TargetMode) != TargetModeIsolated || ConflictPolicy(plan.ConflictPolicy) != ConflictFailOnConflict {
		return snapshot, ErrRecoveryAPIConflict
	}
	if jobID == "" {
		snapshot.sampledAt = guidedObservationNow(target)
		preflight, err := guidedPreviewPreflightTx(ctx, tx, plan, snapshot.sampledAt)
		if err != nil {
			return snapshot, err
		}
		snapshot.preflight = preflight
	} else if PlanState(plan.State) != PlanStateExecuted {
		return snapshot, ErrRecoveryAPIConflict
	}
	if jobID != "" {
		result = tx.WithContext(ctx).Clauses(clause.Locking{Strength: clause.LockingStrengthUpdate}).Where("id = ? AND plan_id = ?", jobID, plan.ID).Limit(1).Find(&job)
		if result.Error != nil {
			return snapshot, result.Error
		}
		if result.RowsAffected != 1 {
			return snapshot, backupasset.ErrNotFound
		}
		switch JobState(job.State) {
		case JobStateSucceeded, JobStateFailed, JobStateCanceled, JobStateNeedsAttention:
		default:
			return snapshot, ErrRecoveryAPIConflict
		}
		delivery, guided, err := loadGuidedDeliveryTx(ctx, tx, plan, job)
		if err != nil || !guided || delivery.RequesterID != requester {
			return snapshot, ErrRecoveryAPIConflict
		}
		receipts, err := readGuidedReceipts(delivery)
		if err != nil || delivery.PublishedAt == nil || !validDigest(delivery.PublicationEvidenceDigest) || receipts.Inspection == nil || receipts.Publication == nil || !guidedInspectionValid(*receipts.Inspection) || !guidedIdentityValid(receipts.Publication.Identity) || !validDigest(delivery.LaunchManifestDigest) {
			return snapshot, ErrRecoveryAPIConflict
		}
		snapshot.delivery, snapshot.receipts = delivery, receipts
	}
	// The session binding is also suitable for a preflight-ready observation,
	// but no write permit is constructed or exposed here.
	bindingPlan := plan
	bindingPlan.State = string(PlanStateExecuted)
	binding, err := newRecoveryTargetSessionBindingTx(ctx, tx, bindingPlan)
	if err != nil {
		return snapshot, ErrRecoveryAPIConflict
	}
	if binding.Direct {
		candidate, err := captureGuidedCredentialSnapshotTx(ctx, tx, plan.TargetNodeID, TargetPurposeVerify, guidedObservationNow(target))
		if err != nil || candidate.revisions.NodeRevision != plan.TargetBaseRevision || candidate.revisions.CredentialRevision != plan.CredentialScopeRevision {
			return snapshot, ErrRecoveryAPIConflict
		}
	} else {
		concrete, ok := target.(*recoverySFTPTarget)
		if !ok || concrete == nil || concrete.sessions == nil {
			return snapshot, ErrRecoveryAPIUnavailable
		}
		resolver, ok := concrete.sessions.resolver.(*productionRecoveryTargetNodeSessionResolver)
		if !ok || resolver.revisions == nil {
			return snapshot, ErrRecoveryAPIUnavailable
		}
		revisions, err := resolver.revisions.ResolveRecoveryNodeRevisionsTx(ctx, tx, plan.TargetNodeID, TargetPurposeVerify)
		if err != nil || revisions.NodeRevision != plan.TargetBaseRevision || revisions.CredentialRevision != plan.CredentialScopeRevision {
			return snapshot, ErrRecoveryAPIConflict
		}
		if err := lockRecoveryEligibilityTargetRootRowTx(ctx, tx, plan.TargetNodeID, plan.TargetRootID); err != nil {
			return snapshot, ErrRecoveryAPIConflict
		}
		root, err := settings.NewService(tx).ResolveRecoveryTargetRootTx(ctx, tx, plan.TargetNodeID, plan.TargetRootID)
		if err != nil || root.NodeID != plan.TargetNodeID || root.RootID != plan.TargetRootID || root.Locator != plan.EncryptedTargetRootLocator || root.LocatorDigest != plan.RootLocatorDigest || root.RootObservationRevision != plan.RootRevision {
			return snapshot, ErrRecoveryAPIConflict
		}
		snapshot.root = root
	}
	if jobID == "" {
		now := guidedObservationNow(target)
		if now.Before(snapshot.sampledAt) || validateAuthorizationPreflightBindings(plan, snapshot.preflight, now) != nil {
			return snapshot, ErrRecoveryAPIConflict
		}
		snapshot.sampledAt = now
	}
	snapshot.plan, snapshot.job, snapshot.binding = plan, job, binding
	return snapshot, nil
}

func guidedObservationSame(a, b guidedObservationSnapshot, job bool) bool {
	if a.plan.ID != b.plan.ID || a.plan.BindingDigest != b.plan.BindingDigest || a.plan.TransitionRevision != b.plan.TransitionRevision || a.plan.State != b.plan.State || a.binding != b.binding || a.root != b.root {
		return false
	}
	if !job {
		return !b.sampledAt.Before(a.sampledAt) && reflect.DeepEqual(a.preflight, b.preflight)
	}
	left, right := a.receipts, b.receipts
	left.Progress, right.Progress = nil, nil
	left.LastCheck, right.LastCheck = nil, nil
	return a.job.ID == b.job.ID && a.job.State == b.job.State && a.job.FailureCategory == b.job.FailureCategory &&
		a.delivery.JobID == b.delivery.JobID && a.delivery.RequesterID == b.delivery.RequesterID &&
		a.delivery.Revision == b.delivery.Revision && a.delivery.Phase == b.delivery.Phase &&
		a.delivery.FailureCode == b.delivery.FailureCode && a.delivery.IntentDigest == b.delivery.IntentDigest &&
		a.delivery.EncryptedDestination == b.delivery.EncryptedDestination && a.delivery.LaunchManifestDigest == b.delivery.LaunchManifestDigest &&
		a.delivery.PublicationEvidenceDigest == b.delivery.PublicationEvidenceDigest && reflect.DeepEqual(a.delivery.PublishedAt, b.delivery.PublishedAt) && reflect.DeepEqual(left, right)
}

func guidedObservationCanCommit(initial, current guidedObservationSnapshot, checkedAt time.Time) bool {
	if !guidedObservationSame(initial, current, true) || !reflect.DeepEqual(initial.receipts.LastCheck, current.receipts.LastCheck) {
		return false
	}
	return current.receipts.LastCheck == nil || checkedAt.After(current.receipts.LastCheck.CheckedAt)
}

func guidedCommitCheckTx(tx *gorm.DB, initial, current guidedObservationSnapshot, check GuidedCheck) error {
	if !guidedObservationCanCommit(initial, current, check.CheckedAt) {
		return ErrRecoveryAPIConflict
	}
	current.receipts.LastCheck = &GuidedLastCheck{CheckedAt: check.CheckedAt, Status: check.Status}
	encoded, err := json.Marshal(current.receipts)
	if err != nil {
		return err
	}
	sealed, err := secure.EncryptIfNeeded(string(encoded))
	if err != nil {
		return err
	}
	result := tx.Model(&model.BackupAssetRecoveryDelivery{}).Where("job_id = ? AND revision = ? AND phase = ?", current.delivery.JobID, current.delivery.Revision, current.delivery.Phase).UpdateColumn("encrypted_execution_receipts", sealed)
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected != 1 {
		return ErrRecoveryAPIConflict
	}
	return nil
}

func guidedObservationCapture(ctx context.Context, db *gorm.DB, target TargetPort, requester uint, planID, jobID string) (snapshot guidedObservationSnapshot, err error) {
	if db == nil {
		return snapshot, ErrRecoveryAPIUnavailable
	}
	err = db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var e error
		snapshot, e = guidedObservationLoad(ctx, tx, target, requester, planID, jobID)
		return e
	})
	return
}

func guidedRecordedPorts(metadata *recoverytarget.LaunchServiceMetadata) *[]recoverytarget.LaunchPort {
	if metadata == nil || !validGuidedServiceMetadata(metadata) {
		return nil
	}
	return &metadata.Ports
}

func guidedRequiresHTTP(receipts guidedReceipts, command recoverytarget.LaunchCommand) bool {
	for _, receipt := range receipts.Effects {
		if receipt.Effect.Kind == GuidedLaunchCreateContainer && receipt.Effect.Service == command.Service && receipt.ResourceID == command.ContainerID && receipt.ServiceMetadata != nil {
			return recoverylaunch.IsKuma(receipt.ServiceMetadata.Image)
		}
		if receipt.Effect.Kind == GuidedLaunchComposeUp {
			for _, evidence := range receipt.ServicesEvidence {
				if evidence.Service == command.Service && evidence.ContainerID == command.ContainerID && evidence.Metadata != nil {
					return recoverylaunch.IsKuma(evidence.Metadata.Image)
				}
			}
		}
	}
	return false
}

func guidedRunningReady(result *recoverytarget.LaunchResult, command recoverytarget.LaunchCommand, requiresHTTP bool) bool {
	return result != nil && result.ObjectID == command.ContainerID && result.Ready && command.Ports != nil && (!requiresHTTP || command.ProbePort != nil)
}

// guidedObservedServices derives the check exclusively from completed effects.
func guidedObservedServices(receipts guidedReceipts, jobID string) ([]recoverytarget.LaunchCommand, error) {
	started := func(value *bool) bool {
		return value != nil && *value
	}
	if receipts.Management == "compose" {
		if receipts.PendingEffect != nil || len(receipts.Effects) != 1 || !validGuidedComposeReceipt(receipts.Effects[0], jobID) {
			return nil, ErrRecoveryAPIConflict
		}
		network := receipts.Effects[0].SplitNetwork
		if receipts.Split == nil && network != "" || receipts.Split != nil && (!receipts.Split.Verified || network == "" || network != receipts.Split.NetworkID) {
			return nil, ErrRecoveryAPIConflict
		}
		services := make([]recoverytarget.LaunchCommand, 0, len(receipts.Effects[0].ServicesEvidence))
		for _, evidence := range receipts.Effects[0].ServicesEvidence {
			if !started(evidence.Started) {
				return nil, ErrRecoveryAPIConflict
			}
			services = append(services, recoverytarget.LaunchCommand{Action: "recheck", Service: evidence.Service, ImageID: evidence.ImageID, NetworkID: evidence.NetworkID, BridgeID: evidence.BridgeID, ContainerID: evidence.ContainerID, ProbePort: evidence.ProbePort, Ports: guidedRecordedPorts(evidence.Metadata)})
		}
		return services, nil
	}
	if receipts.Management != "" && receipts.Management != "engine" {
		return nil, ErrRecoveryAPIConflict
	}
	services := make([]recoverytarget.LaunchCommand, 0)
	for i, start := range receipts.Effects {
		if start.Effect.Kind != GuidedLaunchStart {
			continue
		}
		if !started(start.Started) || !validGuidedEffect(start.Effect) || start.ResourceID != start.Effect.ContainerID || !guidedEffectHasLineage(start.Effect, receipts.Effects[:i]) {
			return nil, ErrRecoveryAPIConflict
		}
		var created *GuidedLaunchEffectReceipt
		for j := range i {
			entry := &receipts.Effects[j]
			if entry.Effect.Kind == GuidedLaunchCreateContainer && entry.Effect.Service == start.Effect.Service && entry.ResourceID == start.ResourceID {
				if created != nil || !guidedEffectHasLineage(entry.Effect, receipts.Effects[:j]) {
					return nil, ErrRecoveryAPIConflict
				}
				created = entry
			}
		}
		if created == nil || !validGuidedEffect(created.Effect) {
			return nil, ErrRecoveryAPIConflict
		}
		for _, existing := range services {
			if existing.Service == start.Effect.Service {
				return nil, ErrRecoveryAPIConflict
			}
		}
		services = append(services, recoverytarget.LaunchCommand{Action: "recheck", Service: start.Effect.Service, ImageID: created.Effect.ImageID, NetworkID: created.Effect.NetworkID, ContainerID: start.ResourceID, ProbePort: created.ProbePort, Ports: guidedRecordedPorts(created.ServiceMetadata)})
	}
	if len(services) == 0 || len(services) > 128 {
		return nil, ErrRecoveryAPIConflict
	}
	return services, nil
}

func guidedObservationPhysicalRoot(ctx context.Context, session *recoveryTargetSession, snapshot guidedObservationSnapshot) error {
	if snapshot.binding.Direct {
		return nil
	}
	if session == nil || session.client == nil {
		return ErrRecoveryAPIUnavailable
	}
	info, canonical, err := observeRecoveryEligibilityCanonicalDirectory(ctx, session.client, snapshot.binding.RootLocator)
	if err != nil || info == nil || canonical != snapshot.binding.RootLocator || info.Mode().Perm()&0o002 != 0 {
		return ErrRecoveryAPIConflict
	}
	uid, gid, ok := recoverySFTPFileOwner(info)
	if !ok {
		return ErrRecoveryAPIUnavailable
	}
	vfs, err := session.client.StatVFS(canonical)
	if err != nil || vfs == nil || vfs.Fsid == 0 {
		return ErrRecoveryAPIUnavailable
	}
	parent, err := session.client.StatVFS(path.Dir(canonical))
	if err != nil || parent == nil || parent.Fsid != vfs.Fsid {
		return ErrRecoveryAPIConflict
	}
	binding := recoveryTargetPreflightSessionBinding{nodeID: snapshot.binding.NodeID, rootID: snapshot.binding.RootID, rootLocator: canonical, rootLocatorDigest: snapshot.binding.RootLocatorDigest}
	revision, err := recoverySFTPRootObservationRevision(binding, info.Mode(), uid, gid, vfs.Fsid)
	if err != nil || revision != snapshot.plan.RootRevision {
		return ErrRecoveryAPIConflict
	}
	filesystem, err := recoverySFTPFilesystemObservationRevision(vfs)
	if err != nil || filesystem != snapshot.plan.FilesystemRevision {
		return ErrRecoveryAPIConflict
	}
	return nil
}

// A recheck owns one dedicated Verify transport for its whole request. Each
// service still receives a fresh frame and its own authorization observations.
type guidedObservationTransport interface {
	Open(context.Context) error
	RevalidateConnection(context.Context) error
	VerifyTrust() error
	PhysicalRoot(context.Context) error
	Stage(context.Context, recoveryhelpertransport.Frame) error
	Run(context.Context, recoveryhelpertransport.Frame, func(context.Context) error) ([]byte, error)
	Invalidate()
	Close()
}

type guidedObservationSSH struct {
	target    TargetPort
	snapshot  guidedObservationSnapshot
	session   *recoveryTargetSession
	staged    *recoveryhelpertransport.Staged
	trust     guidedObservationTrust
	allowAuto bool
}

// Direct targets always require strict trust. Registered targets follow the
// ordinary node dialer's strict-mode setting, including its permissive mode.
type guidedObservationTrust struct {
	strict     bool
	autoAccept bool
	digest     [32]byte
}

// The ordinary dialer can add an unknown key during the handshake. In that
// mode retain a fresh authenticated connection for each service, as before.
func guidedObservationSeparateConnections(direct bool) bool {
	if direct {
		return false
	}
	strict, err := util.ReadBoolEnv("SSH_STRICT_HOST_KEY_CHECKING", true)
	if err != nil || !strict {
		return false
	}
	auto, err := sshutil.AutoAcceptNewHosts()
	return err != nil || auto
}

func captureGuidedObservationTrust(direct bool) (guidedObservationTrust, error) {
	trust := guidedObservationTrust{strict: true}
	if !direct {
		strict, err := util.ReadBoolEnv("SSH_STRICT_HOST_KEY_CHECKING", true)
		if err != nil {
			return trust, ErrRecoveryAPIUnavailable
		}
		trust.strict = strict
		if strict {
			auto, autoErr := sshutil.AutoAcceptNewHosts()
			trust.autoAccept = autoErr != nil || auto
		}
	}
	if trust.strict {
		var err error
		trust.digest, err = guidedKnownHostsDigest()
		if err != nil {
			return trust, ErrRecoveryAPIUnavailable
		}
	}
	return trust, nil
}

func (transport *guidedObservationSSH) Open(ctx context.Context) error {
	concrete, ok := transport.target.(*recoverySFTPTarget)
	if !ok || concrete == nil || concrete.sessions == nil {
		return ErrRecoveryAPIUnavailable
	}
	// The ordinary registered-target dialer creates its known_hosts file when
	// strict checking is enabled. Preserve that existing first-use behavior.
	if !transport.snapshot.binding.Direct {
		if _, err := sshutil.ResolveSSHHostKeyCallback(); err != nil {
			return ErrRecoveryAPIUnavailable
		}
	}
	trust, err := captureGuidedObservationTrust(transport.snapshot.binding.Direct)
	if err != nil {
		return err
	}
	if trust.autoAccept && !transport.allowAuto {
		return ErrRecoveryAPIConflict
	}
	correlation := transport.snapshot.plan.ID
	if transport.snapshot.job.ID != "" {
		correlation = transport.snapshot.job.ID
	}
	transport.session, err = concrete.sessions.Open(withoutGuidedTransport(ctx), transport.snapshot.binding, TargetPurposeVerify, correlation)
	if err != nil {
		return ErrRecoveryAPIUnavailable
	}
	if trust.autoAccept {
		// The existing node dialer may have added the authenticated key. This
		// connection is never reused for a different service in that mode.
		transport.trust, err = captureGuidedObservationTrust(false)
		return err
	}
	transport.trust = trust
	return transport.VerifyTrust()
}

func (transport *guidedObservationSSH) VerifyTrust() error {
	trust, err := captureGuidedObservationTrust(transport.snapshot.binding.Direct)
	if err != nil || trust != transport.trust {
		return ErrRecoveryAPIConflict
	}
	return nil
}

func (transport *guidedObservationSSH) RevalidateConnection(ctx context.Context) error {
	if transport.snapshot.binding.Direct {
		return validateGuidedEffectParent(ctx, transport.session.sshClient, transport.snapshot.binding)
	}
	return nil
}

func (transport *guidedObservationSSH) PhysicalRoot(ctx context.Context) error {
	return guidedObservationPhysicalRoot(ctx, transport.session, transport.snapshot)
}

func (transport *guidedObservationSSH) Stage(ctx context.Context, frame recoveryhelpertransport.Frame) error {
	var err error
	transport.staged, err = recoveryhelpertransport.Stage(ctx, transport.session.sshClient, frame)
	if err != nil {
		return ErrRecoveryAPIUnavailable
	}
	return nil
}

func (transport *guidedObservationSSH) Run(ctx context.Context, frame recoveryhelpertransport.Frame, beforeStart func(context.Context) error) ([]byte, error) {
	return transport.staged.Run(ctx, frame, beforeStart)
}

func (transport *guidedObservationSSH) Invalidate() { transport.staged.Invalidate() }

func (transport *guidedObservationSSH) Close() {
	if transport.staged != nil {
		closeCtx, cancel := context.WithTimeout(context.Background(), guidedCloseTimeout)
		_ = transport.staged.Close(closeCtx)
		cancel()
		transport.staged = nil
	}
	if transport.session != nil {
		_ = transport.session.Close()
		transport.session = nil
	}
}

type guidedWireObserver struct {
	transport  guidedObservationTransport
	openTried  bool
	openErr    error
	stageTried bool
	stageErr   error
}

func (observer *guidedWireObserver) observe(ctx context.Context, wire recoverytarget.Request, revalidate func(context.Context) error) (result recoverytarget.Response, err error) {
	frame, err := recoveryhelpertransport.Prepare(wire)
	if err != nil {
		return result, ErrRecoveryAPIUnavailable
	}
	if err := revalidate(ctx); err != nil {
		return result, err
	}
	fresh := !observer.openTried
	if fresh {
		observer.openTried = true
		observer.openErr = observer.transport.Open(ctx)
	}
	if observer.openErr != nil {
		return result, observer.openErr
	}
	if observer.stageTried && observer.stageErr != nil {
		return result, observer.stageErr
	}
	if err := observer.transport.VerifyTrust(); err != nil {
		if observer.stageTried {
			observer.transport.Invalidate()
		}
		return result, err
	}
	if !fresh {
		if err := observer.transport.RevalidateConnection(ctx); err != nil {
			return result, err
		}
	}
	if err := observer.transport.PhysicalRoot(ctx); err != nil {
		return result, err
	}
	if err := revalidate(ctx); err != nil {
		return result, err
	}
	if !observer.stageTried {
		observer.stageTried = true
		observer.stageErr = observer.transport.Stage(ctx, frame)
	}
	if observer.stageErr != nil {
		return result, observer.stageErr
	}
	commandCtx, cancel := context.WithTimeout(ctx, guidedCommandTimeout)
	defer cancel()
	var trustErr error
	data, err := observer.transport.Run(commandCtx, frame, func(ctx context.Context) error {
		if err := revalidate(ctx); err != nil {
			return err
		}
		trustErr = observer.transport.VerifyTrust()
		return trustErr
	})
	if trustErr != nil {
		observer.transport.Invalidate()
		return result, trustErr
	}
	if err != nil {
		return result, ErrRecoveryAPIUnavailable
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	var extra any
	if len(data) > recoveryhelpertransport.MaxResponseBytes || decoder.Decode(&result) != nil || decoder.Decode(&extra) != io.EOF || result.Version != recoverytarget.SchemaVersion {
		observer.transport.Invalidate()
		return recoverytarget.Response{}, ErrRecoveryAPIUnavailable
	}
	if err := observer.transport.PhysicalRoot(ctx); err != nil {
		return recoverytarget.Response{}, err
	}
	if err := revalidate(ctx); err != nil {
		return recoverytarget.Response{}, err
	}
	if err := observer.transport.VerifyTrust(); err != nil {
		observer.transport.Invalidate()
		return recoverytarget.Response{}, err
	}
	return result, nil
}

func guidedObservationRevalidate(ctx context.Context, db *gorm.DB, target TargetPort, requester uint, initial guidedObservationSnapshot) error {
	current, err := guidedObservationCapture(ctx, db, target, requester, initial.plan.ID, initial.job.ID)
	if err != nil {
		return err
	}
	if !guidedObservationSame(initial, current, initial.job.ID != "") {
		return ErrRecoveryAPIConflict
	}
	return nil
}

// PreviewGuidedLaunchTarget observes the selected target without creating a job.
func PreviewGuidedLaunchTarget(ctx context.Context, db *gorm.DB, target TargetPort, requester uint, planID string, preview *GuidedPreviewInput) (GuidedLaunchPreview, error) {
	return previewGuidedLaunchTarget(ctx, db, target, requester, planID, preview, guidedPreviewObserveSSH)
}

type guidedPreviewObserver func(context.Context, *gorm.DB, TargetPort, uint, guidedObservationSnapshot, string) (GuidedLaunchPreview, error)

func previewGuidedLaunchTarget(ctx context.Context, db *gorm.DB, target TargetPort, requester uint, planID string, preview *GuidedPreviewInput, observe guidedPreviewObserver) (GuidedLaunchPreview, error) {
	command, err := guidedPreviewCommand(preview)
	if err != nil {
		return GuidedLaunchPreview{}, err
	}
	initial, err := guidedObservationCapture(ctx, db, target, requester, planID, "")
	if err != nil {
		return GuidedLaunchPreview{}, err
	}
	if observe == nil {
		return GuidedLaunchPreview{}, ErrRecoveryAPIUnavailable
	}
	result, err := observe(ctx, db, target, requester, initial, command)
	if err != nil {
		return GuidedLaunchPreview{}, err
	}
	if initial.plan.DatabaseTargetNodeID != 0 {
		if err := previewDatabaseImages(ctx, db, target, requester, initial, &result); err != nil {
			return GuidedLaunchPreview{}, err
		}
	}
	if err := guidedObservationRevalidate(ctx, db, target, requester, initial); err != nil {
		return GuidedLaunchPreview{}, err
	}
	if len(preview.Images) > 0 {
		result.ImagesBundled = new(preview.Bundled == len(preview.Images))
	}
	if len(preview.Platforms) > 0 && result.PlatformCompatible == nil {
		return GuidedLaunchPreview{}, ErrRecoveryAPIUnavailable
	}
	if guidedPreviewPortConflict(preview.Ports) {
		result.PortsAvailable = new(false)
	}
	return result, nil
}

func guidedPreviewObserveSSH(ctx context.Context, db *gorm.DB, target TargetPort, requester uint, initial guidedObservationSnapshot, command string) (GuidedLaunchPreview, error) {
	concrete, ok := target.(*recoverySFTPTarget)
	if !ok || concrete == nil || concrete.sessions == nil {
		return GuidedLaunchPreview{}, ErrRecoveryAPIUnavailable
	}
	if err := guidedObservationRevalidate(ctx, db, target, requester, initial); err != nil {
		return GuidedLaunchPreview{}, err
	}
	session, err := concrete.sessions.Open(withoutGuidedTransport(ctx), initial.binding, TargetPurposeVerify, initial.plan.ID)
	if err != nil {
		return GuidedLaunchPreview{}, ErrRecoveryAPIUnavailable
	}
	defer func() { _ = session.Close() }()
	var result GuidedLaunchPreview
	observeRoot := func(ctx context.Context) (uint64, error) {
		if initial.binding.Direct {
			identity, _, fsid, bytes, _, err := observeGuidedDirectPhysical(ctx, session.sshClient, session.client.StatVFS, initial.binding.RootLocator, initial.binding.DirectLeaf, false, nil)
			expected := recoverytarget.Identity{Device: initial.binding.ParentDevice, Inode: initial.binding.ParentInode, MountID: initial.binding.ParentMountID}
			if err != nil || identity != expected {
				return 0, ErrRecoveryAPIConflict
			}
			return bytes, result.observeBatchCapacity(fsid, bytes, 0)
		}
		return result.observeRegisteredCapacity(ctx, session, initial)
	}
	var compatible *bool
	compose, images, ports, err := runGuidedPreviewSSH(ctx, session.sshClient, command, &compatible, func(ctx context.Context) error {
		if _, err := observeRoot(ctx); err != nil {
			return err
		}
		return guidedObservationRevalidate(ctx, db, target, requester, initial)
	})
	if err != nil {
		return GuidedLaunchPreview{}, err
	}
	available, err := observeRoot(ctx)
	if err != nil {
		return GuidedLaunchPreview{}, err
	}
	result.SchemaVersion, result.ComposeAvailable, result.AvailableBytes = 1, compose, &available
	result.PortsAvailable, result.ImagesCached, result.PlatformCompatible = ports, images, compatible
	return result, nil
}

func (p *GuidedLaunchPreview) observeRegisteredCapacity(ctx context.Context, session *recoveryTargetSession, snapshot guidedObservationSnapshot) (uint64, error) {
	if err := guidedObservationPhysicalRoot(ctx, session, snapshot); err != nil {
		return 0, err
	}
	vfs, err := session.client.StatVFS(snapshot.binding.RootLocator)
	if err != nil || vfs == nil {
		return 0, ErrRecoveryAPIUnavailable
	}
	revision, err := recoverySFTPFilesystemObservationRevision(vfs)
	if err != nil || revision != snapshot.plan.FilesystemRevision {
		return 0, ErrRecoveryAPIConflict
	}
	bytes, ok := recoveryAvailableBytes(vfs.Bavail, vfs.Frsize)
	if !ok {
		return 0, ErrRecoveryAPIUnavailable
	}
	return uint64(bytes), p.observeBatchCapacity(vfs.Fsid, uint64(bytes), snapshot.root.Policy.ReserveBytes)
}

func (p *GuidedLaunchPreview) observeBatchCapacity(fsid, free uint64, reserve int64) error {
	key := batchFilesystem(fsid)
	if key == "" || reserve < 0 || p.BatchFilesystem != "" && key != p.BatchFilesystem {
		return ErrRecoveryAPIConflict
	}
	available := free - min(free, uint64(reserve))
	if p.BatchFilesystem == "" || available < p.BatchAvailable {
		p.BatchAvailable = available
	}
	p.BatchFilesystem = key
	return nil
}

// RecheckGuidedRecovery observes exact started resources and only appends the
// observation to the encrypted delivery receipt; it never changes job outcome.
func RecheckGuidedRecovery(ctx context.Context, db *gorm.DB, target TargetPort, requester uint, jobID string) (GuidedCheck, error) {
	if _, bounded := ctx.Deadline(); !bounded {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, 2*time.Minute)
		defer cancel()
	}
	initial, err := guidedObservationCapture(ctx, db, target, requester, "", jobID)
	if err != nil {
		return GuidedCheck{}, err
	}
	services, err := guidedRecheckServices(initial.delivery, initial.receipts)
	if err != nil {
		return GuidedCheck{}, err
	}
	parent := path.Dir(initial.delivery.EncryptedDestination)
	if parent == "." {
		parent = ""
	}
	wire := recoverytarget.Request{Version: recoverytarget.SchemaVersion, Operation: "recheck", JobID: jobID, Root: initial.binding.RootLocator, Parent: parent, Name: path.Base(initial.delivery.EncryptedDestination), Expected: &initial.receipts.Inspection.Identity, ExpectedPublishedIdentity: &initial.receipts.Publication.Identity}
	if initial.binding.Direct {
		identity := recoverytarget.Identity{Device: initial.binding.ParentDevice, Inode: initial.binding.ParentInode, MountID: initial.binding.ParentMountID}
		wire.DirectParent = &identity
	}
	status := "ready"
	if initial.plan.DatabaseTargetNodeID != 0 {
		s, err := readSplitTarget(ctx, db, initial.plan.ID, initial.plan.DatabaseTargetNodeID)
		if err != nil || !s.readinessBound(initial) {
			status = "unknown"
		} else {
			ids := make([]string, len(services))
			for i, svc := range services {
				ids[i] = svc.ContainerID
			}
			if _, _, err = s.observe(ctx, db, jobID, initial.receipts.Publication, initial.receipts.Split.Publication, ids, uniqueSplitIDs(initial.receipts.Database.PGContainers)); err != nil {
				status = "unknown"
			}
		}
		if status == "unknown" {
			services = nil
		}
	}
	if initial.receipts.PendingEffect != nil {
		status = "unknown"
	}
	for _, effect := range initial.receipts.Effects {
		if effect.Effect.Kind != GuidedLaunchResolveImage {
			continue
		}
		found := false
		for _, service := range services {
			if service.Service == effect.Effect.Service {
				found = true
				break
			}
		}
		if !found {
			status = "unknown"
		}
	}
	transport := &guidedObservationSSH{target: target, snapshot: initial}
	defer transport.Close()
	observer := guidedWireObserver{transport: transport}
	observe := observer.observe
	if guidedObservationSeparateConnections(initial.binding.Direct) {
		observe = func(ctx context.Context, wire recoverytarget.Request, revalidate func(context.Context) error) (recoverytarget.Response, error) {
			separate := &guidedObservationSSH{target: target, snapshot: initial, allowAuto: true}
			defer separate.Close()
			individual := guidedWireObserver{transport: separate}
			return individual.observe(ctx, wire, revalidate)
		}
	}
	for i := range services {
		services[i].ManifestSHA256 = initial.delivery.LaunchManifestDigest
		wire.Launch = &services[i]
		response, observeErr := observe(ctx, wire, func(ctx context.Context) error {
			return guidedObservationRevalidate(ctx, db, target, requester, initial)
		})
		if observeErr != nil {
			if errors.Is(observeErr, ErrRecoveryAPIConflict) || errors.Is(observeErr, backupasset.ErrNotFound) || ctx.Err() != nil {
				return GuidedCheck{}, observeErr
			}
			if status != "not_ready" {
				status = "unknown"
			}
			continue
		}
		if response.Outcome != recoverytarget.Ready || response.Launch == nil {
			if status != "not_ready" {
				status = "unknown"
			}
			continue
		}
		switch response.Launch.Status {
		case recoverydocker.NotRunning, recoverydocker.NotReady:
			status = "not_ready"
		case recoverydocker.Running:
			if !guidedRunningReady(response.Launch, services[i], guidedRequiresHTTP(initial.receipts, services[i])) {
				if status != "not_ready" {
					status = "unknown"
				}
			}
		default:
			if status != "not_ready" {
				status = "unknown"
			}
		}
	}
	transport.Close()
	check := GuidedCheck{SchemaVersion: 1, CheckedAt: time.Now().UTC(), Status: status}
	err = db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		current, err := guidedObservationLoad(ctx, tx, target, requester, initial.plan.ID, jobID)
		if err != nil {
			return err
		}
		return guidedCommitCheckTx(tx, initial, current, check)
	})
	if err != nil {
		return GuidedCheck{}, err
	}
	return check, nil
}
