package model

import (
	"context"
	"fmt"
	"reflect"
	"strconv"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/schema"
)

// BackupAssetGuidedTarget records the private, immutable authority of one guided plan.
type BackupAssetGuidedTarget struct {
	PlanID        string    `gorm:"primaryKey;size:32" json:"-"`
	TargetNodeID  uint      `gorm:"not null" json:"-"`
	TargetRootID  string    `gorm:"size:32;not null;uniqueIndex:idx_guided_target_root" json:"-"`
	EncryptedLeaf string    `gorm:"type:text;not null" json:"-"`
	ParentDevice  uint64    `gorm:"type:text;not null;serializer:guided_uint64" json:"-"`
	ParentInode   uint64    `gorm:"type:text;not null;serializer:guided_uint64" json:"-"`
	ParentMountID uint64    `gorm:"type:text;not null;serializer:guided_uint64" json:"-"`
	CreatedAt     time.Time `gorm:"not null" json:"-"`
}

func (BackupAssetGuidedTarget) TableName() string { return "backup_asset_guided_targets" }

func (target *BackupAssetGuidedTarget) BeforeSave(_ *gorm.DB) error {
	return encryptBackupAssetField(&target.EncryptedLeaf)
}

func (target *BackupAssetGuidedTarget) AfterFind(_ *gorm.DB) error {
	return decryptBackupAssetField(&target.EncryptedLeaf)
}

// Filesystem identifiers are unsigned 64-bit values, while both supported SQL
// engines have signed integer storage. Decimal text preserves all their bits.
type guidedUint64Serializer struct{}

func (guidedUint64Serializer) Scan(ctx context.Context, field *schema.Field, dst reflect.Value, dbValue interface{}) error {
	var text string
	switch value := dbValue.(type) {
	case string:
		text = value
	case []byte:
		text = string(value)
	default:
		return fmt.Errorf("invalid guided target filesystem identity type %T", dbValue)
	}
	value, err := strconv.ParseUint(text, 10, 64)
	if err != nil {
		return err
	}
	return field.Set(ctx, dst, value)
}

func (guidedUint64Serializer) Value(_ context.Context, _ *schema.Field, _ reflect.Value, fieldValue interface{}) (interface{}, error) {
	return strconv.FormatUint(fieldValue.(uint64), 10), nil
}

func init() { schema.RegisterSerializer("guided_uint64", guidedUint64Serializer{}) }
