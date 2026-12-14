package runtime

import (
	"context"
	"errors"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/backupasset/processing"
	"xirang/backend/internal/backupasset/processing/capabilities"
	"xirang/backend/internal/backupasset/processing/capabilityspec"
	"xirang/backend/internal/model"
)

// SetBundledDefinitionsEnabledHook connects the feature lifecycle to the supervisor.
func (runtime *Runtime) SetBundledDefinitionsEnabledHook(hook func(bool)) {
	if runtime != nil && runtime.processingManager != nil {
		runtime.processingManager.bundledDefinitionsEnabled = hook
	}
}

// BundledWorkerHandshake selects the expected definition set independently of
// the Worker's advertisements and publishes it only after registration commits.
func (runtime *Runtime) BundledWorkerHandshake(ctx context.Context, identity processing.WorkerTransportIdentity, request processing.HandshakeRequest) (processing.HandshakeResult, error) {
	if runtime == nil || runtime.processingManager == nil {
		return processing.HandshakeResult{}, processing.ErrProtocolUnavailable
	}
	return runtime.processingManager.bundledHandshake(ctx, identity, request)
}

// BundledWorkerConfirmed gates a successful response on supervisor confirmation.
// A registration without malware can continue to provide the other profiles.
func (runtime *Runtime) BundledWorkerConfirmed() error {
	if runtime == nil || runtime.processingManager == nil {
		return processing.ErrProtocolUnavailable
	}
	manager := runtime.processingManager
	snapshot := manager.bundledDefinition.Load()
	if snapshot == nil {
		return processing.ErrProtocolUnavailable
	}
	if snapshot.malwareAdvertised {
		if _, ok := manager.bundledMalwareIdentity(); !ok {
			return processing.ErrProtocolUnavailable
		}
	}
	return nil
}

// BundledDefinitionFingerprint is suitable for confirming a committed, fresh
// registration to the supervisor. It is empty when scanning is unavailable.
func (runtime *Runtime) BundledDefinitionFingerprint() string {
	if runtime == nil || runtime.processingManager == nil || !runtime.processingManager.bundledPull.Load() {
		return ""
	}
	manager := runtime.processingManager
	snapshot := manager.bundledDefinition.Load()
	if snapshot == nil || !snapshot.candidate || !manager.bundledScanner.Load() {
		return ""
	}
	status, err := manager.definitionStatus()
	if err != nil || status.Candidate.Fingerprint != snapshot.set.Fingerprint ||
		status.Candidate.DailyVersion != snapshot.set.DailyVersion || !status.Candidate.BuiltAt.Equal(snapshot.set.BuiltAt) ||
		status.ActiveInvalid != snapshot.activeInvalid {
		return ""
	}
	now := time.Now()
	if manager.now != nil {
		now = manager.now()
	}
	if !snapshot.set.Fresh(now) {
		return ""
	}
	return snapshot.set.Fingerprint
}

func (runtime *managedProcessingRuntime) bundledHandshake(ctx context.Context, identity processing.WorkerTransportIdentity, request processing.HandshakeRequest) (processing.HandshakeResult, error) {
	if runtime == nil || runtime.bundledProcessingFingerprint == "" {
		return processing.HandshakeResult{}, processing.ErrProtocolUnavailable
	}
	runtime.bundledHandshakeMu.Lock()
	defer runtime.bundledHandshakeMu.Unlock()
	runtime.bundledStateMu.Lock()
	epoch, disabled := runtime.bundledEpoch, runtime.bundledDisabled
	runtime.bundledStateMu.Unlock()
	if disabled {
		return processing.HandshakeResult{}, processing.ErrProtocolUnavailable
	}
	status, statusErr := runtime.definitionStatus()
	set := status.Desired()
	if statusErr != nil {
		set = capabilities.DefinitionSet{Fingerprint: runtime.bundledProcessingFingerprint}
	}
	registry, err := processing.NewProductionCapabilityRegistryWithBundles(processing.BundledCapabilityBundles(runtime.bundledProcessingFingerprint, set.Fingerprint))
	if err != nil {
		return processing.HandshakeResult{}, err
	}
	// The Worker can have selected its advertisements immediately before the
	// supervisor changed definitions. Retry against a fresh status in that case;
	// an incompatible protocol version remains a terminal protocol error.
	if _, err := processing.ValidateHandshake(identity, request, registry); err != nil {
		if errors.Is(err, processing.ErrProtocolCapabilityUnsupported) && bundledStaleMalwareAdvertisement(identity, request, registry) {
			return processing.HandshakeResult{}, processing.ErrProtocolUnavailable
		}
		return processing.HandshakeResult{}, err
	}
	malwareAdvertised := false
	for _, advertisement := range request.Capabilities {
		if advertisement.Capability == capabilityspec.CapabilityMalwareScan {
			malwareAdvertised = true
			break
		}
	}
	now := time.Now()
	if runtime.now != nil {
		now = runtime.now()
	}
	if malwareAdvertised && (statusErr != nil || !set.Fresh(now) || (status.ActiveInvalid && status.Candidate.Fingerprint == "")) {
		return processing.HandshakeResult{}, processing.ErrProtocolUnavailable
	}
	previous := runtime.bundledDefinition.Load()
	verified := previous != nil && previous.verified && !status.ActiveInvalid && previous.set.Fingerprint == set.Fingerprint &&
		previous.set.DailyVersion == set.DailyVersion && previous.set.BuiltAt.Equal(set.BuiltAt)
	if malwareAdvertised && !verified {
		verify := runtime.verifyBundledDefinitions
		if verify == nil {
			verify = capabilities.VerifyDefinitionSet
		}
		if err := verify(set, runtime.bundledProcessingFingerprint); err != nil {
			return processing.HandshakeResult{}, err
		}
		verified = true
	}
	worker := runtime.WorkerProtocol()
	if worker == nil {
		return processing.HandshakeResult{}, processing.ErrProtocolUnavailable
	}
	result, err := worker.HandshakeBundled(ctx, identity, request, registry)
	if err != nil {
		return result, err
	}
	// A status change during registration cannot be acknowledged as the new
	// desired generation. The next handshake converges on the trusted state.
	if statusErr == nil {
		current, err := runtime.definitionStatus()
		desired := current.Desired()
		if err != nil || desired.Fingerprint != set.Fingerprint || desired.DailyVersion != set.DailyVersion ||
			!desired.BuiltAt.Equal(set.BuiltAt) || (current.Candidate.Fingerprint != "") != (status.Candidate.Fingerprint != "") ||
			current.ActiveInvalid != status.ActiveInvalid {
			runtime.bundledScanner.Store(false)
			runtime.notifyBundledChange()
			return processing.HandshakeResult{}, processing.ErrProtocolUnavailable
		}
	}
	runtime.bundledStateMu.Lock()
	if runtime.bundledDisabled || runtime.bundledEpoch != epoch {
		runtime.bundledStateMu.Unlock()
		return processing.HandshakeResult{}, processing.ErrProtocolUnavailable
	}
	runtime.bundledScanner.Store(false)
	runtime.bundledDefinition.Store(&bundledDefinitionSnapshot{set: set, registry: registry, workerID: result.WorkerID, instanceID: request.InstanceID, malwareAdvertised: malwareAdvertised, verified: verified,
		candidate: status.Candidate.Fingerprint != "", activeInvalid: status.ActiveInvalid})
	runtime.bundledStateMu.Unlock()
	select {
	case runtime.wake <- struct{}{}:
	default:
	}
	return result, nil
}

// Only a well-formed malware advertisement with a different pipeline can be
// explained by a definition change. Other unsupported capabilities remain
// protocol errors instead of causing an endless retry.
func bundledStaleMalwareAdvertisement(identity processing.WorkerTransportIdentity, request processing.HandshakeRequest, registry *processing.CapabilityRegistry) bool {
	index := -1
	seen := false
	for i, advertisement := range request.Capabilities {
		if advertisement.Capability != capabilityspec.CapabilityMalwareScan || advertisement.CapabilitySchema != "malware.scan.v1" ||
			advertisement.OutputProfile != capabilityspec.ProfileSignatureScanV1 {
			continue
		}
		if seen {
			return false
		}
		seen = true
		pipeline, ok := registry.ActivePipelineFingerprint(advertisement.Capability, advertisement.OutputProfile)
		if ok && pipeline != advertisement.PipelineFingerprint {
			index = i
		}
	}
	if index < 0 {
		return false
	}
	advertisement := request.Capabilities[index]
	other := request
	other.Capabilities = make([]processing.CapabilityAdvertisement, 0, len(request.Capabilities)-1)
	other.Capabilities = append(other.Capabilities, request.Capabilities[:index]...)
	other.Capabilities = append(other.Capabilities, request.Capabilities[index+1:]...)
	if _, err := processing.ValidateHandshake(identity, other, registry); err != nil {
		return false
	}
	candidateRegistry, err := processing.NewCapabilityRegistry([]processing.CapabilityDefinition{{
		Capability: advertisement.Capability, CapabilitySchema: advertisement.CapabilitySchema,
		PipelineFingerprint: advertisement.PipelineFingerprint, OutputProfile: advertisement.OutputProfile,
	}})
	if err != nil {
		return false
	}
	other.Capabilities = []processing.CapabilityAdvertisement{advertisement}
	_, err = processing.ValidateHandshake(identity, other, candidateRegistry)
	return err == nil
}

func (runtime *managedProcessingRuntime) currentMalwareIdentity(ctx context.Context) (string, string, error) {
	profile, ok := capabilityspec.Lookup(capabilityspec.CapabilityMalwareScan, capabilityspec.ProfileSignatureScanV1, false)
	if !ok {
		return "", "", processing.ErrProtocolUnavailable
	}
	if runtime.bundledProcessingFingerprint != "" {
		snapshot, ok := runtime.bundledMalwareIdentity()
		if !ok {
			return "", "", backupasset.ErrCapabilityUnavailable
		}
		pipeline, ok := snapshot.registry.ActivePipelineFingerprint(profile.Capability, profile.OutputProfile)
		if !ok {
			return "", "", processing.ErrProtocolUnavailable
		}
		return pipeline, snapshot.set.Fingerprint, nil
	}
	fingerprint, err := runtime.activeUpdaterFingerprint(ctx)
	if err != nil || fingerprint == "" {
		return "", fingerprint, err
	}
	registry, err := productionCapabilityRegistryForFingerprint(fingerprint)
	if err != nil {
		return "", "", err
	}
	pipeline, _ := registry.ActivePipelineFingerprint(profile.Capability, profile.OutputProfile)
	return pipeline, fingerprint, nil
}

func (runtime *managedProcessingRuntime) malwarePublicationIdentityTx(ctx context.Context, tx *gorm.DB) (string, string, error) {
	identity, err := runtime.activePublicationIdentityTx(ctx, tx, capabilityspec.CapabilityMalwareScan, capabilityspec.ProfileSignatureScanV1)
	if err != nil || identity.PipelineFingerprint == "" {
		return "", "", err
	}
	if runtime.bundledProcessingFingerprint != "" {
		snapshot, ok := runtime.bundledMalwareIdentity()
		if !ok {
			return "", "", backupasset.ErrCapabilityUnavailable
		}
		pipeline, ok := snapshot.registry.ActivePipelineFingerprint(capabilityspec.CapabilityMalwareScan, capabilityspec.ProfileSignatureScanV1)
		if !ok || pipeline != identity.PipelineFingerprint {
			return "", "", backupasset.ErrCapabilityUnavailable
		}
		return pipeline, snapshot.set.Fingerprint, nil
	}
	fingerprint, err := runtime.activeProcessingFingerprintTx(ctx, tx, true)
	return identity.PipelineFingerprint, fingerprint, err
}

func (runtime *managedProcessingRuntime) bundledPublicationIdentityTx(ctx context.Context, tx *gorm.DB, capability, profile string) (processing.ActivePublicationIdentity, error) {
	snapshot, ok := runtime.bundledMalwareIdentity()
	if !ok {
		return processing.ActivePublicationIdentity{}, backupasset.ErrCapabilityUnavailable
	}
	pipeline, ok := snapshot.registry.ActivePipelineFingerprint(capability, profile)
	if !ok {
		return processing.ActivePublicationIdentity{}, backupasset.ErrCapabilityUnavailable
	}
	var row model.BackupAssetWorkerCapability
	query := tx.WithContext(ctx).Clauses(clause.Locking{Strength: "UPDATE"}).Where(
		"worker_id = ? AND capability = ? AND capability_schema = ? AND output_profile = ? AND pipeline_fingerprint = ? AND health_state = ?",
		snapshot.workerID, capability, "malware.scan.v1", profile, pipeline, "ready",
	).Limit(1).Find(&row)
	if query.Error != nil {
		return processing.ActivePublicationIdentity{}, query.Error
	}
	current, fresh := runtime.bundledMalwareIdentity()
	if query.RowsAffected != 1 || !fresh || current != snapshot {
		return processing.ActivePublicationIdentity{}, backupasset.ErrCapabilityUnavailable
	}
	return processing.ActivePublicationIdentity{PipelineFingerprint: pipeline, SecurityPolicyRevision: processingSecurityPolicyRevision}, nil
}
