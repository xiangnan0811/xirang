package recoverytarget

import (
	"encoding/json"
	"strings"
	"unicode/utf8"
)

// PGImportCommand refers only to an authenticated regular file. Empty names
// request unambiguous resolution from the archive and compiled project.
type PGImportCommand struct {
	SHA256      string `json:"sha256"`
	Service     string `json:"service"`
	ProjectPath string `json:"project_path,omitempty"`
	Database    string `json:"database"`
	Scope       string `json:"scope"`
	// Private Core-to-helper field, never persisted in launch receipts.
	RoleEvidence []byte `json:"role_evidence,omitempty"`
}

func pgName(name string) bool {
	return name != "" && len(name) <= 63 && utf8.ValidString(name) && !strings.ContainsAny(name, "\x00\r\n")
}

func validPGImports(imports []PGImportCommand) bool {
	if len(imports) == 0 || len(imports) > 128 {
		return false
	}
	seen := make(map[string]bool, len(imports))
	for _, c := range imports {
		if !lowerHex(c.SHA256, 64) || seen[c.SHA256] || len(c.Service) > 255 || strings.ContainsAny(c.Service, "\x00\r\n") {
			return false
		}
		seen[c.SHA256] = true
		if c.ProjectPath != "" && (c.Service == "" || c.Scope != "database" || len(c.RoleEvidence) == 0) {
			return false
		}
		switch c.Scope {
		case "database":
			if c.Database != "" && !pgName(c.Database) || len(c.RoleEvidence) > 256<<10 {
				return false
			}
		case "cluster":
			if len(imports) != 1 || c.Database != "" || c.RoleEvidence != nil {
				return false
			}
		default:
			return false
		}
	}
	return true
}

func validPGImportsFrame(raw json.RawMessage, imports []PGImportCommand) bool {
	var frames []map[string]json.RawMessage
	if !validPGImports(imports) || json.Unmarshal(raw, &frames) != nil || len(frames) != len(imports) {
		return false
	}
	for i, frame := range frames {
		required := []string{"sha256", "service", "database", "scope"}
		if imports[i].ProjectPath != "" {
			required = append(required, "project_path")
		}
		if len(imports[i].RoleEvidence) > 0 {
			required = append(required, "role_evidence")
		}
		if !members(frame, required, nil) {
			return false
		}
		for _, v := range frame {
			if len(v) == 0 || v[0] != '"' {
				return false
			}
		}
	}
	return true
}
