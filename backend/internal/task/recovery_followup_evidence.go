package task

import (
	"context"
	"encoding/json"
	"path"
	"strings"

	"gorm.io/gorm"
	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/backupsource"
	"xirang/backend/internal/model"
	"xirang/backend/internal/secure"
	"xirang/backend/internal/task/executor"
)

// Recovery workspace cleanup must not invalidate an independently scheduled
// backup. Bind the validated delivery snapshot to exactly one successor.
type followupEvidence struct {
	Version                                   int
	RequesterID, SourceTaskID, TaskID, NodeID uint
	JobID, Directory, Config, Host, Username  string
	Port                                      int
	Application                               executor.RecoverySourceEvidence
	Network                                   *RecoveryFollowupNetwork  `json:",omitempty"`
	DatabaseEndpoint                          *followupDatabaseEndpoint `json:",omitempty"`
}

func validFollowupApplication(e executor.RecoverySourceEvidence, job, dir string) bool {
	if e.JobID == "" {
		return e.ProjectName == "" && e.Directory == "" && len(e.ServiceIDs) == 0 && len(e.ServiceImages) == 0 && len(e.ServiceRepositoryDigests) == 0 && len(e.PGDigests) == 0
	}
	if len(e.ServiceImages) != len(e.ServiceIDs) || !e.ValidRepositoryDigests() {
		return false
	}
	for name, digests := range e.PGDigests {
		if e.ServiceIDs[name] == "" || len(digests) == 0 {
			return false
		}
		for _, digest := range digests {
			if len(digest) != 64 || strings.Trim(digest, "0123456789abcdef") != "" {
				return false
			}
		}
	}
	if e.JobID != job || e.Directory != dir || e.ProjectName != "xirang-"+job || len(e.ServiceIDs) == 0 {
		return false
	}
	seen := make(map[string]bool, len(e.ServiceIDs))
	for name, id := range e.ServiceIDs {
		if name == "" || len(id) != 64 || seen[id] || strings.Trim(id, "0123456789abcdef") != "" {
			return false
		}
		image, ok := strings.CutPrefix(e.ServiceImages[name], "sha256:")
		if !ok || len(image) != 64 || strings.Trim(image, "0123456789abcdef") != "" {
			return false
		}
		seen[id] = true
	}
	return true
}

func sealRecoverySourceEvidence(row RecoveryFollowup, next model.Task, node model.Node, source RecoveryFollowupSource) (string, error) {
	if !validFollowupApplication(source.Evidence, row.JobID, source.Directory) || node.Host == "" || row.TaskID != next.ID || node.ID != next.NodeID || row.RequesterID != source.RequesterID || row.SourceTaskID != source.TaskID || source.JobID != row.JobID {
		return "", ErrFollowupScope
	}
	snapshot := followupEvidence{Version: 1, RequesterID: row.RequesterID, SourceTaskID: row.SourceTaskID, TaskID: next.ID, NodeID: node.ID, JobID: row.JobID, Directory: source.Directory, Config: next.BackupSourcesJSON, Host: node.Host, Username: node.Username, Port: node.Port, Application: source.Evidence}
	if !source.Evidence.ValidSplitBinding(next.NodeID) || !source.SplitNetwork.matches(source.Evidence) {
		return "", ErrFollowupScope
	}
	if source.SplitNetwork != nil {
		if source.databaseEndpoint.Host == "" {
			return "", ErrFollowupScope
		}
		snapshot.Network = source.SplitNetwork
		snapshot.DatabaseEndpoint = &source.databaseEndpoint
	}
	raw, err := json.Marshal(snapshot)
	if err != nil {
		return "", ErrFollowupScope
	}
	return secure.EncryptString(string(raw))
}

func loadRecoverySourceEvidence(ctx context.Context, db *gorm.DB, successor model.Task) (executor.RecoverySourceEvidence, bool, error) {
	var empty executor.RecoverySourceEvidence
	if successor.ExecutorType != backupsource.ExecutorType {
		return empty, false, nil
	}
	var rows []RecoveryFollowup
	if err := db.WithContext(ctx).Where("task_id = ? AND action = ?", successor.ID, "migrate").Limit(2).Find(&rows).Error; err != nil {
		return empty, false, err
	}
	if len(rows) == 0 {
		return empty, false, nil
	}
	if len(rows) != 1 || !secure.IsEncrypted(rows[0].EncryptedSourceEvidence) {
		return empty, false, ErrFollowupScope
	}
	row := rows[0]
	raw, err := secure.DecryptString(row.EncryptedSourceEvidence)
	var snap followupEvidence
	if err != nil || json.Unmarshal([]byte(raw), &snap) != nil || snap.Version != 1 || snap.TaskID != successor.ID || snap.RequesterID != row.RequesterID || snap.SourceTaskID != row.SourceTaskID || snap.NodeID != successor.NodeID || snap.JobID != row.JobID || backupasset.ValidateOpaqueID(row.JobID) != nil || !path.IsAbs(snap.Directory) || snap.Directory == "/" || path.Clean(snap.Directory) != snap.Directory || snap.Config != successor.BackupSourcesJSON || !validFollowupApplication(snap.Application, row.JobID, snap.Directory) {
		return empty, false, ErrFollowupScope
	}
	var node model.Node
	if err := db.WithContext(ctx).Select("id, host, port, username, archived").First(&node, snap.NodeID).Error; err != nil {
		return empty, false, err
	}
	if node.Archived || node.Host != snap.Host || node.Port != snap.Port || node.Username != snap.Username {
		return empty, false, ErrFollowupScope
	}
	if !snap.Application.ValidSplitBinding(snap.NodeID) || !snap.Network.matches(snap.Application) || (snap.Network == nil) != (snap.DatabaseEndpoint == nil) {
		return empty, false, ErrFollowupScope
	}
	if snap.Network != nil {
		m := Manager{db: db}
		if err := snap.checkNetwork(ctx, m.composedNodes(successor)); err != nil {
			return empty, false, err
		}
	}
	if err := verifyRecoveryCredentials(ctx, db, snap); err != nil {
		return empty, false, err
	}
	return snap.Application, snap.Application.JobID != "", nil
}
