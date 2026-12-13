package recovery

import (
	"strings"
	"testing"
	"time"

	"xirang/backend/internal/backupasset/recoverytarget"
)

func TestGuidedObservedServicesRequiresConfirmedLineage(t *testing.T) {
	digest := func(c string) string { return strings.Repeat(c, 64) }
	image, network, container := "sha256:"+digest("a"), digest("b"), digest("c")
	binds := []recoverytarget.Identity{}
	receipts := guidedReceipts{Effects: []GuidedLaunchEffectReceipt{
		{Effect: GuidedLaunchEffect{Kind: GuidedLaunchResolveImage, Service: "app", EffectID: digest("1")}, ResourceID: image},
		{Effect: GuidedLaunchEffect{Kind: GuidedLaunchCreateNetwork, Service: "network", EffectID: digest("2")}, ResourceID: network},
		{Effect: GuidedLaunchEffect{Kind: GuidedLaunchCreateContainer, Service: "app", EffectID: digest("3"), ImageID: image, NetworkID: network}, ResourceID: container, BindIdentities: binds, ProbePort: &recoverytarget.ProbePort{HostPort: 3001, ContainerPort: 3001, Protocol: "tcp"}},
		{Effect: GuidedLaunchEffect{Kind: GuidedLaunchStart, Service: "app", EffectID: digest("4"), ContainerID: container, BindIdentities: binds}, ResourceID: container},
	}}
	services, err := guidedObservedServices(receipts, "job", "checking")
	if err != nil || len(services) != 1 || services[0].ContainerID != container || services[0].ImageID != image || services[0].NetworkID != network || services[0].ProbePort == nil {
		t.Fatalf("confirmed service: %+v, %v", services, err)
	}
	if _, err := guidedObservedServices(receipts, "job", "failed"); err == nil {
		t.Fatal("legacy receipt outside checking cannot prove startup")
	}
	receipts.Effects[3].Started = new(false)
	if _, err := guidedObservedServices(receipts, "job", "checking"); err == nil {
		t.Fatal("not-running receipt cannot prove startup")
	}
	receipts.Effects[3].Started = new(true)
	if _, err := guidedObservedServices(receipts, "job", "failed"); err != nil {
		t.Fatalf("confirmed startup in terminal job: %v", err)
	}
	cases := []struct {
		name   string
		change func(*guidedReceipts)
	}{
		{"missing start receipt", func(r *guidedReceipts) { r.Effects = r.Effects[:3] }},
		{"wrong container", func(r *guidedReceipts) { r.Effects[3].ResourceID = digest("d") }},
		{"wrong image lineage", func(r *guidedReceipts) { r.Effects[2].Effect.ImageID = "sha256:" + digest("d") }},
		{"duplicate start", func(r *guidedReceipts) { r.Effects = append(r.Effects, r.Effects[3]) }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			altered := receipts
			altered.Effects = append([]GuidedLaunchEffectReceipt(nil), receipts.Effects...)
			tc.change(&altered)
			if _, err := guidedObservedServices(altered, "job", "checking"); err == nil {
				t.Fatal("accepted incomplete or inconsistent startup evidence")
			}
		})
	}
}

func TestGuidedObservedServicesRequiresConfirmedComposeReceipt(t *testing.T) {
	jobID := strings.Repeat("1", 32)
	receipt := GuidedLaunchEffectReceipt{
		Effect:           GuidedLaunchEffect{Kind: GuidedLaunchComposeUp, EffectID: strings.Repeat("2", 64)},
		ProjectName:      "xirang-" + jobID,
		ServicesEvidence: []recoverytarget.LaunchServiceEvidence{{Service: "app", ContainerID: strings.Repeat("3", 64), ImageID: "sha256:" + strings.Repeat("4", 64), NetworkID: strings.Repeat("5", 64)}},
	}
	receipts := guidedReceipts{Management: "compose", Effects: []GuidedLaunchEffectReceipt{receipt}}
	services, err := guidedObservedServices(receipts, jobID, "checking")
	if err != nil || len(services) != 1 || services[0].ContainerID != receipt.ServicesEvidence[0].ContainerID {
		t.Fatalf("confirmed compose service: %+v, %v", services, err)
	}
	receipts.PendingEffect = &receipt.Effect
	if _, err := guidedObservedServices(receipts, jobID, "checking"); err == nil {
		t.Fatal("accepted an unresolved compose effect")
	}
	receipts.PendingEffect = nil
	receipts.Effects[0].ProjectName = "xirang-another-job"
	if _, err := guidedObservedServices(receipts, jobID, "checking"); err == nil {
		t.Fatal("accepted another project's receipt")
	}
}

func TestGuidedRecordedPortsDistinguishesUnknownAndEmpty(t *testing.T) {
	if guidedRecordedPorts(nil) != nil || guidedRecordedPorts(&recoverytarget.LaunchServiceMetadata{}) != nil {
		t.Fatal("missing port evidence was treated as an empty set")
	}
	metadata := &recoverytarget.LaunchServiceMetadata{Image: "louislam/uptime-kuma:1", Ports: []recoverytarget.LaunchPort{}, Mounts: []recoverytarget.LaunchMount{}}
	ports := guidedRecordedPorts(metadata)
	if ports == nil || *ports == nil || len(*ports) != 0 {
		t.Fatal("confirmed empty port set was lost")
	}
	metadata.Ports = []recoverytarget.LaunchPort{{HostPort: 3001, ContainerPort: 3001, Protocol: "tcp"}}
	ports = guidedRecordedPorts(metadata)
	if ports == nil || len(*ports) != 1 || (*ports)[0].HostPort != 3001 {
		t.Fatal("recorded binding was lost")
	}
}

func TestGuidedRunningReadinessRequiresMatchingEvidence(t *testing.T) {
	ports := []recoverytarget.LaunchPort{}
	command := recoverytarget.LaunchCommand{Service: "app", ContainerID: "container", Ports: &ports}
	result := &recoverytarget.LaunchResult{ObjectID: "container", Ready: true}
	if !guidedRunningReady(result, command, false) {
		t.Fatal("non-Kuma service with confirmed ports should be ready")
	}
	if guidedRunningReady(result, command, true) {
		t.Fatal("Kuma without HTTP evidence cannot be ready")
	}
	command.ProbePort = &recoverytarget.ProbePort{HostPort: 3001, ContainerPort: 3001, Protocol: "tcp"}
	if !guidedRunningReady(result, command, true) {
		t.Fatal("Kuma with confirmed HTTP and ports should be ready")
	}
	command.Ports = nil
	if guidedRunningReady(result, command, false) || guidedRunningReady(result, command, true) {
		t.Fatal("missing historical port evidence cannot be ready")
	}
	command.Ports = &ports
	result.ObjectID = "another-container"
	if guidedRunningReady(result, command, false) {
		t.Fatal("different container cannot be ready")
	}
}

func TestGuidedRequiresHTTPUsesRecordedImage(t *testing.T) {
	command := recoverytarget.LaunchCommand{Service: "app", ContainerID: "container"}
	metadata := &recoverytarget.LaunchServiceMetadata{Image: "louislam/uptime-kuma:1"}
	receipts := guidedReceipts{Effects: []GuidedLaunchEffectReceipt{{Effect: GuidedLaunchEffect{Kind: GuidedLaunchCreateContainer, Service: "app"}, ResourceID: "container", ServiceMetadata: metadata}}}
	if !guidedRequiresHTTP(receipts, command) {
		t.Fatal("Kuma requires HTTP")
	}
	metadata.Image = "nginx:latest"
	if guidedRequiresHTTP(receipts, command) {
		t.Fatal("ordinary image should not require HTTP")
	}
	metadata.Image = "louislam/uptime-kuma:1"
	receipts.Effects[0].ResourceID = "other"
	if guidedRequiresHTTP(receipts, command) {
		t.Fatal("another container's image must not select the probe")
	}
	receipts.Effects = []GuidedLaunchEffectReceipt{{Effect: GuidedLaunchEffect{Kind: GuidedLaunchComposeUp}, ServicesEvidence: []recoverytarget.LaunchServiceEvidence{{Service: "app", ContainerID: "container", Metadata: metadata}}}}
	if !guidedRequiresHTTP(receipts, command) {
		t.Fatal("Compose Kuma requires HTTP")
	}
}

func TestGuidedObservationAllowsOnlyDiagnosticReceiptChanges(t *testing.T) {
	before := guidedObservationSnapshot{receipts: guidedReceipts{Version: 1, IntentDigest: "intent"}}
	after := before
	after.receipts.Progress = &GuidedProgress{Stage: "checking"}
	after.receipts.LastCheck = &GuidedLastCheck{CheckedAt: time.Now(), Status: "unknown"}
	if !guidedObservationSame(before, after, true) {
		t.Fatal("diagnostic update invalidated observation")
	}
	after.receipts.IntentDigest = "different"
	if guidedObservationSame(before, after, true) {
		t.Fatal("accepted changed authoritative receipt")
	}
}
