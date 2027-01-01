package ws

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"testing"
	"time"

	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"xirang/backend/internal/model"
)

func TestEventAuthorizationSQLite(t *testing.T) { testEventAuthorization(t, openHubTestDB(t)) }

func TestEventAuthorizationPostgres(t *testing.T) {
	dsn := os.Getenv("TEST_POSTGRES_DSN")
	if dsn == "" {
		t.Skip("TEST_POSTGRES_DSN is not configured")
	}
	u, err := url.Parse(dsn)
	if err != nil || (u.Scheme != "postgres" && u.Scheme != "postgresql") {
		t.Fatal("invalid PostgreSQL DSN")
	}
	base, err := gorm.Open(postgres.Open(dsn), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	sqlBase, err := base.DB()
	if err != nil {
		t.Fatal(err)
	}
	schema := fmt.Sprintf("xirang_ws_%d", time.Now().UnixNano())
	if _, err := sqlBase.Exec("CREATE SCHEMA " + schema); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := sqlBase.Exec("DROP SCHEMA " + schema + " CASCADE"); err != nil {
			t.Error(err)
		}
		_ = sqlBase.Close()
	})
	q := u.Query()
	q.Set("search_path", schema)
	u.RawQuery = q.Encode()
	db, err := gorm.Open(postgres.Open(u.String()), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })
	testEventAuthorization(t, db)
}

func testEventAuthorization(t *testing.T, db *gorm.DB) {
	t.Helper()
	if err := db.AutoMigrate(&model.Task{}, &model.TaskRun{}, &model.TaskLog{}, &model.RestoreDrillEvidence{}, &model.NodeOwner{}, &model.TaskBackupSourceNode{}, &model.TaskCacheSourceNode{}, &model.TaskRunSourceNode{}); err != nil {
		t.Fatal(err)
	}
	for i := uint(1); i <= 3; i++ {
		node := model.Node{ID: i, Name: fmt.Sprintf("node-%d", i), BackupDir: fmt.Sprintf("node-%d", i), Host: "localhost", Username: "test"}
		if err := db.Create(&node).Error; err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range []uint{11, 12} {
		user := model.User{ID: id, Username: fmt.Sprintf("user-%d", id), PasswordHash: "test", Role: "operator"}
		if err := db.Create(&user).Error; err != nil {
			t.Fatal(err)
		}
	}
	task := model.Task{Name: "source", NodeID: 2, ExecutorType: "rsync"}
	other := model.Task{Name: "other", NodeID: 1, ExecutorType: "rsync"}
	for _, v := range []*model.Task{&task, &other} {
		if err := db.Create(v).Error; err != nil {
			t.Fatal(err)
		}
	}
	run := model.TaskRun{TaskID: task.ID, NodeIDSnapshot: 2, TriggerType: "drill", Status: "failed"}
	ordinary := model.TaskRun{TaskID: task.ID, NodeIDSnapshot: 1, TriggerType: "manual", Status: "failed"}
	foreign := model.TaskRun{TaskID: other.ID, NodeIDSnapshot: 1, TriggerType: "manual", Status: "failed"}
	if err := db.Create(&run).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&task).Update("node_id", 1).Error; err != nil {
		t.Fatal(err)
	}
	for _, v := range []*model.TaskRun{&ordinary, &foreign} {
		if err := db.Create(v).Error; err != nil {
			t.Fatal(err)
		}
	}
	evidence := model.RestoreDrillEvidence{TaskID: task.ID, TaskRunID: run.ID, SandboxNodeID: 3, SandboxPath: "/sandbox", Status: "failed"}
	if err := db.Create(&evidence).Error; err != nil {
		t.Fatal(err)
	}
	for _, o := range []model.NodeOwner{{UserID: 11, NodeID: 1}, {UserID: 11, NodeID: 2}, {UserID: 11, NodeID: 3}, {UserID: 12, NodeID: 1}, {UserID: 12, NodeID: 2}} {
		if err := db.Create(&o).Error; err != nil {
			t.Fatal(err)
		}
	}
	h := NewHub(db, nil, false)
	mk := func(role string, user uint, nodes ...uint) *client {
		scope := map[uint]struct{}{}
		for _, n := range nodes {
			scope[n] = struct{}{}
		}
		c := &client{send: make(chan LogEvent, 64), access: AccessScope{Role: role, UserID: user, AllowedNodeIDs: scope}}
		h.clients[c] = struct{}{}
		return c
	}
	var renewed, renewedFiltered *client
	good := mk("operator", 11, 1)
	filtered := mk("operator", 11, 1)
	filtered.filterTaskID = &task.ID
	narrow := mk("operator", 11, 2)
	denied := mk("operator", 12, 1)
	viewer := mk("viewer", 0)
	admin := mk("admin", 0)
	unknown := mk("unknown", 0)
	zero := uint(0)
	marker := &client{send: make(chan LogEvent, 1), filterTaskID: &zero, access: AccessScope{Role: "admin"}}
	h.clients[marker] = struct{}{}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); h.Run(ctx) }()
	t.Cleanup(func() { cancel(); <-done })
	send := func(id uint, runID *uint, want ...*client) {
		t.Helper()
		h.broadcast <- LogEvent{TaskID: task.ID, TaskRunID: runID, LogID: id}
		h.broadcast <- LogEvent{TaskID: 0}
		select {
		case <-marker.send:
		case <-time.After(5 * time.Second):
			t.Fatal("broadcast timed out")
		}
		select {
		case e := <-admin.send:
			if e.LogID != id {
				t.Fatalf("admin order: %+v", e)
			}
		default:
			t.Fatal("missing admin event")
		}
		<-admin.send // marker event
		allowed := map[*client]bool{}
		for _, c := range want {
			allowed[c] = true
		}
		allowed[filtered] = allowed[good]
		if renewed != nil {
			allowed[renewedFiltered] = allowed[renewed]
		}
		for _, c := range []*client{good, filtered, narrow, denied, viewer, unknown, renewed, renewedFiltered} {
			if c == nil {
				continue
			}
			select {
			case e := <-c.send:
				if !allowed[c] || e.LogID != id {
					t.Fatalf("unexpected delivery role=%s user=%d event=%+v", c.access.Role, c.access.UserID, e)
				}
			default:
				if allowed[c] {
					t.Fatalf("missing role=%s user=%d event=%d", c.access.Role, c.access.UserID, id)
				}
			}
		}
	}
	send(1, &run.ID, good, viewer)
	send(2, &ordinary.ID, good, denied, viewer)
	send(3, nil, good, denied, viewer)
	send(4, &foreign.ID, viewer)
	for _, id := range []*uint{&run.ID, &ordinary.ID, nil, &foreign.ID} {
		if err := db.Create(&model.TaskLog{TaskID: task.ID, TaskRunID: id, Level: "info", Message: "log"}).Error; err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		access AccessScope
		want   int
	}{{good.access, 3}, {denied.access, 2}, {narrow.access, 0}} {
		events, err := h.loadBackfillEvents(0, nil, tc.access)
		if err != nil || len(events) != tc.want {
			t.Fatalf("backfill user=%d: count=%d want=%d err=%v", tc.access.UserID, len(events), tc.want, err)
		}
	}
	if err := db.Delete(&evidence).Error; err != nil {
		t.Fatal(err)
	}
	send(41, &run.ID, viewer)
	if err := db.Create(&evidence).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Where("user_id = ? AND node_id = ?", 11, 3).Delete(&model.NodeOwner{}).Error; err != nil {
		t.Fatal(err)
	}
	send(5, &run.ID, viewer)
	if err := db.Create(&model.NodeOwner{UserID: 11, NodeID: 3}).Error; err != nil {
		t.Fatal(err)
	}
	send(6, &run.ID, good, viewer)
	if err := db.Model(&evidence).Update("task_id", other.ID).Error; err != nil {
		t.Fatal(err)
	}
	send(7, &run.ID, viewer)
	if err := db.Model(&evidence).Update("task_id", task.ID).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Where("user_id = ? AND node_id = ?", 11, 2).Delete(&model.NodeOwner{}).Error; err != nil {
		t.Fatal(err)
	}
	send(8, &run.ID, viewer)
	if err := db.Create(&model.NodeOwner{UserID: 11, NodeID: 2}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Where("user_id = ? AND node_id = ?", 11, 1).Delete(&model.NodeOwner{}).Error; err != nil {
		t.Fatal(err)
	}
	send(9, nil, denied, viewer)
	if err := db.Create(&model.NodeOwner{UserID: 11, NodeID: 1}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&task).Update("node_id", 2).Error; err != nil {
		t.Fatal(err)
	}
	send(10, &run.ID, narrow, viewer)
	if err := db.Model(&task).Update("node_id", 1).Error; err != nil {
		t.Fatal(err)
	}
	send(11, &run.ID, good, viewer)
	if err := db.Migrator().RenameTable("node_owners", "node_owners_unavailable"); err != nil {
		t.Fatal(err)
	}
	send(12, &run.ID, viewer)
	if events, err := h.loadBackfillEvents(0, nil, good.access); err == nil || len(events) != 0 {
		t.Fatalf("backfill must fail closed: %v %+v", err, events)
	}
	if err := db.Migrator().RenameTable("node_owners_unavailable", "node_owners"); err != nil {
		t.Fatal(err)
	}
	send(13, &run.ID, good, viewer)

	// Grant a node after connection. Only reauthenticated connections may
	// receive events requiring the new node, even for the same user ID.
	if err := db.Where("user_id = ? AND node_id = ?", 11, 3).Delete(&model.NodeOwner{}).Error; err != nil {
		t.Fatal(err)
	}
	if !h.canAccessTask(good.access, task.ID) {
		t.Fatal("original connection lacks primary node")
	}
	if err := db.Create(&model.NodeOwner{UserID: 11, NodeID: 3}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Exec("INSERT INTO task_backup_source_nodes (task_id, node_id) VALUES (?, ?)", task.ID, 3).Error; err != nil {
		t.Fatal(err)
	}
	h.mu.Lock()
	renewed = mk("operator", 11, 1, 3)
	renewedFiltered = mk("operator", 11, 1, 3)
	renewedFiltered.filterTaskID = &task.ID
	h.mu.Unlock()
	send(14, nil, renewed, viewer)
	if h.canAccessTask(denied.access, task.ID) || h.canAccessTask(good.access, task.ID) || !h.canAccessTask(renewed.access, task.ID) {
		t.Fatal("filtered subscription did not check newly added source")
	}
	checkReplay := func(oldCount, newCount int) {
		t.Helper()
		for _, filter := range []*uint{nil, &task.ID} {
			for _, tc := range []struct {
				c    *client
				want int
			}{{good, oldCount}, {renewed, newCount}} {
				events, err := h.loadBackfillEvents(0, filter, tc.c.access)
				if err != nil || len(events) != tc.want {
					t.Fatalf("replay %v: got %d want %d err %v", tc.c.access, len(events), tc.want, err)
				}
			}
		}
	}
	checkReplay(0, 3)
	if err := db.Where("user_id = ? AND node_id = ?", 11, 3).Delete(&model.NodeOwner{}).Error; err != nil {
		t.Fatal(err)
	}
	send(15, nil, viewer)
	checkReplay(0, 0)
	if h.canAccessTask(renewed.access, task.ID) {
		t.Fatal("filtered subscription retained revoked source access")
	}
	if err := db.Create(&model.NodeOwner{UserID: 11, NodeID: 3}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Exec("DELETE FROM task_backup_source_nodes WHERE task_id = ?", task.ID).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Exec("INSERT INTO task_run_source_nodes (run_id, node_id, pause_writers) VALUES (?, ?, ?)", ordinary.ID, 3, false).Error; err != nil {
		t.Fatal(err)
	}
	send(16, &ordinary.ID, renewed, viewer)
	send(17, nil, good, renewed, denied, viewer)
	checkReplay(2, 3)
	// The log itself remains visible after removing the secondary source. Its
	// attached status must not reveal a different run requiring that source.
	if err := db.Model(&task).Update("status", "failed").Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&ordinary).Update("status", "success").Error; err != nil {
		t.Fatal(err)
	}
	hidden := model.TaskRun{TaskID: task.ID, TriggerType: "manual", Status: "failed"}
	if err := db.Create(&hidden).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.TaskRunSourceNode{RunID: hidden.ID, NodeID: 3}).Error; err != nil {
		t.Fatal(err)
	}
	checkStatus := func() {
		t.Helper()
		for _, tc := range []struct {
			access AccessScope
			want   string
		}{{good.access, "pending"}, {renewed.access, "failed"}, {denied.access, "pending"}, {admin.access, "failed"}} {
			events, err := h.loadBackfillEvents(0, &task.ID, tc.access)
			if err != nil || len(events) == 0 {
				t.Fatalf("replay status: %v", err)
			}
			for _, event := range events {
				if event.Status != tc.want {
					t.Fatalf("user=%d status=%q want=%q", tc.access.UserID, event.Status, tc.want)
				}
			}
		}
	}
	if err := db.Create(&model.TaskCacheSourceNode{TaskID: task.ID, RunID: hidden.ID, NodeID: 3, Field: "status"}).Error; err != nil {
		t.Fatal(err)
	}
	checkStatus()
	if err := db.Delete(&hidden).Error; err != nil {
		t.Fatal(err)
	}
	checkStatus()
	if events, err := h.loadBackfillEvents(0, &task.ID, denied.access); err != nil || len(events) != 1 || events[0].TaskRunID != nil {
		t.Fatalf("historical source leaked in replay: events=%+v err=%v", events, err)
	}
	if err := db.Exec("DELETE FROM task_run_source_nodes WHERE run_id = ?", ordinary.ID).Error; err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		access AccessScope
		want   string
	}{{good.access, "success"}, {renewed.access, "failed"}, {denied.access, "success"}} {
		events, err := h.loadBackfillEvents(0, &task.ID, tc.access)
		if err != nil || len(events) == 0 || events[0].Status != tc.want {
			t.Fatalf("older visible execution status: %+v %v", events, err)
		}
	}

	// Inaccessible rows must not consume the 500-event replay window.
	cursor := model.TaskLog{TaskID: other.ID, Level: "info", Message: "cursor"}
	if err := db.Create(&cursor).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Exec("INSERT INTO task_backup_source_nodes (task_id, node_id) VALUES (?, ?)", task.ID, 3).Error; err != nil {
		t.Fatal(err)
	}
	logs := make([]model.TaskLog, 501)
	for i := range logs {
		logs[i] = model.TaskLog{TaskID: task.ID, Level: "info", Message: "hidden"}
	}
	if err := db.CreateInBatches(logs, 100).Error; err != nil {
		t.Fatal(err)
	}
	visibleLog := model.TaskLog{TaskID: other.ID, Level: "info", Message: "visible"}
	if err := db.Create(&visibleLog).Error; err != nil {
		t.Fatal(err)
	}
	events, err := h.loadBackfillEvents(cursor.ID, nil, good.access)
	if err != nil || len(events) != 1 || events[0].LogID != visibleLog.ID {
		t.Fatalf("replay limit applied before ownership: events=%+v err=%v", events, err)
	}
	if err := db.Exec("DELETE FROM task_backup_source_nodes WHERE task_id = ?", task.ID).Error; err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{"task_backup_source_nodes", "task_run_source_nodes"} {
		if err := db.Migrator().RenameTable(table, table+"_unavailable"); err != nil {
			t.Fatal(err)
		}
		send(18, &ordinary.ID, viewer)
		if events, err := h.loadBackfillEvents(0, nil, good.access); err == nil || len(events) != 0 {
			t.Fatalf("%s failure must hide replay: events=%+v err=%v", table, events, err)
		}
		if err := db.Migrator().RenameTable(table+"_unavailable", table); err != nil {
			t.Fatal(err)
		}
	}
	cancel()
	<-done
	if err := db.Callback().Query().After("gorm:query").Register("fail_after_rows", func(tx *gorm.DB) {
		if tx.Statement.Table == "tasks" {
			_ = tx.AddError(errors.New("simulated scan failure"))
		}
	}); err != nil {
		t.Fatal(err)
	}
	if got := h.visibleEventOwners(context.Background(), LogEvent{TaskID: task.ID, TaskRunID: &run.ID}, map[uint]struct{}{11: {}}); len(got) != 0 {
		t.Fatalf("failed scan returned partial owners: %v", got)
	}
	if events, err := h.loadBackfillEvents(0, nil, AccessScope{Role: "admin"}); err == nil || len(events) != 0 {
		t.Fatalf("failed status scan returned partial backfill: events=%v err=%v", events, err)
	}
	if err := db.Callback().Query().Remove("fail_after_rows"); err != nil {
		t.Fatal(err)
	}
	canceled, cancelQuery := context.WithCancel(context.Background())
	cancelQuery()
	if got := h.visibleEventOwners(canceled, LogEvent{TaskID: task.ID, TaskRunID: &run.ID}, map[uint]struct{}{11: {}}); len(got) != 0 {
		t.Fatalf("canceled query returned owners: %v", got)
	}
}
