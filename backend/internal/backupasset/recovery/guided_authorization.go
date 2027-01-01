package recovery

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"time"
	"unicode"

	"xirang/backend/internal/auth"
	"xirang/backend/internal/model"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const (
	guidedStartIntentDomain = "xirang.recovery.guided-start.v1"
	guidedStartKeyDomain    = "xirang.recovery.guided-start-key.v1"
	guidedAdmissionReason   = "guided recovery: admitted execution deadline v1"
)

// GuidedStartRequest is a private server boundary. Destination is relative to
// a registered root or the exact leaf frozen by a scoped guided plan.
// Proof is transient and must not be logged or persisted.
type GuidedStartRequest struct {
	RequesterID          uint
	Session              RecoveryAuthorizationSession `json:"-"`
	JWTManager           *auth.JWTManager             `json:"-"`
	Proof                string                       `json:"-"`
	PlanID               string
	ExpectedPlanRevision uint64
	PreflightID          string
	IdempotencyKey       string `json:"-"`
	Destination          string `json:"-"`
	LaunchManifestDigest string
	Management           string
	DatabaseScope        string
}

func (GuidedStartRequest) String() string           { return "GuidedStartRequest{redacted}" }
func (request GuidedStartRequest) GoString() string { return request.String() }

// GuidedStartResult does not expose the internal write grant or its secret.
type GuidedStartResult struct {
	PlanID string `json:"plan_id"`
	JobID  string `json:"job_id"`
	Replay bool   `json:"replay"`
}

// ValidGuidedRecoveryDestination validates the complete root-relative delivery
// path before proof issuance and before starting the authorized job.
func ValidGuidedRecoveryDestination(destination string) bool {
	if !validTargetRelativeLocator(destination) || destination == recoveryWorkspaceLocatorDirectory ||
		strings.HasPrefix(destination, recoveryWorkspaceLocatorDirectory+"/") {
		return false
	}
	componentStart := 0
	for index, character := range destination {
		if unicode.IsControl(character) {
			return false
		}
		if character == '/' {
			if index-componentStart > 255 {
				return false
			}
			componentStart = index + 1
		}
	}
	return len(destination)-componentStart <= 255
}

func validateGuidedStartRequest(request GuidedStartRequest, now time.Time) error {
	if now.IsZero() || request.JWTManager == nil || request.RequesterID == 0 ||
		!validOpaqueID(request.PlanID) || request.ExpectedPlanRevision == 0 ||
		!validOpaqueID(request.PreflightID) || !validPlanIdempotencyKey(request.IdempotencyKey) ||
		!validAuthorizationSession(request.Session, request.RequesterID, now) ||
		!validOpaqueID(request.Session.JTI) || !ValidGuidedRecoveryDestination(request.Destination) ||
		(request.LaunchManifestDigest != "" && !validDigest(request.LaunchManifestDigest)) ||
		!validGuidedManagement(request.Management, request.DatabaseScope) {
		return ErrInvalidRecoveryAuthorization
	}
	return nil
}

func guidedStartSessionDigest(session RecoveryAuthorizationSession) string {
	return framedDigest(recoveryAuthorizationSessionDomain, session.JTI,
		strconv.FormatUint(uint64(session.UserID), 10), session.Role,
		strconv.FormatUint(uint64(session.TokenVersion), 10), session.ExpiresAt.UTC().Format(time.RFC3339Nano))
}

func guidedStartKeyDigest(request GuidedStartRequest) string {
	return framedDigest(guidedStartKeyDomain, strconv.FormatUint(uint64(request.RequesterID), 10), request.IdempotencyKey)
}

func guidedStartIntentDigest(request GuidedStartRequest, plan model.BackupAssetRecoveryPlan) string {
	fields := []string{
		strconv.FormatUint(uint64(request.RequesterID), 10), request.PlanID, plan.BindingDigest,
		strconv.FormatUint(request.ExpectedPlanRevision, 10), request.PreflightID,
		request.IdempotencyKey, request.Destination, request.LaunchManifestDigest,
		guidedStartSessionDigest(request.Session),
	}
	if request.Management == "compose" || request.Management == "postgres_cluster" {
		fields = append(fields, request.Management)
	}
	if request.DatabaseScope != "" {
		fields = append(fields, request.DatabaseScope)
	}
	return framedDigest(guidedStartIntentDomain, fields...)
}

// validateGuidedSession uses the same manager's durable and in-process
// revocation checks as authentication. A transaction locks the current user so
// role or token-version changes cannot race the authorization commit.
func validateGuidedSession(ctx context.Context, db *gorm.DB, request GuidedStartRequest, now time.Time, lock bool) error {
	if err := validateGuidedStartRequest(request, now); err != nil {
		return err
	}
	query := db.WithContext(ctx).Select("id", "role", "token_version", "totp_enabled", "totp_reenrollment_required")
	if lock {
		query = query.Clauses(clause.Locking{Strength: clause.LockingStrengthUpdate})
	}
	var user model.User
	result := query.Where("id = ?", request.RequesterID).Limit(1).Find(&user)
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected != 1 || user.Role != request.Session.Role || user.TokenVersion != request.Session.TokenVersion ||
		!user.TOTPEnabled || user.TOTPReenrollmentRequired {
		return ErrAuthorizationDenied
	}
	revoked, err := request.JWTManager.IsSessionRevokedWithDB(ctx, db.WithContext(ctx), request.Session.JTI)
	if err != nil {
		return ErrAuthorizationUnavailable
	}
	if revoked {
		return ErrAuthorizationDenied
	}
	return nil
}

func loadGuidedReadyPlan(ctx context.Context, db *gorm.DB, request GuidedStartRequest, now time.Time, lock bool) (model.BackupAssetRecoveryPlan, error) {
	var plan model.BackupAssetRecoveryPlan
	query := db.WithContext(ctx)
	if lock {
		query = query.Clauses(clause.Locking{Strength: clause.LockingStrengthUpdate})
	}
	loaded := query.Where("id = ? AND requester_id = ?", request.PlanID, request.RequesterID).Limit(1).Find(&plan)
	if loaded.Error != nil {
		return plan, loaded.Error
	}
	if loaded.RowsAffected != 1 || plan.Endpoint != GuidedPlanEndpoint ||
		plan.TransitionRevision != request.ExpectedPlanRevision || PlanState(plan.State) != PlanStatePreflightReady ||
		TargetMode(plan.TargetMode) != TargetModeIsolated || ConflictPolicy(plan.ConflictPolicy) != ConflictFailOnConflict ||
		!validDigest(plan.BindingDigest) ||
		(plan.SecurityDecision != string(SecurityDecisionAllowClean) && plan.SecurityDecision != string(SecurityDecisionAdminOverride)) {
		return plan, ErrAuthorizationDenied
	}
	if lock {
		// Match preflight: plan, repository, then both targets in ID order.
		if err := lockRecoveryAuthorityRepositoryTx(ctx, db, plan.RepositoryID); err != nil {
			return plan, err
		}
		if err := BindSplitPlan(ctx, db, plan); err != nil {
			return plan, err
		}
	}
	if plan.DatabaseTargetNodeID != 0 {
		s, err := readSplitTarget(ctx, db, plan.ID, plan.DatabaseTargetNodeID)
		if err != nil || !s.accepts(plan, request) {
			return plan, ErrSplitTargetUnavailable
		}
	}
	// A scoped target's exact new directory is frozen when its guided plan is
	// created. A caller cannot redirect the proof to a different leaf.
	target, scoped, targetErr := loadGuidedTargetTx(ctx, db, plan)
	if targetErr != nil || (scoped && target.EncryptedLeaf != request.Destination) {
		return plan, ErrAuthorizationDenied
	}
	var preflight model.BackupAssetRecoveryPreflight
	query = db.WithContext(ctx)
	if lock {
		query = query.Clauses(clause.Locking{Strength: clause.LockingStrengthUpdate})
	}
	loaded = query.Where("id = ? AND plan_id = ?", request.PreflightID, plan.ID).Limit(1).Find(&preflight)
	if loaded.Error != nil {
		return plan, loaded.Error
	}
	if loaded.RowsAffected != 1 || validateAuthorizationPreflightBindings(plan, preflight, now) != nil ||
		(request.Management == "postgres_cluster" && !guidedClusterPreflight(preflight, request.LaunchManifestDigest)) {
		return plan, ErrAuthorizationDenied
	}
	return plan, nil
}

// GuidedStartIntentDigest reads the current exact guided plan and preflight for
// proof issuance. It returns no locator or session secret and performs no node
// mutation. Start repeats these checks under transaction locks.
func (service *AuthorizationService) GuidedStartIntentDigest(ctx context.Context, request GuidedStartRequest) (string, error) {
	if (request.Management == "compose" || request.Management == "postgres_cluster") && request.LaunchManifestDigest == "" {
		return "", ErrInvalidRecoveryAuthorization
	}
	if service == nil || service.db == nil {
		return "", ErrAuthorizationUnavailable
	}
	ctx = sourceValidationContext(ctx)
	now := service.now().UTC()
	if err := validateGuidedSession(ctx, service.db, request, now, false); err != nil {
		return "", publicAuthorizationReadError(ctx, err)
	}
	if request.Session.ExpiresAt.UTC().Before(now.Add(auth.StepUpProofTTLForAction(auth.StepUpActionAssetGuidedRecover))) ||
		service.receiptReplayTTL < auth.StepUpProofTTLForAction(auth.StepUpActionAssetGuidedRecover) {
		return "", ErrAuthorizationProofLifetime
	}
	plan, err := loadGuidedReadyPlan(ctx, service.db, request, now, false)
	if err != nil {
		if errors.Is(err, ErrSplitTargetUnavailable) {
			return "", err
		}
		return "", publicAuthorizationReadError(ctx, err)
	}
	if plan.DatabaseTargetNodeID != 0 {
		if _, err := LoadGuidedSplit(ctx, service.db, plan, ""); err != nil {
			return "", ErrSplitTargetUnavailable
		}
	}
	return guidedStartIntentDigest(request, plan), nil
}

func loadGuidedStartReplay(ctx context.Context, db *gorm.DB, request GuidedStartRequest) (GuidedStartResult, bool, error) {
	var delivery model.BackupAssetRecoveryDelivery
	loaded := db.WithContext(ctx).Where("requester_id = ? AND start_idempotency_key_digest = ?",
		request.RequesterID, guidedStartKeyDigest(request)).Limit(1).Find(&delivery)
	if loaded.Error != nil {
		return GuidedStartResult{}, false, loaded.Error
	}
	if loaded.RowsAffected == 0 {
		return GuidedStartResult{}, false, nil
	}
	if delivery.StartSessionDigest != guidedStartSessionDigest(request.Session) {
		return GuidedStartResult{}, true, ErrAuthorizationSessionMismatch
	}
	var job model.BackupAssetRecoveryJob
	loaded = db.WithContext(ctx).Where("id = ?", delivery.JobID).Limit(1).Find(&job)
	if loaded.Error != nil {
		return GuidedStartResult{}, true, loaded.Error
	}
	if loaded.RowsAffected != 1 || job.PlanID != request.PlanID || job.PreflightID != request.PreflightID {
		return GuidedStartResult{}, true, ErrAuthorizationIdempotencyConflict
	}
	var plan model.BackupAssetRecoveryPlan
	loaded = db.WithContext(ctx).Where("id = ? AND requester_id = ?", job.PlanID, request.RequesterID).Limit(1).Find(&plan)
	if loaded.Error != nil {
		return GuidedStartResult{}, true, loaded.Error
	}
	if loaded.RowsAffected != 1 || plan.Endpoint != GuidedPlanEndpoint || job.PlanBindingDigest != plan.BindingDigest ||
		delivery.StartIntentDigest != guidedStartIntentDigest(request, plan) {
		return GuidedStartResult{}, true, ErrAuthorizationIdempotencyConflict
	}
	return GuidedStartResult{PlanID: plan.ID, JobID: job.ID, Replay: true}, true, nil
}

// LookupGuidedStartReplay checks a submitted Start against its durable receipt
// without reading the source. The current session and complete request must
// match; the launch digest comes only from that receipt.
func (service *AuthorizationService) LookupGuidedStartReplay(ctx context.Context, request GuidedStartRequest, startAfterRestore bool) (GuidedStartResult, bool, error) {
	if service == nil || service.db == nil {
		return GuidedStartResult{}, false, ErrAuthorizationUnavailable
	}
	ctx = sourceValidationContext(ctx)
	if err := validateGuidedSession(ctx, service.db, request, service.now().UTC(), false); err != nil {
		return GuidedStartResult{}, false, publicAuthorizationReadError(ctx, err)
	}
	var delivery model.BackupAssetRecoveryDelivery
	loaded := service.db.WithContext(ctx).Where("requester_id = ? AND start_idempotency_key_digest = ?", request.RequesterID, guidedStartKeyDigest(request)).Limit(1).Find(&delivery)
	if loaded.Error != nil {
		return GuidedStartResult{}, false, publicAuthorizationReadError(ctx, loaded.Error)
	}
	if loaded.RowsAffected == 0 {
		var count int64
		if err := service.db.WithContext(ctx).Model(&model.BackupAssetRecoveryDelivery{}).
			Joins("JOIN backup_asset_recovery_jobs AS jobs ON jobs.id = backup_asset_recovery_deliveries.job_id").
			Where("backup_asset_recovery_deliveries.requester_id = ? AND jobs.plan_id = ?", request.RequesterID, request.PlanID).
			Count(&count).Error; err != nil {
			return GuidedStartResult{}, false, publicAuthorizationReadError(ctx, err)
		}
		if count != 0 {
			return GuidedStartResult{}, true, ErrAuthorizationIdempotencyConflict
		}
		return GuidedStartResult{}, false, nil
	}
	if startAfterRestore != (delivery.LaunchManifestDigest != "") {
		return GuidedStartResult{}, true, ErrAuthorizationIdempotencyConflict
	}
	request.LaunchManifestDigest = delivery.LaunchManifestDigest
	if request.Management == "postgres_cluster" {
		receipts, err := readGuidedReceipts(delivery)
		if err != nil || receipts.Management != request.Management {
			return GuidedStartResult{}, true, ErrAuthorizationIdempotencyConflict
		}
		request.LaunchManifestDigest = receipts.ClusterDigest
	}
	result, found, err := loadGuidedStartReplay(ctx, service.db, request)
	return result, found, guidedReplayError(ctx, err)
}

func guidedProofUsed(ctx context.Context, db *gorm.DB, proofDigest string) (bool, error) {
	var count int64
	if err := db.WithContext(ctx).Model(&model.BackupAssetRecoveryDelivery{}).
		Where("start_proof_digest = ?", proofDigest).Count(&count).Error; err != nil {
		return false, err
	}
	if count != 0 {
		return true, nil
	}
	return authorizationProofDigestExists(ctx, db, proofDigest)
}

func verifyGuidedStartProof(ctx context.Context, db *gorm.DB, request GuidedStartRequest, digest string, now time.Time) (*auth.Claims, error) {
	claims, err := request.JWTManager.VerifyGuidedRecoveryProof(db.WithContext(ctx), request.Proof,
		request.RequesterID, request.Session.Role, request.Session.TokenVersion, request.Session.JTI, digest)
	if err != nil {
		if errors.Is(err, auth.ErrGuidedRecoveryVerifierUnavailable) {
			return nil, ErrAuthorizationUnavailable
		}
		return nil, ErrAuthorizationDenied
	}
	if claims == nil || claims.ExpiresAt == nil || !now.Before(claims.ExpiresAt.UTC()) {
		return nil, ErrAuthorizationDenied
	}
	if claims.ExpiresAt.UTC().After(request.Session.ExpiresAt.UTC()) {
		return nil, ErrAuthorizationProofLifetime
	}
	return claims, nil
}

func guidedReplayError(ctx context.Context, err error) error {
	if err == nil {
		return nil
	}
	return publicAuthorizationReadError(ctx, err)
}

// StartGuidedRecovery consumes one intent-bound proof and commits the existing
// grant, job, leases and delivery receipt in a single transaction. Its internal
// grant secret is generated here and is never returned to the caller.
func (service *AuthorizationService) StartGuidedRecovery(ctx context.Context, request GuidedStartRequest) (GuidedStartResult, error) {
	if (request.Management == "compose" || request.Management == "postgres_cluster") && request.LaunchManifestDigest == "" {
		return GuidedStartResult{}, ErrInvalidRecoveryAuthorization
	}
	if service == nil || service.db == nil {
		return GuidedStartResult{}, ErrAuthorizationUnavailable
	}
	ctx = sourceValidationContext(ctx)
	now := service.now().UTC()
	if err := validateGuidedSession(ctx, service.db, request, now, false); err != nil {
		return GuidedStartResult{}, publicAuthorizationReadError(ctx, err)
	}
	if replay, found, err := loadGuidedStartReplay(ctx, service.db, request); found || err != nil {
		return replay, guidedReplayError(ctx, err)
	}
	plan, err := loadGuidedReadyPlan(ctx, service.db, request, now, false)
	if err != nil {
		if replay, found, replayErr := loadGuidedStartReplay(ctx, service.db, request); found || replayErr != nil {
			return replay, guidedReplayError(ctx, replayErr)
		}
		if errors.Is(err, ErrSplitTargetUnavailable) {
			return GuidedStartResult{}, err
		}
		return GuidedStartResult{}, publicAuthorizationReadError(ctx, err)
	}
	intent := guidedStartIntentDigest(request, plan)
	claims, err := verifyGuidedStartProof(ctx, service.db, request, intent, now)
	if err != nil {
		return GuidedStartResult{}, err
	}
	if plan.DatabaseTargetNodeID != 0 {
		if _, err := LoadGuidedSplit(ctx, service.db, plan, ""); err != nil {
			return GuidedStartResult{}, ErrSplitTargetUnavailable
		}
	}
	proofDigest := framedDigest(recoveryAuthorizationProofDomain, claims.ID)
	if used, err := guidedProofUsed(ctx, service.db, proofDigest); err != nil {
		return GuidedStartResult{}, publicAuthorizationReadError(ctx, err)
	} else if used {
		if replay, found, replayErr := loadGuidedStartReplay(ctx, service.db, request); found || replayErr != nil {
			return replay, guidedReplayError(ctx, replayErr)
		}
		return GuidedStartResult{}, ErrAuthorizationProofUsed
	}
	var secretBytes [32]byte
	if _, err := rand.Read(secretBytes[:]); err != nil {
		return GuidedStartResult{}, ErrAuthorizationUnavailable
	}
	secret := base64.RawURLEncoding.EncodeToString(secretBytes[:])
	clear(secretBytes[:])
	defer clearPrivateString(&secret)

	replayExpiry := now.Add(service.receiptReplayTTL)
	if replayExpiry.After(request.Session.ExpiresAt.UTC()) {
		replayExpiry = request.Session.ExpiresAt.UTC()
	}
	grantExpiry := now.Add(service.writeGrantTTL)
	if grantExpiry.After(replayExpiry) {
		grantExpiry = replayExpiry
	}
	if claims.ExpiresAt.Time.UTC().After(replayExpiry) {
		return GuidedStartResult{}, ErrAuthorizationProofLifetime
	}
	base := RecoveryAuthorizationRequest{
		RequesterID: request.RequesterID, PlanID: request.PlanID, ExpectedPlanRevision: request.ExpectedPlanRevision,
		PreflightID: request.PreflightID, Session: request.Session, Reason: "guided recovery",
		Operation: AuthorizationReceiptExecute, Category: AuthorizationReceiptCategoryExecute,
	}
	normalized := normalizedRecoveryAuthorization{
		request: base, proofDigest: proofDigest, sessionDigest: guidedStartSessionDigest(request.Session),
		grantSecretHash: authorizationGrantSecretHash(AuthorizationReceiptCategoryWrite, request.PlanID, "", "", secret),
		grantExpiresAt:  grantExpiry, replayExpiresAt: replayExpiry,
	}
	prepared, err := service.prepareExecuteAggregateForState(ctx, normalized, now, true)
	if err != nil {
		if replay, found, replayErr := loadGuidedStartReplay(ctx, service.db, request); found || replayErr != nil {
			return replay, guidedReplayError(ctx, replayErr)
		}
		return GuidedStartResult{}, publicPreparedExecuteError(err)
	}
	defer clear(prepared.cleanupKey.Key)

	for attempt := range authorizationRetryAttempts {
		observationInput := normalized
		observationInput.request.Operation = AuthorizationReceiptWriteAuthorize
		observationInput.request.Category = AuthorizationReceiptCategoryWrite
		authority, observeErr := service.observeAuthorizationAuthority(ctx, observationInput)
		if observeErr == nil && request.Management == "postgres_cluster" {
			namespace := authority.observation.binding.sourceNamespace
			if namespace == nil || namespace.observation == nil || !namespace.observation.captured.offlineRsync || namespace.observation.captured.composedSource {
				return GuidedStartResult{}, ErrAuthorizationDenied
			}
		} else if observeErr == nil && request.LaunchManifestDigest != "" {
			if err := authorizeGuidedDatabase(request.DatabaseScope, authority.observation.binding.security.PrivateEvidence); err != nil {
				return GuidedStartResult{}, err
			}
		}
		if observeErr == nil {
			var result GuidedStartResult
			created := false
			observeErr = service.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
				startedAt := service.now().UTC()
				if startedAt.Before(authority.observedAt) {
					return ErrAuthorizationDenied
				}
				if err := validateGuidedSession(ctx, tx, request, startedAt, true); err != nil {
					return err
				}
				if replay, found, replayErr := loadGuidedStartReplay(ctx, tx, request); found || replayErr != nil {
					result = replay
					return replayErr
				}
				lockedPlan, err := loadGuidedReadyPlan(ctx, tx, request, startedAt, true)
				if err != nil {
					return err
				}
				if guidedStartIntentDigest(request, lockedPlan) != intent {
					return ErrAuthorizationDenied
				}
				lockedClaims, err := verifyGuidedStartProof(ctx, tx, request, intent, startedAt)
				if err != nil {
					return err
				}
				if framedDigest(recoveryAuthorizationProofDomain, lockedClaims.ID) != proofDigest {
					return ErrAuthorizationDenied
				}
				if used, err := guidedProofUsed(ctx, tx, proofDigest); err != nil {
					return err
				} else if used {
					return ErrAuthorizationProofUsed
				}
				write := normalized
				write.request.Operation = AuthorizationReceiptWriteAuthorize
				write.request.Category = AuthorizationReceiptCategoryWrite
				_, direct, err := loadGuidedTargetTx(ctx, tx, lockedPlan)
				if err != nil {
					return ErrAuthorizationDenied
				}
				if direct {
					write.guidedDeadline = newPlanPreflightExpiry(tx, startedAt, service.policy.ExecutionTimeout)
					write.request.Reason = guidedAdmissionReason
				}
				issued, err := service.persistWriteAuthorizationTx(ctx, tx, write, &lockedPlan, startedAt, authority)
				if err != nil {
					return err
				}
				lockedPlan.State = string(PlanStateAuthorized)
				lockedPlan.TransitionRevision = issued.PlanTransitionRevision
				execute := normalized
				execute.guidedDeadline = write.guidedDeadline
				execute.request.GrantID = issued.GrantID
				execute.request.ExpectedPlanRevision = issued.PlanTransitionRevision
				executed, err := service.persistExecuteAuthorizationTx(ctx, tx, execute, &lockedPlan, prepared, startedAt, authority, true)
				if err != nil {
					return err
				}
				var job model.BackupAssetRecoveryJob
				if err := tx.WithContext(ctx).Where("id = ?", executed.JobID).Take(&job).Error; err != nil {
					return err
				}
				deliveryIntent, err := guidedDeliveryIntentDigest(lockedPlan, job, request.Destination, request.LaunchManifestDigest, request.Management, request.DatabaseScope)
				if err != nil {
					return ErrAuthorizationDenied
				}
				delivery := model.BackupAssetRecoveryDelivery{
					JobID: job.ID, RequesterID: request.RequesterID, IntentDigest: deliveryIntent,
					EncryptedDestination: request.Destination, LaunchManifestDigest: request.LaunchManifestDigest,
					StartIdempotencyKeyDigest: guidedStartKeyDigest(request), StartIntentDigest: intent,
					StartProofDigest: proofDigest, StartSessionDigest: normalized.sessionDigest,
					Phase: "awaiting_files", Revision: 1, CreatedAt: startedAt, UpdatedAt: startedAt,
				}
				if request.Management == "compose" || request.Management == "postgres_cluster" {
					initial := guidedReceipts{Version: 1, IntentDigest: deliveryIntent, Management: request.Management, DatabaseScope: request.DatabaseScope}
					if lockedPlan.DatabaseTargetNodeID != 0 {
						s, err := readSplitTarget(ctx, tx, lockedPlan.ID, lockedPlan.DatabaseTargetNodeID)
						if err != nil {
							return err
						}
						initial.Split = &splitDeliveryReceipt{TargetDigest: s.digest(), NodeID: s.Y.NodeID, Directory: s.Y.Directory, NetworkID: s.Y.Network.ID}
					}
					if request.Management == "postgres_cluster" {
						initial.ClusterDigest, delivery.LaunchManifestDigest = request.LaunchManifestDigest, ""
					}
					receipts, err := json.Marshal(initial)
					if err != nil {
						return ErrAuthorizationUnavailable
					}
					delivery.EncryptedExecutionReceipts = string(receipts)
				}
				if err := tx.WithContext(ctx).Create(&delivery).Error; err != nil {
					return err
				}
				if service.beforePersist != nil {
					if err := service.beforePersist(authorizationPersistBeforeCommit); err != nil {
						return &authorizationFaultError{cause: err}
					}
				}
				if err := ctx.Err(); err != nil {
					return err
				}
				finishedAt := service.now().UTC()
				if finishedAt.Before(startedAt) || !validAuthorizationSession(request.Session, request.RequesterID, finishedAt) ||
					!finishedAt.Before(lockedClaims.ExpiresAt.UTC()) || !finishedAt.Before(grantExpiry) ||
					!finishedAt.Before(replayExpiry) || !finishedAt.Before(authority.expiresAt) ||
					(!authority.observation.expiresAt.IsZero() && !finishedAt.Before(authority.observation.expiresAt)) {
					return ErrAuthorizationDenied
				}
				result = GuidedStartResult{PlanID: lockedPlan.ID, JobID: job.ID}
				created = true
				return nil
			})
			if observeErr == nil {
				if created {
					provider, _ := recoveryJobProvider(ctx, service.db, result.JobID)
					service.metrics.ObserveState(provider, JobStateQueued)
					service.metrics.ObserveCategory(AuthorizationReceiptCategoryExecute, MetricOutcomeSuccess)
					service.writeAuthorizationAudit(ctx, base, RecoveryAuthorizationResult{PlanID: result.PlanID, JobID: result.JobID})
				}
				return result, nil
			}
		}
		if err := ctx.Err(); err != nil {
			return GuidedStartResult{}, err
		}
		if replay, found, replayErr := loadGuidedStartReplay(ctx, service.db, request); found || replayErr != nil {
			return replay, guidedReplayError(ctx, replayErr)
		}
		if isAuthorizationPublicError(observeErr) || isAuthorizationFault(observeErr) ||
			errors.Is(observeErr, context.Canceled) || errors.Is(observeErr, context.DeadlineExceeded) {
			return GuidedStartResult{}, observeErr
		}
		if used, readErr := guidedProofUsed(ctx, service.db, proofDigest); readErr == nil && used {
			return GuidedStartResult{}, ErrAuthorizationProofUsed
		}
		if !isAuthorizationRetryable(observeErr) || attempt+1 == authorizationRetryAttempts {
			return GuidedStartResult{}, ErrAuthorizationUnavailable
		}
		if err := waitForPlanCreateRetry(ctx, attempt); err != nil {
			return GuidedStartResult{}, err
		}
	}
	return GuidedStartResult{}, ErrAuthorizationUnavailable
}
