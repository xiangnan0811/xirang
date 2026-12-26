package ga

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"xirang/backend/internal/model"

	"gorm.io/gorm"
)

var (
	ErrEnablementBlocked = errors.New("backup asset enablement blocked")
)

type InstallationClass string

const (
	InstallationFresh    InstallationClass = "fresh"
	InstallationExisting InstallationClass = "existing"
)

type ReadinessStatus string

const (
	ReadinessUnknown      ReadinessStatus = "unknown"
	ReadinessBlocked      ReadinessStatus = "blocked"
	ReadinessReady        ReadinessStatus = "ready"
	ReadinessAcknowledged ReadinessStatus = "acknowledged"
)

type ReadinessSnapshot struct {
	Class             InstallationClass
	Status            ReadinessStatus
	InventoryComplete bool
	InventoryDigest   string
	ExportRootValid   bool
	KeyDomainsReady   bool
}

type ReadinessSource interface {
	CurrentReadiness(ctx context.Context) (ReadinessSnapshot, error)
}

type DatabaseReadinessDependencies struct {
	DB          *gorm.DB
	ExportValid func(context.Context) (bool, error)
	KeysReady   func(context.Context) (bool, error)
}

type DatabaseReadiness struct {
	db          *gorm.DB
	exportValid func(context.Context) (bool, error)
	keysReady   func(context.Context) (bool, error)
}

func NewDatabaseReadiness(dependencies DatabaseReadinessDependencies) *DatabaseReadiness {
	return &DatabaseReadiness{
		db: dependencies.DB, exportValid: dependencies.ExportValid, keysReady: dependencies.KeysReady,
	}
}

func (source *DatabaseReadiness) CurrentReadiness(ctx context.Context) (ReadinessSnapshot, error) {
	if source == nil || source.db == nil {
		return ReadinessSnapshot{}, fmt.Errorf("%w: readiness unavailable", ErrEnablementBlocked)
	}
	if ctx == nil {
		ctx = context.Background()
	}
	snapshot := ReadinessSnapshot{Class: InstallationFresh, Status: ReadinessBlocked}
	exportValid, err := optionalReadinessProbe(ctx, source.exportValid)
	if err != nil {
		return ReadinessSnapshot{}, fmt.Errorf("%w: %w", ErrEnablementBlocked, err)
	}
	keysReady, err := optionalReadinessProbe(ctx, source.keysReady)
	if err != nil {
		return ReadinessSnapshot{}, fmt.Errorf("%w: %w", ErrEnablementBlocked, err)
	}
	snapshot.ExportRootValid = exportValid
	snapshot.KeyDomainsReady = keysReady

	var installation model.BackupAssetInstallation
	result := source.db.WithContext(ctx).Where("slot = ?", 1).Limit(1).Find(&installation)
	if result.Error != nil {
		return ReadinessSnapshot{}, fmt.Errorf("%w: %w", ErrEnablementBlocked, result.Error)
	}
	if result.RowsAffected == 0 {
		return snapshot, nil
	}
	snapshot.Class = InstallationClass(installation.Class)
	snapshot.InventoryDigest = strings.TrimSpace(installation.InventoryDigest)

	var run model.BackupAssetInventoryRun
	runResult := source.db.WithContext(ctx).Order("created_at DESC, id DESC").Limit(1).Find(&run)
	if runResult.Error != nil {
		return ReadinessSnapshot{}, fmt.Errorf("%w: %w", ErrEnablementBlocked, runResult.Error)
	}
	snapshot.InventoryComplete = runResult.RowsAffected > 0 &&
		run.Status == InventoryRunComplete && run.ErrorCategory == "" &&
		strings.TrimSpace(run.Digest) == snapshot.InventoryDigest &&
		validInventoryDigest(snapshot.InventoryDigest) && validInventoryCounts(run.CountsJSON)

	switch {
	case !snapshot.InventoryComplete || !snapshot.ExportRootValid || !snapshot.KeyDomainsReady:
		snapshot.Status = ReadinessBlocked
	default:
		snapshot.Status = ReadinessReady
	}
	return snapshot, nil
}

func optionalReadinessProbe(ctx context.Context, probe func(context.Context) (bool, error)) (bool, error) {
	if probe == nil {
		return false, nil
	}
	return probe(ctx)
}

func EvaluateEnablement(snapshot ReadinessSnapshot) error {
	if !snapshot.InventoryComplete || !snapshot.ExportRootValid || !snapshot.KeyDomainsReady || snapshot.InventoryDigest == "" {
		return ErrEnablementBlocked
	}
	if snapshot.Class != InstallationFresh && snapshot.Class != InstallationExisting {
		return ErrEnablementBlocked
	}
	if snapshot.Status != ReadinessReady && snapshot.Status != ReadinessAcknowledged {
		return ErrEnablementBlocked
	}
	return nil
}

func validInventoryCounts(raw string) bool {
	var counts struct {
		Candidates     *int `json:"candidates"`
		Conflicts      *int `json:"conflicts"`
		Unsupported    *int `json:"unsupported"`
		CapabilityGaps *int `json:"capability_gaps"`
	}
	return json.Unmarshal([]byte(raw), &counts) == nil &&
		counts.Candidates != nil && *counts.Candidates >= 0 &&
		counts.Conflicts != nil && *counts.Conflicts >= 0 &&
		counts.Unsupported != nil && *counts.Unsupported >= 0 &&
		counts.CapabilityGaps != nil && *counts.CapabilityGaps >= 0
}
