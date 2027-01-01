package runtime

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"xirang/backend/internal/backupasset/recovery"
	"xirang/backend/internal/backupasset/recoverytarget"
	"xirang/backend/internal/task"
)

func TestRecoveryBatchLiveAndRetiredVolumes(t *testing.T) {
	expected := []string{".xirang-volumes/data", ".xirang-volumes/pg"}
	live, pg := expected[:1], expected[1:]
	if !matchedRecoveryVolumes(expected, live, pg, true) || !matchedRecoveryVolumes(expected, expected, nil, false) {
		t.Fatal("fully accounted mounts rejected")
	}
	if matchedRecoveryVolumes(expected, live, pg, false) || matchedRecoveryVolumes(expected, live, live, true) || matchedRecoveryVolumes(expected, live, nil, true) || matchedRecoveryVolumes(nil, nil, nil, true) {
		t.Fatal("missing or unverified volume accepted")
	}
}

func TestRecoveryBatchRepositoryDigestBinding(t *testing.T) {
	job := strings.Repeat("a", 32)
	id := strings.Repeat("b", 64)
	view := GuidedRecoveryDeliveryView{JobID: job, ProjectName: "xirang-" + job, DatabaseStatus: "not_requested", Services: []GuidedRecoveryServiceView{{Name: "cache", ContainerID: id}}}
	for _, repo := range []string{"redis", "valkey/valkey", "nginx"} {
		digest := repo + "@sha256:" + strings.Repeat("d", 64)
		svc := recoverytarget.LaunchServiceEvidence{Service: "cache", ContainerID: id, ImageID: "sha256:" + strings.Repeat("c", 64), Metadata: &recoverytarget.LaunchServiceMetadata{Image: "docker.io/" + repo + ":latest"}, Started: new(true), RepositoryDigest: digest}
		app := recovery.GuidedLaunchEffectReceipt{Effect: recovery.GuidedLaunchEffect{Kind: recovery.GuidedLaunchComposeUp}, ProjectName: view.ProjectName, ServicesEvidence: []recoverytarget.LaunchServiceEvidence{svc}}
		evidence, err := bindFollowupServices(view, "/srv/app", app, nil)
		if err != nil || evidence.ServiceRepositoryDigests["cache"] != digest {
			t.Fatal("authenticated origin lost", err)
		}
		for _, invalid := range []string{"private/" + digest, repo + "@sha256:not-an-id", repo + ":latest"} {
			app.ServicesEvidence[0].RepositoryDigest = invalid
			if _, err := bindFollowupServices(view, "/srv/app", app, nil); !errors.Is(err, task.ErrFollowupScope) {
				t.Fatal("unrelated digest bound")
			}
		}
	}
}

func TestRecoveryBatchImportLineage(t *testing.T) {
	job := strings.Repeat("1", 32)
	a, b := strings.Repeat("a", 64), strings.Repeat("b", 64)
	image := "sha256:" + strings.Repeat("c", 64)
	view := GuidedRecoveryDeliveryView{JobID: job, ProjectName: "xirang-" + job, DatabaseStatus: "imported", Services: []GuidedRecoveryServiceView{{Name: "pg1", ContainerID: a}, {Name: "pg2", ContainerID: b}}}
	launch := recovery.GuidedLaunchEffectReceipt{Effect: recovery.GuidedLaunchEffect{Kind: recovery.GuidedLaunchComposeUp}, ProjectName: view.ProjectName, ServicesEvidence: []recoverytarget.LaunchServiceEvidence{{Service: "pg1", ContainerID: a, ImageID: image, Started: new(true)}, {Service: "pg2", ContainerID: b, ImageID: image, Started: new(true)}}}
	pg := recovery.GuidedLaunchEffectReceipt{PGContainers: []string{a, b, a}, PGImported: []string{strings.Repeat("5", 64), strings.Repeat("3", 64), strings.Repeat("2", 64)}}
	e, err := bindFollowupServices(view, "/srv/restored", launch, &pg)
	if err != nil || !slices.Equal(e.PGDigests["pg1"], []string{pg.PGImported[0], pg.PGImported[2]}) || !slices.Equal(e.PGDigests["pg2"], pg.PGImported[1:2]) || e.ServiceImages["pg2"] != image {
		t.Fatal("import ownership or order changed", err)
	}
	reject := func() {
		t.Helper()
		if _, err := bindFollowupServices(view, "/srv/restored", launch, &pg); !errors.Is(err, task.ErrFollowupScope) {
			t.Fatal("foreign service accepted", err)
		}
	}
	pg.PGContainers[1] = strings.Repeat("d", 64)
	reject()
	pg.PGContainers[1] = b
	launch.ServicesEvidence[0].ImageID = "postgres:latest"
	reject()
	launch.ServicesEvidence[0].ImageID = image
	launch.ServicesEvidence[1].Started = nil
	reject()
}
