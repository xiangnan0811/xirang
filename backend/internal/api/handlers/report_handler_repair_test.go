package handlers

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	"xirang/backend/internal/middleware"
	"xirang/backend/internal/model"

	"github.com/gin-gonic/gin"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func TestReportOwnershipLookupFailures(t *testing.T) {
	t.Setenv("APP_ENV", "development")
	db, err := gorm.Open(sqlite.Open("file:"+handlerTestDBName(t)+"?mode=memory&cache=shared"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&model.User{}, &model.NodeOwner{}, &model.ReportConfig{}, &model.Report{}); err != nil {
		t.Fatal(err)
	}
	cfg := model.ReportConfig{Name: "owned", ScopeType: "node_ids", ScopeValue: "[42]", Cron: "0 0 * * *"}
	if err := db.Create(&cfg).Error; err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	report := model.Report{ConfigID: cfg.ID, PeriodStart: now, PeriodEnd: now, GeneratedAt: now}
	if err := db.Create(&report).Error; err != nil {
		t.Fatal(err)
	}
	gin.SetMode(gin.TestMode)
	router := func(role string) *gin.Engine {
		r := gin.New()
		r.Use(func(c *gin.Context) { c.Set("role", role); c.Set("userID", uint(7)); c.Next() })
		h := NewReportHandler(db)
		r.GET("/report-configs", middleware.RBAC("reports:read"), h.ListConfigs)
		r.GET("/report-configs/:id/reports", middleware.RBAC("reports:read"), h.ListReports)
		r.GET("/reports/:id", middleware.RBAC("reports:read"), h.GetReport)
		return r
	}
	operator := router("operator")
	paths := []string{"/report-configs", fmt.Sprintf("/report-configs/%d/reports", cfg.ID), fmt.Sprintf("/reports/%d", report.ID)}
	for i, path := range paths {
		w := doSLOJSON(operator, "GET", path, "")
		want := http.StatusForbidden
		if i == 0 {
			want = http.StatusOK
		}
		if w.Code != want {
			t.Fatalf("unowned %s: %d %s", path, w.Code, w.Body.String())
		}
	}
	owner := model.NodeOwner{NodeID: 42, UserID: 7}
	if err := db.Create(&owner).Error; err != nil {
		t.Fatal(err)
	}
	for _, path := range paths {
		w := doSLOJSON(operator, "GET", path, "")
		if w.Code != http.StatusOK {
			t.Fatalf("owned %s: %d %s", path, w.Code, w.Body.String())
		}
	}
	for _, path := range []string{"/report-configs/999999/reports", "/reports/999999"} {
		w := doSLOJSON(operator, "GET", path, "")
		if w.Code != http.StatusNotFound {
			t.Fatalf("missing %s: %d %s", path, w.Code, w.Body.String())
		}
	}
	if err := db.Migrator().DropTable(&model.NodeOwner{}); err != nil {
		t.Fatal(err)
	}
	for _, path := range paths {
		w := doSLOJSON(operator, "GET", path, "")
		if w.Code != http.StatusInternalServerError {
			t.Fatalf("ownership failure %s: %d %s", path, w.Code, w.Body.String())
		}
		var response struct {
			Data json.RawMessage `json:"data"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil {
			t.Fatal(err)
		}
		if string(response.Data) != "null" {
			t.Fatalf("ownership failure exposed data: %s", response.Data)
		}
	}
	for _, path := range []string{"/report-configs/999999/reports", "/reports/999999"} {
		w := doSLOJSON(operator, "GET", path, "")
		if w.Code != http.StatusNotFound {
			t.Fatalf("missing with ownership unavailable %s: %d %s", path, w.Code, w.Body.String())
		}
	}
	for _, role := range []string{"admin", "viewer"} {
		for _, path := range paths {
			w := doSLOJSON(router(role), "GET", path, "")
			if w.Code != http.StatusOK {
				t.Fatalf("%s bypass %s: %d %s", role, path, w.Code, w.Body.String())
			}
		}
	}
	if err := db.Migrator().DropTable(&model.ReportConfig{}); err != nil {
		t.Fatal(err)
	}
	for _, path := range paths {
		w := doSLOJSON(router("admin"), "GET", path, "")
		if w.Code != http.StatusInternalServerError {
			t.Fatalf("config read failure %s: %d %s", path, w.Code, w.Body.String())
		}
	}
}
