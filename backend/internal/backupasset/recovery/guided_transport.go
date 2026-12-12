package recovery

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"time"

	"xirang/backend/internal/backupasset/recoverydocker"
	"xirang/backend/internal/backupasset/recoveryhelpertransport"
	"xirang/backend/internal/backupasset/recoverytarget"

	"golang.org/x/crypto/ssh"
)

// createGuidedDirectWorkspace owns the dedicated SSH client. The authorization
// callback is checked before staging and again immediately before helper exec.
func createGuidedDirectWorkspace(ctx context.Context, client *ssh.Client, parent, leaf string, expected recoverytarget.Identity, jobID string, marker []byte, beforeStart func(context.Context) error) error {
	if client == nil {
		return ErrRecoveryTargetUnavailable
	}
	defer func() { _ = client.Close() }()
	if beforeStart == nil {
		return ErrRecoveryTargetUnavailable
	}
	ctx, cancel := context.WithTimeout(ctx, guidedCommandTimeout)
	defer cancel()
	wire := recoverytarget.Request{Version: recoverytarget.SchemaVersion, Operation: "create_workspace", JobID: jobID,
		Root: parent, Name: leaf, DirectParent: &expected, WorkspaceMarker: marker}
	frame, err := recoveryhelpertransport.Prepare(wire)
	if err != nil {
		return ErrRecoveryTargetUnavailable
	}
	actual, _, _, err := probeGuidedDirectSSH(ctx, client, parent, leaf, true)
	if err != nil {
		return err
	}
	if actual != expected {
		return ErrRecoveryTargetChanged
	}
	if err := beforeStart(ctx); err != nil {
		return err
	}
	staged, err := recoveryhelpertransport.Stage(ctx, client, frame)
	if err != nil {
		return ErrRecoveryTargetUnavailable
	}
	defer func() {
		closeCtx, closeCancel := context.WithTimeout(context.Background(), guidedCloseTimeout)
		defer closeCancel()
		_ = staged.Close(closeCtx)
	}()
	data, err := staged.Run(ctx, frame, beforeStart)
	if err != nil {
		if errors.Is(err, recoveryhelpertransport.ErrNotStarted) {
			return ErrRecoveryTargetUnavailable
		}
		return ErrGuidedDeliveryUnknown
	}
	var result recoverytarget.Response
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	var extra any
	if len(data) > recoveryhelpertransport.MaxResponseBytes || decoder.Decode(&result) != nil || decoder.Decode(&extra) != io.EOF ||
		result != (recoverytarget.Response{Version: recoverytarget.SchemaVersion, Outcome: result.Outcome}) {
		staged.Invalidate()
		return ErrGuidedDeliveryUnknown
	}
	switch result.Outcome {
	case recoverytarget.Ready:
		return nil
	case recoverytarget.Conflict:
		return ErrRecoveryTargetChanged
	case recoverytarget.Unavailable, recoverytarget.InvalidRequest:
		return ErrRecoveryTargetUnavailable
	default:
		staged.Invalidate()
		return ErrGuidedDeliveryUnknown
	}
}

// NewProductionGuidedDelivery reuses the Recovery-owned target's authenticated
// session factory. Connection addresses and credentials never come from a delivery request.
func NewProductionGuidedDelivery(target TargetPort) (GuidedDeliveryPort, error) {
	concrete, ok := target.(*recoverySFTPTarget)
	if !ok || concrete == nil || concrete.sessions == nil {
		return nil, ErrRecoveryTargetUnavailable
	}
	return &guidedTransport{open: func(ctx context.Context, permit GuidedDeliveryPermit, request GuidedDeliveryRequest, frame recoveryhelpertransport.Frame, operation string) (guidedHelper, error) {
		binding := recoveryTargetSessionBinding{PlanID: request.PlanID, PlanBindingDigest: request.PlanBindingDigest,
			NodeID: request.NodeID, NodeRevision: request.NodeRevision, CredentialRevision: request.CredentialRevision,
			RootID: request.RootID, RootRevision: request.RootRevision, RootLocator: request.RootLocator, RootLocatorDigest: request.RootLocatorDigest}
		if request.Direct {
			binding.Direct, binding.DirectLeaf = true, request.Name
			binding.ParentDevice, binding.ParentInode, binding.ParentMountID = request.ExpectedParent.Device, request.ExpectedParent.Inode, request.ExpectedParent.MountID
		}
		binding.bindingDigest = binding.digest()
		if !binding.valid() || permit.Validate(ctx, request) != nil {
			return nil, GuidedDeliveryFailure{Code: "unavailable"}
		}
		session, err := concrete.sessions.Open(withoutGuidedTransport(ctx), binding, TargetPurposeWrite, request.JobID)
		if err != nil {
			return nil, GuidedDeliveryFailure{Code: "unavailable"}
		}
		if permit.Validate(ctx, request) != nil {
			_ = session.Close()
			return nil, GuidedDeliveryFailure{Code: "unavailable"}
		}
		if request.Direct {
			identity, _, _, probeErr := probeGuidedDirectSSH(ctx, session.sshClient, request.RootLocator, request.Name, operation != "launch")
			if probeErr != nil || identity != request.ExpectedParent || permit.Validate(ctx, request) != nil {
				_ = session.Close()
				return nil, GuidedDeliveryFailure{Code: "unavailable"}
			}
		}
		staged, err := recoveryhelpertransport.Stage(ctx, session.sshClient, frame)
		if err != nil {
			_ = session.Close()
			return nil, GuidedDeliveryFailure{Code: "unavailable"}
		}
		return &productionGuidedHelper{staged: staged, session: session}, nil
	}}, nil
}

type guidedHelper interface {
	Run(context.Context, recoveryhelpertransport.Frame, recoverytarget.Request, func(context.Context) error) ([]byte, error)
	Invalidate()
	Close(context.Context)
}

type productionGuidedHelper struct {
	staged  *recoveryhelpertransport.Staged
	session *recoveryTargetSession
}

func (helper *productionGuidedHelper) Run(ctx context.Context, frame recoveryhelpertransport.Frame, _ recoverytarget.Request, beforeStart func(context.Context) error) ([]byte, error) {
	return helper.staged.Run(ctx, frame, beforeStart)
}
func (helper *productionGuidedHelper) Invalidate() { helper.staged.Invalidate() }
func (helper *productionGuidedHelper) Close(ctx context.Context) {
	_ = helper.staged.Close(ctx)
	_ = helper.session.Close()
}

type guidedTransport struct {
	open func(context.Context, GuidedDeliveryPermit, GuidedDeliveryRequest, recoveryhelpertransport.Frame, string) (guidedHelper, error)
}

// A single launch may contain multiple bounded image pulls. Each command has
// its own deadline; the claim's permit remains authoritative at every dispatch.
const guidedSessionTimeout = 4 * time.Hour
const guidedCommandTimeout = 5 * time.Minute
const guidedCloseTimeout = 10 * time.Second
const guidedReadinessTimeout = 40 * time.Second
const guidedReadinessInitialDelay = 250 * time.Millisecond
const guidedReadinessMaxDelay = 2 * time.Second

func guidedFrame(request GuidedDeliveryRequest, operation string) recoverytarget.Request {
	wire := recoverytarget.Request{Version: recoverytarget.SchemaVersion, Operation: operation, JobID: request.JobID,
		Root: request.RootLocator, Parent: request.Parent, Name: request.Name}
	if request.Direct {
		wire.DirectParent = &request.ExpectedParent
	}
	return wire
}

func guidedOpen(ctx context.Context, transport *guidedTransport, permit GuidedDeliveryPermit, request GuidedDeliveryRequest, frame recoveryhelpertransport.Frame, operation string) (guidedHelper, error) {
	if transport == nil || transport.open == nil || permit.Validate(ctx, request) != nil {
		return nil, GuidedDeliveryFailure{Code: "unavailable"}
	}
	helper, err := transport.open(ctx, permit, request, frame, operation)
	if err != nil || helper == nil {
		return nil, GuidedDeliveryFailure{Code: "unavailable"}
	}
	return helper, nil
}

func guidedClose(helper guidedHelper, resultErr *error) {
	if *resultErr != nil {
		_, unknown := guidedFailureCode(*resultErr)
		if unknown {
			helper.Invalidate()
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), guidedCloseTimeout)
	defer cancel()
	helper.Close(ctx)
}

func guidedRun(ctx context.Context, helper guidedHelper, permit GuidedDeliveryPermit, request GuidedDeliveryRequest, frame recoveryhelpertransport.Frame, wire recoverytarget.Request) (recoverytarget.Response, error) {
	if permit.Validate(ctx, request) != nil {
		return recoverytarget.Response{}, GuidedDeliveryFailure{Code: "unavailable"}
	}
	commandCtx, cancel := context.WithTimeout(ctx, guidedCommandTimeout)
	defer cancel()
	data, err := helper.Run(commandCtx, frame, wire, func(ctx context.Context) error { return permit.Validate(ctx, request) })
	if err != nil {
		if errors.Is(err, recoveryhelpertransport.ErrNotStarted) {
			return recoverytarget.Response{}, GuidedDeliveryFailure{Code: "unavailable"}
		}
		return recoverytarget.Response{}, ErrGuidedDeliveryUnknown
	}
	var response recoverytarget.Response
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	var extra any
	if len(data) > recoveryhelpertransport.MaxResponseBytes || decoder.Decode(&response) != nil || decoder.Decode(&extra) != io.EOF || response.Version != recoverytarget.SchemaVersion {
		return recoverytarget.Response{}, ErrGuidedDeliveryUnknown
	}
	switch response.Outcome {
	case recoverytarget.Conflict:
		return response, GuidedDeliveryFailure{Code: "conflict"}
	case recoverytarget.SourceDrift:
		return response, GuidedDeliveryFailure{Code: "source_drift"}
	case recoverytarget.Unavailable:
		return response, GuidedDeliveryFailure{Code: "unavailable"}
	case recoverytarget.InvalidRequest:
		return response, GuidedDeliveryFailure{Code: "invalid_request"}
	case recoverytarget.Unknown:
		return response, ErrGuidedDeliveryUnknown
	case recoverytarget.Ready, recoverytarget.Prepared, recoverytarget.Published:
		return response, nil
	default:
		return recoverytarget.Response{}, ErrGuidedDeliveryUnknown
	}
}

func guidedPrepareFrame(wire recoverytarget.Request) (recoveryhelpertransport.Frame, error) {
	frame, err := recoveryhelpertransport.Prepare(wire)
	if err != nil {
		return frame, GuidedDeliveryFailure{Code: "invalid_request"}
	}
	return frame, nil
}

func (transport *guidedTransport) Inspect(ctx context.Context, permit GuidedDeliveryPermit, request GuidedDeliveryRequest) (result GuidedDeliveryInspection, resultErr error) {
	wire := guidedFrame(request, "inspect")
	frame, err := guidedPrepareFrame(wire)
	if err != nil {
		return GuidedDeliveryInspection{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, guidedCommandTimeout)
	defer cancel()
	helper, err := guidedOpen(ctx, transport, permit, request, frame, wire.Operation)
	if err != nil {
		return GuidedDeliveryInspection{}, err
	}
	defer guidedClose(helper, &resultErr)
	response, err := guidedRun(ctx, helper, permit, request, frame, wire)
	if err != nil {
		return GuidedDeliveryInspection{}, err
	}
	if response.Outcome != recoverytarget.Ready || response.Identity == nil || response.AvailableBytes == nil ||
		response.PayloadIdentity != nil || response.PublishedIdentity != nil || response.Launch != nil || response.ItemCount != 0 || response.LogicalBytes != 0 {
		return GuidedDeliveryInspection{}, ErrGuidedDeliveryUnknown
	}
	inspection := GuidedDeliveryInspection{Identity: *response.Identity, AvailableBytes: *response.AvailableBytes}
	if !guidedInspectionValid(inspection) || inspection.Identity.Root.Device != inspection.Identity.Parent.Device || inspection.Identity.Root.MountID != inspection.Identity.Parent.MountID ||
		(request.Direct && (inspection.Identity.Root != request.ExpectedParent || inspection.Identity.Parent != request.ExpectedParent)) {
		return GuidedDeliveryInspection{}, ErrGuidedDeliveryUnknown
	}
	return inspection, nil
}

func (transport *guidedTransport) Prepare(ctx context.Context, permit GuidedDeliveryPermit, request GuidedDeliveryRequest, inspection GuidedDeliveryInspection, marker string, expected *GuidedPayloadReceipt) (result GuidedPayloadReceipt, resultErr error) {
	wire := guidedFrame(request, "prepare")
	wire.Expected, wire.ExpectedWorkspaceMarkerSHA256 = &inspection.Identity, marker
	if expected != nil {
		if expected.MarkerSHA256 != marker || !guidedIdentityValid(expected.Identity) {
			return GuidedPayloadReceipt{}, GuidedDeliveryFailure{Code: "invalid_request"}
		}
		wire.ExpectedPayloadIdentity = &expected.Identity
	}
	frame, err := guidedPrepareFrame(wire)
	if err != nil {
		return GuidedPayloadReceipt{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, guidedCommandTimeout)
	defer cancel()
	helper, err := guidedOpen(ctx, transport, permit, request, frame, wire.Operation)
	if err != nil {
		return GuidedPayloadReceipt{}, err
	}
	defer guidedClose(helper, &resultErr)
	response, err := guidedRun(ctx, helper, permit, request, frame, wire)
	if err != nil {
		return GuidedPayloadReceipt{}, err
	}
	if response.Outcome != recoverytarget.Prepared || response.PayloadIdentity == nil || !guidedIdentityValid(*response.PayloadIdentity) ||
		(expected != nil && *response.PayloadIdentity != expected.Identity) ||
		response.PayloadIdentity.Device != inspection.Identity.Root.Device || response.PayloadIdentity.MountID != inspection.Identity.Root.MountID ||
		response.Identity != nil || response.AvailableBytes != nil || response.PublishedIdentity != nil || response.Launch != nil || response.ItemCount != 0 || response.LogicalBytes != 0 {
		return GuidedPayloadReceipt{}, ErrGuidedDeliveryUnknown
	}
	return GuidedPayloadReceipt{Identity: *response.PayloadIdentity, MarkerSHA256: marker}, nil
}

func (transport *guidedTransport) Publish(ctx context.Context, permit GuidedDeliveryPermit, request GuidedDeliveryRequest, inspection GuidedDeliveryInspection, payload GuidedPayloadReceipt, items []recoverytarget.Item) (result GuidedPublicationReceipt, resultErr error) {
	wire := guidedFrame(request, "publish")
	wire.Expected, wire.ExpectedWorkspaceMarkerSHA256, wire.ExpectedPayloadIdentity, wire.Items = &inspection.Identity, payload.MarkerSHA256, &payload.Identity, items
	frame, err := guidedPrepareFrame(wire)
	if err != nil {
		return GuidedPublicationReceipt{}, err
	}
	count, size, err := guidedManifestTotals(items)
	if err != nil {
		return GuidedPublicationReceipt{}, GuidedDeliveryFailure{Code: "invalid_request"}
	}
	ctx, cancel := context.WithTimeout(ctx, guidedCommandTimeout)
	defer cancel()
	helper, err := guidedOpen(ctx, transport, permit, request, frame, wire.Operation)
	if err != nil {
		return GuidedPublicationReceipt{}, err
	}
	defer guidedClose(helper, &resultErr)
	response, err := guidedRun(ctx, helper, permit, request, frame, wire)
	if err != nil {
		return GuidedPublicationReceipt{}, err
	}
	if response.Outcome != recoverytarget.Published || response.PublishedIdentity == nil || *response.PublishedIdentity != payload.Identity ||
		response.ItemCount != count || response.LogicalBytes != size || response.Identity != nil || response.AvailableBytes != nil || response.PayloadIdentity != nil || response.Launch != nil {
		return GuidedPublicationReceipt{}, ErrGuidedDeliveryUnknown
	}
	return GuidedPublicationReceipt{Identity: *response.PublishedIdentity, ItemCount: count, LogicalBytes: size}, nil
}

func guidedLaunchServiceValid(service string) bool {
	if len(service) == 0 || len(service) > 255 {
		return false
	}
	for i, c := range service {
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' {
			continue
		}
		if i > 0 && (c == '_' || c == '-' || c == '.') {
			continue
		}
		return false
	}
	return true
}

func guidedLaunchResult(response recoverytarget.Response) (*recoverytarget.LaunchResult, error) {
	if response.Outcome != recoverytarget.Ready || response.Launch == nil || response.Identity != nil || response.AvailableBytes != nil ||
		response.PayloadIdentity != nil || response.PublishedIdentity != nil || response.ItemCount != 0 || response.LogicalBytes != 0 {
		return nil, ErrGuidedDeliveryUnknown
	}
	result := response.Launch
	switch result.Status {
	case recoverydocker.OK, recoverydocker.Running, recoverydocker.NotRunning, recoverydocker.NotReady:
		return result, nil
	case recoverydocker.Conflict:
		return nil, GuidedDeliveryFailure{Code: "conflict"}
	case recoverydocker.Rejected:
		return nil, GuidedDeliveryFailure{Code: "launch_failed"}
	case recoverydocker.Unavailable:
		return result, GuidedDeliveryFailure{Code: "unavailable"}
	default:
		return nil, ErrGuidedDeliveryUnknown
	}
}

func guidedObjectID(id string, image bool) bool {
	if image {
		if !strings.HasPrefix(id, "sha256:") {
			return false
		}
		id = strings.TrimPrefix(id, "sha256:")
	}
	return validDigest(id)
}

func (transport *guidedTransport) Launch(ctx context.Context, permit GuidedDeliveryPermit, request GuidedDeliveryRequest, inspection GuidedDeliveryInspection, publication GuidedPublicationReceipt, items []recoverytarget.Item, callbacks GuidedLaunchCallbacks) (outcome GuidedLaunchOutcome, resultErr error) {
	if callbacks.BeginEffect == nil || callbacks.RecordReceipt == nil || callbacks.BeginChecking == nil || !validDigest(request.LaunchManifestDigest) {
		return GuidedLaunchOutcome{}, GuidedDeliveryFailure{Code: "invalid_request"}
	}
	count, size, err := guidedManifestTotals(items)
	if err != nil || count != publication.ItemCount || size != publication.LogicalBytes {
		return GuidedLaunchOutcome{}, GuidedDeliveryFailure{Code: "invalid_request"}
	}
	wire := guidedFrame(request, "launch")
	wire.Expected, wire.ExpectedPublishedIdentity, wire.Items = &inspection.Identity, &publication.Identity, items
	wire.Launch = &recoverytarget.LaunchCommand{Action: "describe", ManifestSHA256: request.LaunchManifestDigest}
	frame, err := guidedPrepareFrame(wire)
	if err != nil {
		return GuidedLaunchOutcome{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, guidedSessionTimeout)
	defer cancel()
	helper, err := guidedOpen(ctx, transport, permit, request, frame, wire.Operation)
	if err != nil {
		return GuidedLaunchOutcome{}, err
	}
	defer guidedClose(helper, &resultErr)
	dispatch := func(frame recoveryhelpertransport.Frame, command recoverytarget.LaunchCommand) (*recoverytarget.LaunchResult, error) {
		wire.Launch = &command
		response, err := guidedRun(ctx, helper, permit, request, frame, wire)
		if err != nil {
			return nil, err
		}
		return guidedLaunchResult(response)
	}
	description, err := dispatch(frame, *wire.Launch)
	if err != nil {
		return GuidedLaunchOutcome{}, err
	}
	if description.Status != recoverydocker.OK || description.ObjectID != "" || description.Ready || description.BindIdentities != nil || len(description.Services) == 0 || len(description.Services) > 128 {
		return GuidedLaunchOutcome{}, ErrGuidedDeliveryUnknown
	}
	seen := make(map[string]bool, len(description.Services))
	for _, name := range description.Services {
		if !guidedLaunchServiceValid(name) || seen[name] {
			return GuidedLaunchOutcome{}, ErrGuidedDeliveryUnknown
		}
		seen[name] = true
	}
	bindings := make(map[string][]recoverytarget.Identity, len(description.Services))
	effect := func(command recoverytarget.LaunchCommand, lane string, image bool, expectedID string) (string, error) {
		wire.Launch = &command
		frame, err := guidedPrepareFrame(wire)
		if err != nil {
			return "", err
		}
		entry := GuidedLaunchEffect{Kind: GuidedLaunchEffectKind(command.Action), Service: lane,
			ImageID: command.ImageID, NetworkID: command.NetworkID, ContainerID: command.ContainerID,
			EffectID: framedDigest("xirang/recovery/guided-launch-effect/v1", request.IntentDigest, request.JobID, command.Action, lane)}
		if command.Action == "start" && command.BindIdentities != nil {
			entry.BindIdentities = *command.BindIdentities
		}
		if err := callbacks.BeginEffect(ctx, entry); err != nil {
			return "", err
		}
		result, err := dispatch(frame, command)
		if err != nil {
			return "", err
		}
		accepted := result.Status == recoverydocker.OK
		if command.Action == "start" {
			accepted = result.Status == recoverydocker.Running || result.Status == recoverydocker.NotRunning
		}
		if !accepted || result.Ready || len(result.Services) != 0 || !guidedObjectID(result.ObjectID, image) || expectedID != "" && result.ObjectID != expectedID || (command.Action == "create_container") != (result.BindIdentities != nil) {
			return "", ErrGuidedDeliveryUnknown
		}
		receipt := GuidedLaunchEffectReceipt{Effect: entry, ResourceID: result.ObjectID}
		if result.BindIdentities != nil {
			receipt.BindIdentities = *result.BindIdentities
			if receipt.BindIdentities == nil {
				return "", ErrGuidedDeliveryUnknown
			}
		}
		if err := callbacks.RecordReceipt(ctx, receipt); err != nil {
			return "", ErrGuidedDeliveryUnknown
		}
		if command.Action == "create_container" {
			bindings[lane] = receipt.BindIdentities
		}
		if command.Action == "start" && result.Status != recoverydocker.Running {
			return "", GuidedDeliveryFailure{Code: "launch_failed"}
		}
		return result.ObjectID, nil
	}
	base := func(action, service string) recoverytarget.LaunchCommand {
		return recoverytarget.LaunchCommand{Action: action, ManifestSHA256: request.LaunchManifestDigest, Service: service}
	}
	images := make(map[string]string, len(description.Services))
	containers := make(map[string]string, len(description.Services))
	for _, service := range description.Services {
		id, err := effect(base("resolve_image", service), service, true, "")
		if err != nil {
			return GuidedLaunchOutcome{}, err
		}
		images[service] = id
	}
	network, err := effect(base("create_network", ""), "network", false, "")
	if err != nil {
		return GuidedLaunchOutcome{}, err
	}
	for _, service := range description.Services {
		command := base("create_container", service)
		command.ImageID, command.NetworkID = images[service], network
		id, err := effect(command, service, false, "")
		if err != nil {
			return GuidedLaunchOutcome{}, err
		}
		containers[service] = id
	}
	for _, service := range description.Services {
		command := base("start", service)
		command.ContainerID = containers[service]
		binds := bindings[service]
		command.BindIdentities = &binds
		if _, err := effect(command, service, false, containers[service]); err != nil {
			return GuidedLaunchOutcome{}, err
		}
	}
	if err := callbacks.BeginChecking(ctx); err != nil {
		return GuidedLaunchOutcome{}, err
	}
	outcome = GuidedLaunchOutcome{ManifestDigest: request.LaunchManifestDigest, Services: make([]GuidedServiceReadiness, 0, len(description.Services))}
	readinessCtx, readinessCancel := context.WithTimeout(ctx, guidedReadinessTimeout)
	defer readinessCancel()
	for _, service := range description.Services {
		command := base("check", service)
		command.ImageID, command.NetworkID, command.ContainerID = images[service], network, containers[service]
		delay := guidedReadinessInitialDelay
		for {
			wire.Launch = &command
			frame, err := guidedPrepareFrame(wire)
			if err != nil {
				return GuidedLaunchOutcome{}, err
			}
			response, err := guidedRun(readinessCtx, helper, permit, request, frame, wire)
			if err != nil {
				return GuidedLaunchOutcome{}, err
			}
			result, err := guidedLaunchResult(response)
			if result == nil || (err != nil && result.Status != recoverydocker.Unavailable) {
				return GuidedLaunchOutcome{}, err
			}
			if result.BindIdentities != nil || len(result.Services) != 0 {
				return GuidedLaunchOutcome{}, ErrGuidedDeliveryUnknown
			}
			switch result.Status {
			case recoverydocker.Running, recoverydocker.NotRunning:
				if result.ObjectID != containers[service] || (result.Status != recoverydocker.Running && result.Ready) {
					return GuidedLaunchOutcome{}, ErrGuidedDeliveryUnknown
				}
			default:
				if result.ObjectID != "" || result.Ready {
					return GuidedLaunchOutcome{}, ErrGuidedDeliveryUnknown
				}
			}
			if result.Status == recoverydocker.Running && result.Ready {
				break
			}
			failure := error(GuidedDeliveryFailure{Code: "launch_failed"})
			if result.Status == recoverydocker.Unavailable {
				failure = err
			} else if result.Status != recoverydocker.NotReady {
				return GuidedLaunchOutcome{}, failure
			}
			timer := time.NewTimer(delay)
			select {
			case <-readinessCtx.Done():
				timer.Stop()
				return GuidedLaunchOutcome{}, failure
			case <-timer.C:
			}
			if delay < guidedReadinessMaxDelay {
				delay *= 2
				if delay > guidedReadinessMaxDelay {
					delay = guidedReadinessMaxDelay
				}
			}
		}
		outcome.Services = append(outcome.Services, GuidedServiceReadiness{Service: service, ContainerID: containers[service], Ready: true})
	}
	return outcome, nil
}
