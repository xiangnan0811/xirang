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
	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/model"
	"xirang/backend/internal/profile"
	"xirang/backend/internal/rsyncconfinement"
)

var ErrDatabaseCopyEvidence = errors.New("没有匹配的数据库单文件备份证据")
var ErrDatabaseCopyConflict = errors.New("旧数据库副本的任务归属或写入状态无法确认")

// DatabaseExportEligible checks current authority only. It never contacts a
// node, executes hooks, or treats the current endpoint as historical evidence.
func DatabaseExportEligible(db *gorm.DB, p model.Policy) (bool, error) {
	if p.AppCredentialID == nil || *p.AppCredentialID == 0 {
		return false, nil
	}
	var credential model.AppCredential
	if err := db.First(&credential, *p.AppCredentialID).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return false, nil
		}
		return false, err
	}
	if credential.Type != p.AppProfile {
		return false, nil
	}
	access, err := profile.ResolveAppProfileAccessFromRaw(credential.Config)
	if err != nil {
		return false, nil
	}
	pre, post, err := profile.RenderHooks(p.AppProfile, access.Config())
	if err != nil || strings.TrimSpace(p.PreHook) != "" && p.PreHook != pre || p.BackupScope == "" && strings.TrimSpace(p.PostHook) != "" && p.PostHook != post {
		return false, nil
	}
	_, _, err = profile.ExportScript(p.AppProfile, access.Config())
	return err == nil, nil
}

// A config digest includes the SSH endpoint. A mismatch cannot identify which
// fields changed. Only allow revalidation at the existing exclusive generated
// file, and only against the original manifest. Never substitute a derived path.
func validateDriftedCopy(db *gorm.DB, t model.Task) error {
	p := t.Policy
	if p == nil || t.PolicyID == nil || *t.PolicyID != p.ID || t.Node.ID != t.NodeID || t.Node.Host == "" || p.BackupScope != "" || t.RsyncTarget == "" || t.RsyncTarget != PolicyNodeTargetPath(p.TargetPath, p.ID, t.NodeID) {
		return ErrDatabaseCopyConflict
	}
	if raw := strings.TrimSpace(t.ExecutorConfig); raw != "" && raw != "{}" {
		legacy, err := backupasset.EncodeRsyncPublicationConfig(backupasset.PublicationLegacyMutable)
		if err != nil || raw != legacy {
			return ErrDatabaseCopyConflict
		}
	}
	eligible, err := DatabaseExportEligible(db, *p)
	if err != nil {
		return err
	}
	if !eligible {
		return ErrDatabaseCopyConflict
	}
	var bindings int64
	if err := db.Model(&model.PolicyNode{}).Where("policy_id = ? AND node_id = ?", p.ID, t.NodeID).Count(&bindings).Error; err != nil {
		return err
	}
	if bindings != 1 {
		return ErrDatabaseCopyConflict
	}
	var links int64
	if err := db.Model(&model.TaskRepositoryLink{}).Where("task_id = ? AND unlinked_at IS NULL", t.ID).Count(&links).Error; err != nil {
		return err
	}
	if links != 0 {
		return ErrDatabaseCopyConflict
	}
	owners, err := ProtectedTargets(db)
	if err != nil {
		return err
	}
	var others []model.Task
	if err := db.Select("id", "rsync_target", "executor_type").Where("id <> ?", t.ID).Find(&others).Error; err != nil {
		return err
	}
	for _, other := range others {
		if IsCoreLocalTarget(other.ExecutorType, other.RsyncTarget) {
			owners = append(owners, TargetOwner{TaskID: other.ID, Target: other.RsyncTarget})
		}
	}
	canonical, err := ValidateTargetOwnership(t.RsyncTarget, TargetOwner{TaskID: t.ID}, owners)
	if err != nil || canonical != t.RsyncTarget {
		return ErrDatabaseCopyConflict
	}
	return nil
}

// DatabaseCopyEvidence selects a frozen historical generation, or the last
// actual writer before the switch. A later failed write invalidates success.
func DatabaseCopyEvidence(db *gorm.DB, t model.Task, r model.DatabaseBackupRepair) (model.TaskRun, model.RsyncCaptureManifestEntry, error) {
	var run model.TaskRun
	var entry model.RsyncCaptureManifestEntry
	if t.ID == 0 || t.ArchivedAt != nil || t.ExecutorType != "rsync" || t.Source != "policy" || t.PolicyID == nil || t.NodeID == 0 {
		return run, entry, ErrDatabaseCopyEvidence
	}
	q := db.Where("task_id = ? AND trigger_type NOT IN ?", t.ID, []string{"restore", "drill"})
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
	if run.ID != 0 && (run.NodeIDSnapshot != t.NodeID || run.Status != model.TaskRunStatusSuccess || run.BackupGenerationState != model.TaskRunGenerationStateVerified) {
		return run, entry, ErrDatabaseCopyConflict
	}
	if _, err := hex.DecodeString(run.BackupConfigFingerprint); run.ID == 0 || run.BackupCaptureLayout != model.TaskRunCaptureLayoutSingleFile || len(run.BackupConfigFingerprint) != sha256.Size*2 || err != nil {
		return run, entry, ErrDatabaseCopyEvidence
	}
	m, err := model.DecodeRsyncCaptureManifest(run.BackupCaptureManifest)
	if err != nil || m.Layout != run.BackupCaptureLayout || m.Root != "" || len(m.Entries) != 1 {
		return run, entry, ErrDatabaseCopyEvidence
	}
	root, err := model.DecodeRsyncCaptureRootSidecar(run.BackupCaptureRoot, m.Version)
	entry = m.Entries[0]
	_, digestErr := hex.DecodeString(entry.SHA256)
	if err != nil || root != m.Root || entry.Kind != "file" || entry.Path != "" || entry.Size <= 0 || len(entry.SHA256) != sha256.Size*2 || digestErr != nil {
		return run, entry, ErrDatabaseCopyEvidence
	}
	if r.TaskID == 0 {
		current := model.TaskRunBackupConfigFingerprint(t)
		if current == "" {
			return run, entry, ErrDatabaseCopyConflict
		}
		if current != run.BackupConfigFingerprint {
			if err := validateDriftedCopy(db, t); err != nil {
				return run, entry, err
			}
		}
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
