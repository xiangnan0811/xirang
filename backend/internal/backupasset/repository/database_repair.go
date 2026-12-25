package repository

import (
	"context"
	"fmt"

	"gorm.io/gorm"
	"xirang/backend/internal/model"
)

// CanPrepareUnlinkedDatabaseTarget uses the same checks as actual publication.
// A disabled asset runtime cannot create a binding for a managed installation.
func CanPrepareUnlinkedDatabaseTarget(ctx context.Context, tx *gorm.DB, t model.Task) (bool, error) {
	tombstones, err := NewLifecycleManagedHistoryTombstones(tx)
	if err != nil {
		return false, err
	}
	resolver, err := NewManagedHistoryResolver(ManagedHistoryResolverDependencies{DB: tx, Tombstones: tombstones})
	if err != nil {
		return false, err
	}
	return resolver.legacyFallbackAllowed(ctx, t)
}

// CheckDatabaseRepairBinding requires a real, pristine mutable binding even
// when installation-wide fallback would otherwise admit an unlinked writer.
func CheckDatabaseRepairBinding(ctx context.Context, tx *gorm.DB, t model.Task) error {
	tombstones, err := NewLifecycleManagedHistoryTombstones(tx)
	if err != nil {
		return err
	}
	resolver, err := NewManagedHistoryResolver(ManagedHistoryResolverDependencies{DB: tx, Tombstones: tombstones})
	if err != nil {
		return err
	}
	state, err := resolver.legacyFallbackBindingState(ctx, t)
	if err != nil {
		return err
	}
	if state != legacyFallbackExactPristine {
		return fmt.Errorf("database backup binding unavailable")
	}
	return nil
}
