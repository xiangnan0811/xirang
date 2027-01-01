// Package localpaths identifies task operands executed in the Core namespace.
package localpaths

import (
	"context"
	"strings"

	"xirang/backend/internal/backupsource"
	"xirang/backend/internal/model"
	"xirang/backend/internal/util"
)

// Sources returns only source paths that the task reads on Core. Restic and
// Rclone execute on the SSH node; Rsync and composed captures may run locally.
func Sources(ctx context.Context, task model.Task, resolve func(context.Context, uint) (model.Node, error)) ([]string, error) {
	local := strings.TrimSpace(task.Node.Host) == ""
	switch strings.ToLower(strings.TrimSpace(task.ExecutorType)) {
	case "rsync":
		if local && strings.TrimSpace(task.RsyncSource) != "" && !util.IsRemotePathSpec(task.RsyncSource) {
			return []string{task.RsyncSource}, nil
		}
	case backupsource.ExecutorType:
		config, err := backupsource.Decode(task.BackupSourcesJSON)
		if err != nil {
			return nil, err
		}
		var paths []string
		localNodes := make(map[uint]bool)
		for _, source := range config.Sources {
			if source.Kind != backupsource.KindFiles && source.Kind != backupsource.KindSQLite {
				continue
			}
			if config.Version == 2 {
				var known bool
				local, known = localNodes[source.NodeID]
				if !known {
					node, err := resolve(ctx, source.NodeID)
					if err != nil {
						return nil, err
					}
					local = strings.TrimSpace(node.Host) == ""
					localNodes[source.NodeID] = local
				}
			}
			if local && !util.IsRemotePathSpec(source.Path) {
				paths = append(paths, source.Path)
			}
		}
		return paths, nil
	}
	return nil, nil
}

// RsyncTarget is local even when the source belongs to a remote node.
func RsyncTarget(task model.Task) string {
	if strings.TrimSpace(task.RsyncTarget) == "" || util.IsRemotePathSpec(task.RsyncTarget) {
		return ""
	}
	return task.RsyncTarget
}
