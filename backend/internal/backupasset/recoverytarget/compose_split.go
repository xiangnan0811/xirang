package recoverytarget

import (
	"encoding/json"
	"slices"

	"xirang/backend/internal/backupasset/recoverylaunch"
)

func authorizedSplitProjection(cmd *LaunchCommand, spec *recoverylaunch.ComposeSpec) bool {
	plan, ok := recoverylaunch.PlanSplit(spec)
	return ok && (cmd.Action != "compose_up" || slices.Equal(plan.ApplicationPorts, cmd.ApplicationPorts))
}

func validDatabaseServicesFrame(raw json.RawMessage, services []recoverylaunch.SplitDatabaseService) bool {
	var frames []map[string]json.RawMessage
	if !recoverylaunch.ValidSplitDatabases(services) || json.Unmarshal(raw, &frames) != nil || len(frames) != len(services) {
		return false
	}
	for i, frame := range frames {
		s := services[i]
		keys := []string{"name", "source_name", "project_dir", "image", "image_id", "platform", "archive"}
		if s.ContainerName != "" {
			keys = append(keys, "container_name")
		}
		if s.Restart != "" {
			keys = append(keys, "restart")
		}
		if s.User != "" {
			keys = append(keys, "user")
		}
		if s.Database != "" {
			keys = append(keys, "database")
		}
		if !members(frame, keys, nil) {
			return false
		}
	}
	return true
}

// Y receives no Compose document, application secrets or application mounts.
// Its typed projection is frozen by Core alongside the authorized item set.
func splitDatabaseSpec(c *LaunchCommand, items map[string]Item) *recoverylaunch.ComposeSpec {
	if !validLaunchCommand(c) || c.PGSplit == nil || c.Action != "pg_import" {
		return nil
	}
	spec := &recoverylaunch.ComposeSpec{}
	archives := map[string]bool{}
	dumps := map[string]bool{}
	for _, cmd := range c.PGImports {
		dumps[cmd.SHA256] = true
	}
	for _, s := range c.DatabaseServices {
		if s.Platform != c.PGSplit.Database.Platform || items[s.Archive].Type != "regular" {
			return nil
		}
		archives[s.Archive] = true
		spec.Services = append(spec.Services, s.Service())
	}
	for name, it := range items {
		if it.Type == "directory" || archives[name] {
			continue
		}
		if it.Type != "regular" || !dumps[it.SHA256] {
			return nil
		}
		delete(dumps, it.SHA256)
	}
	if len(dumps) > 0 {
		return nil
	}
	return spec
}
