package repository

import (
	"context"
	"errors"
	"fmt"
	"math"
	"time"

	"gorm.io/gorm"

	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/backupasset/authoritylock"
)

const autoLinkBatchSize = 100

var (
	errAutoConnectAuthorization   = errors.New("automatic authorization unavailable")
	errAutoConnectProbe           = errors.New("automatic provider probe failed")
	errAutoConnectProviderTimeout = errors.New("automatic provider probe timed out")
	errAutoConnectRisk            = errors.New("automatic risk or identity changed")
)

// AutoConnectReason projects only stable, non-sensitive reason codes.
func AutoConnectReason(err error) string {
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return "deadline"
	case errors.Is(err, context.Canceled):
		return "canceled"
	case errors.Is(err, errAutoConnectAuthorization), errors.Is(err, backupasset.ErrForbidden), errors.Is(err, gorm.ErrRecordNotFound):
		return "authorization"
	case errors.Is(err, errAutoConnectProviderTimeout):
		return "provider_timeout"
	case errors.Is(err, errAutoConnectProbe):
		return "probe_failed"
	case errors.Is(err, errAutoConnectRisk), errors.Is(err, backupasset.ErrConflict):
		return "risk_or_identity_changed"
	default:
		return "unavailable"
	}
}

type autoLinkCandidate struct {
	grant    autoLinkGrant
	request  ConnectRequest
	actor    RequestContext
	provider backupasset.ProviderKind
}

// Each adapter's automatic probe has a finite upper bound even when several
// independently bounded provider commands are needed.
func autoConnectProbeBudget(kind backupasset.ProviderKind, operationTimeout time.Duration) (time.Duration, error) {
	commands := time.Duration(1)
	switch kind {
	case backupasset.ProviderRestic:
		commands = 2 // version and config
	case backupasset.ProviderRclone:
		commands = 7 // version, features, list, and up to four range checks
	}
	if operationTimeout <= 0 || operationTimeout > (time.Duration(math.MaxInt64)-3*time.Second)/commands {
		return 0, fmt.Errorf("%w: automatic connection budget overflow", backupasset.ErrInvalidState)
	}
	return commands * operationTimeout, nil
}

// Reserve a full timeout for each command in the existing probe implementations
// plus bounded database preparation, revalidation, and transaction retries.
func autoConnectGroupBudget(candidates []autoLinkCandidate, operationTimeout time.Duration) (time.Duration, error) {
	budget := time.Minute
	for _, candidate := range candidates {
		probeBudget, err := autoConnectProbeBudget(candidate.provider, operationTimeout)
		if err != nil {
			return 0, err
		}
		itemBudget := probeBudget + 3*time.Second
		if budget > time.Duration(math.MaxInt64)-itemBudget {
			return 0, fmt.Errorf("%w: automatic connection budget overflow", backupasset.ErrInvalidState)
		}
		budget += itemBudget
	}
	return budget, nil
}

// Bound the risk grant reads and authority revalidation independently of the
// ordinary page; no provider work occurs in this stage.
func autoConnectPreflightBudget(riskCount int) (time.Duration, error) {
	if riskCount < 0 || int64(riskCount) > (math.MaxInt64-int64(time.Minute))/int64(3*time.Second) {
		return 0, fmt.Errorf("%w: automatic preflight budget overflow", backupasset.ErrInvalidState)
	}
	return time.Minute + time.Duration(riskCount)*3*time.Second, nil
}

// SetAutoConnectAdmission is installed once while composing runtime, before
// background work starts. The callback must check requested state and the
// completed inventory through the provided transaction.
func (service *Service) SetAutoConnectAdmission(admit func(context.Context, *gorm.DB) error) {
	service.autoConnectAdmission = admit
}

// SetAutoConnectWake installs the runtime's nonblocking reconciliation signal.
func (service *Service) SetAutoConnectWake(wake func()) { service.autoConnectWake = wake }

func (service *Service) autoConnectAdmissionTx(ctx context.Context, tx *gorm.DB) error {
	if err := authoritylock.LockAutomation(ctx, tx); err != nil {
		return err
	}
	if service.autoConnectAdmission == nil {
		return fmt.Errorf("%w: automatic admission unavailable", backupasset.ErrInvalidState)
	}
	return service.autoConnectAdmission(ctx, tx)
}

// AutoConnect probes a bounded set of administrator-authorized scopes and
// commits all prepared links atomically when they cover protected-history risk.
// It does not mutate Provider bytes or change a task's publication mode.
func (service *Service) AutoConnect(ctx context.Context) error {
	return service.autoConnect(ctx, nil)
}

// AutoConnectBackground retains the ordinary deadline except for a protected
// group, whose bounded budget is derived from its number of risk pages.
func (service *Service) AutoConnectBackground(ctx, ordinaryCtx context.Context) error {
	return service.autoConnect(ordinaryCtx, ctx)
}

func (service *Service) autoConnect(ctx, background context.Context) error {
	if service == nil || service.db == nil {
		return fmt.Errorf("%w: automatic connection unavailable", backupasset.ErrInvalidState)
	}
	select {
	case service.autoConnectToken <- struct{}{}:
		defer func() { <-service.autoConnectToken }()
	case <-ctx.Done():
		return ctx.Err()
	}
	if err := service.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error { return service.autoConnectAdmissionTx(ctx, tx) }); err != nil {
		return err
	}
	var grants []autoLinkGrant
	grantQuery := func() *gorm.DB {
		return service.db.WithContext(ctx).Table("backup_asset_auto_links AS g").Select("g.*").Joins("JOIN tasks t ON t.id = g.task_id").Where("t.archived_at IS NULL").Where("NOT EXISTS (SELECT 1 FROM task_repository_links l WHERE l.task_id = g.task_id)")
	}
	if err := grantQuery().Where("g.task_id > ?", service.autoConnectAfter).Order("g.task_id").Limit(autoLinkBatchSize).Scan(&grants).Error; err != nil {
		return err
	}
	if len(grants) == autoLinkBatchSize {
		service.autoConnectAfter = grants[len(grants)-1].TaskID
	} else {
		service.autoConnectAfter = 0
	}
	candidates := make([]autoLinkCandidate, 0, len(grants))
	authorizationBlocked := false
	authorityChanged := false
	loadCandidate := func(grant autoLinkGrant) error {
		if grant.ActorID == 0 {
			authorizationBlocked = true
			return nil
		}
		request := ConnectRequest{TaskID: grant.TaskID, autoLinkFingerprint: grant.Fingerprint, autoLinkActorID: grant.ActorID, autoLinkTargetIdentity: grant.TargetIdentity}
		task, err := service.loadAutoLinkTaskSnapshot(ctx, request)
		if errors.Is(err, backupasset.ErrForbidden) || errors.Is(err, gorm.ErrRecordNotFound) {
			authorizationBlocked = true
			return nil
		}
		if errors.Is(err, errAutoLinkTargetIdentity) {
			authorityChanged = true
			return nil
		}
		if errors.Is(err, backupasset.ErrConflict) {
			// A missing successful backup is not a grant failure. A stale
			// approved scope, however, must be reported as blocked authority.
			scope, scopeErr := autoLinkScope(service.db.WithContext(ctx), grant.TaskID)
			if scopeErr != nil {
				return scopeErr
			}
			authorityChanged = authorityChanged || scope != grant.Fingerprint
			return nil
		}
		if err != nil {
			return err
		}
		kind := bindingProviderForTask(task)
		if !isComposedTask(task) && (kind == backupasset.ProviderRsync || kind == backupasset.ProviderRestic || kind == backupasset.ProviderRclone) {
			candidates = append(candidates, autoLinkCandidate{grant: grant, request: request, actor: RequestContext{Actor: backupasset.AuditActor{UserID: grant.ActorID, Role: "admin"}}, provider: kind})
		}
		return nil
	}
	seen := make(map[uint]bool, len(grants))
	for _, grant := range grants {
		seen[grant.TaskID] = true
		if err := loadCandidate(grant); err != nil {
			return err
		}
	}
	protected := false
	for _, candidate := range candidates {
		protected = protected || candidate.provider == backupasset.ProviderRestic
	}
	var risk []uint
	riskIDs := make(map[uint]bool)
	if protected {
		var err error
		risk, err = AutomationRisk(ctx, service.db.WithContext(ctx))
		if err != nil {
			return err
		}
		if background != nil && len(risk) > 0 {
			if err := ctx.Err(); err != nil {
				return err
			}
			budget, err := autoConnectPreflightBudget(len(risk))
			if err != nil {
				return err
			}
			ordinaryCtx := ctx
			var cancel context.CancelFunc
			ctx, cancel = context.WithTimeout(background, budget)
			defer cancel()
			if err := ordinaryCtx.Err(); err != nil {
				return err
			}
		}
		// Revalidate every risk grant from its page, including entries in the
		// ordinary page. No earlier snapshot may authorize a protected probe.
		for _, id := range risk {
			riskIDs[id] = true
		}
		kept := candidates[:0]
		for _, candidate := range candidates {
			if !riskIDs[candidate.grant.TaskID] {
				kept = append(kept, candidate)
			}
		}
		candidates = kept
		for _, id := range risk {
			delete(seen, id)
		}
		for start := 0; start < len(risk); start += autoLinkBatchSize {
			end := min(start+autoLinkBatchSize, len(risk))
			var page []autoLinkGrant
			if err := grantQuery().Where("g.task_id IN ?", risk[start:end]).Order("g.task_id").Limit(autoLinkBatchSize).Scan(&page).Error; err != nil {
				return err
			}
			present := make(map[uint]bool, len(page))
			for _, grant := range page {
				present[grant.TaskID] = true
				if !seen[grant.TaskID] {
					seen[grant.TaskID] = true
					if err := loadCandidate(grant); err != nil {
						return err
					}
				}
			}
			for _, id := range risk[start:end] {
				if !present[id] {
					authorizationBlocked = true
				}
			}
		}
	}
	if len(candidates) == 0 {
		if authorizationBlocked {
			return fmt.Errorf("%w: %w", backupasset.ErrConflict, errAutoConnectAuthorization)
		}
		if protected || authorityChanged {
			return fmt.Errorf("%w: %w", backupasset.ErrConflict, errAutoConnectRisk)
		}
		return nil
	}
	// A first protected Restic link may change admission for every unlinked
	// legacy task. Do not probe it unless this candidate set covers all risks.
	covered := make(map[uint]bool, len(candidates))
	for _, candidate := range candidates {
		covered[candidate.grant.TaskID] = true
	}
	complete := true
	for _, id := range risk {
		if !covered[id] {
			complete = false
			break
		}
	}
	if background != nil && len(risk) > 0 && complete {
		if err := ctx.Err(); err != nil {
			return err
		}
		limits, err := service.providerOperationLimits()
		if err != nil {
			return err
		}
		budget, err := autoConnectGroupBudget(candidates, limits.Timeout)
		if err != nil {
			return err
		}
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(background, budget)
		defer cancel()
	}
	prepared := make([]*connectPrepared, 0, len(candidates))
	preparedIDs := make(map[uint]bool, len(candidates))
	hasRestic := false
	probeFailed := false
	providerTimeout := false
	blockedRisk := (protected && !complete) || authorityChanged
	protectedFailed := false
	for _, candidate := range candidates {
		if candidate.provider == backupasset.ProviderRestic && (!complete || protectedFailed) {
			blockedRisk = true
			continue
		}
		item, err := service.prepareConnect(ctx, candidate.request, candidate.actor)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			reason, _, capability := CapabilityFromError(err)
			switch {
			case errors.Is(err, context.DeadlineExceeded), capability && reason.Code == backupasset.CapabilityProviderOperationTimeout:
				providerTimeout = true
			case errors.Is(err, backupasset.ErrForbidden), errors.Is(err, gorm.ErrRecordNotFound):
				authorizationBlocked = true
			case errors.Is(err, backupasset.ErrConflict):
				blockedRisk = true
			default:
				probeFailed = true
			}
			if riskIDs[candidate.grant.TaskID] {
				protectedFailed = true
			}
			continue
		}
		prepared = append(prepared, item)
		preparedIDs[candidate.grant.TaskID] = true
		hasRestic = hasRestic || candidate.provider == backupasset.ProviderRestic
	}
	resultError := func() error {
		if providerTimeout {
			return fmt.Errorf("%w: %w", backupasset.ErrConflict, errAutoConnectProviderTimeout)
		}
		if probeFailed {
			return fmt.Errorf("%w: %w", backupasset.ErrConflict, errAutoConnectProbe)
		}
		if authorizationBlocked {
			return fmt.Errorf("%w: %w", backupasset.ErrConflict, errAutoConnectAuthorization)
		}
		if blockedRisk {
			return fmt.Errorf("%w: %w", backupasset.ErrConflict, errAutoConnectRisk)
		}
		return nil
	}
	if len(prepared) == 0 {
		return resultError()
	}
	if hasRestic {
		for _, id := range risk {
			if !preparedIDs[id] {
				// Mutable links do not create protected history and may still
				// progress independently of a failed protected group.
				kept := prepared[:0]
				for _, item := range prepared {
					if item.provider != backupasset.ProviderRestic {
						kept = append(kept, item)
					}
				}
				prepared = kept
				hasRestic = false
				blockedRisk = true
				break
			}
		}
	}
	if len(prepared) == 0 {
		return resultError()
	}
	commit := func() error {
		expiry, err := service.preparedCredentialExpiry(prepared)
		if err != nil {
			return err
		}
		commitCtx := ctx
		cancel := func() {}
		if !expiry.IsZero() {
			remaining := expiry.Sub(service.utcNow())
			if remaining <= 0 {
				return fmt.Errorf("%w: Provider probe SSH authorization expired", backupasset.ErrConflict)
			}
			commitCtx, cancel = context.WithTimeout(ctx, remaining)
		}
		defer cancel()
		return service.db.WithContext(commitCtx).Transaction(func(tx *gorm.DB) error {
			if err := service.autoConnectAdmissionTx(commitCtx, tx); err != nil {
				return err
			}
			if hasRestic {
				current, err := AutomationRisk(commitCtx, tx)
				if err != nil {
					return err
				}
				for _, id := range current {
					if !preparedIDs[id] {
						return fmt.Errorf("%w: legacy task risk changed", backupasset.ErrConflict)
					}
				}
			}
			for _, item := range prepared {
				if err := service.commitPreparedConnect(commitCtx, tx, item); err != nil {
					return err
				}
			}
			if _, err := service.preparedCredentialExpiry(prepared); err != nil {
				return err
			}
			return commitCtx.Err()
		})
	}
	commitWithRetry := func() error {
		err := commit()
		constraintRetried := false
		for attempts := 1; attempts < connectTransactionRetryLimit; {
			switch {
			case errors.Is(err, errConnectRepositoryPrelockRetry):
				attempts++
				err = commit()
			case isConnectConstraintConflict(err) && !constraintRetried:
				constraintRetried = true
				attempts++
				err = commit()
			default:
				attempts = connectTransactionRetryLimit
			}
		}
		return err
	}
	err := commitWithRetry()
	var protectedErr error
	if err != nil && hasRestic && ctx.Err() == nil && (errors.Is(err, backupasset.ErrConflict) || errors.Is(err, backupasset.ErrForbidden) || errors.Is(err, gorm.ErrRecordNotFound)) {
		// The protected transaction rolled back. Independently revalidate and
		// commit only mutable links when their own authority still holds.
		kept := prepared[:0]
		for _, item := range prepared {
			if item.provider != backupasset.ProviderRestic {
				kept = append(kept, item)
			}
		}
		if len(kept) != 0 {
			prepared = kept
			hasRestic = false
			protectedErr = err
			err = commitWithRetry()
		}
	}
	if err != nil {
		return err
	}
	for _, item := range prepared {
		service.finishPreparedConnect(item)
	}
	if service.autoConnectWake != nil {
		service.autoConnectWake()
	}
	if protectedErr != nil {
		return protectedErr
	}
	return resultError()
}
