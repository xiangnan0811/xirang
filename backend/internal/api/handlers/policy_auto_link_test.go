package handlers

import (
	"context"
	"errors"
	"testing"

	"gorm.io/gorm"

	"xirang/backend/internal/backupasset"
	backuprepository "xirang/backend/internal/backupasset/repository"
	"xirang/backend/internal/model"
	"xirang/backend/internal/policy"
)

func TestPolicyAutoLinkApprovesOnlyCanonicalGeneratedScope(t *testing.T) {
	db := openPolicyHandlerTestDB(t)
	p := model.Policy{Name: "grant-policy", SourcePath: "/source", TargetPath: "/backup", CronSpec: "0 * * * *"}
	if err := db.Create(&p).Error; err != nil {
		t.Fatal(err)
	}
	nodes := []model.Node{{Name: "scope-a", Host: "a.invalid", Username: "reader", BackupDir: "scope-a"}, {Name: "scope-b", Host: "b.invalid", Username: "reader", BackupDir: "scope-b"}}
	for i := range nodes {
		if err := db.Create(&nodes[i]).Error; err != nil {
			t.Fatal(err)
		}
		if err := db.Create(&model.PolicyNode{PolicyID: p.ID, NodeID: nodes[i].ID}).Error; err != nil {
			t.Fatal(err)
		}
	}
	generated := model.Task{Name: "safe", NodeID: nodes[0].ID, PolicyID: &p.ID, Source: "policy", ExecutorType: "rsync", RsyncSource: p.SourcePath, RsyncTarget: policy.PolicyNodeTargetPath(p.TargetPath, p.ID, nodes[0].ID), Status: "pending"}
	modified := model.Task{Name: "modified", NodeID: nodes[1].ID, PolicyID: &p.ID, Source: "policy", ExecutorType: "rsync", RsyncSource: p.SourcePath, RsyncTarget: "/arbitrary", Status: "pending"}
	if err := db.Create(&generated).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&modified).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Transaction(func(tx *gorm.DB) error { return recordPolicyAutoLinks(context.Background(), tx, p, 1) }); err != nil {
		t.Fatal(err)
	}
	var ids []uint
	if err := db.Table("backup_asset_auto_links").Order("task_id").Pluck("task_id", &ids).Error; err != nil {
		t.Fatal(err)
	}
	if len(ids) != 1 || ids[0] != generated.ID {
		t.Fatalf("approved tasks: %v", ids)
	}
	var fingerprint string
	if err := db.Table("backup_asset_auto_links").Where("task_id = ?", generated.ID).Pluck("fingerprint", &fingerprint).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&model.Policy{}).Where("id = ?", p.ID).Update("description", "changed").Error; err != nil {
		t.Fatal(err)
	}
	if err := backuprepository.ValidateAutoLinkScopeTx(context.Background(), db, generated.ID, fingerprint); !errors.Is(err, backupasset.ErrConflict) {
		t.Fatalf("changed policy scope accepted: %v", err)
	}
	if err := db.Model(&model.Policy{}).Where("id = ?", p.ID).Update("description", p.Description).Error; err != nil {
		t.Fatal(err)
	}
	if err := backuprepository.ValidateAutoLinkScopeTx(context.Background(), db, generated.ID, fingerprint); err != nil {
		t.Fatalf("restored approved policy rejected: %v", err)
	}
	if err := db.Transaction(func(tx *gorm.DB) error { return recordPolicyAutoLinks(context.Background(), tx, p, 0) }); err != nil {
		t.Fatal(err)
	}
	var count int64
	if err := db.Table("backup_asset_auto_links").Count(&count).Error; err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("operator policy edit retained %d grants", count)
	}
}
