package handlers

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"testing"

	"xirang/backend/internal/escalation"
	"xirang/backend/internal/model"

	"gorm.io/gorm"
)

func TestSLOEscalationPolicySelection(t *testing.T) {
	for _, engine := range []string{"sqlite", "postgres"} {
		t.Run(engine, func(t *testing.T) {
			t.Setenv("APP_ENV", "development")
			db := openPristineMigratedRetryTransactionDB(t, engine)
			user := model.User{Username: "slo-policy-test", PasswordHash: "test", Role: "admin"}
			if err := db.Create(&user).Error; err != nil {
				t.Fatal(err)
			}
			policies := []model.EscalationPolicy{
				{Name: "slo-policy-a", MinSeverity: "warning", Levels: "[]"},
				{Name: "slo-policy-b", MinSeverity: "warning", Levels: "[]"},
			}
			if err := db.Create(&policies).Error; err != nil {
				t.Fatal(err)
			}
			r := newSLORouter(db, "admin", user.ID)
			body := func(selection string) string {
				return `{"name":"slo","metric_type":"success_rate","threshold":0.99,"enabled":true` + selection + `}`
			}
			w := doSLOJSON(r, "POST", "/api/v1/slos", body(fmt.Sprintf(`,"escalation_policy_id":%d`, policies[0].ID)))
			if w.Code != http.StatusCreated {
				t.Fatalf("create: %d %s", w.Code, w.Body.String())
			}
			var created struct {
				Data model.SLODefinition `json:"data"`
			}
			if err := json.Unmarshal(w.Body.Bytes(), &created); err != nil {
				t.Fatal(err)
			}
			if created.Data.EscalationPolicyID == nil || *created.Data.EscalationPolicyID != policies[0].ID {
				t.Fatalf("create response policy: %v", created.Data.EscalationPolicyID)
			}
			path := "/api/v1/slos/" + sloIDStr(created.Data.ID)
			assertPolicy := func(want *uint) {
				t.Helper()
				var got model.SLODefinition
				if err := db.First(&got, created.Data.ID).Error; err != nil {
					t.Fatal(err)
				}
				if (got.EscalationPolicyID == nil) != (want == nil) || (want != nil && *got.EscalationPolicyID != *want) {
					t.Fatalf("policy got %v, want %v", got.EscalationPolicyID, want)
				}
			}
			assertPolicy(&policies[0].ID)
			for _, tc := range []struct {
				name, selection string
				status          int
				want            *uint
			}{
				{"omit", "", http.StatusOK, &policies[0].ID},
				{"replace", fmt.Sprintf(`,"escalation_policy_id":%d`, policies[1].ID), http.StatusOK, &policies[1].ID},
				{"missing", `,"escalation_policy_id":999999`, http.StatusBadRequest, &policies[1].ID},
				{"zero", `,"escalation_policy_id":0`, http.StatusBadRequest, &policies[1].ID},
				{"negative", `,"escalation_policy_id":-1`, http.StatusBadRequest, &policies[1].ID},
				{"wrong type", `,"escalation_policy_id":"1"`, http.StatusBadRequest, &policies[1].ID},
				{"clear", `,"escalation_policy_id":null`, http.StatusOK, nil},
			} {
				t.Run(tc.name, func(t *testing.T) {
					w := doSLOJSON(r, "PATCH", path, body(tc.selection))
					if w.Code != tc.status {
						t.Fatalf("got %d want %d: %s", w.Code, tc.status, w.Body.String())
					}
					if tc.status == http.StatusOK {
						var response struct {
							Data model.SLODefinition `json:"data"`
						}
						if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil {
							t.Fatal(err)
						}
						got := response.Data.EscalationPolicyID
						if (got == nil) != (tc.want == nil) || (tc.want != nil && *got != *tc.want) {
							t.Fatalf("response policy: %v, want %v", got, tc.want)
						}
					}
					assertPolicy(tc.want)
				})
			}
			for _, selection := range []string{`,"escalation_policy_id":999999`, `,"escalation_policy_id":0`, `,"escalation_policy_id":"1"`} {
				w := doSLOJSON(r, "POST", "/api/v1/slos", body(selection))
				if w.Code != http.StatusBadRequest {
					t.Fatalf("invalid create %s: %d %s", selection, w.Code, w.Body.String())
				}
			}
			for _, selection := range []string{"", `,"escalation_policy_id":null`} {
				w := doSLOJSON(r, "POST", "/api/v1/slos", body(selection))
				if w.Code != http.StatusCreated {
					t.Fatalf("unselected create %s: %d %s", selection, w.Code, w.Body.String())
				}
				var result struct {
					Data model.SLODefinition `json:"data"`
				}
				if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
					t.Fatal(err)
				}
				if result.Data.EscalationPolicyID != nil {
					t.Fatalf("unexpected policy: %v", result.Data.EscalationPolicyID)
				}
			}
			bind := fmt.Sprintf(`,"escalation_policy_id":%d`, policies[1].ID)
			if w := doSLOJSON(r, "PATCH", path, body(bind)); w.Code != http.StatusOK {
				t.Fatalf("bind before delete: %d %s", w.Code, w.Body.String())
			}
			assertPolicy(&policies[1].ID)
			if err := escalation.NewService(db).Delete(t.Context(), policies[1].ID); err != nil {
				t.Fatal(err)
			}
			assertPolicy(nil)
			if err := db.Callback().Query().Before("gorm:query").Register("test:fail_policy_read", func(tx *gorm.DB) {
				if tx.Statement.Table == "escalation_policies" {
					_ = tx.AddError(errors.New("simulated policy read failure"))
				}
			}); err != nil {
				t.Fatal(err)
			}
			selection := fmt.Sprintf(`,"escalation_policy_id":%d`, policies[0].ID)
			for _, operation := range []struct{ method, path string }{{"POST", "/api/v1/slos"}, {"PATCH", path}} {
				w := doSLOJSON(r, operation.method, operation.path, body(selection))
				if w.Code != http.StatusInternalServerError {
					t.Fatalf("policy read failure %s: %d %s", operation.method, w.Code, w.Body.String())
				}
			}
			assertPolicy(nil)
		})
	}
}

func TestSLOSummaryComputeErrorAndInsufficient(t *testing.T) {
	db := openSLOHandlerTestDB(t)
	for _, name := range []string{"first", "second"} {
		if err := db.Create(&model.SLODefinition{Name: name, MetricType: "success_rate", Threshold: 0.99, WindowDays: 28, Enabled: true, CreatedBy: 1}).Error; err != nil {
			t.Fatal(err)
		}
	}
	r := newSLORouter(db, "viewer", 2)
	w := doSLOJSON(r, "GET", "/api/v1/slos/compliance-summary", "")
	if w.Code != http.StatusOK {
		t.Fatalf("summary: %d %s", w.Code, w.Body.String())
	}
	var summary struct {
		Data sloSummaryResponse `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &summary); err != nil {
		t.Fatal(err)
	}
	if summary.Data.Total != 0 || summary.Data.Insufficient != 2 {
		t.Fatalf("unexpected insufficient summary: %+v", summary.Data)
	}
	queries := 0
	if err := db.Callback().Query().Before("gorm:query").Register("test:fail_second_nodes_read", func(tx *gorm.DB) {
		if tx.Statement.Table == "nodes" {
			queries++
			if queries == 2 {
				_ = tx.AddError(errors.New("simulated node read failure"))
			}
		}
	}); err != nil {
		t.Fatal(err)
	}
	w = doSLOJSON(r, "GET", "/api/v1/slos/compliance-summary", "")
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("expected failed summary, got %d: %s", w.Code, w.Body.String())
	}
	var failed struct {
		Data json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &failed); err != nil {
		t.Fatal(err)
	}
	if string(failed.Data) != "null" {
		t.Fatalf("partial data returned: %s", failed.Data)
	}
}
