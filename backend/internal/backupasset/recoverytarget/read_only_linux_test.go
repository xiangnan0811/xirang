//go:build linux

package recoverytarget

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"xirang/backend/internal/backupasset/recoverydocker"
)

func TestRecheckUsesReceiptWithoutReadingChangedManifest(t *testing.T) {
	req, project := launchFixture(t, false)
	req.Operation = "recheck"
	req.Items = nil
	req.Launch = &LaunchCommand{Action: "recheck", ManifestSHA256: req.Launch.ManifestSHA256, Service: "app", ImageID: launchImageID, NetworkID: launchNetworkID, ContainerID: launchContainerID, ProbePort: &ProbePort{HostIP: "127.0.0.1", HostPort: 3100, ContainerPort: 3001, Protocol: "tcp"}}
	if err := os.WriteFile(filepath.Join(project, "docker-compose.yml"), []byte("application changed this file"), 0o600); err != nil {
		t.Fatal(err)
	}
	frame, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := decodeRequest(frame); !ok {
		t.Fatal("valid recheck rejected")
	}
	fake := &launchFake{probe: recoverydocker.Running}
	result := fake.execute(req)
	if result.Outcome != Ready || result.Launch == nil || !result.Launch.Ready || result.Launch.ObjectID != launchContainerID {
		t.Fatalf("unexpected recheck: %+v", result)
	}
	if fake.probePort.HostPort != 3100 || fake.checkImage != recoverydocker.ImageID(launchImageID) || fake.checkNetwork != recoverydocker.NetworkID(launchNetworkID) {
		t.Fatal("did not inspect the recorded binding")
	}
	if err := os.Rename(project, project+"-old"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(project, 0o700); err != nil {
		t.Fatal(err)
	}
	fake.calls = nil
	if result := fake.execute(req); result.Outcome != SourceDrift || len(fake.calls) != 0 {
		t.Fatal("replaced published directory was inspected")
	}
}

func TestRecheckPreservesReadOnlyInspectionOutcome(t *testing.T) {
	for _, status := range []recoverydocker.Status{recoverydocker.Unavailable, recoverydocker.Unknown} {
		t.Run(string(status), func(t *testing.T) {
			req, _ := launchFixture(t, false)
			req.Operation, req.Items = "recheck", nil
			req.Launch = &LaunchCommand{Action: "recheck", ManifestSHA256: req.Launch.ManifestSHA256, Service: "app", ImageID: launchImageID, NetworkID: launchNetworkID, ContainerID: launchContainerID}
			fake := &launchFake{inspect: []recoverydocker.Status{status}}
			result := fake.execute(req)
			want := Ready
			if status == recoverydocker.Unknown {
				want = Unknown
			}
			if result.Outcome != want || result.Launch == nil || result.Launch.Status != status || result.Launch.Ready || len(fake.calls) != 1 || fake.calls[0] != "inspect" {
				t.Fatalf("status=%s result=%+v calls=%v", status, result, fake.calls)
			}
		})
	}
}

func TestRecheckRejectsUntrustedProbePort(t *testing.T) {
	req, _ := launchFixture(t, false)
	req.Operation, req.Items = "recheck", nil
	req.Launch = &LaunchCommand{Action: "recheck", ManifestSHA256: req.Launch.ManifestSHA256, Service: "app", ImageID: launchImageID, NetworkID: launchNetworkID, ContainerID: launchContainerID, ProbePort: &ProbePort{HostIP: "192.0.2.1", HostPort: 3100, ContainerPort: 3001, Protocol: "tcp"}}
	if ValidateRequest(req) {
		t.Fatal("accepted a nonlocal probe")
	}
}

func TestComposeVersionCapabilities(t *testing.T) {
	for version, want := range map[string]bool{"v2.30.1": true, "5.8.1": true, "1.29.2": false, "v2": false, "garbage": false} {
		if got := (boundedVersion{text: version}).valid(); got != want {
			t.Fatalf("version %q: %v", version, got)
		}
	}
}
