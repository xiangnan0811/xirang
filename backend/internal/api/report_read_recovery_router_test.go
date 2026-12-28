package api

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"xirang/backend/internal/model"
)

func TestReportReadOwnershipFailure(t *testing.T) {
	f := newReportSchedulePreviewFixture(t)
	if err := f.db.Model(&model.ReportConfig{}).Where("id = ?", f.configID).Updates(map[string]any{
		"scope_type": "node_ids", "scope_value": "[1]",
	}).Error; err != nil {
		t.Fatal(err)
	}
	list := "/api/v1/report-configs"
	history := fmt.Sprintf("%s/%d/reports", list, f.configID)
	item := fmt.Sprintf("/api/v1/reports/%d", f.reportID)
	read := func(path string, role string) int {
		return reportSchedulePreviewRequest(f.router, path, f.tokens[role], nil).Code
	}
	if read(list, "operator") != http.StatusOK || read(history, "operator") != http.StatusForbidden || read(item, "operator") != http.StatusForbidden {
		t.Fatal("a successful ownership lookup with no owned nodes must deny individual reports")
	}
	if err := f.db.Migrator().DropTable(&model.NodeOwner{}); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{list, history, item} {
		response := reportSchedulePreviewRequest(f.router, path, f.tokens["operator"], nil)
		assertReportSchedulePreviewError(t, response, http.StatusInternalServerError, "")
		if strings.Contains(response.Body.String(), "node_owners") || strings.Contains(response.Body.String(), "preview-sentinel") {
			t.Fatal("ownership failure leaked storage or report details")
		}
		if read(path, "admin") != http.StatusOK || read(path, "viewer") != http.StatusOK {
			t.Fatalf("unexpected ownership filtering for unrestricted reads of %s", path)
		}
	}
}
