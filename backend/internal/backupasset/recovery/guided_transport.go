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
	frame, err := guidedWorkspaceFrame(parent, leaf, expected, jobID, marker)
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
	return runGuidedDirectWorkspace(ctx, &productionGuidedHelper{staged: staged}, frame, beforeStart)
}

func guidedWorkspaceFrame(parent, leaf string, expected recoverytarget.Identity, jobID string, marker []byte) (recoveryhelpertransport.Frame, error) {
	wire := recoverytarget.Request{Version: recoverytarget.SchemaVersion, Operation: "create_workspace", JobID: jobID,
		Root: parent, Name: leaf, DirectParent: &expected, WorkspaceMarker: marker}
	return recoveryhelpertransport.Prepare(wire)
}

func runGuidedDirectWorkspace(ctx context.Context, helper guidedHelper, frame recoveryhelpertransport.Frame, beforeStart func(context.Context) error) error {
	data, err := helper.Run(ctx, frame, recoverytarget.Request{}, beforeStart)
	if err != nil {
		if errors.Is(err, recoveryhelpertransport.ErrNotStarted) {
			return ErrRecoveryTargetUnavailable
		}
		helper.Invalidate()
		return ErrGuidedDeliveryUnknown
	}
	var result recoverytarget.Response
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	var extra any
	if len(data) > recoveryhelpertransport.MaxResponseBytes || decoder.Decode(&result) != nil || decoder.Decode(&extra) != io.EOF ||
		result != (recoverytarget.Response{Version: recoverytarget.SchemaVersion, Outcome: result.Outcome}) {
		helper.Invalidate()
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
		helper.Invalidate()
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
		binding := guidedDeliveryBinding(request)
		if !binding.valid() {
			return nil, GuidedDeliveryFailure{Code: "unavailable"}
		}
		if owner, ok := ctx.Value(guidedClaimHelperKey{}).(*guidedClaimHelper); ok && request.Direct && request.NodeID != request.DatabaseNodeID {
			if request != owner.request {
				invalidateGuidedClaim(ctx)
				return nil, GuidedDeliveryFailure{Code: "unavailable"}
			}
			helper, err := owner.acquire(ctx, concrete.sessions, binding, request.JobID, frame, operation != "launch", func(ctx context.Context) error { return permit.Validate(ctx, request) })
			if err != nil {
				return nil, GuidedDeliveryFailure{Code: "unavailable"}
			}
			return helper, nil
		}
		purpose := TargetPurposeWrite
		if operation == "cleanup_workspace" {
			purpose = TargetPurposeCleanup
		}
		session, err := concrete.sessions.Open(withoutGuidedTransport(ctx), binding, purpose, request.JobID)
		if err != nil {
			return nil, GuidedDeliveryFailure{Code: "unavailable"}
		}
		if permit.Validate(ctx, request) != nil {
			_ = session.Close()
			return nil, GuidedDeliveryFailure{Code: "unavailable"}
		}
		if request.Direct {
			identity, _, _, probeErr := probeGuidedDirectSSH(ctx, session.sshClient, request.RootLocator, request.Name, operation != "launch" && operation != "cleanup_workspace")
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
	if helper.session != nil {
		_ = helper.session.Close()
	}
}

type guidedTransport struct {
	open func(context.Context, GuidedDeliveryPermit, GuidedDeliveryRequest, recoveryhelpertransport.Frame, string) (guidedHelper, error)
}

// A single launch may contain multiple bounded image pulls. Each command has
// its own deadline; the claim's permit remains authoritative at every dispatch.
const guidedSessionTimeout = 4 * time.Hour
const guidedCommandTimeout = 5 * time.Minute
const guidedCloseTimeout = 10 * time.Second
const guidedReadinessTimeout = 120 * time.Second
const guidedReadinessSettlementGrace = 20 * time.Second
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
	if transport == nil || transport.open == nil {
		return nil, GuidedDeliveryFailure{Code: "unavailable"}
	}
	if permit.Validate(ctx, request) != nil {
		invalidateGuidedClaim(ctx)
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
	return guidedRunBeforeStart(ctx, helper, permit, request, frame, wire, nil)
}

func guidedRunBeforeStart(ctx context.Context, helper guidedHelper, permit GuidedDeliveryPermit, request GuidedDeliveryRequest, frame recoveryhelpertransport.Frame, wire recoverytarget.Request, finalCheck func(context.Context) error) (recoverytarget.Response, error) {
	operation := wire.Operation
	if wire.Launch != nil {
		operation = wire.Launch.Action
	}
	if operation == "recheck" {
		operation = "check"
	}
	// Private helper actions have no schema-1 operation value. Keep the
	// stage and counters readable when the live tracker disappears.
	switch operation {
	case "pg_import", "pg_verify", "pg_network", "create_workspace", "cleanup_workspace":
		operation = ""
	}
	// Read-only checks still validate immediately before dispatch. Avoid a
	// second full remote authority observation in the same invocation.
	if wire.Operation != "recheck" && permit.Validate(ctx, request) != nil {
		invalidateBorrowedGuidedHelper(helper)
		return recoverytarget.Response{}, GuidedDeliveryFailure{Code: "unavailable"}
	}
	if opening, _ := ctx.Value(guidedOpeningKey{}).(*guidedOpening); opening != nil {
		// Drop the sealed observation before sending any command. In particular,
		// the launch session can outlive a large source catalog by many minutes.
		opening.observed = observedRecoveryAuthority{}
		ctx = context.WithValue(ctx, guidedOpeningKey{}, (*guidedOpening)(nil))
	}
	commandCtx, cancel := context.WithTimeout(ctx, guidedCommandTimeout)
	defer cancel()
	var validationErr error
	data, err := helper.Run(commandCtx, frame, wire, func(ctx context.Context) error {
		if wire.Operation == "recheck" {
			ctx = context.WithValue(ctx, guidedCheckingPermitKey{}, true)
		}
		if finalCheck != nil {
			ctx = context.WithValue(ctx, guidedPermitEvidenceKey{}, new(observedRecoveryAuthority))
		}
		if err := permit.Validate(ctx, request); err != nil {
			validationErr = err
			return err
		}
		if finalCheck != nil {
			if err := finalCheck(ctx); err != nil {
				validationErr = err
				return err
			}
		}
		guidedOperation(ctx, operation, operation == "check")
		return nil
	})
	if validationErr != nil {
		if wire.Operation == "recheck" && errors.Is(validationErr, errRecoveryTargetObservationExpired) &&
			errors.Is(err, recoveryhelpertransport.ErrNotStarted) && ctx.Err() == nil {
			return recoverytarget.Response{}, errRecoveryTargetObservationExpired
		}
		invalidateBorrowedGuidedHelper(helper)
	}
	if err != nil {
		if errors.Is(err, recoveryhelpertransport.ErrNotStarted) {
			return recoverytarget.Response{}, GuidedDeliveryFailure{Code: "unavailable"}
		}
		invalidateBorrowedGuidedHelper(helper)
		return recoverytarget.Response{}, ErrGuidedDeliveryUnknown
	}
	var response recoverytarget.Response
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	var extra any
	if len(data) > recoveryhelpertransport.MaxResponseBytes || decoder.Decode(&response) != nil || decoder.Decode(&extra) != io.EOF || response.Version != recoverytarget.SchemaVersion || (response.PGNetwork != nil && wire.Operation != "pg_network") {
		invalidateBorrowedGuidedHelper(helper)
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
		invalidateBorrowedGuidedHelper(helper)
		return response, ErrGuidedDeliveryUnknown
	case recoverytarget.Ready, recoverytarget.Prepared, recoverytarget.Published:
		return response, nil
	default:
		invalidateBorrowedGuidedHelper(helper)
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
	openingCtx := guidedOpeningContext(ctx)
	helper, err := guidedOpen(openingCtx, transport, permit, request, frame, wire.Operation)
	if err != nil {
		return GuidedDeliveryInspection{}, err
	}
	defer guidedClose(helper, &resultErr)
	response, err := guidedRun(openingCtx, helper, permit, request, frame, wire)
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
	openingCtx := guidedOpeningContext(ctx)
	helper, err := guidedOpen(openingCtx, transport, permit, request, frame, wire.Operation)
	if err != nil {
		return GuidedPayloadReceipt{}, err
	}
	defer guidedClose(helper, &resultErr)
	response, err := guidedRun(openingCtx, helper, permit, request, frame, wire)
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
	if err := recoverytarget.PrepareConfigPublication(&wire); err != nil {
		return GuidedPublicationReceipt{}, err
	}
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
	openingCtx := guidedOpeningContext(ctx)
	helper, err := guidedOpen(openingCtx, transport, permit, request, frame, wire.Operation)
	if err != nil {
		return GuidedPublicationReceipt{}, err
	}
	defer guidedClose(helper, &resultErr)
	response, err := guidedRun(openingCtx, helper, permit, request, frame, wire)
	if err != nil {
		return GuidedPublicationReceipt{}, err
	}
	if response.Outcome != recoverytarget.Published || response.PublishedIdentity == nil || *response.PublishedIdentity != payload.Identity ||
		response.ItemCount != count || response.LogicalBytes != size || response.Identity != nil || response.AvailableBytes != nil || response.PayloadIdentity != nil || response.Launch != nil {
		return GuidedPublicationReceipt{}, ErrGuidedDeliveryUnknown
	}
	return GuidedPublicationReceipt{Identity: *response.PublishedIdentity, ItemCount: count, LogicalBytes: size, FidelityLimited: &response.FidelityLimited}, nil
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

// Only the dispatch that received the refusal may settle its pending effect.
// A failed local receipt commit requires a locked read before classification.
type guidedEffectFailure struct {
	effect    GuidedLaunchEffect
	cause     error
	recording bool
}

func (f *guidedEffectFailure) Error() string { return f.cause.Error() }
func (f *guidedEffectFailure) Unwrap() error { return f.cause }

func guidedDispatchFailure(effect GuidedLaunchEffect, err error) error {
	if _, unknown := guidedFailureCode(err); unknown {
		return ErrGuidedDeliveryUnknown
	}
	return &guidedEffectFailure{effect: effect, cause: err}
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
	launchItems, err := recoverytarget.PrepareConfigLaunch(items)
	if err != nil {
		return GuidedLaunchOutcome{}, GuidedDeliveryFailure{Code: "source_drift"}
	}
	wire := guidedFrame(request, "launch")
	wire.Expected, wire.ExpectedPublishedIdentity, wire.Items = &inspection.Identity, &publication.Identity, launchItems
	wire.Launch = &recoverytarget.LaunchCommand{Action: "describe", ManifestSHA256: request.LaunchManifestDigest}
	if split := callbacks.split; split != nil {
		if request != split.x || request.Management != "compose" || !split.target.validPair() || !sameSplitImports(callbacks.pgImports, split.target.Imports) {
			return GuidedLaunchOutcome{}, ErrRecoveryWorkerFenceLost
		}
		wire.Launch.PGSplit = split.target.pgNetwork()
	} else if request.DatabaseNodeID != 0 {
		return GuidedLaunchOutcome{}, ErrRecoveryWorkerFenceLost
	}
	clusterOnly := request.Management == "postgres_cluster"
	if clusterOnly {
		imports := callbacks.pgImports
		if len(imports) != 1 || imports[0].Scope != "cluster" || imports[0].SHA256 != request.LaunchManifestDigest || imports[0].Service != "" || imports[0].Database != "" {
			return GuidedLaunchOutcome{}, GuidedDeliveryFailure{Code: "invalid_request"}
		}
		wire.Launch.Action, wire.Launch.PGImports = "pg_import", imports
	}
	frame, err := guidedPrepareFrame(wire)
	if err != nil {
		return GuidedLaunchOutcome{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, guidedSessionTimeout)
	defer cancel()
	openingCtx := guidedOpeningContext(ctx)
	helper, err := guidedOpen(openingCtx, transport, permit, request, frame, wire.Operation)
	if err != nil {
		return GuidedLaunchOutcome{}, err
	}
	defer guidedClose(helper, &resultErr)
	dispatch := func(frame recoveryhelpertransport.Frame, command recoverytarget.LaunchCommand) (*recoverytarget.LaunchResult, error) {
		wire.Launch = &command
		var finalCheck func(context.Context) error
		if split := callbacks.split; split != nil && command.Action == "compose_up" {
			finalCheck = func(ctx context.Context) error { return split.verifyTargets(ctx, publication, command.PGContainers) }
		}
		runCtx := ctx
		// Only describe immediately follows opening. Other frames follow an
		// effect transaction (including the legacy cluster-only import).
		if command.Action == "describe" {
			runCtx = openingCtx
		}
		response, err := guidedRunBeforeStart(runCtx, helper, permit, request, frame, wire, finalCheck)
		if err != nil {
			if response.Launch != nil || response.Identity != nil || response.AvailableBytes != nil || response.PayloadIdentity != nil || response.PublishedIdentity != nil || response.ItemCount != 0 || response.LogicalBytes != 0 || response.FidelityLimited {
				return nil, ErrGuidedDeliveryUnknown
			}
			return nil, err
		}
		if response.Launch != nil && response.Launch.PGIdentities != nil && (command.Action != "pg_verify" || response.Launch.Status != recoverydocker.OK) {
			return nil, ErrGuidedDeliveryUnknown
		}
		if command.Action != "pg_import" && response.Launch != nil && (response.Launch.PGImported != nil || response.Launch.PGContainers != nil) {
			return nil, ErrGuidedDeliveryUnknown
		}
		result, err := guidedLaunchResult(response)
		// Only an unambiguous negative response proves no import/start.
		// Never erase the dispatch on a contradictory partial receipt.
		if r := response.Launch; err != nil && r != nil && (r.PGImported != nil || r.PGContainers != nil || r.ObjectID != "" || r.Ready || r.ProjectName != "" || r.ServicesEvidence != nil || r.Services != nil || r.BindIdentities != nil || r.ServiceMetadata != nil || r.ProbePort != nil) {
			return nil, ErrGuidedDeliveryUnknown
		}
		if response.Launch != nil && response.Launch.PGRoleBlocked {
			if response.Launch.Status != recoverydocker.Rejected || len(command.PGImports) == 0 || !errors.Is(err, GuidedDeliveryFailure{Code: "launch_failed"}) || response.Launch.PGImported != nil || response.Launch.PGContainers != nil {
				return nil, ErrGuidedDeliveryUnknown
			}
			return nil, ErrGuidedPGRoleBlocked
		}
		return result, err
	}
	importDatabase := func(frame recoveryhelpertransport.Frame, pg recoverytarget.LaunchCommand) ([]string, error) {
		entry := guidedImportEffect(request.IntentDigest, pg.PGImports)
		if err := callbacks.BeginEffect(ctx, entry); err != nil {
			return nil, err
		}
		result, err := dispatch(frame, pg)
		if err != nil {
			return nil, guidedDispatchFailure(entry, err)
		}
		if result.Status != recoverydocker.OK || result.ObjectID != "" || result.Ready || result.ProjectName != "" || result.BindIdentities != nil || result.ServiceMetadata != nil || result.ProbePort != nil || len(result.ServicesEvidence) != 0 || len(result.Services) != 0 || !matchesGuidedImports(pg.PGImports, result.PGImported) || !validGuidedContainers(result.PGContainers, len(pg.PGImports)) {
			return nil, ErrGuidedDeliveryUnknown
		}
		if err := callbacks.RecordReceipt(ctx, GuidedLaunchEffectReceipt{Effect: entry, PGImported: result.PGImported, PGContainers: result.PGContainers}); err != nil {
			return nil, &guidedEffectFailure{effect: entry, cause: ErrGuidedDeliveryUnknown, recording: true}
		}
		return result.PGContainers, nil
	}
	if clusterOnly {
		_, err := importDatabase(frame, *wire.Launch)
		return GuidedLaunchOutcome{}, err
	}
	description, err := dispatch(frame, *wire.Launch)
	if err != nil {
		return GuidedLaunchOutcome{}, err
	}
	if description.Status != recoverydocker.OK || description.ObjectID != "" || description.Ready || description.BindIdentities != nil || description.ProbePort != nil || description.ServiceMetadata != nil || description.ProjectName != "" || len(description.ServicesEvidence) != 0 || len(description.Services) == 0 || len(description.Services) > 128 {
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
	ports := make(map[string]*recoverytarget.ProbePort, len(description.Services))
	servicePorts := make(map[string]*[]recoverytarget.LaunchPort, len(description.Services))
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
		if !accepted || result.Ready || len(result.Services) != 0 || result.ProjectName != "" || len(result.ServicesEvidence) != 0 || !guidedObjectID(result.ObjectID, image) || expectedID != "" && result.ObjectID != expectedID || (command.Action == "create_container") != (result.BindIdentities != nil) {
			return "", ErrGuidedDeliveryUnknown
		}
		if command.Action != "create_container" && (result.ProbePort != nil || result.ServiceMetadata != nil) {
			return "", ErrGuidedDeliveryUnknown
		}
		receipt := GuidedLaunchEffectReceipt{Effect: entry, ResourceID: result.ObjectID, ProbePort: result.ProbePort, ServiceMetadata: result.ServiceMetadata}
		if command.Action == "start" {
			started := result.Status == recoverydocker.Running
			receipt.Started = &started
		}
		if !validGuidedServiceMetadata(receipt.ServiceMetadata) {
			return "", ErrGuidedDeliveryUnknown
		}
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
			ports[lane] = receipt.ProbePort
			if receipt.ServiceMetadata != nil {
				values := append([]recoverytarget.LaunchPort{}, receipt.ServiceMetadata.Ports...)
				servicePorts[lane] = &values
			}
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
	networks := make(map[string]string, len(description.Services))
	var bridges map[string]string
	if request.Management == "compose" {
		command := base("compose_up", "")
		if split := callbacks.split; split != nil {
			if err := split.verifyTargets(ctx, publication, nil); err != nil {
				return GuidedLaunchOutcome{}, GuidedDeliveryFailure{Code: "unavailable"}
			}
			pg, err := split.importDatabase(ctx, transport, callbacks)
			if err != nil {
				return GuidedLaunchOutcome{}, err
			}
			command, err = split.verifyBeforeStart(ctx, pg, publication, wire, dispatch)
			if err != nil {
				return GuidedLaunchOutcome{}, err
			}
		} else if imports := callbacks.pgImports; len(imports) != 0 {
			pg := base("pg_import", "")
			pg.PGImports = imports
			wire.Launch = &pg
			frame, err := guidedPrepareFrame(wire)
			if err != nil {
				return GuidedLaunchOutcome{}, err
			}
			command.PGContainers, err = importDatabase(frame, pg)
			if err != nil {
				return GuidedLaunchOutcome{}, err
			}
			command.PGImports = imports
		}
		wire.Launch = &command
		frame, err := guidedPrepareFrame(wire)
		if err != nil {
			return GuidedLaunchOutcome{}, err
		}
		entry := GuidedLaunchEffect{Kind: GuidedLaunchComposeUp, EffectID: framedDigest("xirang/recovery/guided-launch-effect/v1", request.IntentDigest, request.JobID, command.Action, "")}
		if err := callbacks.BeginEffect(ctx, entry); err != nil {
			return GuidedLaunchOutcome{}, err
		}
		result, err := dispatch(frame, command)
		if err != nil {
			return GuidedLaunchOutcome{}, guidedDispatchFailure(entry, err)
		}
		receipt := GuidedLaunchEffectReceipt{Effect: entry, ProjectName: result.ProjectName, ServicesEvidence: result.ServicesEvidence}
		if callbacks.split != nil {
			receipt.SplitNetwork = callbacks.split.target.X.Network.ID
			if !callbacks.split.target.matchesApplicationPorts(receipt.ServicesEvidence) {
				return GuidedLaunchOutcome{}, ErrGuidedDeliveryUnknown
			}
		}
		if result.Status != recoverydocker.OK || result.ObjectID != "" || result.Ready || result.BindIdentities != nil || result.ProbePort != nil || result.ServiceMetadata != nil || len(result.Services) != 0 || !validGuidedComposeReceipt(receipt, request.JobID) || len(receipt.ServicesEvidence) != len(description.Services) {
			return GuidedLaunchOutcome{}, ErrGuidedDeliveryUnknown
		}
		if callbacks.split == nil && !guidedContainsDatabase(receipt, command.PGContainers) {
			return GuidedLaunchOutcome{}, ErrGuidedDeliveryUnknown
		}
		for _, service := range receipt.ServicesEvidence {
			if !seen[service.Service] {
				return GuidedLaunchOutcome{}, ErrGuidedDeliveryUnknown
			}
			images[service.Service], networks[service.Service], containers[service.Service] = service.ImageID, service.NetworkID, service.ContainerID
			if service.BridgeID != "" {
				if bridges == nil {
					bridges = make(map[string]string)
				}
				bridges[service.Service] = service.BridgeID
			}
			ports[service.Service] = service.ProbePort
			if service.Metadata != nil {
				values := append([]recoverytarget.LaunchPort{}, service.Metadata.Ports...)
				servicePorts[service.Service] = &values
			}
		}
		if err := callbacks.RecordReceipt(ctx, receipt); err != nil {
			return GuidedLaunchOutcome{}, ErrGuidedDeliveryUnknown
		}
		for _, service := range receipt.ServicesEvidence {
			if service.Started == nil {
				return GuidedLaunchOutcome{}, GuidedDeliveryFailure{Code: "unavailable"}
			}
			if !*service.Started {
				return GuidedLaunchOutcome{}, GuidedDeliveryFailure{Code: "launch_failed"}
			}
		}
	} else {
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
			networks[service] = network
		}
	}
	checkingDeadline, err := callbacks.BeginChecking(ctx)
	if err != nil {
		return GuidedLaunchOutcome{}, err
	}
	outcome = GuidedLaunchOutcome{ManifestDigest: request.LaunchManifestDigest, Services: make([]GuidedServiceReadiness, 0, len(description.Services))}
	// The publication and complete launch receipts are already durable. Recheck
	// binds those identities without repeatedly hashing the recovered payload.
	wire.Operation, wire.Items = "recheck", nil
	readinessCtx, readinessCancel := context.WithDeadline(ctx, checkingDeadline)
	defer readinessCancel()
	for _, service := range description.Services {
		command := base("recheck", service)
		command.ImageID, command.NetworkID, command.ContainerID = images[service], networks[service], containers[service]
		command.BridgeID = bridges[service]
		command.ProbePort = ports[service]
		command.Ports = servicePorts[service]
		delay := guidedReadinessInitialDelay
		for {
			if ctx.Err() != nil {
				return GuidedLaunchOutcome{}, ctx.Err()
			}
			if readinessCtx.Err() != nil || !time.Now().Before(checkingDeadline) {
				return GuidedLaunchOutcome{}, GuidedDeliveryFailure{Code: "readiness_timeout"}
			}
			wire.Launch = &command
			frame, err := guidedPrepareFrame(wire)
			if err != nil {
				return GuidedLaunchOutcome{}, err
			}
			response, err := guidedRun(readinessCtx, helper, permit, request, frame, wire)
			if err != nil {
				// Checking is read-only: a lost response does not make an earlier
				// confirmed start an unknown mutation.
				if ctx.Err() != nil {
					return GuidedLaunchOutcome{}, ctx.Err()
				}
				if readinessCtx.Err() != nil {
					return GuidedLaunchOutcome{}, GuidedDeliveryFailure{Code: "readiness_timeout"}
				}
				if !errors.Is(err, errRecoveryTargetObservationExpired) {
					return GuidedLaunchOutcome{}, GuidedDeliveryFailure{Code: "unavailable"}
				}
			} else {
				if ctx.Err() != nil {
					return GuidedLaunchOutcome{}, ctx.Err()
				}
				if readinessCtx.Err() != nil || !time.Now().Before(checkingDeadline) {
					return GuidedLaunchOutcome{}, GuidedDeliveryFailure{Code: "readiness_timeout"}
				}
				result, err := guidedLaunchResult(response)
				if result == nil || (err != nil && result.Status != recoverydocker.Unavailable) {
					if code, unknown := guidedFailureCode(err); !unknown {
						if code == "launch_failed" {
							code = "readiness_failed"
						}
						return GuidedLaunchOutcome{}, GuidedDeliveryFailure{Code: code}
					}
					invalidateBorrowedGuidedHelper(helper)
					return GuidedLaunchOutcome{}, GuidedDeliveryFailure{Code: "unavailable"}
				}
				if result.BindIdentities != nil || result.ProbePort != nil || result.ServiceMetadata != nil || result.ProjectName != "" || len(result.ServicesEvidence) != 0 || len(result.Services) != 0 {
					invalidateBorrowedGuidedHelper(helper)
					return GuidedLaunchOutcome{}, GuidedDeliveryFailure{Code: "unavailable"}
				}
				switch result.Status {
				case recoverydocker.Running, recoverydocker.NotRunning:
					if result.ObjectID != containers[service] || (result.Status != recoverydocker.Running && result.Ready) {
						invalidateBorrowedGuidedHelper(helper)
						return GuidedLaunchOutcome{}, GuidedDeliveryFailure{Code: "unavailable"}
					}
				default:
					if result.ObjectID != "" || result.Ready {
						invalidateBorrowedGuidedHelper(helper)
						return GuidedLaunchOutcome{}, GuidedDeliveryFailure{Code: "unavailable"}
					}
				}
				if result.Status == recoverydocker.Running && result.Ready {
					break
				}
				if result.Status != recoverydocker.Unavailable && result.Status != recoverydocker.NotReady {
					return GuidedLaunchOutcome{}, GuidedDeliveryFailure{Code: "readiness_failed"}
				}
			}
			timer := time.NewTimer(delay)
			select {
			case <-readinessCtx.Done():
				timer.Stop()
				if ctx.Err() != nil {
					return GuidedLaunchOutcome{}, ctx.Err()
				}
				return GuidedLaunchOutcome{}, GuidedDeliveryFailure{Code: "readiness_timeout"}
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
	if callbacks.CompleteReady != nil {
		if err := callbacks.CompleteReady(ctx, outcome); err != nil {
			return GuidedLaunchOutcome{}, err
		}
	}
	return outcome, nil
}
