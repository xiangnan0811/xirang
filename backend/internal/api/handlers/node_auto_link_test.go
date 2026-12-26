package handlers

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"xirang/backend/internal/backupasset/authoritylock"
	"xirang/backend/internal/model"
)

func TestNodeOwnerWritesWaitForAutomationPostgres(t *testing.T) {
	for _, operation := range []string{"add", "remove"} {
		t.Run(operation, func(t *testing.T) {
			fx := newRetryTransactionFixture(t, "postgres")
			nodeID, userID := fx.nodes[0].ID, fx.operator.ID
			if operation == "remove" {
				if err := fx.db.Create(&model.NodeOwner{NodeID: nodeID, UserID: userID}).Error; err != nil {
					t.Fatal(err)
				}
			}
			holder := fx.db.Begin()
			if holder.Error != nil {
				t.Fatal(holder.Error)
			}
			defer holder.Rollback()
			if err := authoritylock.LockAutomation(context.Background(), holder); err != nil {
				t.Fatal(err)
			}
			router := gin.New()
			handler := NewNodeHandler(fx.db, nil, nil)
			router.POST("/nodes/:id/owners", handler.AddOwner)
			router.DELETE("/nodes/:id/owners/:user_id", handler.RemoveOwner)
			request := func(ctx context.Context) *httptest.ResponseRecorder {
				method, path, body := http.MethodPost, fmt.Sprintf("/nodes/%d/owners", nodeID), fmt.Sprintf(`{"user_id":%d}`, userID)
				if operation == "remove" {
					method, path, body = http.MethodDelete, fmt.Sprintf("/nodes/%d/owners/%d", nodeID, userID), ""
				}
				req := httptest.NewRequest(method, path, strings.NewReader(body)).WithContext(ctx)
				req.Header.Set("Content-Type", "application/json")
				response := httptest.NewRecorder()
				router.ServeHTTP(response, req)
				return response
			}
			ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
			response := request(ctx)
			cancel()
			if response.Code == http.StatusOK {
				t.Fatal("owner write bypassed automation lock")
			}
			var count int64
			if err := fx.db.Model(&model.NodeOwner{}).Where("node_id = ? AND user_id = ?", nodeID, userID).Count(&count).Error; err != nil {
				t.Fatal(err)
			}
			if (operation == "add" && count != 0) || (operation == "remove" && count != 1) {
				t.Fatalf("owner changed under lock: %d", count)
			}
			if err := holder.Commit().Error; err != nil {
				t.Fatal(err)
			}
			if response := request(context.Background()); response.Code != http.StatusOK {
				t.Fatalf("owner write after unlock: %d %s", response.Code, response.Body.String())
			}
		})
	}
}
