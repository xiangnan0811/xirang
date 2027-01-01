package recovery

import (
	"errors"
	"testing"

	"xirang/backend/internal/backupasset/recoverytarget"
)

func TestFidelityGuidedManifest(t *testing.T) {
	item := recoverytarget.Item{Type: "directory", Path: "app/empty"}
	if err := setGuidedFidelity(&item, nil, nil, nil, nil, ""); err != nil || item.Mode != nil {
		t.Fatalf("legacy entry gained metadata: %+v, %v", item, err)
	}
	zero := uint32(0)
	when := int64(0)
	if err := setGuidedFidelity(&item, &zero, &zero, &zero, &when, ""); err != nil || item.Mode == nil || item.MtimeNS == nil {
		t.Fatalf("zero-valued metadata lost: %+v, %v", item, err)
	}
	invalid := uint32(0o100644)
	for _, tc := range []struct {
		mode, uid, gid *uint32
		group          string
	}{
		{&zero, nil, &zero, ""}, {&invalid, &zero, &zero, ""}, {&zero, &zero, &zero, "bad"},
	} {
		if err := setGuidedFidelity(&item, tc.mode, tc.uid, tc.gid, &when, tc.group); !errors.Is(err, ErrRecoverySourceChanged) {
			t.Fatalf("invalid source metadata accepted: %v", err)
		}
	}
}
