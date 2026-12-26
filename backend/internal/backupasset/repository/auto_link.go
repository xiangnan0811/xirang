package repository

import (
	"context"
	"errors"
	"fmt"

	"gorm.io/gorm"

	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/backupasset/authoritylock"
)

const autoLinkBatchSize = 100

type autoLinkCandidate struct {
	grant    autoLinkGrant
	request  ConnectRequest
	actor    RequestContext
	provider backupasset.ProviderKind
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
	if service == nil || service.db == nil {
		return fmt.Errorf("%w: automatic connection unavailable", backupasset.ErrInvalidState)
	}
	service.autoConnectMu.Lock()
	defer service.autoConnectMu.Unlock()
	if err := service.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error { return service.autoConnectAdmissionTx(ctx, tx) }); err != nil {
		return err
	}
	var grants []autoLinkGrant
	if err := service.db.WithContext(ctx).Table("backup_asset_auto_links AS g").Select("g.*").Joins("JOIN tasks t ON t.id = g.task_id").Where("g.task_id > ? AND g.actor_id > 0 AND t.archived_at IS NULL", service.autoConnectAfter).Where("NOT EXISTS (SELECT 1 FROM task_repository_links l WHERE l.task_id = g.task_id)").Order("g.task_id").Limit(autoLinkBatchSize).Scan(&grants).Error; err != nil {
		return err
	}
	if len(grants) == autoLinkBatchSize {
		service.autoConnectAfter = grants[len(grants)-1].TaskID
	} else {
		service.autoConnectAfter = 0
	}
	candidates := make([]autoLinkCandidate, 0, len(grants))
	for _, grant := range grants {
		request := ConnectRequest{TaskID: grant.TaskID, autoLinkFingerprint: grant.Fingerprint}
		task, err := service.loadAutoLinkTaskSnapshot(ctx, request)
		if errors.Is(err, backupasset.ErrConflict) || errors.Is(err, backupasset.ErrForbidden) || errors.Is(err, gorm.ErrRecordNotFound) {
			continue
		}
		if err != nil {
			return err
		}
		kind := bindingProviderForTask(task)
		if isComposedTask(task) || (kind != backupasset.ProviderRsync && kind != backupasset.ProviderRestic && kind != backupasset.ProviderRclone) {
			continue
		}
		candidates = append(candidates, autoLinkCandidate{grant: grant, request: request, actor: RequestContext{Actor: backupasset.AuditActor{UserID: grant.ActorID, Role: "admin"}}, provider: kind})
	}
	if len(candidates) == 0 {
		return nil
	}
	// A first protected Restic link may change admission for every unlinked
	// legacy task. Do not probe it unless this candidate set covers all risks.
	risk, err := AutomationRisk(ctx, service.db.WithContext(ctx))
	if err != nil {
		return err
	}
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
	prepared := make([]*connectPrepared, 0, len(candidates))
	preparedIDs := make(map[uint]bool, len(candidates))
	hasRestic := false
	probeFailed := false
	blockedRisk := false
	for _, candidate := range candidates {
		if candidate.provider == backupasset.ProviderRestic && !complete {
			blockedRisk = true
			continue
		}
		item, err := service.prepareConnect(ctx, candidate.request, candidate.actor)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			probeFailed = true
			continue
		}
		prepared = append(prepared, item)
		preparedIDs[candidate.grant.TaskID] = true
		hasRestic = hasRestic || candidate.provider == backupasset.ProviderRestic
	}
	if len(prepared) == 0 {
		if probeFailed {
			return fmt.Errorf("%w: automatic repository probe failed", backupasset.ErrConflict)
		}
		if blockedRisk {
			return fmt.Errorf("%w: legacy task risk is not covered", backupasset.ErrConflict)
		}
		return nil
	}
	if hasRestic {
		for _, id := range risk {
			if !preparedIDs[id] {
				return fmt.Errorf("%w: legacy task is not ready for automatic connection", backupasset.ErrConflict)
			}
		}
	}
	commit := func() error {
		return service.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			if err := service.autoConnectAdmissionTx(ctx, tx); err != nil {
				return err
			}
			if hasRestic {
				current, err := AutomationRisk(ctx, tx)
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
				if err := service.commitPreparedConnect(ctx, tx, item); err != nil {
					return err
				}
			}
			return nil
		})
	}
	err = commit()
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
	if err != nil {
		return err
	}
	for _, item := range prepared {
		service.finishPreparedConnect(item)
	}
	if service.autoConnectWake != nil {
		service.autoConnectWake()
	}
	if probeFailed {
		return fmt.Errorf("%w: automatic repository probe failed", backupasset.ErrConflict)
	}
	if blockedRisk {
		return fmt.Errorf("%w: legacy task risk is not covered", backupasset.ErrConflict)
	}
	return nil
}
