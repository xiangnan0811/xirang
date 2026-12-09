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
	ErrEnablementBlocked       = errors.New("backup asset enablement blocked")
	ErrEnablementAckRequired   = errors.New("backup asset enablement requires acknowledgment")
	ErrInvalidInventoryDigest  = errors.New("backup asset inventory digest is invalid")
	ErrInventoryDigestMismatch = errors.New("backup asset inventory digest mismatch")
	ErrAcknowledgeNotRequired  = errors.New("backup asset acknowledgment is not required")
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
	Class                InstallationClass
	Status               ReadinessStatus
	InventoryComplete    bool
	InventoryDigest      string
	AcknowledgedDigest   string
	ExportRootValid      bool
	KeyDomainsReady      bool
	PriorEmptyEnablement bool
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
	if installation.Readiness == string(ReadinessAcknowledged) && snapshot.InventoryDigest != "" {
		snapshot.AcknowledgedDigest = snapshot.InventoryDigest
	}

	var run model.BackupAssetInventoryRun
	runResult := source.db.WithContext(ctx).Order("created_at DESC, id DESC").Limit(1).Find(&run)
	if runResult.Error != nil {
		return ReadinessSnapshot{}, fmt.Errorf("%w: %w", ErrEnablementBlocked, runResult.Error)
	}
	snapshot.InventoryComplete = runResult.RowsAffected > 0 &&
		run.Status == InventoryRunComplete && run.ErrorCategory == "" &&
		strings.TrimSpace(run.Digest) == snapshot.InventoryDigest &&
		snapshot.InventoryDigest != ""

	switch {
	case !snapshot.InventoryComplete || !snapshot.ExportRootValid || !snapshot.KeyDomainsReady:
		snapshot.Status = ReadinessBlocked
	case snapshot.Class == InstallationExisting && snapshot.AcknowledgedDigest == snapshot.InventoryDigest && snapshot.InventoryDigest != "":
		snapshot.Status = ReadinessAcknowledged
	default:
		snapshot.Status = ReadinessReady
	}
	if snapshot.Class == InstallationExisting && snapshot.Status == ReadinessReady &&
		installation.EnablementSucceededAt != nil && !installation.EnablementSucceededAt.IsZero() {
		emptyDigest, err := inventoryDigest(InventoryDocument{
			Candidates: []InventoryCandidate{}, Conflicts: []InventoryConflict{},
		})
		if err != nil {
			return ReadinessSnapshot{}, fmt.Errorf("%w: %w", ErrEnablementBlocked, err)
		}
		emptyCounts, err := json.Marshal(InventoryCounts{})
		if err != nil {
			return ReadinessSnapshot{}, fmt.Errorf("%w: %w", ErrEnablementBlocked, err)
		}
		if run.Digest == emptyDigest && installation.InventoryDigest == emptyDigest && run.CountsJSON == string(emptyCounts) {
			var previous model.BackupAssetInventoryRun
			result := source.db.WithContext(ctx).Select("id").Where("status = ? AND digest <> ?", InventoryRunComplete, emptyDigest).Limit(1).Find(&previous)
			if result.Error != nil {
				return ReadinessSnapshot{}, fmt.Errorf("%w: %w", ErrEnablementBlocked, result.Error)
			}
			snapshot.PriorEmptyEnablement = result.RowsAffected == 0
		}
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
	if !snapshot.InventoryComplete || !snapshot.ExportRootValid || !snapshot.KeyDomainsReady {
		return ErrEnablementBlocked
	}
	switch snapshot.Class {
	case InstallationFresh:
		if snapshot.Status != ReadinessReady && snapshot.Status != ReadinessAcknowledged {
			return ErrEnablementBlocked
		}
		return nil
	case InstallationExisting:
		if snapshot.Status == ReadinessReady && snapshot.PriorEmptyEnablement && snapshot.InventoryDigest != "" {
			return nil
		}
		if snapshot.InventoryDigest == "" || snapshot.AcknowledgedDigest != snapshot.InventoryDigest {
			if snapshot.Status == ReadinessReady || snapshot.Status == ReadinessAcknowledged {
				return ErrEnablementAckRequired
			}
			return ErrEnablementBlocked
		}
		if snapshot.Status != ReadinessAcknowledged {
			return ErrEnablementAckRequired
		}
		return nil
	default:
		return ErrEnablementBlocked
	}
}
