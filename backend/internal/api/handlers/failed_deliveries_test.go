package handlers

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"xirang/backend/internal/alerting"
	"xirang/backend/internal/config"
	"xirang/backend/internal/database"
	"xirang/backend/internal/middleware"
	"xirang/backend/internal/model"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

func TestFailedDeliveriesSQLite(t *testing.T) {
	db := openAlertHandlerTestDB(t)
	exerciseFailedDeliveries(t, db)
}

func exerciseFailedDeliveryCursorZone(t *testing.T) {
	t.Helper()
	fixture := openMigratedRetryTransactionDB(t, "postgres")
	var schema string
	if err := fixture.Raw("SELECT current_schema()").Scan(&schema).Error; err != nil || schema == "" {
		t.Fatalf("isolated schema: %v", err)
	}
	dsn, err := url.Parse(strings.TrimSpace(os.Getenv("TEST_POSTGRES_DSN")))
	if err != nil {
		t.Fatal(err)
	}
	params := dsn.Query()
	params.Set("search_path", schema)
	params.Del("TimeZone")
	params.Set("timezone", "Asia/Shanghai")
	dsn.RawQuery = params.Encode()
	db, err := database.OpenQuiet(config.Config{DBType: "postgres", PostgresDSN: dsn.String()})
	if err != nil {
		t.Fatal(err)
	}
	pool, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pool.Close() })
	now := time.Now().UTC().Add(-time.Minute).Truncate(time.Microsecond)
	for i := 1; i <= 21; i++ {
		if err := db.Create(&model.AlertDelivery{ID: uint(i), AlertID: 1, IntegrationID: 1, Status: "failed", CreatedAt: now, DeliveryKey: fmt.Sprintf("direct-%d", i)}).Error; err != nil {
			t.Fatal(err)
		}
	}
	r := gin.New()
	r.Use(func(c *gin.Context) { c.Set(middleware.CtxRole, "admin") })
	r.GET("/failures", NewAlertHandler(db).FailedDeliveries)
	read := func(cursor string) failedDeliveryPage {
		t.Helper()
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/failures?hours=1&cursor="+url.QueryEscape(cursor), nil))
		var result struct {
			Data failedDeliveryPage `json:"data"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil || rec.Code != 200 {
			t.Fatalf("short window: %s (%v)", rec.Body.String(), err)
		}
		return result.Data
	}
	first := read("")
	if first.NextCursor == nil || len(first.Items) != 20 || !first.Items[19].CreatedAt.Equal(now) {
		t.Fatalf("wrong clock: %+v", first)
	}
	last := read(*first.NextCursor)
	if len(last.Items) != 1 || last.Items[0].ID != 1 || last.NextCursor != nil {
		t.Fatalf("wrong page: %+v", last)
	}
}

func exerciseFailedDeliveries(t *testing.T, db *gorm.DB) {
	t.Helper()
	seedAlertDeliveryStatsFixture(t, db)
	get := func(role string, user uint, query string, want int) failedDeliveryPage {
		t.Helper()
		r := gin.New()
		r.Use(func(c *gin.Context) { c.Set(middleware.CtxRole, role); c.Set(middleware.CtxUserID, user) })
		r.GET("/alerts/failed-deliveries", NewAlertHandler(db).FailedDeliveries)
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/alerts/failed-deliveries?"+query, nil))
		var envelope struct {
			Code int                `json:"code"`
			Data failedDeliveryPage `json:"data"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &envelope); err != nil || rec.Code != want || envelope.Code != want {
			t.Fatalf("%s %s: %d %s (%v)", role, query, rec.Code, rec.Body.String(), err)
		}
		for _, forbidden := range []string{"PRIVATE", "last_error", "attempt_id", "delivery_key", "endpoint", "example.test", "lease_expires_at"} {
			if strings.Contains(rec.Body.String(), forbidden) {
				t.Fatalf("unexpected %q: %s", forbidden, rec.Body.String())
			}
		}
		if want == 200 && envelope.Data.Items == nil {
			t.Fatalf("missing items: %s", rec.Body.String())
		}
		return envelope.Data
	}
	if page := get("admin", 1, "", 200); len(page.Items) != 0 || page.NextCursor != nil || page.WindowHours != 24 {
		t.Fatalf("retired failure must be hidden: %+v", page)
	}
	now := time.Now().UTC().Add(-time.Minute).Truncate(time.Microsecond)
	private := model.Alert{ID: 2008, NodeID: alertStatsOwnedNodeID, Severity: "warning", ErrorCode: alerting.GuidedRecoveryNotificationPrefix + "PRIVATE", Status: "open", TriggeredAt: now}
	if err := db.Create(&private).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&model.Alert{}).Where("id = ?", alertStatsOwnedAlertID).Update("status", "resolved").Error; err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 27; i++ {
		row := model.AlertDelivery{ID: uint(4000 + i), AlertID: alertStatsOwnedAlertID, IntegrationID: alertStatsIntegrationAID, Status: "failed", AttemptCount: 2, LastError: "PRIVATE", AttemptID: "PRIVATE", DeliveryKey: fmt.Sprintf("PRIVATE-%d", i), CreatedAt: now}
		switch i {
		case 1:
			row.AlertID = private.ID
		case 2:
			row.AlertID = alertStatsMissingParentID
			row.IntegrationID = 9099
		case 3:
			row.AlertID = alertStatsUnownedAlertID
		case 4:
			row.CreatedAt = now.Add(-25 * time.Hour)
		case 5:
			row.Status = "retrying"
		case 6:
			row.AlertID = alertStatsNullReasonID
			row.Decision = "unknown"
		case 7:
			row.IntegrationID = alertStatsIntegrationBID
		}
		if err := db.Create(&row).Error; err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		role string
		user uint
		want int
	}{
		{"admin", 1, 24}, {"viewer", 999, 24}, {"operator", alertStatsOperatorID, 22}, {"operator", alertStatsNoOwnerUserID, 0},
	} {
		stats := requestAlertDeliveryStats(t, db, tc.role, tc.user, 24)
		page := get(tc.role, tc.user, "hours=24", 200)
		if stats.TotalFailed != int64(tc.want) || len(page.Items) != min(tc.want, 20) {
			t.Fatalf("%s stats=%d first page=%d", tc.role, stats.TotalFailed, len(page.Items))
		}
		if tc.want == 0 {
			continue
		}
		if page.NextCursor == nil || page.Items[0].IntegrationName != "stats-a" || page.Items[0].AttemptCount != 2 {
			t.Fatalf("bad first page: %+v", page)
		}
		more := get(tc.role, tc.user, "hours=24&cursor="+url.QueryEscape(*page.NextCursor), 200)
		rows := append(page.Items, more.Items...)
		if more.NextCursor != nil || len(rows) != tc.want {
			t.Fatalf("bad next page: %+v", more)
		}
		for i, row := range rows {
			wantID := 4027 - i
			if wantID <= 4005 {
				wantID -= 2
			}
			if int(row.ID) != wantID || (row.AlertID == nil) != (row.ID == 4002) {
				t.Fatalf("%s item %d: %+v", tc.role, i, row)
			}
		}
		get(tc.role, tc.user, "hours=72&cursor="+url.QueryEscape(*page.NextCursor), 400)
		get(tc.role, tc.user, "integration_id=2001&cursor="+url.QueryEscape(*page.NextCursor), 400)
	}
	if rows := get("viewer", 999, "integration_id=2002", 200).Items; len(rows) != 1 || rows[0].ID != 4007 {
		t.Fatalf("channel result: %+v", rows)
	}
	if rows := get("operator", alertStatsOperatorID, "integration_id=9099", 200).Items; len(rows) != 0 {
		t.Fatalf("orphan exposed: %+v", rows)
	}
	if page := get("admin", 1, "hours=72", 200); page.WindowHours != 72 || page.NextCursor == nil || len(get("admin", 1, "hours=72&cursor="+url.QueryEscape(*page.NextCursor), 200).Items) != 5 {
		t.Fatal("long window missing older delivery")
	}
	for _, q := range []string{"integration_id=0", "integration_id=-2", "integration_id=invalid", "cursor=bad", "cursor=24,0,1,1,1"} {
		get("admin", 1, q, 400)
	}
	if err := db.Migrator().DropTable(&model.AlertDelivery{}); err != nil {
		t.Fatal(err)
	}
	get("admin", 1, "", 500)
}
