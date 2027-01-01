package task

import (
	"context"
	"encoding/json"
	"path"
	"slices"
	"strings"
	"time"

	"xirang/backend/internal/backupasset/recoveryhelpertransport"
	"xirang/backend/internal/backupasset/recoverytarget"
	"xirang/backend/internal/logger"
	"xirang/backend/internal/model"
	"xirang/backend/internal/sshutil"
	"xirang/backend/internal/task/executor"
)

// RecoveryFollowupNetwork is copied from the two independently authenticated
// launch receipts. It is stored only inside the encrypted successor snapshot.
type RecoveryFollowupNetwork struct {
	Application, Database               recoverytarget.PGNetwork
	DatabaseDirectory, AllocationDigest string
}

type followupDatabaseEndpoint struct {
	Host, Username string
	Port           int
}

func (s *RecoveryFollowupNetwork) matches(e executor.RecoverySourceEvidence) bool {
	if s == nil {
		return e.DatabaseNodeID == 0
	}
	return e.DatabaseNodeID != 0 && recoverytarget.MatchPGNetworks(s.Application, s.Database) && s.Database.ID == e.DatabaseNetworkID && s.Database.Name == e.DatabaseNetworkName && path.IsAbs(s.DatabaseDirectory) && s.DatabaseDirectory != "/" && path.Clean(s.DatabaseDirectory) == s.DatabaseDirectory && len(s.AllocationDigest) == 64 && strings.Trim(s.AllocationDigest, "0123456789abcdef") == ""
}

func (s followupDatabaseEndpoint) matches(n model.Node) bool {
	return n.ID != 0 && !n.Archived && s.Host != "" && s.Host == n.Host && s.Username == n.Username && s.Port == n.Port
}

func (s followupEvidence) checkNetwork(ctx context.Context, resolve executor.ComposedNodeResolver) error {
	if s.Network == nil {
		return nil
	}
	e := s.Application
	app, err := resolve(ctx, s.NodeID)
	if err != nil || app.ID != s.NodeID || app.Archived || app.Host != s.Host || app.Port != s.Port || app.Username != s.Username {
		return ErrFollowupScope
	}
	database, err := resolve(ctx, e.DatabaseNodeID)
	if err != nil || database.ID != e.DatabaseNodeID || !s.DatabaseEndpoint.matches(database) {
		return ErrFollowupScope
	}
	var x, y []string
	for name, id := range e.ServiceIDs {
		if e.DatabaseServiceIDs[name] == id {
			y = append(y, id)
		} else {
			x = append(x, id)
		}
	}
	if len(x) == 0 || len(y) == 0 {
		return ErrFollowupScope
	}
	if err := verifyFollowupNetwork(ctx, app, e.JobID, s.Directory, x, s.Network.Application); err != nil {
		return err
	}
	return verifyFollowupNetwork(ctx, database, e.JobID, s.Network.DatabaseDirectory, y, s.Network.Database)
}

// Use exactly the same local-engine inspection as the recovery workers. The
// helper neither opens a listener nor receives application credentials.
func verifyFollowupNetwork(ctx context.Context, node model.Node, job, dir string, ids []string, expected recoverytarget.PGNetwork) error {
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	slices.Sort(ids)
	frame, err := recoveryhelpertransport.Prepare(recoverytarget.Request{Version: recoverytarget.SchemaVersion, Operation: "pg_network", JobID: job, Root: path.Dir(dir), Name: path.Base(dir), PGContainers: ids})
	if err != nil {
		return ErrFollowupScope
	}
	client, err := executor.DialSSHForNodePurpose(ctx, node, sshutil.PurposeTaskBackup)
	if err != nil {
		return ErrFollowupScope
	}
	staged, err := recoveryhelpertransport.Stage(ctx, client, frame)
	if err != nil {
		return ErrFollowupScope
	}
	defer func() {
		closeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		if err := staged.Close(closeCtx); err != nil {
			logger.Module("task").Warn().Msg("后继任务网络核验结束后清理助手失败，目标节点可能留有临时文件")
		}
	}()
	raw, err := staged.Run(ctx, frame, nil)
	if err != nil {
		return ErrFollowupScope
	}
	var response recoverytarget.Response
	if json.Unmarshal(raw, &response) != nil || response.Outcome != recoverytarget.Ready || response.PGNetwork == nil || *response.PGNetwork != expected {
		return ErrFollowupScope
	}
	return nil
}
