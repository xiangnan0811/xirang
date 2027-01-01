package recovery

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"path"
	"strings"

	"xirang/backend/internal/backupasset/recoverytarget"
	"xirang/backend/internal/backupsource"
)

var errPGScope = errors.New("PostgreSQL import scope unavailable")
var errPGRoleEvidence = errors.New("PostgreSQL role evidence authentication failed")

// PGImportScopes resolves the authorized point inventory, never a live task
// configuration. A cluster export cannot stand in for a missing database.
func PGImportScopes(items []recoverytarget.Item, inventory backupsource.Inventory, allowCluster bool) ([]recoverytarget.PGImportCommand, error) {
	sources := make(map[string]string)
	for _, src := range inventory.Sources {
		if src.Kind != backupsource.KindPostgres {
			continue
		}
		if _, duplicate := sources[src.Output]; !src.Verified || src.Output == "" || duplicate || src.PGRoleEvidence != "" && inventory.Version != 2 {
			return nil, errPGScope
		}
		sources[src.Output] = src.PGRoleEvidence
	}
	var imports []recoverytarget.PGImportCommand
	hashes := make(map[string]int)
	for _, item := range items {
		if item.Type == "regular" {
			hashes[item.SHA256]++
		}
		scope := "database"
		sealed, selected := sources[item.Path]
		if !selected {
			switch path.Base(item.Path) {
			case ".xirang-docker-postgres.sql", ".xirang-postgres.sql":
				if !allowCluster || len(sources) != 0 {
					return nil, errPGScope
				}
				scope = "cluster"
			default:
				continue
			}
		}
		if item.Type != "regular" || item.Size == 0 || len(item.SHA256) != 64 || strings.ToLower(item.SHA256) != item.SHA256 {
			return nil, errPGScope
		}
		if _, err := hex.DecodeString(item.SHA256); err != nil {
			return nil, errPGScope
		}
		cmd := recoverytarget.PGImportCommand{Scope: scope, SHA256: item.SHA256}
		if sealed != "" {
			raw, err := backupsource.OpenSealedConfig(item.Path, []byte(sealed))
			var payload struct {
				Digest  string          `json:"digest"`
				Roles   json.RawMessage `json:"roles"`
				Project string          `json:"project_path"`
				Service string          `json:"service"`
			}
			if err != nil || json.Unmarshal(raw, &payload) != nil || payload.Digest != item.SHA256 || len(payload.Roles) == 0 || payload.Project != "" && payload.Service == "" {
				return nil, errPGRoleEvidence
			}
			cmd.RoleEvidence = payload.Roles
			cmd.ProjectPath, cmd.Service = payload.Project, payload.Service
		}
		imports = append(imports, cmd)
	}
	// Inventory describes the complete point. Only delivered, selected items
	// may become effects, even when several databases share one role.
	if len(imports) > 128 || len(sources) == 0 && len(imports) > 1 {
		return nil, errPGScope
	}
	for _, c := range imports {
		if hashes[c.SHA256] != 1 {
			return nil, errPGScope
		}
	}
	return imports, nil
}
