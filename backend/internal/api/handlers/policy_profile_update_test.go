package handlers

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"xirang/backend/internal/model"
	"xirang/backend/internal/profile"
)

func TestPolicyUpdateProfileBinding(t *testing.T) {
	for _, id := range []string{"mysql", "mongodb", "docker-redis"} {
		t.Run(id, func(t *testing.T) {
			db := setupCredentialTestDB(t)
			if err := db.AutoMigrate(&model.Node{}, &model.Task{}, &model.PolicyNode{}); err != nil {
				t.Fatal(err)
			}
			cfg := map[string]any{"host": "old", "container_name": "old"}
			pre, post, err := profile.RenderHooks(id, cfg)
			if err != nil {
				t.Fatal(err)
			}
			old := model.AppCredential{Name: "old", Type: id, Config: `{"host":"old","container_name":"old"}`}
			next := model.AppCredential{Name: "new", Type: id, Config: `{"host":"new","container_name":"new"}`}
			for _, c := range []*model.AppCredential{&old, &next} {
				if err := db.Create(c).Error; err != nil {
					t.Fatal(err)
				}
			}
			p := model.Policy{Name: "old binding", SourcePath: "/srv/app", TargetPath: "/backup", CronSpec: "0 2 * * *", AppProfile: id, AppCredentialID: &old.ID, PreHook: pre, PostHook: post}
			if err := db.Create(&p).Error; err != nil {
				t.Fatal(err)
			}
			r := setupIntegrationAppAwareRouter(db)
			r.PUT("/policies/:id", NewPolicyHandler(db, nil).Update)
			update := func(before, after string, want int) {
				t.Helper()
				body, err := json.Marshal(map[string]any{
					"name": p.Name, "source_path": p.SourcePath, "cron_spec": p.CronSpec,
					"app_profile": id, "app_credential_id": next.ID, "pre_hook": before, "post_hook": after,
				})
				if err != nil {
					t.Fatal(err)
				}
				req := httptest.NewRequest(http.MethodPut, "/policies/1", bytes.NewReader(body))
				req.Header.Set("Content-Type", "application/json")
				w := httptest.NewRecorder()
				r.ServeHTTP(w, req)
				if w.Code != want {
					t.Fatalf("update=%d expected=%d %s", w.Code, want, w.Body.String())
				}
			}
			check := func(before, after string) {
				t.Helper()
				var stored model.Policy
				if err := db.First(&stored, p.ID).Error; err != nil {
					t.Fatal(err)
				}
				if stored.AppCredentialID == nil || *stored.AppCredentialID != next.ID || stored.PreHook != before || stored.PostHook != after {
					t.Fatal("unexpected stored credential or hook")
				}
			}
			update(pre, post, 200)
			check("", "")
			update(pre, post, 409)
			check("", "")
			if id == "mongodb" {
				update(pre, "", 409)
				check("", "")
				const authenticated = "mongodump --username backup --password 'FAKE PASSWORD FOR TEST ONLY'"
				update(authenticated+" --out /tmp/xirang-mongo-backup", "", 409)
				check("", "")
				for _, command := range []string{
					"mongodump --db sales", "mongodump --db orders",
					authenticated + " --db 'sales'", authenticated + " --db 'orders'",
				} {
					custom := command + " --out /tmp/xirang-mongo-backup"
					update(custom, "echo custom", 200)
					check(custom, "echo custom")
				}
			}
			update("echo custom", "echo complete", 200)
			check("echo custom", "echo complete")
		})
	}
}
