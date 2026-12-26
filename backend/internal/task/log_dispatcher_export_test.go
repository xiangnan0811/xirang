package task

import (
	"strings"
	"testing"

	"xirang/backend/internal/model"
	"xirang/backend/internal/profile"
	"xirang/backend/internal/runtimeevidence"
)

func TestExportEventLogBoundaries(t *testing.T) {
	db := openManagerTestDB(t)
	taskEntity := seedTaskForManagerTest(t, db)
	dispatcher := &LogDispatcher{db: db, batchSize: 1}
	prefixes := []string{"本次备份将纳入并核验数据库导出物 ", "已核验本次数据库导出物入备："}
	for _, id := range []string{"mysql", "postgres", "mongodb", "redis", "docker-mysql", "docker-postgres", "docker-mongodb", "docker-redis"} {
		_, filename, err := profile.ExportScript(id, map[string]interface{}{"container_name": "test-container"})
		if err != nil {
			t.Fatal(err)
		}
		for _, prefix := range prefixes {
			message := prefix + filename
			dispatcher.dispatchExportEvent(taskEntity.ID, nil, message, "running")
			// An executor may emit the exact same text: it is still untrusted.
			dispatcher.Dispatch(taskEntity.ID, nil, "info", message, "running")
		}
	}
	var logs []model.TaskLog
	if err := db.Order("id asc").Find(&logs).Error; err != nil {
		t.Fatal(err)
	}
	if len(logs) != 32 {
		t.Fatalf("got %d log records, want 32", len(logs))
	}
	for i := 0; i < len(logs); i += 2 {
		trusted, untrusted := logs[i].Message, logs[i+1].Message
		if !strings.Contains(trusted, ".xirang-") || runtimeevidence.SanitizeTaskLogEvent(trusted) != trusted {
			t.Fatalf("trusted event not preserved in storage/read: %q", trusted)
		}
		if SanitizeRuntimeEvidenceForRead(trusted) == trusted {
			t.Fatalf("non-log evidence was exempted from strict sanitization: %q", trusted)
		}
		if untrusted == trusted || runtimeevidence.SanitizeTaskLogEvent(untrusted) == trusted {
			t.Fatalf("untrusted output was treated as a generated event: %q", untrusted)
		}
	}
}

func TestExportEventRejectsAdditionalOrCustomData(t *testing.T) {
	prefix := "已核验本次数据库导出物入备："
	for _, message := range []string{
		prefix + ".xirang-postgres.sql.example.com",
		prefix + ".xirang-postgres.sql /srv/private/db.sql",
		prefix + ".xirang-postgres.sql token=FAKE_TOKEN_FOR_TEST",
		prefix + "private.example.com",
		prefix + ".xirang-postgres.sql\n-----BEGIN PRIVATE KEY-----\nFAKE_PRIVATE_KEY_FOR_TEST\n-----END PRIVATE KEY-----",
	} {
		got := runtimeevidence.SanitizeTaskLogEvent(message)
		for _, secret := range []string{"private.example.com", "/srv/private/db.sql", "FAKE_TOKEN_FOR_TEST", "FAKE_PRIVATE_KEY_FOR_TEST", "BEGIN PRIVATE KEY", "END PRIVATE KEY", "postgres.sql.example.com"} {
			if strings.Contains(got, secret) {
				t.Fatalf("log leaked %q in %q", secret, got)
			}
		}
		if got == message {
			t.Fatalf("unsafe event was preserved: %q", got)
		}
	}
}
