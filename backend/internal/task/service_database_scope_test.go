package task

import (
	"testing"

	"xirang/backend/internal/model"
	policyPkg "xirang/backend/internal/policy"
)

func TestEmptySourceRequiresGeneratedDatabasePolicy(t *testing.T) {
	policyID, credentialID := uint(5), uint(9)
	req := CreateTaskInput{Name: "database", NodeID: 1, PolicyID: &policyID, ExecutorType: "rsync", RsyncTarget: "/backup/database"}
	p := model.Policy{ID: policyID, BackupScope: policyPkg.BackupScopeDatabaseOnly, AppProfile: "postgres", AppCredentialID: &credentialID}
	if err := ValidateTaskInput(req); err == nil {
		t.Fatal("manual task accepted an empty source")
	}
	if err := ValidateGeneratedDatabaseTaskInput(req, p, true); err != nil {
		t.Fatalf("generated database task rejected: %v", err)
	}
	p.PreHook = "echo override"
	if err := ValidateGeneratedDatabaseTaskInput(req, p, true); err == nil {
		t.Fatal("custom pre-hook accepted as a built-in exporter")
	}
}
