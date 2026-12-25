package model

import (
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"strings"
	"time"
)

// WithoutProtectedDatabasePoints applies before pagination and aggregate
// counts. The column is supplied by the query builder, not request data.
func WithoutProtectedDatabasePoints(query *gorm.DB, qualifiedPointID string) *gorm.DB {
	schema := query.Session(&gorm.Session{NewDB: true})
	if !schema.Migrator().HasTable(&DatabaseBackupArtifact{}) && !schema.Migrator().HasTable("schema_migrations") {
		return query
	}
	table, column, ok := strings.Cut(qualifiedPointID, ".")
	if !ok {
		column, table = table, ""
	}
	return query.Where("NOT EXISTS (SELECT 1 FROM database_backup_artifacts AS protected_copy WHERE protected_copy.point_id = ?)", clause.Column{Table: table, Name: column})
}

// IsProtectedDatabasePoint fails closed for ordinary content consumers.
// Standalone stores without the asset schema have no protected records.
func IsProtectedDatabasePoint(db *gorm.DB, pointID string) bool {
	if !db.Migrator().HasTable(&DatabaseBackupArtifact{}) && !db.Migrator().HasTable("schema_migrations") {
		return false
	}
	var count int64
	return db.Model(&DatabaseBackupArtifact{}).Where("point_id = ?", pointID).Count(&count).Error != nil || count > 0
}

// DatabaseBackupRepair outlives the task. Neither of its paths is a public
// locator. RunID refers to the original capture, never to the new repository.
type DatabaseBackupRepair struct {
	TaskID            uint      `gorm:"primaryKey;autoIncrement:false" json:"-"`
	NodeID            uint      `gorm:"not null" json:"-"`
	PolicyID          uint      `gorm:"not null" json:"-"`
	RunID             uint      `gorm:"not null;default:0" json:"-"`
	OldTarget         string    `gorm:"not null;default:''" json:"-"`
	OriginalProfile   string    `gorm:"not null;default:''" json:"-"`
	NewTarget         string    `gorm:"uniqueIndex;not null" json:"-"`
	State             string    `gorm:"not null" json:"-"`
	DirectoryIdentity string    `gorm:"not null;default:''" json:"-"`
	WasEnabled        bool      `gorm:"not null" json:"-"`
	CreatedAt         time.Time `json:"-"`
	UpdatedAt         time.Time `json:"-"`
}
