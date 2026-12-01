package model

import "testing"

func TestComposedFingerprintBindsSources(t *testing.T) {
	base := Task{NodeID: 1, ExecutorType: "composed", RsyncTarget: "/backup", BackupSourcesJSON: `{"version":1,"sources":[{"id":"a","kind":"files","path":"/srv","output":"data"}]}`}
	first := TaskRunBackupConfigFingerprint(base)
	if first == "" {
		t.Fatal("missing composed fingerprint")
	}
	base.BackupSourcesJSON = `{"version":1,"sources":[{"id":"a","kind":"files","path":"/other","output":"data"}]}`
	if second := TaskRunBackupConfigFingerprint(base); second == "" || second == first {
		t.Fatal("source change did not change fingerprint")
	}
	base.BackupSourcesJSON = ""
	if TaskRunBackupConfigFingerprint(base) != "" {
		t.Fatal("missing sources must fail closed")
	}
}

func TestLegacyFingerprintIgnoresSourceField(t *testing.T) {
	base := Task{NodeID: 1, ExecutorType: "rsync", RsyncSource: "/srv", RsyncTarget: "/backup"}
	before := TaskRunBackupConfigFingerprint(base)
	base.BackupSourcesJSON = "not-used"
	if got := TaskRunBackupConfigFingerprint(base); before == "" || got != before {
		t.Fatal("legacy fingerprint changed")
	}
}
