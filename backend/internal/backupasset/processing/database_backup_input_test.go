package processing

import (
	"errors"
	"strings"
	"testing"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"xirang/backend/internal/backupasset/processing/capabilityspec"
	"xirang/backend/internal/model"
)

func TestProtectedDatabaseWorkerInputRequiresExactAdmittedScan(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(processingTestSQLiteDSN(t)), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&model.DatabaseBackupArtifact{}, &model.BackupAssetProcessingInterest{}); err != nil {
		t.Fatal(err)
	}
	artifact := model.DatabaseBackupArtifact{ID: strings.Repeat("d", 32), TaskID: 1, RunID: 1, NodeID: 1, RepositoryID: strings.Repeat("e", 32), PointID: strings.Repeat("a", 32)}
	if err := db.Create(&artifact).Error; err != nil {
		t.Fatal(err)
	}
	profile, ok := capabilityspec.Lookup(capabilityspec.CapabilityMalwareScan, capabilityspec.ProfileSignatureScanV1, false)
	if !ok {
		t.Fatal("malware profile unavailable")
	}
	descriptor := validWorkDescriptor()
	descriptor.Capability, descriptor.CapabilitySchema, descriptor.OutputProfile = profile.Capability, profile.CapabilitySchema, profile.OutputProfile
	descriptor.Parameters = CanonicalProductionParameters(profile)
	jobID := strings.Repeat("9", 32)
	if err := authorizeProtectedDatabaseInput(db, descriptor, jobID); !errors.Is(err, ErrGrantDenied) {
		t.Fatalf("scan without admission: %v", err)
	}
	interest := model.BackupAssetProcessingInterest{ID: strings.Repeat("8", 32), JobID: jobID, OwnerKind: string(InterestSystem), OwnerKey: "database-backup:" + artifact.ID, Active: true, PriorityClass: string(PriorityInteractive)}
	if err := db.Create(&interest).Error; err != nil {
		t.Fatal(err)
	}
	if err := authorizeProtectedDatabaseInput(db, descriptor, jobID); err != nil {
		t.Fatalf("admitted scan: %v", err)
	}
	descriptor.Capability = capabilityspec.CapabilityTextExtract
	if err := authorizeProtectedDatabaseInput(db, descriptor, jobID); !errors.Is(err, ErrGrantDenied) {
		t.Fatalf("unrelated processing: %v", err)
	}
}
