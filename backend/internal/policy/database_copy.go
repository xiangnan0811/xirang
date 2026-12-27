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
	return openVerifiedDatabaseCopy(ctx, db, taskID, nil)
}

// OpenVerifiedDatabaseCopySnapshot verifies the entire historical copy while
// pinning only the requested range in an unlinked temporary file.
func OpenVerifiedDatabaseCopySnapshot(ctx context.Context, db *gorm.DB, taskID uint, offset, length int64) (*os.File, model.TaskRun, model.RsyncCaptureManifestEntry, error) {
	return openVerifiedDatabaseCopy(ctx, db, taskID, &databaseCopyRange{offset: offset, length: length})
}

type databaseCopyRange struct{ offset, length int64 }

func openVerifiedDatabaseCopy(ctx context.Context, db *gorm.DB, taskID uint, requested *databaseCopyRange) (*os.File, model.TaskRun, model.RsyncCaptureManifestEntry, error) {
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
	var snapshot *os.File
	if requested != nil {
		if requested.offset < 0 || requested.length < 0 || requested.offset > entry.Size || requested.length > entry.Size-requested.offset {
			return nil, run, entry, ErrDatabaseCopyEvidence
		}
		snapshot, err = os.CreateTemp("", "xirang-database-copy-*")
		if err != nil {
			return nil, run, entry, err
		}
		if err = os.Remove(snapshot.Name()); err != nil {
			_ = snapshot.Close()
			return nil, run, entry, err
		}
		defer func() {
			if !ok {
				_ = snapshot.Close()
			}
		}()
	}
	digest, err := hashDatabaseCopy(ctx, f, entry.Size, requested, snapshot)
	if err != nil {
		return nil, run, entry, err
	}
	after, err := f.Stat()
	if err != nil || after.Size() != entry.Size || !after.ModTime().Equal(info.ModTime()) || digest != entry.SHA256 {
		return nil, run, entry, ErrDatabaseCopyEvidence
	}
	result := f
	if snapshot != nil {
		if err = f.Close(); err != nil {
			return nil, run, entry, err
		}
		result = snapshot
	}
	if _, err = result.Seek(0, io.SeekStart); err != nil {
		return nil, run, entry, err
	}
	ok = true
	return result, run, entry, nil
}

func hashDatabaseCopy(ctx context.Context, source io.Reader, size int64, requested *databaseCopyRange, snapshot io.Writer) (string, error) {
	hash := sha256.New()
	buf := make([]byte, min(size, 1<<20))
	var copied int64
	for pos := int64(0); pos < size; {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		n, err := io.ReadFull(source, buf[:min(size-pos, int64(len(buf)))])
		if err != nil {
			return "", err
		}
		chunk := buf[:n]
		_, _ = hash.Write(chunk)
		if requested != nil {
			start := max(pos, requested.offset)
			end := min(pos+int64(n), requested.offset+requested.length)
			if start < end {
				written, writeErr := snapshot.Write(chunk[start-pos : end-pos])
				copied += int64(written)
				if writeErr != nil {
					return "", writeErr
				}
				if written != int(end-start) {
					return "", io.ErrShortWrite
				}
			}
		}
		pos += int64(n)
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if requested != nil && copied != requested.length {
		return "", ErrDatabaseCopyEvidence
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}
