package retention

import (
	"context"
	"reflect"
	"testing"
	"time"

	"xirang/backend/internal/model"
)

func TestPausedLegacyTasksOnlyReturnsUnresolvedTasks(t *testing.T) {
	db := newLifecycleCoordinatorTestDB(t)
	if err := db.AutoMigrate(&model.Alert{}); err != nil {
		t.Fatal(err)
	}
	first, second := uint(7), uint(9)
	now := time.Now().UTC()
	alerts := []model.Alert{
		{NodeID: 1, NodeName: "node", TaskID: &first, Severity: "warning", Status: "open", ErrorCode: "XR-RETN-LEGACY-7", Message: "paused", TriggeredAt: now},
		{NodeID: 1, NodeName: "node", TaskID: &first, Severity: "warning", Status: "acked", ErrorCode: "XR-RETN-LEGACY-7", Message: "paused", TriggeredAt: now},
		{NodeID: 1, NodeName: "node", TaskID: &second, Severity: "warning", Status: "resolved", ErrorCode: "XR-RETN-LEGACY-9", Message: "resolved", TriggeredAt: now},
		{NodeID: 1, NodeName: "node", TaskID: &second, Severity: "warning", Status: "open", ErrorCode: "unrelated", Message: "other", TriggeredAt: now},
	}
	if err := db.Create(&alerts).Error; err != nil {
		t.Fatal(err)
	}
	got, err := PausedLegacyTasks(context.Background(), db)
	if err != nil || !reflect.DeepEqual(got, []uint{first}) {
		t.Fatalf("paused tasks=%v err=%v", got, err)
	}
}
