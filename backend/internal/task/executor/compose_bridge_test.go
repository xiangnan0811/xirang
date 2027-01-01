package executor

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"xirang/backend/internal/backupasset/recoverylaunch"
)

func TestComposeBridgeCaptureEvidence(t *testing.T) {
	e, _, _ := splitRecoveryFixture()
	e.ApplicationBridgeID = strings.Repeat("8", 64)
	e.ApplicationBridgeServices = []string{"p1-web"}
	if !e.ValidSplitBinding(8) {
		t.Fatal("valid bridge evidence refused")
	}
	ctx := WithRecoverySourceEvidence(t.Context(), e)
	e.ApplicationBridgeServices[0] = "p1-db"
	if e.ValidSplitBinding(8) {
		t.Fatal("PG service acquired default bridge")
	}
	e, _ = RecoverySourceEvidenceFromContext(ctx)
	if !slices.Equal(e.ApplicationBridgeServices, []string{"p1-web"}) {
		t.Fatal("receipt mutation changed sealed selection")
	}
	id := e.ServiceImages["p1-web"]
	c := managedContainer{ID: e.ServiceIDs["p1-web"], Name: "web", ImageID: id, WorkDir: e.Directory, Config: managedConfig(e), BridgeID: e.ApplicationBridgeID}
	live := managedProject{Services: map[string]managedContainer{"p1-web": c}, Images: map[string]managedImage{id: {Platform: "linux/amd64", Size: 1}}, Internal: true, NetworkID: e.DatabaseNetworkID, Config: `{"services":{"p1-web":{}},"networks":{"database":{"name":"internal","external":true},"default":{"name":"` + e.ProjectName + `_default","external":false}}}`}
	if _, err := live.verify(e); err != nil {
		t.Fatal(err)
	}
	for _, wrong := range []string{"", strings.Repeat("9", 64)} {
		c.BridgeID = wrong
		live.Services["p1-web"] = c
		if _, err := live.verify(e); err == nil {
			t.Fatal("unrecorded bridge accepted")
		}
	}
	web := recoverylaunch.ComposeService{Name: "p1-web", SourceName: "web", Ports: []recoverylaunch.PortBinding{{HostIP: "127.0.0.1", HostPort: 18080, ContainerPort: 8080, Protocol: "tcp"}}}
	copy := slices.Clone(web.Ports)
	copy[0].HostIP = ""
	if samePublishedPorts(web.Ports, copy) {
		t.Fatal("loopback broadened to wildcard")
	}
	p := composeProject{}
	p.recordBridge(web, id)
	dir := t.TempDir()
	if err := writeImageIndex(dir, p); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(dir, "bridge.json"))
	if err != nil {
		t.Fatal(err)
	}
	var proof map[string]string
	if json.Unmarshal(data, &proof) != nil || len(proof) != 1 || proof["web"] != recoverylaunch.BridgeProof("web", id, web.Ports) {
		t.Fatal("lost original per-project service identity")
	}
}
