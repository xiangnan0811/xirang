package runtime

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"io"
	"path"
	"reflect"
	"strings"
	"time"
	"unicode/utf8"

	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/backupasset/catalog"
	"xirang/backend/internal/backupasset/content"
	"xirang/backend/internal/backupasset/provider"
	"xirang/backend/internal/backupasset/recovery"
	"xirang/backend/internal/backupasset/recoverylaunch"
	"xirang/backend/internal/backupasset/recoverytarget"
	"xirang/backend/internal/model"
	"xirang/backend/internal/secure"

	"gorm.io/gorm"
)

// GuidedComposedEntries exposes the already authenticated selection only to
// recovery's internal eligibility and authorization checks.
func (e *managedComposedSecurityEvidence) GuidedComposedEntries() []provider.RsyncComposedEntry {
	return e.entries
}

type GuidedRecoveryPortView struct {
	HostPort      uint16 `json:"host_port"`
	ContainerPort uint16 `json:"container_port"`
	HostIP        string `json:"host_ip,omitempty"`
}

type GuidedRecoveryMountView struct {
	Source string `json:"source"`
	Target string `json:"target"`
}

type GuidedRecoveryServiceView struct {
	Name        string                    `json:"name"`
	ContainerID string                    `json:"container_id"`
	Image       string                    `json:"image,omitempty"`
	Ports       []GuidedRecoveryPortView  `json:"ports,omitempty"`
	Restart     string                    `json:"restart,omitempty"`
	Mounts      []GuidedRecoveryMountView `json:"mounts,omitempty"`
}

// GuidedRecoveryDeliveryView contains only the owner-visible durable outcome.
type GuidedRecoveryDeliveryView struct {
	DatabaseTargetNodeID        uint                        `json:"database_target_node_id,omitempty"`
	DatabaseAbsoluteDestination string                      `json:"database_absolute_destination,omitempty"`
	DatabasePhase               string                      `json:"database_phase,omitempty"`
	DatabaseFilesPublished      *bool                       `json:"database_files_published,omitempty"`
	DatabaseConnectionVerified  *bool                       `json:"database_connection_verified,omitempty"`
	DatabaseContainerIDs        []string                    `json:"database_container_ids,omitempty"`
	DatabaseReason              string                      `json:"database_reason,omitempty"`
	SchemaVersion               int                         `json:"schema_version"`
	JobID                       string                      `json:"job_id"`
	Phase                       string                      `json:"phase"`
	Destination                 string                      `json:"destination"`
	AbsoluteDestination         string                      `json:"absolute_destination,omitempty"`
	FailureCode                 string                      `json:"failure_code,omitempty"`
	FilesPublished              bool                        `json:"files_published"`
	DatabaseStatus              string                      `json:"database_status"`
	BusinessStatus              string                      `json:"business_status"`
	FidelityLimited             bool                        `json:"fidelity_limited"`
	StartRequested              bool                        `json:"start_requested"`
	Progress                    *recovery.GuidedProgress    `json:"progress,omitempty"`
	FinishedAt                  *time.Time                  `json:"finished_at,omitempty"`
	StoppedStage                string                      `json:"stopped_stage,omitempty"`
	AppStarted                  *bool                       `json:"app_started,omitempty"`
	Management                  string                      `json:"management,omitempty"`
	ProjectName                 string                      `json:"project_name,omitempty"`
	Services                    []GuidedRecoveryServiceView `json:"services,omitempty"`
	LastCheck                   *recovery.GuidedLastCheck   `json:"last_check,omitempty"`
	GuidedReadiness             *recovery.GuidedLastCheck   `json:"guided_readiness,omitempty"`
	RecheckAvailable            bool                        `json:"recheck_available"`
}

func (runtime *Runtime) ResolveGuidedWholePointEntryIDs(ctx context.Context, scope catalog.AuthorizationScope, repositoryID, pointID, generationID string) ([]string, error) {
	if runtime == nil || runtime.foundation == nil || runtime.catalogService == nil {
		return nil, guidedLaunchUnavailable()
	}
	config, err := runtime.foundation.RecoveryConfig()
	if err != nil || !config.Enabled || config.MaxSelectionItems <= 0 {
		return nil, guidedLaunchUnavailable()
	}
	return ResolveGuidedWholePointEntryIDs(ctx, runtime.catalogService, scope, repositoryID, pointID, generationID, min(config.MaxSelectionItems, recovery.MaxRecoverySelectionItems))
}

// guidedPlanSnapshot is private: its source binding must never be exposed in an API.
type guidedPlanSnapshot struct {
	plan  model.BackupAssetRecoveryPlan
	items []model.BackupAssetRecoveryPlanItem
}

func loadGuidedPlanSnapshot(ctx context.Context, db *gorm.DB, requesterID uint, planID string) (guidedPlanSnapshot, error) {
	var snapshot guidedPlanSnapshot
	if requesterID == 0 || backupasset.ValidateOpaqueID(planID) != nil {
		return snapshot, backupasset.ErrNotFound
	}
	validator, err := recovery.NewSourceValidator(db)
	if err != nil {
		return snapshot, guidedLaunchUnavailable()
	}
	err = db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		result := tx.Select("id", "requester_id", "endpoint", "repository_id", "recovery_point_id", "catalog_generation_id", "source_revision_digest", "source_revision_kind", "immutable_locator_digest", "immutable_manifest_digest", "observation_fingerprint", "observed_at", "encrypted_source_locator", "selection_digest", "binding_digest", "target_mode", "conflict_policy", "state", "transition_revision").
			Where("id = ? AND requester_id = ? AND endpoint = ?", planID, requesterID, recovery.GuidedPlanEndpoint).Limit(1).Find(&snapshot.plan)
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected != 1 {
			return backupasset.ErrNotFound
		}
		if snapshot.plan.TargetMode != string(recovery.TargetModeIsolated) || snapshot.plan.ConflictPolicy != string(recovery.ConflictFailOnConflict) || !validRecoveryDowngradeDigest(snapshot.plan.BindingDigest) {
			return recovery.ErrRecoverySourceChanged
		}
		result = tx.Select("id", "plan_id", "ordinal", "recovery_point_id", "catalog_generation_id", "entry_id", "entry_type", "source_fingerprint", "relative_path_digest").Where("plan_id = ?", planID).Order("ordinal ASC").Limit(recovery.MaxRecoverySelectionItems + 1).Find(&snapshot.items)
		if result.Error != nil {
			return result.Error
		}
		if len(snapshot.items) == 0 || len(snapshot.items) > recovery.MaxRecoverySelectionItems {
			return recovery.ErrRecoverySourceChanged
		}
		for i, item := range snapshot.items {
			if item.Ordinal != i || item.PlanID != planID || item.RecoveryPointID != snapshot.plan.RecoveryPointID || item.CatalogGenerationID != snapshot.plan.CatalogGenerationID || backupasset.ValidateAssetRef(backupasset.AssetRef{RecoveryPointID: item.RecoveryPointID, EntryID: item.EntryID}) != nil {
				return recovery.ErrRecoverySourceChanged
			}
		}
		return validator.RevalidatePlanTx(ctx, tx, snapshot.plan)
	}, &sql.TxOptions{Isolation: sql.LevelRepeatableRead})
	if err != nil {
		if ctx.Err() != nil {
			return guidedPlanSnapshot{}, ctx.Err()
		}
		if errors.Is(err, backupasset.ErrNotFound) {
			return guidedPlanSnapshot{}, backupasset.ErrNotFound
		}
		if errors.Is(err, recovery.ErrRecoverySourceChanged) || errors.Is(err, recovery.ErrInvalidExactSelection) {
			return guidedPlanSnapshot{}, recovery.ErrRecoverySourceChanged
		}
		return guidedPlanSnapshot{}, guidedLaunchUnavailable()
	}
	return snapshot, nil
}

// A historical SQL export is a whole cluster, never an application project.
// The caller checks the committed point and stored offline proof on both sides.
func detectGuidedLegacyCluster(ctx context.Context, deps guidedLaunchDependencies, actor content.DeliveryActor, session content.DeliverySession, repositoryID, pointID, generationID string, entryIDs []string, manifestDigest string) (GuidedRecoveryLaunchDetection, error) {
	unsupported := GuidedRecoveryLaunchDetection{Status: recoverylaunch.Unsupported}
	request := recovery.SourceSelectionRequest{RepositoryID: repositoryID, RecoveryPointID: pointID, CatalogGenerationID: generationID, MaxItems: deps.maxItems, TargetMode: recovery.TargetModeIsolated}
	for _, id := range entryIDs {
		request.AssetRefs = append(request.AssetRefs, backupasset.AssetRef{RecoveryPointID: pointID, EntryID: id})
	}
	selection, err := deps.selections.FreezeSelection(ctx, request)
	if err != nil {
		return unsupported, guidedLaunchError(ctx, err)
	}
	if selection.Validate() != nil || selection.RepositoryID != repositoryID || selection.RecoveryPointID != pointID || selection.CatalogGenerationID != generationID || selection.SourceRevision.Immutable == nil || selection.SourceRevision.Immutable.ManifestDigest != manifestDigest {
		return unsupported, recovery.ErrRecoverySourceChanged
	}
	if len(selection.AssetRefs) != 1 {
		return unsupported, nil
	}
	ref := selection.AssetRefs[0]
	dump, err := deps.authorize.Authorize(ctx, actor, ref, content.DeliveryPreview)
	if err != nil {
		return unsupported, guidedLaunchError(ctx, err)
	}
	if !validManagedRecoveryPlanSecurityAsset(selection, ref, dump) || dump.MutableRsync || dump.Size > deps.maxBytes {
		return unsupported, nil
	}
	base := path.Base(dump.Path)
	if base != ".xirang-postgres.sql" && base != ".xirang-docker-postgres.sql" {
		return unsupported, nil
	}
	if dump.Size == 0 {
		return unsupported, nil
	}
	source, err := deps.source.OpenContentSource(ctx, content.SourceRequest{Ref: dump.Ref, CatalogGenerationID: generationID, ExpectedSource: dump.SourceFingerprint, ExpectedEntry: dump.EntryFingerprint, Mode: content.SourceModeSequential, MaxBytes: dump.Size})
	if err != nil || source == nil {
		if source != nil {
			_ = source.Close()
		}
		return unsupported, guidedLaunchError(ctx, err)
	}
	stat, caps, reader := source.Stat(), source.Capabilities(), source.Reader()
	if reader == nil || !caps.Sequential || caps.Provider != backupasset.ProviderRsync || stat.Size != dump.Size || !stat.FingerprintStrong || stat.SourceFingerprint != dump.SourceFingerprint || stat.EntryFingerprint != dump.EntryFingerprint {
		_ = source.Close()
		return unsupported, recovery.ErrRecoverySourceChanged
	}
	// Stream the whole authenticated object once. Keep only the bounded
	// sections used by the target's native dump recognizer.
	hash := sha256.New()
	stream := io.TeeReader(reader, hash)
	prefix := make([]byte, min(dump.Size, 4<<20))
	_, err = io.ReadFull(stream, prefix)
	tail := prefix[max(0, len(prefix)-1024):]
	if rest := dump.Size - int64(len(prefix)); err == nil && rest > 0 {
		last := make([]byte, 1024)
		if rest < 1024 {
			copy(last, tail[rest:])
		} else {
			_, err = io.CopyN(io.Discard, stream, rest-1024)
		}
		if err == nil {
			_, err = io.ReadFull(stream, last[max(0, 1024-rest):])
		}
		tail = last
	}
	if err == nil {
		err = source.Revalidate(ctx)
	}
	if err = errors.Join(err, source.Close()); err != nil {
		return unsupported, guidedLaunchError(ctx, err)
	}
	if hex.EncodeToString(hash.Sum(nil)) != dump.EntryFingerprint {
		return unsupported, recovery.ErrRecoverySourceChanged
	}
	if err := deps.session.Validate(ctx, session); err != nil {
		return unsupported, guidedLaunchError(ctx, err)
	}
	if err := deps.authorize.Reauthorize(ctx, actor, dump, content.DeliveryPreview); err != nil {
		return unsupported, guidedLaunchError(ctx, err)
	}
	current, err := deps.selections.FreezeSelection(ctx, request)
	if err != nil {
		return unsupported, guidedLaunchError(ctx, err)
	}
	if current.Validate() != nil || current.SelectionDigest != selection.SelectionDigest || current.SourceRevisionDigest != selection.SourceRevisionDigest {
		return unsupported, recovery.ErrRecoverySourceChanged
	}
	if recoverytarget.LegacyPGMajor(prefix, tail) == "" {
		return unsupported, nil
	}
	return GuidedRecoveryLaunchDetection{Status: recoverylaunch.Supported, Method: "postgres_cluster", ManifestDigest: dump.EntryFingerprint}, nil
}

// PlanLaunchDigest is an internal authorization input; it never belongs in a response.
func (runtime *Runtime) PlanLaunchDigest(ctx context.Context, actor content.DeliveryActor, session content.DeliverySession, planID string, clusterOnly bool) (string, error) {
	detection, err := runtime.guidedPlanLaunchDetection(ctx, actor, session, planID)
	if err != nil {
		return "", err
	}
	method := recoverylaunch.DockerCompose
	if clusterOnly {
		method = "postgres_cluster"
	}
	if detection.Method != method {
		return "", backupasset.ErrConflict
	}
	return detection.ManifestDigest, nil
}

func planLaunchDigest(ctx context.Context, db *gorm.DB, actor content.DeliveryActor, session content.DeliverySession, planID string, maxItems int,
	detect func(context.Context, content.DeliveryActor, content.DeliverySession, string, string, string, []string) (GuidedRecoveryLaunchDetection, error),
) (string, error) {
	before, err := loadGuidedPlanSnapshot(ctx, db, actor.UserID, planID)
	if err != nil {
		return "", err
	}
	validator, err := recovery.NewSourceValidator(db)
	if err != nil {
		return "", guidedLaunchUnavailable()
	}
	ids, err := guidedFrozenSelectionRoots(ctx, db, before)
	if err != nil {
		return "", err
	}
	refs := make([]backupasset.AssetRef, len(ids))
	for i, id := range ids {
		refs[i] = backupasset.AssetRef{RecoveryPointID: before.plan.RecoveryPointID, EntryID: id}
	}
	checkSelection := func() error {
		selection, err := validator.FreezeSelection(ctx, recovery.SourceSelectionRequest{
			RepositoryID: before.plan.RepositoryID, RecoveryPointID: before.plan.RecoveryPointID,
			CatalogGenerationID: before.plan.CatalogGenerationID, AssetRefs: refs,
			MaxItems: maxItems, TargetMode: recovery.TargetModeIsolated,
		})
		if err != nil {
			return guidedLaunchError(ctx, err)
		}
		if selection.Validate() != nil || selection.SelectionDigest != before.plan.SelectionDigest || selection.SourceRevisionDigest != before.plan.SourceRevisionDigest || len(selection.AssetRefs) != len(before.items) {
			return recovery.ErrRecoverySourceChanged
		}
		return nil
	}
	if err := checkSelection(); err != nil {
		return "", err
	}
	detection, err := detect(ctx, actor, session, before.plan.RepositoryID, before.plan.RecoveryPointID, before.plan.CatalogGenerationID, ids)
	if err != nil {
		return "", err
	}
	if detection.Status != recoverylaunch.Supported || !validRecoveryDowngradeDigest(detection.ManifestDigest) {
		return "", backupasset.ErrConflict
	}
	if err := checkSelection(); err != nil {
		return "", err
	}
	after, err := loadGuidedPlanSnapshot(ctx, db, actor.UserID, planID)
	if err != nil {
		return "", err
	}
	if !reflect.DeepEqual(before, after) {
		return "", recovery.ErrRecoverySourceChanged
	}
	return detection.ManifestDigest, nil
}

// guidedFrozenSelectionRoots reconstructs disjoint explicit roots from the
// frozen inventory. The subsequent freezer and plan validation prove that
// their closure still matches every frozen item and its source facts.
func guidedFrozenSelectionRoots(ctx context.Context, db *gorm.DB, snapshot guidedPlanSnapshot) ([]string, error) {
	entryIDs := make([]string, len(snapshot.items))
	for i, item := range snapshot.items {
		entryIDs[i] = item.EntryID
	}
	var rows []struct {
		EntryID       string
		ParentEntryID *string
		EntryType     string
	}
	result := db.WithContext(ctx).Table("catalog_entries").Select("entry_id, parent_entry_id, entry_type").
		Where("generation_id = ? AND recovery_point_id = ? AND entry_id IN ?", snapshot.plan.CatalogGenerationID, snapshot.plan.RecoveryPointID, entryIDs).Find(&rows)
	if result.Error != nil {
		return nil, guidedLaunchError(ctx, result.Error)
	}
	if len(rows) != len(snapshot.items) {
		return nil, recovery.ErrRecoverySourceChanged
	}
	directories := make(map[string]bool, len(rows))
	for _, row := range rows {
		if row.EntryType == string(backupasset.CatalogEntryDirectory) {
			directories[row.EntryID] = true
		}
	}
	ids := make([]string, 0, len(rows))
	for _, row := range rows {
		if row.ParentEntryID == nil || !directories[*row.ParentEntryID] {
			ids = append(ids, row.EntryID)
		}
	}
	if len(ids) == 0 {
		return nil, recovery.ErrRecoverySourceChanged
	}
	return ids, nil
}

type guidedAuthorizationBackend interface {
	GuidedStartIntentDigest(context.Context, recovery.GuidedStartRequest) (string, error)
	StartGuidedRecovery(context.Context, recovery.GuidedStartRequest) (recovery.GuidedStartResult, error)
}

func (runtime *Runtime) LookupGuidedStartReplay(ctx context.Context, request recovery.GuidedStartRequest, start bool) (recovery.GuidedStartResult, bool, error) {
	if runtime == nil || runtime.recoveryAuthorization == nil || runtime.recoveryAuthorization.publication == nil {
		return recovery.GuidedStartResult{}, false, recovery.ErrRecoveryPlanUnavailable
	}
	graph, release, ok := runtime.recoveryAuthorization.publication.acquireAdmission()
	if !ok {
		return recovery.GuidedStartResult{}, false, recovery.ErrRecoveryPlanUnavailable
	}
	defer release()
	backend, ok := graph.authorization.(interface {
		LookupGuidedStartReplay(context.Context, recovery.GuidedStartRequest, bool) (recovery.GuidedStartResult, bool, error)
	})
	if !ok || backend == nil {
		return recovery.GuidedStartResult{}, false, recovery.ErrRecoveryPlanUnavailable
	}
	return backend.LookupGuidedStartReplay(ctx, request, start)
}

func (runtime *Runtime) GuidedStartIntentDigest(ctx context.Context, request recovery.GuidedStartRequest) (string, error) {
	if runtime == nil || runtime.recoveryAuthorization == nil || runtime.recoveryAuthorization.publication == nil {
		return "", recovery.ErrRecoveryPlanUnavailable
	}
	graph, release, ok := runtime.recoveryAuthorization.publication.acquireAdmission()
	if !ok {
		return "", recovery.ErrRecoveryPlanUnavailable
	}
	defer release()
	backend, ok := graph.authorization.(guidedAuthorizationBackend)
	if !ok || backend == nil {
		return "", recovery.ErrRecoveryPlanUnavailable
	}
	return backend.GuidedStartIntentDigest(ctx, request)
}

func (runtime *Runtime) StartGuidedRecovery(ctx context.Context, request recovery.GuidedStartRequest) (recovery.GuidedStartResult, error) {
	if runtime == nil || runtime.recoveryAuthorization == nil || runtime.recoveryAuthorization.publication == nil {
		return recovery.GuidedStartResult{}, recovery.ErrRecoveryPlanUnavailable
	}
	graph, release, ok := runtime.recoveryAuthorization.publication.acquireAdmission()
	if !ok {
		return recovery.GuidedStartResult{}, recovery.ErrRecoveryPlanUnavailable
	}
	defer release()
	backend, ok := graph.authorization.(guidedAuthorizationBackend)
	if !ok || backend == nil {
		return recovery.GuidedStartResult{}, recovery.ErrRecoveryPlanUnavailable
	}
	result, err := backend.StartGuidedRecovery(ctx, request)
	if err == nil && result.JobID != "" && graph.worker != nil {
		graph.worker.TryWake(result.JobID)
	}
	return result, err
}

func (runtime *Runtime) guidedReadDB() *gorm.DB {
	if runtime == nil || runtime.contentAuthorizer == nil {
		return nil
	}
	return runtime.contentAuthorizer.db
}

func guidedReadError(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if errors.Is(err, backupasset.ErrNotFound) {
		return backupasset.ErrNotFound
	}
	return recovery.ErrRecoveryAPIUnavailable
}

// GetGuidedJob uses only durable owner-scoped rows, even if the source is gone.
func (runtime *Runtime) GetGuidedJob(ctx context.Context, requesterID uint, planID string) (*string, error) {
	return runtime.getRecoveryPlanJob(ctx, requesterID, planID, recovery.GuidedPlanEndpoint)
}

// GetControlledJob reads the durable job for an original controlled plan.
func (runtime *Runtime) GetControlledJob(ctx context.Context, requesterID uint, planID string) (*string, error) {
	return runtime.getRecoveryPlanJob(ctx, requesterID, planID, "/api/v1/recovery-plans")
}

func (runtime *Runtime) getRecoveryPlanJob(ctx context.Context, requesterID uint, planID, endpoint string) (*string, error) {
	ctx = nonNilRecoveryRuntimeContext(ctx)
	db := runtime.guidedReadDB()
	if db == nil {
		return nil, recovery.ErrRecoveryAPIUnavailable
	}
	if requesterID == 0 || backupasset.ValidateOpaqueID(planID) != nil {
		return nil, backupasset.ErrNotFound
	}
	var row struct {
		ID    string
		JobID *string
	}
	result := db.WithContext(ctx).Table("backup_asset_recovery_plans AS p").Select("p.id, j.id AS job_id").Joins("LEFT JOIN backup_asset_recovery_jobs AS j ON j.plan_id = p.id").Where("p.id = ? AND p.requester_id = ? AND p.endpoint = ?", planID, requesterID, endpoint).Limit(1).Scan(&row)
	if result.Error != nil {
		return nil, guidedReadError(ctx, result.Error)
	}
	if result.RowsAffected != 1 {
		return nil, backupasset.ErrNotFound
	}
	if row.JobID != nil && backupasset.ValidateOpaqueID(*row.JobID) != nil {
		return nil, recovery.ErrRecoveryAPIUnavailable
	}
	return row.JobID, nil
}

func guidedDeliveryTerminalProjection(delivery *model.BackupAssetRecoveryDelivery, state recovery.JobState, workspacePhase string, dispatchUnknown, receiptKnown bool) {
	if state == recovery.JobStateCanceled || state == recovery.JobStateFailed || state == recovery.JobStateNeedsAttention {
		switch delivery.Phase {
		case "awaiting_files":
			if dispatchUnknown || (state == recovery.JobStateCanceled && !receiptKnown) {
				delivery.Phase, delivery.FailureCode = "unknown", "dispatch_unknown"
			} else if state != recovery.JobStateCanceled || workspacePhase != string(recovery.WorkspacePhaseNone) || delivery.FailureCode != "" {
				delivery.Phase, delivery.FailureCode = "failed", "unavailable"
			}
		case "failed":
			if dispatchUnknown {
				delivery.Phase, delivery.FailureCode = "unknown", "dispatch_unknown"
			}
		case "published", "starting":
			if dispatchUnknown || !receiptKnown || (delivery.Phase == "starting" && delivery.EncryptedExecutionReceipts == "") {
				delivery.Phase, delivery.FailureCode = "unknown", "dispatch_unknown"
			} else {
				delivery.Phase, delivery.FailureCode = "failed", "unavailable"
			}
		case "publishing", "checking":
			delivery.Phase, delivery.FailureCode = "unknown", "dispatch_unknown"
		}
	}
}

func validGuidedDestination(value string) bool {
	if value == "" || len(value) > 4096 || !utf8.ValidString(value) || strings.ContainsAny(value, "\\\x00") || strings.HasPrefix(value, "/") || path.Clean(value) != value || value == "." || value == ".." || strings.HasPrefix(value, "../") {
		return false
	}
	if len(value) >= 2 && value[1] == ':' {
		drive := value[0]
		if drive >= 'a' && drive <= 'z' || drive >= 'A' && drive <= 'Z' {
			return false
		}
	}
	return true
}

// A terminal job may still have an executing goroutine completing its final
// receipt write. Only the newest unambiguous attempt can supply live progress.
func guidedTerminalProgressAttemptMatches(ctx context.Context, db *gorm.DB, jobID, attemptID string) bool {
	if attemptID == "" {
		return false
	}
	var matches int64
	result := db.WithContext(ctx).Table("backup_asset_recovery_attempts AS a").
		Where("a.job_id = ? AND a.id = ?", jobID, attemptID).
		Where("NOT EXISTS (SELECT 1 FROM backup_asset_recovery_attempts AS newer WHERE newer.job_id = a.job_id AND newer.id <> a.id AND newer.created_at >= a.created_at)").
		Count(&matches)
	return result.Error == nil && matches == 1
}

// The active node lease is transferred in the same transaction as a takeover.
// Match its owner and fence to the attempt before using any live observation.
func guidedActiveProgressAttempt(ctx context.Context, db *gorm.DB, jobID string) (string, error) {
	var attempts []struct{ ID string }
	result := db.WithContext(ctx).Table("backup_asset_recovery_node_leases AS l").
		Joins("JOIN backup_asset_recovery_attempts AS a ON a.id = l.attempt_id AND a.job_id = l.job_id AND a.owner_id = l.owner_id AND a.fence = l.fence").
		Where("l.job_id = ? AND l.state = ? AND a.state IN ?", jobID, "active", []string{string(recovery.AttemptStateClaimed), string(recovery.AttemptStateRunning)}).
		Select("a.id").Limit(2).Scan(&attempts)
	if result.Error != nil {
		return "", result.Error
	}
	if len(attempts) != 1 || backupasset.ValidateOpaqueID(attempts[0].ID) != nil {
		return "", nil
	}
	return attempts[0].ID, nil
}

// GetGuidedDelivery reads the encrypted destination through its model hook and
// selects only the fields needed for the public projection.
func (runtime *Runtime) GetGuidedDelivery(ctx context.Context, requesterID uint, jobID string) (GuidedRecoveryDeliveryView, error) {
	return runtime.getGuidedDelivery(ctx, requesterID, jobID, true)
}

func (runtime *Runtime) getGuidedDelivery(ctx context.Context, requesterID uint, jobID string, rereadTerminal bool) (GuidedRecoveryDeliveryView, error) {
	ctx = nonNilRecoveryRuntimeContext(ctx)
	db := runtime.guidedReadDB()
	if db == nil {
		return GuidedRecoveryDeliveryView{}, recovery.ErrRecoveryAPIUnavailable
	}
	if requesterID == 0 || backupasset.ValidateOpaqueID(jobID) != nil {
		return GuidedRecoveryDeliveryView{}, backupasset.ErrNotFound
	}
	var row struct {
		model.BackupAssetRecoveryDelivery `gorm:"embedded"`
		JobState                          string `gorm:"column:job_state"`
		FailureCategory                   string `gorm:"column:failure_category"`
		WorkspacePhase                    string `gorm:"column:workspace_phase"`
		PlanID                            string `gorm:"column:plan_id"`
		ProgressReceipts                  string `gorm:"column:progress_receipts"`
	}
	result := db.WithContext(ctx).Model(&model.BackupAssetRecoveryDelivery{}).
		Select("backup_asset_recovery_deliveries.job_id", "backup_asset_recovery_deliveries.encrypted_destination", "backup_asset_recovery_deliveries.encrypted_execution_receipts AS progress_receipts", "backup_asset_recovery_deliveries.intent_digest", "backup_asset_recovery_deliveries.launch_manifest_digest", "backup_asset_recovery_deliveries.publication_evidence_digest", "backup_asset_recovery_deliveries.phase", "backup_asset_recovery_deliveries.published_at", "backup_asset_recovery_deliveries.failure_code", "j.state AS job_state", "j.failure_category", "j.workspace_phase AS workspace_phase", "p.id AS plan_id").
		Joins("JOIN backup_asset_recovery_jobs AS j ON j.id = backup_asset_recovery_deliveries.job_id").
		Joins("JOIN backup_asset_recovery_plans AS p ON p.id = j.plan_id").
		Where("backup_asset_recovery_deliveries.job_id = ? AND backup_asset_recovery_deliveries.requester_id = ? AND p.requester_id = ? AND p.endpoint = ?", jobID, requesterID, requesterID, recovery.GuidedPlanEndpoint).Limit(1).Scan(&row)
	if result.Error != nil {
		return GuidedRecoveryDeliveryView{}, guidedReadError(ctx, result.Error)
	}
	if result.RowsAffected != 1 {
		return GuidedRecoveryDeliveryView{}, backupasset.ErrNotFound
	}
	delivery := &row.BackupAssetRecoveryDelivery
	if err := delivery.AfterFind(db); err != nil {
		return GuidedRecoveryDeliveryView{}, guidedReadError(ctx, err)
	}
	switch delivery.Phase {
	case "awaiting_files", "publishing", "published", "starting", "checking", "succeeded", "failed", "unknown":
	default:
		return GuidedRecoveryDeliveryView{}, recovery.ErrRecoveryAPIUnavailable
	}
	switch delivery.FailureCode {
	case "", "conflict", "source_drift", "unavailable", "invalid_request", "launch_failed", "dispatch_unknown", "insufficient_space", "execution_timeout", "readiness_timeout", "readiness_failed":
	default:
		return GuidedRecoveryDeliveryView{}, recovery.ErrRecoveryAPIUnavailable
	}
	if !validGuidedDestination(delivery.EncryptedDestination) || (delivery.LaunchManifestDigest != "" && !validRecoveryDowngradeDigest(delivery.LaunchManifestDigest)) {
		return GuidedRecoveryDeliveryView{}, recovery.ErrRecoveryAPIUnavailable
	}
	var plan model.BackupAssetRecoveryPlan
	result = db.WithContext(ctx).Select("id", "endpoint", "target_mode", "conflict_policy", "target_node_id", "target_root_id", "encrypted_target_root_locator", "root_locator_digest").
		Where("id = ? AND requester_id = ? AND endpoint = ?", row.PlanID, requesterID, recovery.GuidedPlanEndpoint).Limit(1).Find(&plan)
	if result.Error != nil {
		return GuidedRecoveryDeliveryView{}, guidedReadError(ctx, result.Error)
	}
	if result.RowsAffected != 1 {
		return GuidedRecoveryDeliveryView{}, recovery.ErrRecoveryAPIUnavailable
	}
	absoluteDestination, err := recovery.GuidedAbsoluteDestination(ctx, db, plan, delivery.EncryptedDestination)
	if err != nil {
		return GuidedRecoveryDeliveryView{}, guidedReadError(ctx, err)
	}
	state := recovery.JobState(row.JobState)
	if !state.Valid() || state == recovery.JobStateDegraded || (state == recovery.JobStateSucceeded) != (delivery.Phase == "succeeded") {
		return GuidedRecoveryDeliveryView{}, recovery.ErrRecoveryAPIUnavailable
	}
	published := delivery.PublishedAt != nil
	switch delivery.Phase {
	case "awaiting_files", "publishing":
		if published {
			return GuidedRecoveryDeliveryView{}, recovery.ErrRecoveryAPIUnavailable
		}
	case "published", "starting", "checking", "succeeded":
		if !published {
			return GuidedRecoveryDeliveryView{}, recovery.ErrRecoveryAPIUnavailable
		}
	}
	if (delivery.Phase == "starting" || delivery.Phase == "checking") && delivery.LaunchManifestDigest == "" {
		return GuidedRecoveryDeliveryView{}, recovery.ErrRecoveryAPIUnavailable
	}
	terminal := state == recovery.JobStateSucceeded || state == recovery.JobStateFailed || state == recovery.JobStateCanceled || state == recovery.JobStateNeedsAttention
	var progress *recovery.GuidedProgress
	var receiptFacts *recovery.GuidedReceiptFacts
	var guidedReadiness *recovery.GuidedLastCheck
	var recheckAvailable bool
	var dispatchUnknown, receiptKnown bool
	plaintext, decryptErr := secure.DecryptIfNeeded(row.ProgressReceipts)
	if decryptErr == nil {
		delivery.EncryptedExecutionReceipts = plaintext
		dispatchUnknown, receiptKnown = recovery.GuidedReceiptDispatchUnknown(*delivery)
	}
	guidedDeliveryTerminalProjection(delivery, state, row.WorkspacePhase, dispatchUnknown, receiptKnown)
	if decryptErr == nil {
		privateReceipt := *delivery
		// Cancellation before any file effect retains the public awaiting_files
		// phase. Database import, however, is no longer scheduled.
		if terminal && privateReceipt.Phase == "awaiting_files" {
			privateReceipt.Phase = "failed"
		}
		guidedReadiness = recovery.ProjectGuidedReadiness(state, row.FailureCategory, privateReceipt)
		if terminal {
			recheckAvailable = recovery.GuidedRecheckAvailable(privateReceipt)
		}
		progress = recovery.GuidedReceiptProgress(privateReceipt)
		receiptFacts = recovery.GuidedReceiptSummary(privateReceipt)
	}
	var live *recovery.GuidedProgress
	var liveAttemptID string
	if manager, ok := runtime.recoveryManager.(*managedRecoveryRuntime); ok && manager != nil {
		if graph, release, acquired := manager.publication.acquire(); acquired {
			if graph.guidedProgress != nil {
				live, liveAttemptID = graph.guidedProgress.SnapshotWithAttempt(jobID)
			}
			release()
		}
	}
	liveMatched := false
	if terminal {
		if live != nil && guidedTerminalProgressAttemptMatches(ctx, db, jobID, liveAttemptID) {
			progress, liveMatched = live, true
		}
	} else if progress != nil || live != nil {
		attemptID, err := guidedActiveProgressAttempt(ctx, db, jobID)
		if err != nil {
			return GuidedRecoveryDeliveryView{}, guidedReadError(ctx, err)
		}
		if progress != nil && (attemptID == "" || progress.AttemptID != attemptID) {
			progress = nil
		}
		if live != nil && attemptID != "" && liveAttemptID == attemptID && live.AttemptID == attemptID {
			progress, liveMatched = live, true
		}
	}
	if rereadTerminal && terminal && !liveMatched {
		// The worker may have saved the final receipt and removed its tracker
		// after the first read. Re-read the full owner-scoped view once so its
		// outcome and diagnostics come from the same authoritative snapshot.
		return runtime.getGuidedDelivery(ctx, requesterID, jobID, false)
	}
	view := GuidedRecoveryDeliveryView{SchemaVersion: 1, JobID: delivery.JobID, Phase: delivery.Phase, Destination: delivery.EncryptedDestination, AbsoluteDestination: absoluteDestination, FailureCode: delivery.FailureCode, FilesPublished: delivery.PublishedAt != nil, StartRequested: delivery.LaunchManifestDigest != "", Progress: progress, GuidedReadiness: guidedReadiness, RecheckAvailable: recheckAvailable}
	view.BusinessStatus, view.DatabaseStatus = "unverified", "unknown"
	if receiptFacts != nil {
		view.DatabaseStatus, view.FidelityLimited = receiptFacts.DatabaseStatus, receiptFacts.FidelityLimited
		view.DatabaseReason = receiptFacts.DatabaseReason
		view.DatabaseContainerIDs = receiptFacts.DatabaseContainerIDs
		if receiptFacts.DatabaseTargetNodeID != 0 {
			view.DatabaseTargetNodeID, view.DatabaseAbsoluteDestination = receiptFacts.DatabaseTargetNodeID, receiptFacts.DatabaseAbsoluteDestination
			view.DatabasePhase = receiptFacts.DatabasePhase
			view.DatabaseFilesPublished, view.DatabaseConnectionVerified = &receiptFacts.DatabaseFilesPublished, &receiptFacts.DatabaseConnectionVerified
		}
		view.AppStarted, view.LastCheck = receiptFacts.AppStarted, receiptFacts.LastCheck
		if view.StartRequested {
			view.Management = receiptFacts.Management
			view.ProjectName = receiptFacts.ProjectName
			for _, service := range receiptFacts.Services {
				projected := GuidedRecoveryServiceView{Name: service.Name, ContainerID: service.ContainerID, Image: service.Image, Restart: service.Restart}
				for _, port := range service.Ports {
					projected.Ports = append(projected.Ports, GuidedRecoveryPortView{HostIP: port.HostIP, HostPort: port.HostPort, ContainerPort: port.ContainerPort})
				}
				for _, mount := range service.Mounts {
					projected.Mounts = append(projected.Mounts, GuidedRecoveryMountView{Source: mount.Source, Target: mount.Target})
				}
				view.Services = append(view.Services, projected)
			}
		}
	}
	if terminal {
		if progress != nil && state != recovery.JobStateSucceeded {
			view.StoppedStage = progress.Stage
		}
		var attempt struct{ ClosedAt *time.Time }
		latest := db.WithContext(ctx).Table("backup_asset_recovery_attempts AS a").Select("a.closed_at").
			Where("a.job_id = ? AND NOT EXISTS (SELECT 1 FROM backup_asset_recovery_attempts AS newer WHERE newer.job_id = a.job_id AND newer.id <> a.id AND newer.created_at >= a.created_at)", jobID).Limit(1).Scan(&attempt)
		if latest.Error != nil {
			return GuidedRecoveryDeliveryView{}, guidedReadError(ctx, latest.Error)
		}
		if latest.RowsAffected == 1 && attempt.ClosedAt != nil && !attempt.ClosedAt.IsZero() {
			finished := attempt.ClosedAt.UTC()
			view.FinishedAt = &finished
		}
	}
	return view, nil
}
