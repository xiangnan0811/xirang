package recoverytarget

import (
	"context"
	"slices"
	"strings"
	"testing"

	"xirang/backend/internal/backupasset/recoverydocker"
	"xirang/backend/internal/backupasset/recoverylaunch"
)

type splitStartObservation struct {
	stoppedSplitProject
	startStatus recoverydocker.Status
}

func (s *splitStartObservation) Start(_ context.Context, id recoverydocker.ContainerID) recoverydocker.Status {
	s.starts = append(s.starts, string(id))
	return s.startStatus
}

// A shared immutable image does not make the two applications interchangeable.
// Unknown is terminal for this dispatch, including loss of the first start ACK.
func TestSplitTwoPublishedApplications(t *testing.T) {
	for _, scenario := range []string{"confirmed", "wrong bridge", "swapped bindings", "member before start", "first start unknown", "new endpoint after start"} {
		t.Run(scenario, func(t *testing.T) {
			network, _ := pgTestNetworks(t)
			bridge := strings.Repeat("b", 64)
			image := "sha256:" + strings.Repeat("c", 64)
			ids := []string{strings.Repeat("1", 64), strings.Repeat("2", 64)}
			engine := &splitStartObservation{startStatus: recoverydocker.Running}
			spec := &recoverylaunch.ComposeSpec{ExternalNetwork: network.Name}
			var names, services []string
			for i, svc := range []string{"p1-web", "p2-web"} {
				port := recoverylaunch.PortBinding{HostIP: "127.0.0.1", HostPort: uint16(19081 + i), ContainerPort: 9090, Protocol: "tcp"}
				app := recoverylaunch.ComposeService{Name: svc, SourceName: "web", Image: "client:test", Copy: &recoverylaunch.ImageCopy{ID: image}, DefaultBridge: true, Ports: []recoverylaunch.PortBinding{port}}
				services = append(services, svc)
				names = append(names, recoverylaunch.ComposeContainerName("project", app))
				spec.Services = append(spec.Services, app)
				engine.containers = append(engine.containers, recoverydocker.ComposeServiceEvidence{Service: svc, ImageID: recoverydocker.ImageID(image), ContainerID: recoverydocker.ContainerID(ids[i]), NetworkID: recoverydocker.NetworkID(network.ID), BridgeID: recoverydocker.NetworkID(bridge), Ports: []recoverydocker.Port{recoverydocker.Port(port)}})
			}
			switch scenario {
			case "wrong bridge":
				engine.containers[1].BridgeID = ""
			case "swapped bindings":
				engine.containers[0].Ports, engine.containers[1].Ports = engine.containers[1].Ports, engine.containers[0].Ports
			case "first start unknown":
				engine.startStatus = recoverydocker.Unknown
			}
			checks := 0
			verify := func(_ context.Context, n PGNetwork, got []string) bool {
				if n != network || !slices.Equal(got, ids) {
					t.Fatal("wrong network or service set")
				}
				checks++
				return scenario != "member before start" && (scenario != "new endpoint after start" || checks != 2)
			}
			r := startVerifiedApplication(t.Context(), engine, spec, "project", services, names, network, func() bool { return true }, verify)
			if scenario == "confirmed" {
				if checks != 2 || !slices.Equal(engine.starts, ids) || r.Outcome != Ready || r.Launch == nil || len(r.Launch.ServicesEvidence) != 2 {
					t.Fatal("unconfirmed launch")
				}
				for i, e := range r.Launch.ServicesEvidence {
					if e.ContainerID != ids[i] || e.ImageID != image || e.BridgeID != bridge || e.NetworkID != network.ID || e.Metadata == nil || len(e.Metadata.Ports) != 1 || e.Metadata.Ports[0].HostPort != uint16(19081+i) {
						t.Fatal("receipt lost approved endpoint identity")
					}
				}
				return
			}
			var want []string
			switch scenario {
			case "first start unknown":
				want = ids[:1]
			case "new endpoint after start":
				want = ids
			}
			if r.Outcome != Unknown || r.Launch != nil || !slices.Equal(engine.starts, want) {
				t.Fatal("uncertain start was replayed or a partial launch acknowledged")
			}
		})
	}
}
