package executor

import (
	"context"
	"encoding/json"
	"maps"
	"slices"
	"strings"

	"xirang/backend/internal/backupasset/recoverylaunch"
	"xirang/backend/internal/backupsource"
)

// ValidSplitBinding prevents a partial two-node snapshot from being interpreted
// as an older single-host task when an identity or service list is missing.
func (e RecoverySourceEvidence) ValidSplitBinding(primary uint) bool {
	if len(e.ApplicationBridgeServices) > 0 {
		if e.DatabaseNodeID == 0 || !composeFullID.MatchString(e.ApplicationBridgeID) {
			return false
		}
		for i, name := range e.ApplicationBridgeServices {
			if e.ServiceIDs[name] == "" || e.DatabaseServiceIDs[name] != "" || i > 0 && e.ApplicationBridgeServices[i-1] >= name {
				return false
			}
		}
	} else if e.ApplicationBridgeID != "" {
		return false
	}
	if e.DatabaseNodeID == 0 {
		return len(e.DatabaseServiceIDs) == 0 && e.DatabaseNetworkID == "" && e.DatabaseNetworkName == "" && len(e.DatabaseServices) == 0 && len(e.DatabaseSources) == 0
	}
	if primary == 0 || primary == e.DatabaseNodeID || e.DatabaseNetworkID == "" || e.DatabaseNetworkName == "" || len(e.DatabaseServiceIDs) == 0 || len(e.DatabaseServiceIDs) >= len(e.ServiceIDs) || len(e.DatabaseServiceIDs) != len(e.PGDigests) || len(e.DatabaseServices) != len(e.DatabaseServiceIDs) {
		return false
	}
	if !recoverylaunch.ValidSplitDatabases(e.DatabaseServices) {
		return false
	}
	for _, service := range e.DatabaseServices {
		if e.DatabaseServiceIDs[service.Name] == "" || service.ImageID != e.ServiceImages[service.Name] {
			return false
		}
	}
	counts := map[string]int{}
	for source, name := range e.DatabaseSources {
		if source == "" || e.DatabaseServiceIDs[name] == "" {
			return false
		}
		counts[name]++
	}
	for name, id := range e.DatabaseServiceIDs {
		if name == "" || !composeFullID.MatchString(id) || e.ServiceIDs[name] != id || len(e.PGDigests[name]) == 0 || e.ServiceImages[name] == "" || counts[name] != len(e.PGDigests[name]) {
			return false
		}
	}
	return true
}

// The dump command must target the exact imported ID, not a name that can be
// rebound between the independent Docker observation and pg_dump.
func matchesSplitPGProof(ctx context.Context, cfg backupsource.Config, projects map[string]*ComposeDiscovery) bool {
	e, ok := ctx.Value(recoverySourceKey{}).(RecoverySourceEvidence)
	if !ok || e.DatabaseNodeID == 0 {
		return true
	}
	ctx = withComposePGProof(ctx, projects)
	counts := map[string]int{}
	for _, source := range cfg.Sources {
		if source.Kind != backupsource.KindPostgres {
			continue
		}
		pg, found := pgSourceFor(ctx, source.ID)
		if !found || pg.ID == "" || pg.CredentialTarget != e.PGCredentials[source.CredentialID] || source.NodeID != e.DatabaseNodeID {
			return false
		}
		name := e.DatabaseSources[source.ID]
		if e.DatabaseServiceIDs[name] != pg.ID {
			return false
		}
		counts[name]++
	}
	for name, imports := range e.PGDigests {
		if counts[name] != len(imports) {
			return false
		}
	}
	return true
}

// Only project the non-secret instance fields required for a live read. The
// helper separately verifies the entire encrypted network on both managers.
const splitContainerEvidenceScript = `import json,subprocess,sys
rows=[]
for cid in sys.argv[1:]:
 fmt='{"ID":{{json .Id}},"Name":{{json .Name}},"Image":{{json .Image}},"Running":{{json .State.Running}},"Ports":{{json .HostConfig.PortBindings}},"Networks":{{json .NetworkSettings.Networks}},"Service":{{json (index .Config.Labels "com.docker.compose.service")}},"Project":{{json (index .Config.Labels "com.docker.compose.project")}},"Binding":{{json (index .Config.Labels "io.xirang.pg-import")}}}'
 data=subprocess.check_output(['docker','--host=unix:///var/run/docker.sock','container','inspect','--format',fmt,cid],env={'PATH':'/usr/local/bin:/usr/bin:/bin','HOME':'/'},stderr=subprocess.DEVNULL)
 rows.append(json.loads(data))
print(json.dumps(rows))`

type splitContainerEvidence struct {
	ID, Name, Image, Service, Project, Binding string
	Running                                    bool
	Ports                                      map[string]json.RawMessage
	Networks                                   map[string]struct{ NetworkID string }
}

func verifySplitDatabase(ctx context.Context, nodes ComposedNodeResolver) error {
	e, ok := ctx.Value(recoverySourceKey{}).(RecoverySourceEvidence)
	if !ok || e.DatabaseNodeID == 0 {
		return nil
	}
	if nodes == nil {
		return errRecoverySourceDrift
	}
	node, err := nodes(ctx, e.DatabaseNodeID)
	if err != nil || node.Archived || strings.TrimSpace(node.Host) == "" || node.ID != e.DatabaseNodeID {
		return errRecoverySourceDrift
	}
	raw, err := composeQuery(ctx, node, splitContainerEvidenceScript, slices.Sorted(maps.Values(e.DatabaseServiceIDs))...)
	var rows []splitContainerEvidence
	if err != nil || json.Unmarshal(raw, &rows) != nil || !e.matchesSplitContainers(rows) {
		return errRecoverySourceDrift
	}
	return nil
}

func (e RecoverySourceEvidence) matchesSplitContainers(rows []splitContainerEvidence) bool {
	if len(rows) == 0 || len(rows) != len(e.DatabaseServiceIDs) {
		return false
	}
	seen := make(map[string]bool, len(rows))
	for _, r := range rows {
		if seen[r.Service] || !r.Running || len(r.Ports) != 0 || len(r.Networks) != 1 || r.Networks[e.DatabaseNetworkName].NetworkID != e.DatabaseNetworkID || r.Project != e.ProjectName || e.DatabaseServiceIDs[r.Service] != r.ID || e.ServiceImages[r.Service] != r.Image {
			return false
		}
		seen[r.Service] = true
		matched := false
		for _, s := range e.DatabaseServices {
			if s.Name != r.Service {
				continue
			}
			if matched || r.Binding != recoverylaunch.PGImportBinding(e.ProjectName, r.Service, s.Image, e.PGDigests[r.Service]) || strings.TrimPrefix(r.Name, "/") != recoverylaunch.ComposeContainerName(e.ProjectName, s.Service()) {
				return false
			}
			matched = true
		}
		if !matched {
			return false
		}
	}
	return true
}
