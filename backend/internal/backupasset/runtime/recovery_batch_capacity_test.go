package runtime

import (
	"slices"
	"testing"
	"xirang/backend/internal/backupasset/recovery"
)

func TestRecoveryBatchReservedDirectMinimum(t *testing.T) {
	const gib = 1 << 30
	view := splitBatchFixture()
	view.ApplicationBytes, view.ApplicationAvailable = 6*gib, 8*gib
	p := recovery.GuidedLaunchPreview{AvailableBytes: new(uint64(10 * gib)), BatchFilesystem: view.ApplicationFilesystem, BatchAvailable: 6 * gib, DatabaseFilesystem: view.DatabaseFilesystem, DatabaseAvailable: view.DatabaseAvailable}
	for _, total := range []uint64{6, 7} {
		for _, reverse := range []bool{true, false} {
			view.ApplicationBytes = (total - 1) * gib
			app := batchObservation{node: 10, destination: "/srv/restores/app"}
			files := batchObservation{node: 10, destination: "/srv/restores/files", required: gib}
			if !app.bindSplit(view.DatabaseNodeID, &view) || !app.mergePreviewCapacity(p) || !files.mergePreviewCapacity(recovery.GuidedLaunchPreview{BatchFilesystem: p.BatchFilesystem, BatchAvailable: 8 * gib}) {
				t.Fatal("valid capacity observations rejected")
			}
			obs := []batchObservation{app, files}
			if reverse {
				slices.Reverse(obs)
			}
			rows := []RecoveryBatchResult{{TaskID: 1}, {TaskID: 2}}
			compareBatchItems(rows, obs)
			for _, row := range rows {
				if row.Blocked != (total > 6) || slices.Contains(row.Issues, RecoveryBatchIssue{Code: "capacity"}) != (total > 6) {
					t.Fatalf("total=%d reverse=%t result=%+v", total, reverse, row)
				}
			}
		}
	}
}

func TestRecoveryBatchMixedTargetCapacity(t *testing.T) {
	const gb = 1 << 30
	tests := []struct {
		name                string
		need, first, second uint64
		different, blocked  bool
	}{
		{"registered plus split", 8, 10, 10, false, true},
		{"second sample drops", 6, 10, 8, false, true},
		{"first sample lower", 6, 8, 10, false, true},
		{"just enough", 6, 10, 9, false, false},
		{"independent disk", 8, 10, 10, true, false},
	}
	for _, side := range []string{"application", "database"} {
		for _, tc := range tests {
			t.Run(side+"/"+tc.name, func(t *testing.T) {
				for _, reversed := range []bool{false, true} {
					view := splitBatchFixture()
					view.ApplicationBytes, view.DatabaseBytes = gb, gb
					view.ApplicationAvailable, view.DatabaseAvailable = 10*gb, 10*gb
					plan := batchObservation{node: 10, destination: "/srv/restores/app"}
					registered := batchObservation{node: 10, required: 3 * gb, destination: "/srv/restores/files"}
					p := recovery.GuidedLaunchPreview{BatchFilesystem: view.ApplicationFilesystem, BatchAvailable: 10 * gb, DatabaseFilesystem: view.DatabaseFilesystem, DatabaseAvailable: 10 * gb}
					root := recovery.GuidedLaunchPreview{BatchFilesystem: p.BatchFilesystem, BatchAvailable: 10 * gb}
					if side == "application" {
						view.ApplicationBytes, view.ApplicationAvailable, p.BatchAvailable = tc.need*gb, tc.first*gb, tc.second*gb
					} else {
						view.DatabaseBytes, view.DatabaseAvailable, p.DatabaseAvailable = tc.need*gb, tc.first*gb, tc.second*gb
						registered.node, root.BatchFilesystem = view.DatabaseNodeID, p.DatabaseFilesystem
					}
					if tc.different {
						root.BatchFilesystem = "other-disk"
					}
					if !plan.bindSplit(view.DatabaseNodeID, &view) || !plan.mergePreviewCapacity(p) || !registered.mergePreviewCapacity(root) {
						t.Fatal("valid observations rejected")
					}
					obs := []batchObservation{plan, registered}
					if reversed {
						slices.Reverse(obs)
					}
					rows := []RecoveryBatchResult{{TaskID: 1}, {TaskID: 2}}
					compareBatchItems(rows, obs)
					for _, row := range rows {
						if row.Blocked != tc.blocked || slices.Contains(row.Issues, RecoveryBatchIssue{Code: "capacity"}) != tc.blocked {
							t.Fatalf("reverse=%v result=%+v", reversed, row)
						}
					}
				}
			})
		}
	}
}
