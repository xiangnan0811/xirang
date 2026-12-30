package model

import "encoding/json"

// TaskRunDiagnostic contains only closed, non-sensitive facts observed during
// this particular run. Nil booleans mean that the fact was not established.
type TaskRunDiagnostic struct {
	Stage            string `json:"stage,omitempty"`
	Reason           string `json:"reason,omitempty"`
	ProtectionReason string `json:"protection_reason,omitempty"`
	BackupScope      string `json:"backup_scope,omitempty"`
	SourceType       string `json:"source_type,omitempty"`
	TargetType       string `json:"target_type,omitempty"`
	AppProfile       string `json:"app_profile,omitempty"`
	WriteStarted     *bool  `json:"write_started,omitempty"`
	Verified         *bool  `json:"verified,omitempty"`
}

func diagnosticValue(value string, allowed ...string) string {
	for _, candidate := range allowed {
		if value == candidate {
			return value
		}
	}
	return ""
}

func cleanTaskRunDiagnostic(d TaskRunDiagnostic) TaskRunDiagnostic {
	d.Stage = diagnosticValue(d.Stage, "preparation", "capture", "admission", "transfer", "verification", "completed")
	d.Reason = diagnosticValue(d.Reason, "legacy_fallback_blocked", "preparation_failed", "capture_failed", "admission_failed", "transfer_failed", "publication_unconfirmed", "verification_failed", "canceled", "timeout", "success", "warning")
	d.ProtectionReason = diagnosticValue(d.ProtectionReason, "active_publication_lease", "installation_managed_history", "repository_managed_history", "ambiguous_binding", "binding_mismatch", "managed_link")
	d.BackupScope = diagnosticValue(d.BackupScope, "database_only", "database_and_files")
	d.SourceType = diagnosticValue(d.SourceType, "local", "ssh")
	d.TargetType = diagnosticValue(d.TargetType, "local", "ssh", "rsync", "restic", "rclone")
	d.AppProfile = diagnosticValue(d.AppProfile, "mysql", "postgres", "mongodb", "redis", "docker-mysql", "docker-postgres", "docker-mongodb", "docker-redis")
	return d
}

// EncodeTaskRunDiagnostic removes any value outside the closed vocabulary.
func EncodeTaskRunDiagnostic(d TaskRunDiagnostic) string {
	d = cleanTaskRunDiagnostic(d)
	if d == (TaskRunDiagnostic{}) {
		return ""
	}
	encoded, err := json.Marshal(d)
	if err != nil {
		return ""
	}
	return string(encoded)
}

// DecodeTaskRunDiagnostic also filters persisted data at the response boundary,
// so malformed or older values never expose arbitrary strings.
func DecodeTaskRunDiagnostic(raw string) *TaskRunDiagnostic {
	if raw == "" {
		return nil
	}
	var d TaskRunDiagnostic
	if json.Unmarshal([]byte(raw), &d) != nil {
		return nil
	}
	d = cleanTaskRunDiagnostic(d)
	if d == (TaskRunDiagnostic{}) {
		return nil
	}
	return &d
}
