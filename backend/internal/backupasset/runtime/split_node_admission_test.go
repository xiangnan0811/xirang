package runtime

import (
	"context"
	"errors"
	"testing"
	"time"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"xirang/backend/internal/model"
	"xirang/backend/internal/task"
)

func TestSplitNodeAdmissionSQLite(t *testing.T) {
	db, err := gorm.Open(sqlite.Open("file:" + t.TempDir() + "/split.db?_busy_timeout=5000&_txlock=immediate&_loc=UTC"))
	if err != nil {
		t.Fatal(err)
	}
	pool, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pool.Close() })
	exerciseSplitNodeAdmission(t, db)
}
func TestSplitNodeAdmissionPostgres(t *testing.T) {
	exerciseSplitNodeAdmission(t, guidedHistoryTestDB(t, "postgres"))
}

func exerciseSplitNodeAdmission(t *testing.T, db *gorm.DB) {
	if err := db.AutoMigrate(&model.Node{}, &model.Policy{}, &model.Task{}, &model.TaskRun{}, &model.TaskRunSourceNode{}, &model.RestoreDrillEvidence{}, &model.BackupAssetRecoveryNodeLease{}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	x, _ := seedNodeWriteCoordinatorTask(t, db, "split-app")
	y, _ := seedNodeWriteCoordinatorTask(t, db, "split-database")
	z, _ := seedNodeWriteCoordinatorTask(t, db, "unrelated")
	now := time.Now().UTC().Truncate(time.Second)
	c := newNodeWriteCoordinatorAt(t, db, now)
	lease := nodeWriteTestLeaseAt(x.ID, now, now.Add(time.Minute))
	lease.DatabaseNodeID = y.ID
	if err := db.Create(lease).Error; err != nil {
		t.Fatal(err)
	}
	for _, node := range []uint{x.ID, y.ID, z.ID} {
		for _, admit := range []func(context.Context, *gorm.DB, uint) error{c.AdmitTaskTx, c.AdmitRecoveryTx, func(ctx context.Context, tx *gorm.DB, nodeID uint) error {
			return c.AdmitDrillTx(ctx, tx, z.ID, nodeID)
		}} {
			err := db.Transaction(func(tx *gorm.DB) error { return admit(ctx, tx, node) })
			if node == z.ID && err != nil || node != z.ID && !errors.Is(err, task.ErrNodeWriteConflict) {
				t.Fatalf("node %d admission: %v", node, err)
			}
		}
	}
	now = now.Add(2 * time.Minute)
	c = newNodeWriteCoordinatorAt(t, db, now)
	if err := db.Transaction(func(tx *gorm.DB) error { return c.ReadmitRecoveryTx(ctx, tx, y.ID, lease.ID) }); err != nil {
		t.Fatal(err)
	}
	var observed model.BackupAssetRecoveryNodeLease
	if err := db.Where("id=?", lease.ID).Take(&observed).Error; err != nil || observed.State != "active" {
		t.Fatalf("takeover expired its own lease: %+v %v", observed, err)
	}
	// Race a new owner of Y against an X+Y cleanup, under the same sorted locks.
	gate := make(chan struct{})
	results := make(chan error, 2)
	for _, pair := range []bool{true, false} {
		go func() {
			<-gate
			results <- db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
				next := nodeWriteTestLeaseAt(y.ID, now, now.Add(time.Minute))
				if pair {
					next.NodeID, next.DatabaseNodeID = x.ID, y.ID
					if err := c.AdmitRecoveryTx(ctx, tx, x.ID); err != nil {
						return err
					}
				}
				if err := c.AdmitRecoveryTx(ctx, tx, y.ID); err != nil {
					return err
				}
				return tx.Create(next).Error
			})
		}()
	}
	close(gate)
	a, b := <-results, <-results
	if a != nil {
		a, b = b, a
	}
	if a != nil || !errors.Is(b, task.ErrNodeWriteConflict) {
		t.Fatalf("expected one winner for Y: %v %v", a, b)
	}
	var count int64
	if err := db.Model(&model.BackupAssetRecoveryNodeLease{}).Where("(node_id=? OR database_node_id=?) AND state='active'", y.ID, y.ID).Count(&count).Error; err != nil || count != 1 {
		t.Fatalf("Y lease count=%d err=%v", count, err)
	}
	if err := db.Where("id=?", lease.ID).Take(&observed).Error; err != nil || observed.State != "expired" || observed.ReleasedAt == nil {
		t.Fatalf("original pair expiration failed: %v", err)
	}
}
