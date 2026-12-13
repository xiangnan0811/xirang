package runtime

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestGuidedPreviewUsesAuthorizedManifestWithoutExposingPrivateInputs(t *testing.T) {
	fixture := newGuidedDiscoveryFixture()
	result, err := fixture.detect(fixture.entries[1].AssetRef.EntryID)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.previewServices) != 1 {
		t.Fatalf("services = %d", len(result.previewServices))
	}
	service := result.previewServices[0]
	if service.name != "uptime-kuma" || service.image != "louislam/uptime-kuma:1" || len(service.ports) != 1 || service.ports[0].HostPort != 3001 || service.ports[0].Protocol != "tcp" {
		t.Fatalf("wrong private preview inputs: %+v", service)
	}
	encoded, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"louislam/uptime-kuma", "private-environment-value", "private-project", "3001"} {
		if strings.Contains(string(encoded), secret) {
			t.Fatalf("private data disclosed in %s", encoded)
		}
	}
}
