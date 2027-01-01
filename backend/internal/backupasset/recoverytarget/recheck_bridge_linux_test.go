//go:build linux

package recoverytarget

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"xirang/backend/internal/backupasset/recoverydocker"
)

func bridgeRecheckFixture(t *testing.T) Request {
	t.Helper()
	req, dir := launchFixture(t, false)
	parent := req.Expected.Parent
	req.Root, req.Parent, req.DirectParent = filepath.Dir(dir), "", &parent
	req.Expected = &IdentitySet{Root: parent, Parent: parent}
	req.Operation, req.Items = "recheck", nil
	req.Launch = &LaunchCommand{Action: "recheck", ManifestSHA256: req.Launch.ManifestSHA256, Service: "app", ImageID: launchImageID, ContainerID: launchContainerID, NetworkID: strings.Repeat("n", 25), BridgeID: launchNetworkID, Ports: &[]LaunchPort{{HostIP: "127.0.0.1", HostPort: 3100, ContainerPort: 3001, Protocol: "tcp"}, {HostIP: "::1", HostPort: 5300, ContainerPort: 53, Protocol: "udp"}}, ProbePort: &ProbePort{HostIP: "127.0.0.1", HostPort: 3100, ContainerPort: 3001, Protocol: "tcp"}}
	return req
}

func TestRecheckBridgeServe(t *testing.T) {
	req := bridgeRecheckFixture(t)
	// A displaced directory makes a valid request stop at the publication guard
	// before accessing any Docker socket. A malformed frame must stop earlier.
	if err := os.Rename(filepath.Join(req.Root, req.Name), filepath.Join(req.Root, "previous")); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name  string
		valid bool
		edit  func(*LaunchCommand)
	}{
		{"approved ports", true, func(*LaunchCommand) {}},
		{"no HTTP probe", true, func(c *LaunchCommand) { c.ProbePort = nil }},
		{"missing bridge", false, func(c *LaunchCommand) { c.BridgeID = "" }},
		{"invalid bridge", false, func(c *LaunchCommand) { c.BridgeID = strings.Repeat("z", 64) }},
		{"overlay used as bridge", false, func(c *LaunchCommand) { c.BridgeID = c.NetworkID }},
		{"single host with bridge", false, func(c *LaunchCommand) { c.NetworkID = launchNetworkID }},
		{"single host without bridge", true, func(c *LaunchCommand) { c.NetworkID = launchNetworkID; c.BridgeID = "" }},
		{"bridge without ports", false, func(c *LaunchCommand) { c.Ports = nil; c.ProbePort = nil }},
		{"bridge with empty ports", false, func(c *LaunchCommand) { c.Ports = &[]LaunchPort{}; c.ProbePort = nil }},
		{"overlay only", true, func(c *LaunchCommand) { c.BridgeID = ""; c.Ports = &[]LaunchPort{}; c.ProbePort = nil }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := req
			c := *req.Launch
			tc.edit(&c)
			r.Launch = &c
			want := InvalidRequest
			if tc.valid {
				want = SourceDrift
			}
			if got := serveRequest(t, r); got.Outcome != want || got.Launch != nil {
				t.Fatalf("got %s, want %s", got.Outcome, want)
			}
		})
	}
	raw, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	for _, member := range []string{`"bridge_id":null`, `"bridge_id":""`, `"Bridge_ID":"` + launchNetworkID + `"`, `"bridge_id":"` + launchNetworkID + `","bridge_id":"` + launchNetworkID + `"`} {
		input := bytes.Replace(raw, []byte(`"bridge_id":"`+launchNetworkID+`"`), []byte(member), 1)
		if _, ok := decodeRequest(input); ok {
			t.Fatalf("accepted malformed bridge member %s", member)
		}
	}
}

type bridgeRecheckEngine struct {
	launchFake
	observed []recoverydocker.NetworkID
	ports    []recoverydocker.Port
}

func (e *bridgeRecheckEngine) InspectBridgedApplication(_ context.Context, c recoverydocker.ContainerID, image recoverydocker.ImageID, overlay, bridge recoverydocker.NetworkID) recoverydocker.Status {
	e.observed = append(e.observed, bridge)
	if string(c) != launchContainerID || string(image) != launchImageID || string(overlay) != strings.Repeat("n", 25) || string(bridge) != launchNetworkID {
		return recoverydocker.Unknown
	}
	return recoverydocker.Running
}
func (e *bridgeRecheckEngine) InspectContainerPorts(_ context.Context, id recoverydocker.ContainerID, ports []recoverydocker.Port) recoverydocker.Status {
	if string(id) != launchContainerID || !slices.Equal(e.ports, ports) {
		return recoverydocker.NotReady
	}
	return recoverydocker.Running
}

func TestRecheckBridgeReceiptObservesBothNetworksAndPorts(t *testing.T) {
	for _, scenario := range []string{"matching", "bridge replaced", "widened host address", "different protocol"} {
		t.Run(scenario, func(t *testing.T) {
			req := bridgeRecheckFixture(t)
			engine := &bridgeRecheckEngine{launchFake: launchFake{probe: recoverydocker.Running}, ports: []recoverydocker.Port{{HostIP: "127.0.0.1", HostPort: 3100, ContainerPort: 3001, Protocol: "tcp"}, {HostIP: "::1", HostPort: 5300, ContainerPort: 53, Protocol: "udp"}}}
			switch scenario {
			case "bridge replaced":
				req.Launch.BridgeID = strings.Repeat("d", 64)
			case "widened host address":
				engine.ports[0].HostIP = "0.0.0.0"
			case "different protocol":
				engine.ports[1].Protocol = "tcp"
			}
			wire, err := json.Marshal(req)
			if err != nil {
				t.Fatal(err)
			}
			decoded, ok := decodeRequest(wire)
			if !ok {
				t.Fatal("valid serialized recheck rejected")
			}
			result := execute(decoded, operations{openEngine: func() (launchEngine, recoverydocker.Status) { return engine, recoverydocker.OK }})
			if scenario == "matching" {
				if result.Outcome != Ready || result.Launch == nil || !result.Launch.Ready || result.Launch.ObjectID != launchContainerID || len(engine.observed) != 2 || !slices.Equal(engine.calls, []string{"probe"}) {
					t.Fatalf("failed dual-network observation: %+v", result)
				}
			} else if result.Launch == nil || result.Launch.Ready || len(engine.calls) != 0 || len(engine.observed) != 1 {
				t.Fatal("drifted identity or publication passed the HTTP gate")
			}
		})
	}
}
