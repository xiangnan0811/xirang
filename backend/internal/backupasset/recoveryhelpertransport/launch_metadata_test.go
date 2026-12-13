package recoveryhelpertransport

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"xirang/backend/internal/backupasset/recoverytarget"
)

func TestLaunchTransportsLargeAuthenticatedMetadata(t *testing.T) {
	endpoint, client := newEndpoint(t)
	mounts := make([]recoverytarget.LaunchMount, 256)
	for i := range mounts {
		mounts[i] = recoverytarget.LaunchMount{Source: "restored/" + strings.Repeat("long-segment/", 90) + fmt.Sprintf("data-%d", i), Target: fmt.Sprintf("/data/%d", i)}
	}
	response := recoverytarget.Response{Version: recoverytarget.SchemaVersion, Outcome: recoverytarget.Ready, Launch: &recoverytarget.LaunchResult{Status: "ok", ObjectID: strings.Repeat("c", 64), ServiceMetadata: &recoverytarget.LaunchServiceMetadata{Image: "example/app:1", Ports: []recoverytarget.LaunchPort{}, Mounts: mounts}}}
	encoded, err := json.Marshal(response)
	if err != nil {
		t.Fatal(err)
	}
	if len(encoded) <= 64<<10 || len(encoded) > MaxResponseBytes {
		t.Fatalf("unexpected metadata response size %d", len(encoded))
	}
	endpoint.response = string(encoded) + "\n"
	id := recoverytarget.Identity{Inode: 1, MountID: 1}
	request := Request{Version: recoverytarget.SchemaVersion, Operation: "launch", JobID: strings.Repeat("a", 32), Root: "/target", Name: "result", Expected: &recoverytarget.IdentitySet{Root: id, Parent: id}, ExpectedPublishedIdentity: &id, Items: []recoverytarget.Item{{Path: "", Type: "directory"}}, Launch: &recoverytarget.LaunchCommand{Action: "describe", ManifestSHA256: strings.Repeat("b", 64)}}
	frame, err := Prepare(request)
	if err != nil {
		t.Fatal(err)
	}
	st := stageFixture(t, client, frame)
	got, err := st.Run(testContext(t), frame, nil)
	if err != nil || string(got) != endpoint.response {
		t.Fatalf("metadata response was not preserved: %v", err)
	}
	if err := st.Close(testContext(t)); err != nil {
		t.Fatal(err)
	}
}
