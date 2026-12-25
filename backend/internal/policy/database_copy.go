package policy

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"gorm.io/gorm"
	"xirang/backend/internal/model"
	"xirang/backend/internal/profile"
	"xirang/backend/internal/rsyncconfinement"
)

var ErrDatabaseCopyEvidence = errors.New("没有匹配的数据库单文件备份证据")

// DatabaseCopyEvidence selects a frozen historical generation, or the last
// actual writer before the switch. A later failed write invalidates success.
func DatabaseCopyEvidence(db *gorm.DB, t model.Task, r model.DatabaseBackupRepair) (model.TaskRun, model.RsyncCaptureManifestEntry, error) {
	var run model.TaskRun
	var entry model.RsyncCaptureManifestEntry
	if t.ID == 0 || t.ArchivedAt != nil || t.ExecutorType != "rsync" || t.Source != "policy" || t.PolicyID == nil || t.NodeID == 0 {
		return run, entry, ErrDatabaseCopyEvidence
	}
	q := db.Where("task_id = ? AND node_id_snapshot = ? AND trigger_type NOT IN ?", t.ID, t.NodeID, []string{"restore", "drill"})
	if r.TaskID != 0 {
		if r.TaskID != t.ID || r.NodeID != t.NodeID || r.PolicyID != *t.PolicyID || r.RunID == 0 || r.OldTarget == "" {
			return run, entry, ErrDatabaseCopyEvidence
		}
		q = q.Where("id = ?", r.RunID)
	} else {
		if t.Policy == nil || !profile.LegacyExportSource(t.Policy.AppProfile, t.RsyncSource) || t.RsyncSource != t.Policy.SourcePath {
			return run, entry, ErrDatabaseCopyEvidence
		}
		q = q.Where("backup_generation_state NOT IN ?", []string{"", model.TaskRunGenerationStateNoStart}).Order("id DESC")
	}
	if err := q.Limit(1).Find(&run).Error; err != nil {
		return run, entry, err
	}
	if run.ID == 0 || run.Status != model.TaskRunStatusSuccess || run.BackupGenerationState != model.TaskRunGenerationStateVerified || run.BackupCaptureLayout != model.TaskRunCaptureLayoutSingleFile || run.BackupConfigFingerprint == "" || (r.TaskID == 0 && run.BackupConfigFingerprint != model.TaskRunBackupConfigFingerprint(t)) {
		return run, entry, ErrDatabaseCopyEvidence
	}
	m, err := model.DecodeRsyncCaptureManifest(run.BackupCaptureManifest)
	if err != nil || m.Layout != run.BackupCaptureLayout || m.Root != "" || len(m.Entries) != 1 {
		return run, entry, ErrDatabaseCopyEvidence
	}
	root, err := model.DecodeRsyncCaptureRootSidecar(run.BackupCaptureRoot, m.Version)
	entry = m.Entries[0]
	if err != nil || root != m.Root || entry.Kind != "file" || entry.Path != "" || entry.Size <= 0 || len(entry.SHA256) != 64 {
		return run, entry, ErrDatabaseCopyEvidence
	}
	return run, entry, nil
}

// OpenDatabaseTarget walks from / without following even intermediate symlinks.
// The returned descriptor is independent of subsequent path replacement.
func OpenDatabaseTarget(path string, directory bool) (*os.File, error) {
	limits, err := rsyncconfinement.LoadPolicyFromEnv()
	if err != nil || limits.ValidateTarget(path, "database_backup") != nil || !filepath.IsAbs(path) || path == "/" || path != filepath.Clean(path) {
		return nil, ErrDatabaseCopyEvidence
	}
	return openDatabaseTarget(strings.TrimPrefix(path, "/"), directory)
}

// OpenVerifiedDatabaseCopy never accepts a caller-provided path. Consumers
// delivering content must pin the verified bytes throughout their read.
func OpenVerifiedDatabaseCopy(ctx context.Context, db *gorm.DB, taskID uint) (*os.File, model.TaskRun, model.RsyncCaptureManifestEntry, error) {
	var t model.Task
	var r model.DatabaseBackupRepair
	var run model.TaskRun
	var entry model.RsyncCaptureManifestEntry
	if taskID == 0 {
		return nil, run, entry, ErrDatabaseCopyEvidence
	}
	db = db.WithContext(ctx)
	if err := db.Preload("Policy").Preload("Node").First(&t, taskID).Error; err != nil {
		return nil, run, entry, err
	}
	if err := db.Where("task_id = ?", taskID).Limit(1).Find(&r).Error; err != nil {
		return nil, run, entry, err
	}
	run, entry, err := DatabaseCopyEvidence(db, t, r)
	if err != nil {
		return nil, run, entry, err
	}
	path := t.RsyncTarget
	if r.TaskID != 0 {
		path = r.OldTarget
	}
	f, err := OpenDatabaseTarget(path, false)
	if err != nil {
		return nil, run, entry, err
	}
	ok := false
	defer func() {
		if !ok {
			_ = f.Close()
		}
	}()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() != entry.Size {
		return nil, run, entry, ErrDatabaseCopyEvidence
	}
	if stat, valid := info.Sys().(*syscall.Stat_t); !valid || stat.Nlink != 1 {
		return nil, run, entry, ErrDatabaseCopyEvidence
	}
	hash := sha256.New()
	for remaining := entry.Size; remaining > 0; {
		if err := ctx.Err(); err != nil {
			return nil, run, entry, err
		}
		n, err := io.CopyN(hash, f, min(remaining, 1<<20))
		if err != nil {
			return nil, run, entry, err
		}
		remaining -= n
	}
	after, err := f.Stat()
	if err != nil || after.Size() != entry.Size || !after.ModTime().Equal(info.ModTime()) || hex.EncodeToString(hash.Sum(nil)) != entry.SHA256 {
		return nil, run, entry, ErrDatabaseCopyEvidence
	}
	if _, err = f.Seek(0, io.SeekStart); err != nil {
		return nil, run, entry, err
	}
	ok = true
	return f, run, entry, nil
}
