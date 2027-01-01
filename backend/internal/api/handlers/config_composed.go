package handlers

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"gorm.io/gorm"

	"xirang/backend/internal/backupsource"
	taskPkg "xirang/backend/internal/task"
)

const (
	configExportVersion3                              = "3.0"
	configImportWarningComposedCredentialUnavailable  = "composed_credential_unavailable"
	configImportWarningComposedExistingBinding        = "composed_existing_binding"
	configImportWarningComposedRebindRequired         = "composed_rebind_required"
	configImportWarningComposedNodeMappingUnavailable = "composed_node_mapping_unavailable"
)

// The source document's credential IDs are not trusted as local identities.
func configImportedComposedSources(data map[string]interface{}) (backupsource.Config, string, error) {
	var empty backupsource.Config
	value, present := data["backup_sources"]
	if !present || value == nil {
		return empty, "", fmt.Errorf("backup sources are required")
	}
	raw, err := json.Marshal(value)
	if err != nil || len(raw) == 0 || raw[0] != '{' {
		return empty, "", fmt.Errorf("invalid backup sources")
	}
	config, err := backupsource.Decode(string(raw))
	if err != nil {
		return empty, "", err
	}
	encoded, err := backupsource.Encode(config)
	return config, encoded, err
}

func validateConfigComposedEnvelope(envelope configImportEnvelope) error {
	foreignIDs := make(map[uint]bool)
	composedTasks := make(map[string]bool)
	for _, data := range envelope.Classic.Tasks {
		for key := range data {
			if strings.HasPrefix(strings.ToLower(key), "backup_sources") && key != "backup_sources" {
				return fmt.Errorf("%w: unknown composed field", errConfigAssetGraphInvalid)
			}
		}
		value, hasSources := data["backup_sources"]
		executor, isString := data["executor_type"].(string)
		composed := isString && strings.EqualFold(strings.TrimSpace(executor), backupsource.ExecutorType)
		if !composed && !hasSources {
			continue
		}
		if !composed || !hasSources || value == nil || strings.TrimSpace(envelope.Version) != configExportVersion3 {
			return fmt.Errorf("%w: invalid composed task", errConfigAssetGraphInvalid)
		}
		composedTasks[configAssetTaskRef(readStringField(data, "name"), readStringField(data, "node_name"))] = true
		sources, _, err := configImportedComposedSources(data)
		if err != nil {
			return fmt.Errorf("%w: invalid composed sources", errConfigAssetGraphInvalid)
		}
		for _, source := range sources.Sources {
			if source.CredentialID != 0 {
				foreignIDs[source.CredentialID] = true
			}
		}
	}
	for _, link := range envelope.Graph.TaskRepositoryLinks {
		name, node, _ := parseConfigAssetTaskRef(link.TaskRef)
		if link.TaskNameSnapshot != "" {
			name = link.TaskNameSnapshot
		}
		if link.NodeNameSnapshot != "" {
			node = link.NodeNameSnapshot
		}
		if composedTasks[configAssetTaskRef(name, node)] {
			return fmt.Errorf("%w: composed task requires local repository binding", errConfigAssetGraphInvalid)
		}
	}
	if len(envelope.SourceCredentialBindings) > 0 && strings.TrimSpace(envelope.Version) != configExportVersion3 {
		return fmt.Errorf("%w: credential bindings require version 3", errConfigAssetGraphInvalid)
	}
	for foreignID := range envelope.SourceCredentialBindings {
		if !foreignIDs[foreignID] {
			return fmt.Errorf("%w: unknown source credential binding", errConfigAssetGraphInvalid)
		}
	}
	return nil
}

func validateLocalComposedGraphLinks(ctx context.Context, db *gorm.DB, envelope configImportEnvelope) error {
	if len(envelope.Graph.TaskRepositoryLinks) == 0 || (envelope.Version != configExportVersion2 && envelope.Version != configExportVersion3) {
		return nil
	}
	var rows []struct {
		Name     string
		NodeName string
	}
	if err := db.WithContext(ctx).Table("tasks").Select("tasks.name, nodes.name AS node_name").Joins("JOIN nodes ON nodes.id = tasks.node_id").Where("tasks.executor_type = ?", backupsource.ExecutorType).Scan(&rows).Error; err != nil {
		return err
	}
	local := make(map[string]bool, len(rows))
	for _, row := range rows {
		local[configAssetTaskRef(row.Name, row.NodeName)] = true
	}
	for _, link := range envelope.Graph.TaskRepositoryLinks {
		name, node, _ := parseConfigAssetTaskRef(link.TaskRef)
		if link.TaskNameSnapshot != "" {
			name = link.TaskNameSnapshot
		}
		if link.NodeNameSnapshot != "" {
			node = link.NodeNameSnapshot
		}
		if local[configAssetTaskRef(name, node)] {
			return fmt.Errorf("%w: composed task requires local repository binding", errConfigAssetGraphInvalid)
		}
	}
	return nil
}

// Bindings are request-local choices, never inferred from matching IDs.
func parseConfigSourceCredentialBindings(raw []byte) (map[uint]uint, error) {
	decoder := json.NewDecoder(strings.NewReader(string(raw)))
	token, err := decoder.Token()
	if err != nil || token != json.Delim('{') {
		return nil, fmt.Errorf("%w: invalid source credential bindings", errConfigAssetGraphInvalid)
	}
	bindings := make(map[uint]uint)
	for decoder.More() {
		token, err := decoder.Token()
		key, ok := token.(string)
		if err != nil || !ok {
			return nil, fmt.Errorf("%w: invalid source credential binding", errConfigAssetGraphInvalid)
		}
		foreignID, err := strconv.ParseUint(key, 10, 0)
		if err != nil || foreignID == 0 || strconv.FormatUint(foreignID, 10) != key {
			return nil, fmt.Errorf("%w: invalid source credential binding", errConfigAssetGraphInvalid)
		}
		if _, duplicate := bindings[uint(foreignID)]; duplicate {
			return nil, fmt.Errorf("%w: duplicate source credential binding", errConfigAssetGraphInvalid)
		}
		var localID uint
		if err := decoder.Decode(&localID); err != nil || localID == 0 {
			return nil, fmt.Errorf("%w: invalid source credential binding", errConfigAssetGraphInvalid)
		}
		bindings[uint(foreignID)] = localID
	}
	return bindings, nil
}

// Check source bytes before decoding task objects into generic maps.

func rejectDuplicateConfigFields(raw []byte, fields map[string]bool) error {
	decoder := json.NewDecoder(strings.NewReader(string(raw)))
	token, err := decoder.Token()
	if err != nil || token != json.Delim('{') {
		return fmt.Errorf("%w: invalid config object", errConfigAssetGraphInvalid)
	}
	seen := make(map[string]bool)
	for decoder.More() {
		token, err := decoder.Token()
		if err != nil {
			return err
		}
		key, ok := token.(string)
		if !ok || (fields[key] && seen[key]) {
			return fmt.Errorf("%w: ambiguous config fields", errConfigAssetGraphInvalid)
		}
		seen[key] = true
		var value json.RawMessage
		if err := decoder.Decode(&value); err != nil {
			return err
		}
	}
	return nil
}
func validateConfigComposedRaw(payload []byte) error {
	if err := rejectDuplicateConfigFields(payload, map[string]bool{"tasks": true}); err != nil {
		return err
	}
	var container map[string]json.RawMessage
	if err := json.Unmarshal(payload, &container); err != nil {
		return err
	}
	var tasks []json.RawMessage
	if raw, ok := container["tasks"]; ok {
		if err := json.Unmarshal(raw, &tasks); err != nil {
			return err
		}
	}
	for _, task := range tasks {
		decoder := json.NewDecoder(strings.NewReader(string(task)))
		if token, err := decoder.Token(); err != nil || token != json.Delim('{') {
			return fmt.Errorf("%w: invalid task object", errConfigAssetGraphInvalid)
		}
		seen := make(map[string]bool)
		for decoder.More() {
			token, err := decoder.Token()
			if err != nil {
				return err
			}
			key, ok := token.(string)
			if !ok || ((key == "executor_type" || key == "backup_sources") && seen[key]) {
				return fmt.Errorf("%w: ambiguous task fields", errConfigAssetGraphInvalid)
			}
			seen[key] = true
			var raw json.RawMessage
			if err := decoder.Decode(&raw); err != nil {
				return err
			}
			if key == "backup_sources" {
				if _, err := backupsource.Decode(string(raw)); err != nil {
					return fmt.Errorf("%w: invalid composed sources", errConfigAssetGraphInvalid)
				}
			}
		}
	}
	return nil
}

func validateDisconnectedComposedImport(req taskPkg.CreateTaskInput) error {
	if strings.TrimSpace(req.RsyncTarget) == "" {
		return taskPkg.ValidateTaskInputWithoutTarget(req)
	}
	return taskPkg.ValidateTaskInput(req)
}

func generateComposedImportTarget(req *taskPkg.CreateTaskInput) error {
	// Generate a fresh local Rsync owner, independent of foreign or policy paths.
	shadow := *req
	shadow.ExecutorType = "rsync"
	shadow.PolicyID = nil
	shadow.RsyncTarget = ""
	if err := taskPkg.AutoGenerateTarget(context.Background(), nil, &shadow); err != nil {
		return err
	}
	req.RsyncTarget = shadow.RsyncTarget
	return nil
}
