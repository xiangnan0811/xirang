package recovery

import (
	"context"
	"errors"
	"testing"
	"time"

	"xirang/backend/internal/backupasset"

	"gorm.io/gorm"
)

func TestComposedNamespaceUsesCommittedPointWithoutSourceNode(t *testing.T) {
	fixture := newRecoverySourceNamespaceAuthorityFixture(t)
	fixture.request.composedSource = true
	fixture.snapshot = recoverySourceNamespaceSnapshot{
		sourceRef: fixture.request.sourceRef, producingTaskID: fixture.request.producingTaskID,
		composedSource: true, pointRevision: 3, producingTaskRunID: 99,
		namespaceEnvelope: "private-evidence", namespaceDigest: "evidence-digest",
		repositoryBindingRevision: fixture.request.repositoryBindingRevision, provenanceRevision: fixture.request.provenanceRevision,
	}
	fixture.durable.captured = fixture.snapshot
	fixture.durable.revalidated = fixture.snapshot

	observation, err := fixture.authority.observe(context.Background(), fixture.request, fixture.pinned)
	if err != nil {
		t.Fatalf("observe committed composed point without task or node: %v", err)
	}
	if fixture.opener.calls != 0 || observation.proof.canonicalPath != "" || !observation.proof.composedSource ||
		observation.proof.producingTaskRunID != 99 || observation.proof.pointRevision != 3 {
		t.Fatal("composed observation did not preserve its historical identity without opening the source node")
	}
	if err := observation.Close(); err != nil || fixture.pinned.closeCount() != 1 {
		t.Fatalf("close pinned source: %v", err)
	}
	if err := fixture.authority.db.Transaction(func(tx *gorm.DB) error {
		return observation.revalidateTx(context.Background(), tx)
	}); err != nil {
		t.Fatalf("revalidate composed point: %v", err)
	}
	fixture.durable.revalidated.pointRevision = 4
	if err := fixture.authority.db.Transaction(func(tx *gorm.DB) error {
		return observation.revalidateTx(context.Background(), tx)
	}); !errors.Is(err, backupasset.ErrConflict) {
		t.Fatalf("point revision drift error = %v", err)
	}
}

func TestOfflineRsyncNeverOpensSource(t *testing.T) {
	fixture := newRecoverySourceNamespaceAuthorityFixture(t)
	fixture.request.offlineRsync = true
	fixture.snapshot = recoverySourceNamespaceSnapshot{
		sourceRef: fixture.request.sourceRef, producingTaskID: fixture.request.producingTaskID,
		offlineRsync: true, pointRevision: 2, producingTaskRunID: 99,
		namespaceEnvelope: "private-evidence", namespaceDigest: "sealed",
		repositoryBindingRevision: fixture.request.repositoryBindingRevision, provenanceRevision: fixture.request.provenanceRevision,
	}
	fixture.durable.captured, fixture.durable.revalidated = fixture.snapshot, fixture.snapshot
	observation, err := fixture.authority.observe(context.Background(), fixture.request, fixture.pinned)
	if err != nil {
		t.Fatal(err)
	}
	if fixture.opener.calls != 0 || observation.proof.composedSource || observation.proof.namespaceDigest != "sealed" {
		t.Fatal("ordinary capture used a live source or changed classification")
	}
	if err := observation.Close(); err != nil {
		t.Fatal(err)
	}
	fixture.durable.revalidated.namespaceDigest = "swapped"
	if err := fixture.authority.db.Transaction(func(tx *gorm.DB) error {
		return observation.revalidateTx(context.Background(), tx)
	}); !errors.Is(err, backupasset.ErrConflict) || fixture.opener.calls != 0 {
		t.Fatalf("proof changed after observation: %v", err)
	}
}

func TestComposedNamespaceRejectsInvalidPointIdentity(t *testing.T) {
	for _, tc := range []struct {
		name   string
		marker bool
		state  string
		taskID uint
		runID  uint
	}{
		{"wrong marker", false, "committed", 41, 99},
		{"uncommitted", true, "verifying", 41, 99},
		{"wrong task", true, "committed", 42, 99},
		{"missing run", true, "committed", 41, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture := newRecoverySourceNamespaceAuthorityFixture(t)
			fixture.request.composedSource = true
			if err := fixture.authority.db.Exec(`CREATE TABLE recovery_points (
				id TEXT PRIMARY KEY, repository_id TEXT NOT NULL, producing_task_id INTEGER,
				producing_task_run_id INTEGER, composed_source BOOLEAN NOT NULL, point_revision INTEGER NOT NULL, state TEXT NOT NULL
			)`).Error; err != nil {
				t.Fatal(err)
			}
			ref := fixture.request.sourceRef
			if err := fixture.authority.db.Exec(`INSERT INTO recovery_points VALUES (?, ?, ?, ?, ?, ?, ?)`,
				ref.RecoveryPointID, ref.RepositoryID, tc.taskID, tc.runID, tc.marker, 1, tc.state).Error; err != nil {
				t.Fatal(err)
			}
			fixture.authority.durable = newRecoverySourceNamespaceGORMDurable(func() time.Time { return fixture.now })
			if _, err := fixture.authority.observe(context.Background(), fixture.request, fixture.pinned); err == nil {
				t.Fatal("invalid composed point accepted")
			}
			if fixture.opener.calls != 0 || fixture.pinned.closeCount() != 1 {
				t.Fatal("invalid point opened a node or leaked the pinned source")
			}
		})
	}
}

func newComposedEligibilityHarness(t *testing.T) *recoveryEligibilityHarness {
	t.Helper()
	h := newRecoveryEligibilityHarness(t)
	snapshot := recoverySourceNamespaceSnapshot{
		sourceRef: h.binding.SourceRef, producingTaskID: 23, composedSource: true,
		pointRevision: 3, producingTaskRunID: 99,
		namespaceEnvelope:         `{"version":1,"repository_id":"r","recovery_point_id":"p","task_id":23,"task_run_id":99,"tagged_attempt":"attempt","fence_digest":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","evidence":{"operands":[{"kind":"files","path":"/source","filesystem_ids":[11]}]}}`,
		namespaceDigest:           "source-evidence-digest",
		repositoryBindingRevision: h.source.current.RepositoryBindingRevision,
		provenanceRevision:        h.source.current.ProvenanceRevision,
	}
	h.source.namespaceCaptured = snapshot
	h.source.namespaceDurable = &lateRecoverySourceNamespaceDurable{current: snapshot}
	h.target.current.targetFilesystemID = 22
	return h
}

func TestComposedEligibilityUsesFilesystemEvidenceAcrossNamespaces(t *testing.T) {
	testCapturedFilesystemIsolation(t, true)
}

func TestOfflineRsyncEligibilityUsesFilesystemEvidence(t *testing.T) {
	testCapturedFilesystemIsolation(t, false)
}

func testCapturedFilesystemIsolation(t *testing.T, composed bool) {
	for _, tc := range []struct {
		name    string
		path    string
		fsid    uint64
		blocked bool
	}{
		{"same path", "/source", 22, false},
		{"nested target", "/source/restore", 22, false},
		{"ancestor target", "/", 22, false},
		{"shared filesystem elsewhere", "/elsewhere", 11, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newComposedEligibilityHarness(t)
			h.source.namespaceCaptured.composedSource = composed
			h.source.namespaceCaptured.offlineRsync = !composed
			h.source.namespaceDurable = &lateRecoverySourceNamespaceDurable{current: h.source.namespaceCaptured}
			h.root.current.Locator = tc.path
			h.target.current.CanonicalRoot = tc.path
			h.target.current.targetFilesystemID = tc.fsid
			observed, err := h.authority.ObserveRecoveryAuthority(context.Background(), h.binding)
			if tc.blocked {
				stage, reason := PreflightFailureDetail(err)
				if !errors.Is(err, ErrRecoveryTargetChanged) || stage != "external_source_overlap" || reason != "shared_filesystem" {
					t.Fatalf("shared filesystem error=%v stage=%q reason=%q", err, stage, reason)
				}
				return
			}
			if err != nil || observed.binding.overlapsSourceRoot {
				t.Fatalf("independent filesystem rejected: %v", err)
			}
		})
	}
}

func TestComposedEligibilityRequiresIsolatedAuthenticatedTarget(t *testing.T) {
	t.Run("isolated and revalidated", func(t *testing.T) {
		h := newComposedEligibilityHarness(t)
		observed, err := h.authority.ObserveRecoveryAuthority(context.Background(), h.binding)
		if err != nil {
			t.Fatalf("observe composed eligibility: %v", err)
		}
		if err := h.authority.db.Transaction(func(tx *gorm.DB) error {
			return h.authority.RevalidateRecoveryAuthorityTx(context.Background(), tx, h.binding, observed)
		}); err != nil {
			t.Fatalf("revalidate composed eligibility: %v", err)
		}
	})
	t.Run("shared filesystem denied", func(t *testing.T) {
		h := newComposedEligibilityHarness(t)
		h.target.current.targetFilesystemID = 11
		if _, err := h.authority.ObserveRecoveryAuthority(context.Background(), h.binding); !errors.Is(err, ErrRecoveryTargetChanged) {
			t.Fatalf("shared filesystem observation error = %v", err)
		}
	})
	t.Run("in place denied", func(t *testing.T) {
		h := newComposedEligibilityHarness(t)
		h.binding.TargetMode = TargetModeInPlace
		if _, err := h.authority.ObserveRecoveryAuthority(context.Background(), h.binding); err == nil {
			t.Fatal("composed in-place recovery accepted")
		}
		if h.target.observeCalls != 0 {
			t.Fatal("in-place request observed target")
		}
	})
	t.Run("target overlap denied", func(t *testing.T) {
		h := newComposedEligibilityHarness(t)
		h.target.current.OverlapsXirangRoot = true
		observed, err := h.authority.ObserveRecoveryAuthority(context.Background(), h.binding)
		if err != nil {
			t.Fatalf("observe target overlap: %v", err)
		}
		if err := h.authority.db.Transaction(func(tx *gorm.DB) error {
			return h.authority.RevalidateRecoveryAuthorityTx(context.Background(), tx, h.binding, observed)
		}); !errors.Is(err, ErrRecoveryTargetChanged) {
			t.Fatalf("overlap revalidation error = %v", err)
		}
	})
	t.Run("historical point drift denied", func(t *testing.T) {
		h := newComposedEligibilityHarness(t)
		observed, err := h.authority.ObserveRecoveryAuthority(context.Background(), h.binding)
		if err != nil {
			t.Fatalf("observe composed eligibility: %v", err)
		}
		h.source.namespaceDurable.(*lateRecoverySourceNamespaceDurable).current.pointRevision++
		if err := h.authority.db.Transaction(func(tx *gorm.DB) error {
			return h.authority.RevalidateRecoveryAuthorityTx(context.Background(), tx, h.binding, observed)
		}); !errors.Is(err, ErrRecoveryTargetChanged) {
			t.Fatalf("point drift error = %v", err)
		}
	})
}
