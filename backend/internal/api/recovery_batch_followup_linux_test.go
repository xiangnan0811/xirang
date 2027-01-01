//go:build linux

package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	backupruntime "xirang/backend/internal/backupasset/runtime"
	"xirang/backend/internal/backupsource"
	"xirang/backend/internal/model"
	"xirang/backend/internal/task"
)

func verifySplitFollowup(t *testing.T, c *coreAcceptance, item coreSelection, jobID string, delivery backupruntime.GuidedRecoveryDeliveryView) {
	t.Helper()
	if c.split == nil || delivery.DatabaseTargetNodeID != c.split.y.ID || item.node.ID != c.split.x.ID || c.split.y.ID == item.node.ID {
		t.Fatal("split acceptance requires two identified targets")
	}
	if len(delivery.DatabaseContainerIDs) != 2 {
		t.Fatal("expected two imported PG service receipts")
	}
	verifyRecoveryFollowup(t, c, item, jobID, delivery)
}

// Invoked only by the isolated Core acceptance test after real publication.
// Trigger a second capture via the normal manager, never fabricate receipts.
func verifyRecoveryFollowup(t *testing.T, c *coreAcceptance, item coreSelection, jobID string, delivery backupruntime.GuidedRecoveryDeliveryView) {
	t.Helper()
	if delivery.FidelityLimited || !delivery.FilesPublished || delivery.JobID != jobID {
		t.Fatal("whole-point publication did not establish fidelity")
	}
	var original model.Task
	coreCheck(t, c.db.First(&original, item.task.ID).Error)
	route := "recovery-jobs/" + jobID + "/followup"
	read := func() task.RecoveryFollowupView {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/"+route, nil)
		req.Header.Set("Authorization", "Bearer "+c.token)
		w := httptest.NewRecorder()
		c.router.ServeHTTP(w, req)
		if w.Code != 200 {
			t.Fatalf("followup GET HTTP %d", w.Code)
		}
		var response struct {
			Data task.RecoveryFollowupView `json:"data"`
		}
		coreCheck(t, json.Unmarshal(w.Body.Bytes(), &response))
		return response.Data
	}
	if read().Action != "unconfirmed" {
		t.Fatal("unexpected prior migration")
	}
	body := map[string]any{"schema_version": 1, "action": "migrate", "expected_task_revision": task.TaskRevision(original)}
	var clients []string
	webDocker, pgDocker := c.docker, c.docker
	if c.split != nil {
		webDocker, pgDocker = c.split.engine(c, "x"), c.split.engine(c, "y")
	}
	if item.launch {
		var dbIDs []string
		if c.split != nil {
			dbIDs = delivery.DatabaseContainerIDs
		}
		for _, svc := range delivery.Services {
			switch {
			case strings.HasSuffix(svc.Name, "db"):
				if c.split != nil {
					t.Fatal("database appeared in application-side receipt")
				}
				dbIDs = append(dbIDs, svc.ContainerID)
			case strings.HasSuffix(svc.Name, "web"):
				clients = append(clients, svc.ContainerID)
			}
		}
		if len(dbIDs) != 2 || dbIDs[0] == dbIDs[1] {
			t.Fatal("incomplete target database receipt")
		}
		for _, id := range dbIDs {
			if len(id) != 64 {
				t.Fatal("missing database identity")
			}
			name := strings.TrimPrefix(pgDocker("", "inspect", "--type=container", "--format={{.Name}}", id), "/")
			if name == "" || !strings.Contains(name, jobID) {
				t.Fatal("unbound target database container")
			}
			credential := model.AppCredential{Name: "target-" + coreID(), Type: "docker-postgres", Config: fmt.Sprintf(`{"container_name":%q,"user":"writer"}`, name)}
			coreCheck(t, c.db.Create(&credential).Error)
		}
		if len(clients) != 2 {
			t.Fatal("both original clients must be exercised")
		}
	}
	if c.split != nil {
		verifySplitExportDenied(t, c, original, route, body, delivery.DatabaseContainerIDs)
		if read().Action != "unconfirmed" {
			t.Fatal("unreadable audit table yielded a migration receipt")
		}
	}
	var receipt task.RecoveryFollowupView
	c.post(route, "", "", body, &receipt)
	if receipt.TaskID == 0 || receipt.Replay || receipt.Action != "migrate" || receipt.SchedulePending {
		t.Fatalf("missing confirmed migration, pending=%t", receipt.SchedulePending)
	}
	replay := read()
	if !replay.Replay || replay.TaskID != receipt.TaskID || replay.Action != receipt.Action || replay.SchedulePending {
		t.Fatal("owner receipt differs from POST")
	}
	c.post(route, "", "", body, &replay)
	if !replay.Replay || replay.TaskID != receipt.TaskID || replay.SchedulePending {
		t.Fatal("original revision replay created another successor")
	}
	var old, next model.Task
	coreCheck(t, c.db.First(&old, original.ID).Error)
	coreCheck(t, c.db.First(&next, receipt.TaskID).Error)
	if old.Enabled || old.CronSpec != "" || !next.Enabled || next.CronSpec != original.CronSpec || next.ExecutorType != original.ExecutorType || next.NodeID != item.node.ID || next.RsyncTarget == original.RsyncTarget {
		t.Fatal("incomplete schedule or repository transfer")
	}
	if item.launch {
		seen := map[string]bool{}
		for _, id := range clients {
			got := webDocker("", "exec", id, "/client", "POST", "successor")
			seen[got] = true
		}
		if !seen["200 writer/app 3 history-a,updated,successor"] || !seen["200 writer/postgres 3 history-b,updated,successor"] {
			t.Fatal("post-migration client write did not reach both expected databases")
		}
	} else {
		before, err := task.ParseRsyncPublicationConfigV1(original.ExecutorConfig)
		coreCheck(t, err)
		after, err := task.ParseRsyncPublicationConfigV1(next.ExecutorConfig)
		coreCheck(t, err)
		if before.PublicationMode != after.PublicationMode || next.RsyncSource != delivery.AbsoluteDestination {
			t.Fatal("versioned source or protection changed")
		}
		for _, name := range []string{"uploads", "empty/nested"} {
			entries, err := os.ReadDir(filepath.Join(delivery.AbsoluteDestination, name))
			if err != nil || len(entries) != 0 {
				t.Fatalf("empty branch %s not preserved: %v", name, err)
			}
		}
		child, err := os.ReadFile(filepath.Join(delivery.AbsoluteDestination, "populated/file.txt"))
		if err != nil || string(child) != "child" {
			t.Fatal("nested file missing", err)
		}
		filename := filepath.Join(delivery.AbsoluteDestination, "note.txt")
		contents, err := os.ReadFile(filename)
		coreCheck(t, err)
		if string(contents) != "history" {
			t.Fatal("ordinary original missing")
		}
		coreCheck(t, os.WriteFile(filename, []byte("successor"), 0600))
	}
	item.task = next
	item.point, item.gen = c.capturePoint(next)
	if item.point.ProducingTaskID == nil || *item.point.ProducingTaskID != next.ID || item.point.State != "committed" {
		t.Fatal("successor did not publish a committed point")
	}
	t.Logf("HTTP followup, read-only receipt, schedule switch and successor publication verified; application=%t", item.launch)
	if c.split != nil {
		cfg, err := backupsource.Decode(next.BackupSourcesJSON)
		coreCheck(t, err)
		seen := map[string]bool{}
		for _, src := range cfg.Sources {
			if src.Kind != backupsource.KindPostgres {
				if src.NodeID != c.split.x.ID {
					t.Fatal("application source on wrong node")
				}
				continue
			}
			if src.NodeID != c.split.y.ID || src.Path != "" || !filepath.IsLocal(src.Output) {
				t.Fatal("not reading live database on Y")
			}
			data, err := os.ReadFile(filepath.Join(next.RsyncTarget, "points", item.point.ID, "tree", src.Output))
			coreCheck(t, err)
			rows := pgDocker(string(data), "exec", "-i", delivery.DatabaseContainerIDs[0], "pg_restore", "--data-only", "--table=notes", "--table=audit_guard", "--file=-")
			if src.Database == "app" && !strings.Contains(rows, "\nprivate-fixture-audit\n") {
				t.Fatal("successor omitted newly readable audit table")
			}
			history := map[string]string{"app": "history-a", "postgres": "history-b"}[src.Database]
			if history == "" || !strings.Contains(rows, "\t"+history+"\n") || !strings.Contains(rows, "\tupdated\n") || !strings.Contains(rows, "\tsuccessor\n") {
				t.Fatal("fresh data missing from successor PG archive")
			}
			seen[src.Database] = true
		}
		if len(seen) != 2 {
			t.Fatal("incomplete successor archive")
		}
		t.Log("split successor contains both fresh logical database archives and restricted audit data")
	}
	c.recoverSuccessor(item)
}

// Exercise the HTTP denial on the private test deployment only. Do not grant
// the application login any extra role, only read access to this fixture table.
func verifySplitExportDenied(t *testing.T, c *coreAcceptance, original model.Task, route string, body map[string]any, ids []string) {
	t.Helper()
	query := func(id, db, sql string) string {
		return c.splitDocker("y", sql, "exec", "-i", id, "psql", "-XqAtw", "-v", "ON_ERROR_STOP=1", "-U", "xirang_restore_admin", "-d", db)
	}
	var app string
	for _, id := range ids {
		if query(id, "template1", `SELECT EXISTS(SELECT FROM pg_database WHERE datname='app');`) == "t" {
			if app != "" {
				t.Fatal("ambiguous app database in fixture")
			}
			app = id
		}
	}
	if app == "" {
		t.Fatal("application database absent")
	}
	if query(app, "app", `SET ROLE appowner; CREATE TABLE audit_guard(body text); REVOKE ALL ON audit_guard FROM PUBLIC, writer, editors; INSERT INTO audit_guard VALUES ('private-fixture-audit'); SELECT has_table_privilege('writer','notes','SELECT') AND NOT has_table_privilege('writer','audit_guard','SELECT');`) != "t" {
		t.Fatal("cannot distinguish application login from export role")
	}
	queued := func() int64 {
		var n int64
		coreCheck(t, c.db.Model(&model.TaskCronOccurrence{}).Where("task_id=? AND state=?", original.ID, "queued").Count(&n).Error)
		return n
	}
	pending := queued()
	raw, err := json.Marshal(body)
	coreCheck(t, err)
	r := httptest.NewRequest(http.MethodPost, "/api/v1/"+route, bytes.NewReader(raw))
	r.Header.Set("Authorization", "Bearer "+c.token)
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	c.router.ServeHTTP(w, r)
	var response struct {
		Data struct{ Reason struct{ Code string } }
	}
	coreCheck(t, json.Unmarshal(w.Body.Bytes(), &response))
	var after model.Task
	coreCheck(t, c.db.First(&after, original.ID).Error)
	if w.Code != 409 || response.Data.Reason.Code != "followup_scope_unverified" || !after.Enabled || after.CronSpec != original.CronSpec || !c.cron.HasTask(original.ID) || task.TaskRevision(after) != task.TaskRevision(original) || queued() != pending {
		t.Fatal("login-only backup credential was not rejected safely", w.Code)
	}
	query(app, "app", `SET ROLE appowner; GRANT SELECT ON audit_guard TO writer;`)
	t.Log("full dump denied despite working application login; original schedule and queue unchanged")
}
