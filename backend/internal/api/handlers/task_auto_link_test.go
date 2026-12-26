package handlers

import (
	"context"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"xirang/backend/internal/middleware"
	"xirang/backend/internal/model"
	gormrepo "xirang/backend/internal/repository/gorm"
)

func TestTaskAutoLinkGrantRequiresAdminAndRevokesOnOperatorEdit(t *testing.T) {
	db := openTaskHandlerTestDB(t)
	if err := db.AutoMigrate(&model.Node{}, &model.Task{}, &model.NodeOwner{}); err != nil {
		t.Fatal(err)
	}
	node := model.Node{Name: "grant-node", Host: "example.invalid", Username: "backup", BackupDir: "grant-node"}
	if err := db.Create(&node).Error; err != nil {
		t.Fatal(err)
	}
	task := model.Task{Name: "grant-task", NodeID: node.ID, ExecutorType: "rsync", RsyncSource: "/source", RsyncTarget: "/backup", Status: "pending"}
	if err := db.Create(&task).Error; err != nil {
		t.Fatal(err)
	}
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Set(middleware.CtxRole, "admin")
	c.Set(middleware.CtxUserID, uint(1))
	if err := db.Transaction(func(tx *gorm.DB) error {
		return taskAutoLinkGrant(c)(context.Background(), gormrepo.NewTaskRepository(tx), task.ID)
	}); err != nil {
		t.Fatal(err)
	}
	var grant struct {
		ActorID     uint
		Fingerprint string
	}
	if err := db.Table("backup_asset_auto_links").Where("task_id = ?", task.ID).Take(&grant).Error; err != nil {
		t.Fatal(err)
	}
	if grant.ActorID != 1 || len(grant.Fingerprint) != 64 {
		t.Fatalf("unexpected grant: %+v", grant)
	}
	c.Set(middleware.CtxRole, "operator")
	c.Set(middleware.CtxUserID, uint(2))
	if err := db.Transaction(func(tx *gorm.DB) error {
		return taskAutoLinkGrant(c)(context.Background(), gormrepo.NewTaskRepository(tx), task.ID)
	}); err != nil {
		t.Fatal(err)
	}
	var count int64
	if err := db.Table("backup_asset_auto_links").Where("task_id = ?", task.ID).Count(&count).Error; err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("operator retained automatic authorization")
	}
}
