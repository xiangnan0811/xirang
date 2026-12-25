package model

import "time"

// DatabaseBackupArtifact binds a historical download to its original verified
// run. Provider locations remain in the run and repair evidence, never here.
type DatabaseBackupArtifact struct {
	ID           string    `gorm:"primaryKey;size:32" json:"-"`
	TaskID       uint      `gorm:"not null;index" json:"-"`
	RunID        uint      `gorm:"not null;uniqueIndex" json:"-"`
	NodeID       uint      `gorm:"not null" json:"-"`
	RepositoryID string    `gorm:"size:32;not null;uniqueIndex" json:"-"`
	PointID      string    `gorm:"size:32;not null;uniqueIndex" json:"-"`
	CreatedAt    time.Time `gorm:"not null" json:"-"`
}

func (DatabaseBackupArtifact) TableName() string { return "database_backup_artifacts" }
