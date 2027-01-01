package runtime

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/backupasset/recovery"

	"gorm.io/gorm"
)

// GuidedJobFilter contains only public filters for an owner-scoped history read.
type GuidedJobFilter struct {
	Status          string
	TargetNodeID    uint
	RecoveryPointID string
	TaskID          uint
	From, To        *time.Time
	Cursor          string
	Limit           int
	Query           string
}

type GuidedJobSummary struct {
	DatabaseTargetNodeID uint                      `json:"database_target_node_id,omitempty"`
	DatabaseNodeName     string                    `json:"database_node_name,omitempty"`
	JobID                string                    `json:"job_id"`
	PlanID               string                    `json:"plan_id"`
	RecoveryPointID      string                    `json:"recovery_point_id"`
	TargetNodeID         uint                      `json:"target_node_id"`
	State                recovery.JobState         `json:"state"`
	Phase                string                    `json:"phase"`
	CreatedAt            time.Time                 `json:"created_at"`
	UpdatedAt            time.Time                 `json:"updated_at"`
	EstimatedBytes       int64                     `json:"estimated_bytes"`
	TotalItems           int64                     `json:"total_items"`
	CompletedItems       int64                     `json:"completed_items"`
	BytesWritten         int64                     `json:"bytes_written"`
	FilesPublished       bool                      `json:"files_published"`
	StartRequested       bool                      `json:"start_requested"`
	Destination          string                    `json:"destination"`
	AbsoluteDestination  string                    `json:"absolute_destination,omitempty"`
	TaskID               *uint                     `json:"task_id,omitempty"`
	TaskName             string                    `json:"task_name,omitempty"`
	NodeName             string                    `json:"node_name,omitempty"`
	FailureCode          string                    `json:"failure_code,omitempty"`
	GuidedReadiness      *recovery.GuidedLastCheck `json:"guided_readiness,omitempty"`
}

type GuidedJobList struct {
	SchemaVersion int                `json:"schema_version"`
	ActiveCount   int64              `json:"active_count"`
	Items         []GuidedJobSummary `json:"items"`
	NextCursor    string             `json:"next_cursor,omitempty"`
}

type guidedHistoryCursor struct {
	Owner      uint   `json:"owner"`
	Filter     string `json:"filter"`
	JobID      string `json:"job_id"`
	KeyVersion int    `json:"key_version"`
	Issued     int64  `json:"issued"`
	Expires    int64  `json:"expires"`
}

func guidedHistoryFilterDigest(filter GuidedJobFilter) string {
	filter.Cursor = ""
	encoded, _ := json.Marshal(filter)
	digest := sha256.Sum256(encoded)
	return fmt.Sprintf("%x", digest)
}

func (runtime *Runtime) guidedHistoryCursor(ctx context.Context, owner uint, filter GuidedJobFilter, jobID string) (string, error) {
	if runtime.keyring == nil {
		return "", recovery.ErrRecoveryAPIUnavailable
	}
	key, err := runtime.keyring.Active(ctx, backupasset.KeyDomainCursorSigning)
	if err != nil || key.Version <= 0 || key.State != backupasset.DomainKeyActive || len(key.Key) < 32 {
		return "", recovery.ErrRecoveryAPIUnavailable
	}
	now := time.Now().UTC()
	claims := guidedHistoryCursor{Owner: owner, Filter: guidedHistoryFilterDigest(filter), JobID: jobID, KeyVersion: key.Version, Issued: now.Unix(), Expires: now.Add(15 * time.Minute).Unix()}
	payload, err := json.Marshal(claims)
	if err != nil {
		return "", recovery.ErrRecoveryAPIUnavailable
	}
	mac := hmac.New(sha256.New, key.Key)
	_, _ = mac.Write([]byte("xirang.guided-history.v1\x00"))
	_, _ = mac.Write(payload)
	return base64.RawURLEncoding.EncodeToString(payload) + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil)), nil
}

func (runtime *Runtime) decodeGuidedHistoryCursor(ctx context.Context, owner uint, filter GuidedJobFilter) (string, error) {
	if runtime.keyring == nil {
		return "", recovery.ErrRecoveryAPIUnavailable
	}
	parts := strings.Split(filter.Cursor, ".")
	if len(parts) != 2 || len(filter.Cursor) > 2048 {
		return "", recovery.ErrRecoveryAPIInvalidPage
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return "", recovery.ErrRecoveryAPIInvalidPage
	}
	sig, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return "", recovery.ErrRecoveryAPIInvalidPage
	}
	var claims guidedHistoryCursor
	now := time.Now().UTC()
	if json.Unmarshal(payload, &claims) != nil || claims.Owner != owner || claims.Filter != guidedHistoryFilterDigest(filter) || claims.KeyVersion <= 0 || claims.Issued <= 0 || claims.Issued > now.Add(time.Minute).Unix() || claims.Expires <= now.Unix() || claims.Expires <= claims.Issued || claims.Expires-claims.Issued > int64((15*time.Minute)/time.Second) || backupasset.ValidateOpaqueID(claims.JobID) != nil {
		return "", recovery.ErrRecoveryAPIInvalidPage
	}
	key, err := runtime.keyring.ByVersion(ctx, backupasset.KeyDomainCursorSigning, claims.KeyVersion)
	if err != nil || len(key.Key) < 32 || (key.State != backupasset.DomainKeyActive && (key.State != backupasset.DomainKeyVerifyOnly || key.VerifyUntil == nil || !now.Before(key.VerifyUntil.UTC()))) {
		return "", recovery.ErrRecoveryAPIInvalidPage
	}
	mac := hmac.New(sha256.New, key.Key)
	_, _ = mac.Write([]byte("xirang.guided-history.v1\x00"))
	_, _ = mac.Write(payload)
	if !hmac.Equal(sig, mac.Sum(nil)) {
		return "", recovery.ErrRecoveryAPIInvalidPage
	}
	return claims.JobID, nil
}

var guidedActiveStates = []string{"queued", "running", "cancel_requested", "verifying"}

func guidedHistoryMatches(base *gorm.DB, filter GuidedJobFilter) *gorm.DB {
	query := base.Joins("LEFT JOIN recovery_points AS rp ON rp.id = p.recovery_point_id").Joins("LEFT JOIN nodes AS n ON n.id = p.target_node_id").Joins("LEFT JOIN nodes AS yn ON yn.id = p.database_target_node_id")
	if filter.Status == "active" {
		query = query.Where("j.state IN ?", guidedActiveStates)
	}
	if filter.Status == "history" {
		query = query.Where("j.state NOT IN ?", guidedActiveStates)
	}
	if filter.TargetNodeID != 0 {
		query = query.Where("(p.target_node_id = ? OR p.database_target_node_id = ?)", filter.TargetNodeID, filter.TargetNodeID)
	}
	if filter.RecoveryPointID != "" {
		query = query.Where("p.recovery_point_id = ?", filter.RecoveryPointID)
	}
	if filter.TaskID != 0 {
		query = query.Where("rp.producing_task_id = ?", filter.TaskID)
	}
	if filter.From != nil {
		query = query.Where("j.created_at >= ?", filter.From.UTC())
	}
	if filter.To != nil {
		query = query.Where("j.created_at <= ?", filter.To.UTC())
	}
	if filter.Query != "" {
		term := strings.NewReplacer("\\", "\\\\", "%", "\\%", "_", "\\_").Replace(strings.ToLower(filter.Query))
		pattern := "%" + term + "%"
		query = query.Where("(LOWER(COALESCE(rp.producing_task_name_snapshot, '')) LIKE ? ESCAPE '\\' OR LOWER(COALESCE(n.name, '')) LIKE ? ESCAPE '\\' OR LOWER(COALESCE(yn.name, '')) LIKE ? ESCAPE '\\' OR LOWER(j.id) LIKE ? ESCAPE '\\')", pattern, pattern, pattern, pattern)
	}
	return query
}

func (runtime *Runtime) ListGuidedJobs(ctx context.Context, owner uint, filter GuidedJobFilter) (GuidedJobList, error) {
	ctx = nonNilRecoveryRuntimeContext(ctx)
	db := runtime.guidedReadDB()
	if db == nil || runtime.RecoveryAPI() == nil {
		return GuidedJobList{}, recovery.ErrRecoveryAPIUnavailable
	}
	if owner == 0 || (filter.Status != "active" && filter.Status != "history" && filter.Status != "all") || filter.Limit < 1 || filter.Limit > 100 || len(filter.Query) > 128 || (filter.RecoveryPointID != "" && backupasset.ValidateOpaqueID(filter.RecoveryPointID) != nil) || (filter.From != nil && filter.To != nil && filter.From.After(*filter.To)) {
		return GuidedJobList{}, recovery.ErrRecoveryAPIInvalidPage
	}
	var result GuidedJobList
	err := db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var readErr error
		result, readErr = runtime.listGuidedJobsSnapshot(ctx, tx, owner, filter)
		return readErr
	}, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		if errors.Is(err, recovery.ErrRecoveryAPIInvalidPage) {
			return GuidedJobList{}, err
		}
		return GuidedJobList{}, guidedReadError(ctx, err)
	}
	return result, nil
}

func (runtime *Runtime) listGuidedJobsSnapshot(ctx context.Context, db *gorm.DB, owner uint, filter GuidedJobFilter) (GuidedJobList, error) {
	result := GuidedJobList{SchemaVersion: 1, Items: []GuidedJobSummary{}}
	base := func() *gorm.DB {
		return db.WithContext(ctx).Table("backup_asset_recovery_jobs AS j").Joins("JOIN backup_asset_recovery_plans AS p ON p.id = j.plan_id").Joins("JOIN backup_asset_recovery_deliveries AS d ON d.job_id = j.id AND d.requester_id = p.requester_id").Where("p.requester_id = ? AND p.endpoint = ?", owner, recovery.GuidedPlanEndpoint)
	}
	if err := base().Where("j.state IN ?", guidedActiveStates).Count(&result.ActiveCount).Error; err != nil {
		return GuidedJobList{}, guidedReadError(ctx, err)
	}
	query := guidedHistoryMatches(base(), filter)
	if filter.Cursor != "" {
		anchor, err := runtime.decodeGuidedHistoryCursor(ctx, owner, filter)
		if err != nil {
			return GuidedJobList{}, err
		}
		var row struct{ CreatedAt time.Time }
		found := base().Select("j.created_at").Where("j.id = ?", anchor).Scan(&row)
		if found.Error != nil {
			return GuidedJobList{}, guidedReadError(ctx, found.Error)
		}
		if found.RowsAffected != 1 {
			return GuidedJobList{}, recovery.ErrRecoveryAPIInvalidPage
		}
		query = query.Where("(j.created_at < ? OR (j.created_at = ? AND j.id < ?))", row.CreatedAt, row.CreatedAt, anchor)
	}
	var rows []struct{ ID string }
	loaded := query.Select("j.id").Order("j.created_at DESC, j.id DESC").Limit(filter.Limit + 1).Scan(&rows)
	if loaded.Error != nil {
		return GuidedJobList{}, guidedReadError(ctx, loaded.Error)
	}
	more := len(rows) > filter.Limit
	if more {
		rows = rows[:filter.Limit]
	}
	ids := make([]string, len(rows))
	for i, row := range rows {
		ids[i] = row.ID
	}
	projected, err := loadGuidedHistoryBatch(ctx, db, owner, ids)
	if err != nil {
		return GuidedJobList{}, err
	}
	for _, row := range rows {
		item, ok := projected[row.ID]
		if !ok {
			return GuidedJobList{}, recovery.ErrRecoveryAPIUnavailable
		}
		result.Items = append(result.Items, item)
	}
	if more {
		var err error
		result.NextCursor, err = runtime.guidedHistoryCursor(ctx, owner, filter, rows[len(rows)-1].ID)
		if err != nil {
			return GuidedJobList{}, err
		}
	}
	return result, nil
}
