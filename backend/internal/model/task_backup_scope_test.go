package model

import "testing"

func TestBackupScopeFingerprintPreservesLegacyAndBindsExplicitScope(t *testing.T) {
	policyID := uint(2)
	task := Task{NodeID: 1, PolicyID: &policyID, Policy: &Policy{ID: policyID}, ExecutorType: "rsync", RsyncSource: "/data", RsyncTarget: "/backup"}
	const legacy = "076a686e5393d428abfe08fc3c2e004b47d8487a2ee45dacceffe310c5880ca0"
	if got := TaskRunBackupConfigFingerprint(task); got != legacy {
		t.Fatalf("legacy fingerprint = %q, want %q", got, legacy)
	}
	task.Policy.BackupScope = "database_and_files"
	files := TaskRunBackupConfigFingerprint(task)
	task.Policy.BackupScope = "database_only"
	database := TaskRunBackupConfigFingerprint(task)
	if files == "" || database == "" || files == database || files == legacy || database == legacy {
		t.Fatalf("scope must bind fingerprint: files=%q database=%q", files, database)
	}
}
