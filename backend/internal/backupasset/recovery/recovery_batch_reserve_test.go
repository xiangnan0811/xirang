package recovery

import (
	"encoding/json"
	"errors"
	"path"
	"strings"
	"testing"

	"gorm.io/gorm"
	"xirang/backend/internal/model"
	"xirang/backend/internal/settings"
)

func TestSplitPreviewDirectReserve(t *testing.T) {
	const gib = 1 << 30
	ctx := t.Context()
	db := guidedCredentialDB(t)
	if err := db.AutoMigrate(&model.SystemSetting{}); err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.Node{ID: 1, Name: "app", Host: "app.invalid", Username: "app", BackupDir: "app"}).Error; err != nil {
		t.Fatal(err)
	}
	registry := settings.NewService(db)
	root := settings.RecoveryTargetRootDefinition{NodeID: 1, RootID: "app-root", SafeLabel: "Application", Locator: "/srv/restores", AuthorityRevision: strings.Repeat("a", 32), RootObservationRevision: "observation-1", Policy: settings.RecoveryTargetRootPolicy{ReserveBytes: 2 * gib, OverlapPolicyBinding: "overlap-1"}}
	register := func() {
		t.Helper()
		if err := db.Transaction(func(tx *gorm.DB) error { _, err := registry.RegisterRecoveryTargetRootTx(ctx, tx, root); return err }); err != nil {
			t.Fatal(err)
		}
	}
	register()
	split := &splitTarget{X: splitEndpoint{NodeID: 1, Directory: "/srv/restores/nested/app", Filesystem: 23}, Y: splitEndpoint{NodeID: 2, Filesystem: 27}}
	binding, policy, err := splitRegistry(ctx, db, 1, path.Dir(split.X.Directory))
	if err != nil || binding == "" || policy.ReserveBytes != 2*gib {
		t.Fatal("real root policy missing", err)
	}
	split.X.Registry = binding
	for _, tc := range []struct {
		name                    string
		low, adjusted, expected uint64
	}{{"middle dip", 8, 8, 6}, {"second already reserved", 10, 7, 7}, {"saturation", 1, 8, 0}} {
		t.Run(tc.name, func(t *testing.T) {
			p := GuidedLaunchPreview{AvailableBytes: new(uint64(10 * gib))}
			for _, raw := range []uint64{10, tc.low, 10} {
				if err := p.observeBatchCapacity(split.X.Filesystem, raw*gib, 0); err != nil {
					t.Fatal(err)
				}
			}
			public, err := json.Marshal(p)
			if err != nil {
				t.Fatal(err)
			}
			if err := p.observeSplitCapacity(ctx, db, split, tc.adjusted*gib, 9*gib); err != nil || p.BatchAvailable != tc.expected*gib || p.DatabaseAvailable != 9*gib {
				t.Fatalf("wrong adjusted result: %d/%d %v", p.BatchAvailable, p.DatabaseAvailable, err)
			}
			after, err := json.Marshal(p)
			if err != nil || string(public) != string(after) || *p.AvailableBytes != 10*gib {
				t.Fatal("public observation changed", err)
			}
		})
	}
	root.AuthorityRevision = strings.Repeat("b", 32)
	root.Policy.ReserveBytes = 0
	register()
	p := GuidedLaunchPreview{BatchAvailable: 8 * gib, BatchFilesystem: splitFilesystem(split.X)}
	if err := p.observeSplitCapacity(ctx, db, split, 8*gib, 8*gib); !errors.Is(err, ErrSplitTargetUnavailable) {
		t.Fatal("changed reservation binding accepted", err)
	}
}
