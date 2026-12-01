package runtime

import (
	"context"
	"fmt"

	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/backupasset/catalog"
	"xirang/backend/internal/backupasset/content"
	"xirang/backend/internal/backupasset/repository"
)

// ComposedSources returns only capture facts bound to the caller's current
// authorized point and exact active Catalog generation.
func (runtime *Runtime) ComposedSources(ctx context.Context, actor content.DeliveryActor, session content.DeliverySession, pointID, generationID string) (repository.ComposedSourcesResponse, error) {
	if runtime == nil || runtime.catalogService == nil || runtime.repository == nil || runtime.contentSession == nil {
		return repository.ComposedSourcesResponse{}, fmt.Errorf("%w: source reader unavailable", backupasset.ErrInvalidState)
	}
	if backupasset.ValidateOpaqueID(pointID) != nil || backupasset.ValidateOpaqueID(generationID) != nil || actor.UserID == 0 {
		return repository.ComposedSourcesResponse{}, fmt.Errorf("%w: source request", backupasset.ErrInvalidState)
	}
	if session.UserID != actor.UserID || session.Role != actor.Role {
		return repository.ComposedSourcesResponse{}, fmt.Errorf("%w: source session binding", backupasset.ErrForbidden)
	}
	scope := catalog.AuthorizationScope{UserID: actor.UserID, Role: actor.Role}
	check := func(ctx context.Context) error {
		if err := runtime.contentSession.Validate(ctx, session); err != nil {
			return fmt.Errorf("%w: source session invalid", backupasset.ErrForbidden)
		}
		view, err := runtime.catalogService.GetRecoveryPoint(ctx, pointID, scope)
		if err != nil {
			return err
		}
		if !view.ComposedSource {
			return fmt.Errorf("%w: recovery point", backupasset.ErrNotFound)
		}
		if view.Catalog.Generation == nil || view.Catalog.Generation.ID != generationID {
			return fmt.Errorf("%w: Catalog generation changed", catalog.ErrCatalogSourceChanged)
		}
		if !view.Catalog.ContentAvailability.Available {
			return fmt.Errorf("%w: source unavailable", backupasset.ErrCapabilityUnavailable)
		}
		if err := runtime.contentSession.Validate(ctx, session); err != nil {
			return fmt.Errorf("%w: source session invalid", backupasset.ErrForbidden)
		}
		return nil
	}
	sources, err := readComposedSourcesWithChecks(ctx, check, func(ctx context.Context, revalidate func(context.Context) error) ([]repository.ComposedSourceView, error) {
		return runtime.repository.ReadComposedSources(ctx, pointID, generationID, revalidate)
	})
	if err != nil {
		return repository.ComposedSourcesResponse{}, err
	}
	return repository.ComposedSourcesResponse{SchemaVersion: 1, RecoveryPointID: pointID, CatalogGenerationID: generationID, Sources: sources}, nil
}

func readComposedSourcesWithChecks(ctx context.Context, check func(context.Context) error, read func(context.Context, func(context.Context) error) ([]repository.ComposedSourceView, error)) ([]repository.ComposedSourceView, error) {
	if err := check(ctx); err != nil {
		return nil, err
	}
	sources, err := read(ctx, check)
	if err != nil {
		if checkErr := check(ctx); checkErr != nil {
			return nil, checkErr
		}
		return nil, err
	}
	if err := check(ctx); err != nil {
		return nil, err
	}
	return sources, nil
}
