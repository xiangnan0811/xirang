package policy

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"

	"gorm.io/gorm"
	"xirang/backend/internal/model"
)

// ProtectedTargets returns detached claims as well as the destination of an
// interrupted repair. Keep old claims ownerless even after archival.
func ProtectedTargets(tx *gorm.DB) ([]TargetOwner, error) {
	if !tx.Migrator().HasTable(&model.DatabaseBackupRepair{}) && !tx.Migrator().HasTable("schema_migrations") {
		return nil, nil
	}
	var records []model.DatabaseBackupRepair
	if err := tx.Find(&records).Error; err != nil {
		return nil, err
	}
	var claims []TargetOwner
	for _, r := range records {
		if r.OldTarget != "" {
			claims = append(claims, TargetOwner{Target: r.OldTarget})
		}
		owner := TargetOwner{Target: r.NewTarget, TaskID: r.TaskID, NodeID: r.NodeID, PolicyID: r.PolicyID}
		if r.State != "ready" {
			claims = append(claims, TargetOwner{Target: r.NewTarget})
		}
		claims = append(claims, owner)
	}
	return claims, nil
}

func ValidateProtectedTargets(tx *gorm.DB, owners []TargetOwner) error {
	if len(owners) == 0 {
		return nil
	}
	protected, err := ProtectedTargets(tx)
	if err != nil {
		return err
	}
	if len(protected) == 0 {
		return nil
	}
	for _, owner := range owners {
		if owner.Target == "" {
			continue
		}
		for _, claim := range protected {
			if owner.TaskID != 0 && claim.TaskID == owner.TaskID && (claim.Target != owner.Target || owner.NodeID != claim.NodeID || owner.PolicyID != claim.PolicyID) {
				return errors.New("数据库备份目录与任务归属不匹配")
			}
		}
		if _, err := ValidateTargetOwnership(owner.Target, owner, protected); err != nil {
			return errors.New("目标与受保护的数据库备份重叠")
		}
	}
	return nil
}

// DirectoryIdentity detects replacement between preparation, connection and use.
func DirectoryIdentity(path string) (string, error) {
	canonical, err := CanonicalTargetPath(path)
	if err != nil || canonical != path || path == string(filepath.Separator) {
		return "", errors.New("无法确认数据库备份目录")
	}
	info, err := os.Lstat(path)
	if err != nil {
		return "", err
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !info.IsDir() || !ok {
		return "", errors.New("数据库备份目标必须是独立目录")
	}
	return fmt.Sprintf("%d:%d", st.Dev, st.Ino), nil
}
