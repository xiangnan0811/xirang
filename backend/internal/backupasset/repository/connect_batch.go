package repository

import (
	"context"
	"fmt"
	"time"

	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/backupasset/authoritylock"

	"gorm.io/gorm"
)

type connectPreparationKey struct{}

type connectPrepared struct {
	provider         backupasset.ProviderKind
	credentialExpiry time.Time
	commit           func(*gorm.DB) error
	finish           func()
}

func (service *Service) preparedCredentialExpiry(prepared []*connectPrepared) (time.Time, error) {
	now := service.utcNow()
	var earliest time.Time
	for _, item := range prepared {
		if item.credentialExpiry.IsZero() {
			continue
		}
		if !item.credentialExpiry.After(now) {
			return time.Time{}, fmt.Errorf("%w: Provider probe SSH authorization expired", backupasset.ErrConflict)
		}
		if earliest.IsZero() || item.credentialExpiry.Before(earliest) {
			earliest = item.credentialExpiry
		}
	}
	return earliest, nil
}

// prepareConnect performs provider observation before the batch transaction.
func (service *Service) prepareConnect(ctx context.Context, request ConnectRequest, requestContext RequestContext) (*connectPrepared, error) {
	var prepared *connectPrepared
	_, err := service.Connect(context.WithValue(ctx, connectPreparationKey{}, &prepared), request, requestContext)
	if err != nil {
		return nil, err
	}
	if prepared == nil {
		return nil, fmt.Errorf("repository connection preparation unavailable")
	}
	return prepared, nil
}

// The caller holds the automation lock and validates risk for the entire batch.
func (service *Service) commitPreparedConnect(_ context.Context, tx *gorm.DB, prepared *connectPrepared) error {
	return prepared.commit(tx)
}

func (service *Service) finishPreparedConnect(prepared *connectPrepared) {
	prepared.finish()
}

func (service *Service) admitManualConnect(ctx context.Context, tx *gorm.DB) error {
	if err := authoritylock.LockAutomation(ctx, tx); err != nil {
		return err
	}
	if service.connectAdmission != nil {
		return service.connectAdmission(ctx, tx)
	}
	return nil
}

func (service *Service) lockAutomationConnect(ctx context.Context, tx *gorm.DB, taskID uint, protectedLink bool) error {
	if err := service.admitManualConnect(ctx, tx); err != nil {
		return err
	}
	if protectedLink {
		return guardAutomationRisk(ctx, tx, taskID)
	}
	return nil
}
