package model

import (
	"time"

	"gorm.io/gorm"
)

// BackupAssetRecoveryDelivery is the private, durable delivery state for one
// authorized recovery job. The destination and launch binding never change.
type BackupAssetRecoveryDelivery struct {
	JobID                      string     `gorm:"primaryKey;size:32" json:"-"`
	RequesterID                uint       `gorm:"not null;uniqueIndex:idx_recovery_delivery_requester_start_key,priority:1" json:"-"`
	StartIdempotencyKeyDigest  string     `gorm:"type:text;not null;uniqueIndex:idx_recovery_delivery_requester_start_key,priority:2" json:"-"`
	StartIntentDigest          string     `gorm:"type:text;not null" json:"-"`
	StartProofDigest           string     `gorm:"type:text;not null;uniqueIndex:idx_recovery_delivery_start_proof" json:"-"`
	StartSessionDigest         string     `gorm:"type:text;not null" json:"-"`
	IntentDigest               string     `gorm:"type:text;not null" json:"-"`
	EncryptedDestination       string     `gorm:"type:text;not null" json:"-"`
	LaunchManifestDigest       string     `gorm:"type:text;not null;default:''" json:"-"`
	Phase                      string     `gorm:"type:text;not null" json:"-"`
	PublicationEvidenceDigest  string     `gorm:"type:text;not null;default:''" json:"-"`
	PublishedAt                *time.Time `json:"-"`
	EncryptedExecutionReceipts string     `gorm:"type:text;not null;default:''" json:"-"`
	FailureCode                string     `gorm:"type:text;not null;default:''" json:"-"`
	Revision                   uint64     `gorm:"not null;default:1" json:"-"`
	CreatedAt                  time.Time  `gorm:"not null" json:"-"`
	UpdatedAt                  time.Time  `gorm:"not null" json:"-"`
}

func (BackupAssetRecoveryDelivery) TableName() string { return "backup_asset_recovery_deliveries" }

func (delivery *BackupAssetRecoveryDelivery) BeforeSave(_ *gorm.DB) error {
	if err := encryptBackupAssetField(&delivery.EncryptedDestination); err != nil {
		return err
	}
	return encryptBackupAssetField(&delivery.EncryptedExecutionReceipts)
}

func (delivery *BackupAssetRecoveryDelivery) AfterFind(_ *gorm.DB) error {
	if err := decryptBackupAssetField(&delivery.EncryptedDestination); err != nil {
		return err
	}
	return decryptBackupAssetField(&delivery.EncryptedExecutionReceipts)
}
