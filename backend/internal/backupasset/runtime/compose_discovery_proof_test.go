package runtime

import (
	"testing"

	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/backupasset/recoverylaunch"
)

func TestGuidedLaunchDiscoveryLegacyRequiresStoredProof(t *testing.T) {
	for _, tc := range []struct {
		name      string
		proof     bool
		producer  uint
		semantics backupasset.PointVersionSemantics
	}{
		{"no producer", true, 0, backupasset.PointXirangManifest},
		{"no source proof", false, 7, backupasset.PointXirangManifest},
		{"mutable source", true, 7, backupasset.PointMutableHead},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newGuidedDiscoveryFixture()
			f.point.ComposedSource = false
			f.point.SourceProofStored = tc.proof
			f.point.ProducingNodeID = tc.producer
			f.point.Semantics = tc.semantics
			result, err := f.detect(f.entries[0].AssetRef.EntryID)
			if err != nil || result.Status != recoverylaunch.Unsupported || result.ManifestDigest != "" || f.openCount != 0 {
				t.Fatalf("unverified ordinary point: %v, %v", result, err)
			}
		})
	}
}
