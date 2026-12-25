package policy

import (
	"testing"

	"xirang/backend/internal/model"
)

func TestValidateBackupScope(t *testing.T) {
	credentialID := uint(4)
	cases := []struct {
		name   string
		policy model.Policy
		valid  bool
	}{
		{"legacy files", model.Policy{SourcePath: "/data"}, true},
		{"legacy empty", model.Policy{}, false},
		{"database only", model.Policy{BackupScope: BackupScopeDatabaseOnly, AppProfile: "docker-postgres", AppCredentialID: &credentialID}, true},
		{"database only with path", model.Policy{BackupScope: BackupScopeDatabaseOnly, SourcePath: "/data", AppProfile: "docker-postgres", AppCredentialID: &credentialID}, false},
		{"database and files", model.Policy{BackupScope: BackupScopeDatabaseAndFiles, SourcePath: "/data", AppProfile: "postgres", AppCredentialID: &credentialID}, true},
		{"database and files without path", model.Policy{BackupScope: BackupScopeDatabaseAndFiles, AppProfile: "postgres", AppCredentialID: &credentialID}, false},
		{"missing credential", model.Policy{BackupScope: BackupScopeDatabaseOnly, AppProfile: "postgres"}, false},
		{"unknown profile", model.Policy{BackupScope: BackupScopeDatabaseOnly, AppProfile: "custom", AppCredentialID: &credentialID}, false},
		{"custom pre hook", model.Policy{BackupScope: BackupScopeDatabaseOnly, AppProfile: "postgres", AppCredentialID: &credentialID, PreHook: "echo custom"}, false},
		{"custom post hook", model.Policy{BackupScope: BackupScopeDatabaseOnly, AppProfile: "postgres", AppCredentialID: &credentialID, PostHook: "echo done"}, true},
		{"unknown scope", model.Policy{BackupScope: "future", SourcePath: "/data"}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := ValidateBackupScope(tc.policy); (err == nil) != tc.valid {
				t.Fatalf("ValidateBackupScope() = %v, valid = %v", err, tc.valid)
			}
		})
	}
}
