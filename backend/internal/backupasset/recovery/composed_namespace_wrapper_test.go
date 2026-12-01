package recovery

import (
	"context"
	"errors"
	"testing"

	"xirang/backend/internal/backupasset/provider"
)

type composedNamespacePinnedSpy struct {
	recoverySourceNamespacePinnedSourceSpy
	calls int
}

func (spy *composedNamespacePinnedSpy) MaterializeComposedEntries(_ context.Context, _ []provider.RestoreEntry) ([]provider.RsyncComposedEntry, error) {
	spy.calls++
	return []provider.RsyncComposedEntry{{}}, nil
}

func TestComposedNamespaceWrapperForwardsTypedEvidence(t *testing.T) {
	pinned := &composedNamespacePinnedSpy{}
	inner := &recoverySourceNamespaceObservation{pinned: pinned, proof: &recoverySourceNamespaceProof{}}
	outer := &RecoverySourceNamespaceObservation{observation: inner}
	entries, err := outer.MaterializeComposedEntries(context.Background(), nil)
	if err != nil || len(entries) != 1 || pinned.calls != 1 {
		t.Fatalf("typed forwarding failed: %v", err)
	}
	inner.pinned = &recoverySourceNamespacePinnedSourceSpy{}
	if _, err := outer.MaterializeComposedEntries(context.Background(), nil); !errors.Is(err, provider.ErrRsyncRestoreUnavailable) {
		t.Fatalf("missing capability: %v", err)
	}
	inner.proof = nil
	if _, err := outer.MaterializeComposedEntries(context.Background(), nil); !errors.Is(err, provider.ErrRsyncRestoreUnavailable) {
		t.Fatalf("missing proof: %v", err)
	}
}
