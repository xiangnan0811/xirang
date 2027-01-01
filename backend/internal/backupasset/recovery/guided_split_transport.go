package recovery

import (
	"context"
	"errors"
	"io"
	"net"
	"slices"
	"syscall"

	"xirang/backend/internal/backupasset/recoverydocker"
	"xirang/backend/internal/backupasset/recoveryhelpertransport"
	"xirang/backend/internal/backupasset/recoverylaunch"
	"xirang/backend/internal/backupasset/recoverytarget"
	"xirang/backend/internal/logger"
	"xirang/backend/internal/model"
)

func (t *guidedTransport) splitWorkspace(ctx context.Context, permit GuidedDeliveryPermit, request GuidedDeliveryRequest, marker []byte, cleanup *splitDeliveryReceipt) (resultErr error) {
	ctx, cancel := context.WithTimeout(ctx, guidedCommandTimeout)
	defer cancel()
	wire := guidedFrame(request, "create_workspace")
	wire.WorkspaceMarker = marker
	if cleanup != nil {
		wire.Operation = "cleanup_workspace"
		wire.ExpectedWorkspaceMarkerSHA256 = cleanup.Marker
		if cleanup.Publication == nil && cleanup.Payload != nil {
			wire.ExpectedPayloadIdentity = &cleanup.Payload.Identity
		}
	}
	frame, err := guidedPrepareFrame(wire)
	if err != nil {
		return err
	}
	openingCtx := guidedOpeningContext(ctx)
	helper, err := guidedOpen(openingCtx, t, permit, request, frame, wire.Operation)
	if err != nil {
		return err
	}
	defer guidedClose(helper, &resultErr)
	resp, err := guidedRun(openingCtx, helper, permit, request, frame, wire)
	if err != nil {
		return err
	}
	if resp != (recoverytarget.Response{Version: recoverytarget.SchemaVersion, Outcome: recoverytarget.Ready}) {
		return ErrGuidedDeliveryUnknown
	}
	return nil
}

// Bound private frames before either workspace is created. Future file
// identities use their maximum encoded width for the size check.
func (s *splitTarget) validateFrames(id string, allocation SplitAllocation) error {
	maxID := recoverytarget.Identity{Device: ^uint64(0), Inode: ^uint64(0), MountID: ^uint64(0)}
	for _, side := range []struct {
		endpoint splitEndpoint
		items    []recoverytarget.Item
	}{{s.X, allocation.Application}, {s.Y, allocation.Database}} {
		e := side.endpoint
		wire := guidedFrame(e.request(id), "publish")
		wire.Items = side.items
		wire.Expected = &recoverytarget.IdentitySet{Root: e.Parent, Parent: e.Parent}
		wire.ExpectedPayloadIdentity = &maxID
		wire.ExpectedWorkspaceMarkerSHA256 = s.ManifestDigest
		if err := recoverytarget.PrepareConfigPublication(&wire); err != nil {
			return err
		}
		if _, err := guidedPrepareFrame(wire); err != nil {
			return err
		}
		wire.Operation = "launch"
		wire.Configs = nil
		wire.ExpectedPayloadIdentity = nil
		wire.ExpectedWorkspaceMarkerSHA256 = ""
		wire.ExpectedPublishedIdentity = &maxID
		cmd := s.importCommand()
		if e.NodeID == s.X.NodeID {
			wire.Items = s.ApplicationItems
			values := make([]string, len(s.Imports))
			for i := range values {
				values[i] = s.ManifestDigest
			}
			pg := GuidedLaunchEffectReceipt{PGIdentities: values, PGContainers: values}
			cmd = s.verifyCommand(pg, nil)
			wire.Launch = &cmd
			if _, err := guidedPrepareFrame(wire); err != nil {
				return err
			}
			cmd = s.applicationCommand(pg)
		}
		wire.Launch = &cmd
		if _, err := guidedPrepareFrame(wire); err != nil {
			return err
		}
	}
	return nil
}

func (s *splitTarget) pgNetwork() *recoverytarget.PGSplit {
	return &recoverytarget.PGSplit{Application: s.X.Network, Database: s.Y.Network}
}
func (s *splitTarget) importCommand() recoverytarget.LaunchCommand {
	network := s.pgNetwork()
	network.Clients = s.Clients
	return recoverytarget.LaunchCommand{Action: "pg_import", ManifestSHA256: s.ManifestDigest, PGImports: s.Imports, PGSplit: network, DatabaseServices: s.Plan.DatabaseServices}
}
func (s *splitTarget) verifyCommand(receipt GuidedLaunchEffectReceipt, applicationIDs []string) recoverytarget.LaunchCommand {
	network := s.pgNetwork()
	network.Identities = receipt.PGIdentities
	network.ApplicationContainers = applicationIDs
	return recoverytarget.LaunchCommand{Action: "pg_verify", ManifestSHA256: s.ManifestDigest, PGImports: s.Imports, PGContainers: receipt.PGContainers, PGSplit: network}
}

// The signed plan is the sole source of X's original business mappings.
// Neither database import nor the transient login probe publishes ports.
func (s *splitTarget) applicationCommand(pg GuidedLaunchEffectReceipt) recoverytarget.LaunchCommand {
	cmd := s.verifyCommand(pg, nil)
	cmd.Action = "compose_up"
	if len(s.Plan.ApplicationPorts) > 0 {
		cmd.ApplicationPorts = s.Plan.ApplicationPorts
	}
	return cmd
}

func (s *splitTarget) matchesApplicationPorts(services []recoverytarget.LaunchServiceEvidence) bool {
	var expected map[recoverylaunch.SplitPort]int
	if len(s.Plan.ApplicationPorts) > 0 {
		expected = make(map[recoverylaunch.SplitPort]int, len(s.Plan.ApplicationPorts))
	}
	for _, port := range s.Plan.ApplicationPorts {
		expected[port]++
	}
	for _, svc := range services {
		if slices.Contains(s.Plan.ApplicationBridgeServices, svc.Service) != (svc.BridgeID != "") {
			return false
		}
		if svc.Metadata == nil {
			continue
		}
		for _, p := range svc.Metadata.Ports {
			key := recoverylaunch.SplitPort{Service: svc.Service, HostIP: p.HostIP, HostPort: p.HostPort, ContainerPort: p.ContainerPort, Protocol: p.Protocol}
			if expected[key] == 0 {
				return false
			}
			if expected[key] == 1 {
				delete(expected, key)
			} else {
				expected[key]--
			}
		}
	}
	return len(expected) == 0
}

func verifiedSplitConnection(result *recoverytarget.LaunchResult, identities []string) bool {
	return result != nil && result.Status == recoverydocker.OK && result.Ready && len(identities) > 0 && slices.Equal(result.PGIdentities, identities) && result.PGContainers == nil && result.PGImported == nil && !result.PGRoleBlocked && result.ObjectID == "" && result.ProjectName == "" && result.Services == nil && result.ServicesEvidence == nil && result.ProbePort == nil && result.BindIdentities == nil && result.ServiceMetadata == nil
}
func splitImportResult(response recoverytarget.Response, imports []recoverytarget.PGImportCommand, effect GuidedLaunchEffect) (GuidedLaunchEffectReceipt, error) {
	var empty GuidedLaunchEffectReceipt
	result, err := guidedLaunchResult(response)
	if err != nil {
		if r := response.Launch; r != nil {
			if r.PGIdentities != nil || r.PGContainers != nil || r.PGImported != nil || r.Ready || r.ObjectID != "" || r.ServicesEvidence != nil || r.ProjectName != "" || r.Services != nil || r.BindIdentities != nil || r.ServiceMetadata != nil || r.ProbePort != nil {
				return empty, ErrGuidedDeliveryUnknown
			}
			if r.PGRoleBlocked && errors.Is(err, GuidedDeliveryFailure{Code: "launch_failed"}) {
				err = ErrGuidedPGRoleBlocked
			}
		}
		return empty, guidedDispatchFailure(effect, err)
	}
	if result.Status != recoverydocker.OK || result.PGRoleBlocked || result.ObjectID != "" || result.Ready || result.ProjectName != "" || result.BindIdentities != nil || result.ServiceMetadata != nil || result.ProbePort != nil || result.ServicesEvidence != nil || result.Services != nil || !matchesGuidedImports(imports, result.PGImported) || !validGuidedContainers(result.PGContainers, len(imports)) || !validGuidedContainers(result.PGIdentities, len(imports)) {
		return empty, ErrGuidedDeliveryUnknown
	}
	return GuidedLaunchEffectReceipt{Effect: effect, PGImported: result.PGImported, PGContainers: result.PGContainers, PGIdentities: result.PGIdentities}, nil
}

func (l *splitLaunch) importDatabase(ctx context.Context, t *guidedTransport, callbacks GuidedLaunchCallbacks) (receipt GuidedLaunchEffectReceipt, resultErr error) {
	var empty GuidedLaunchEffectReceipt
	if !sameSplitImports(callbacks.pgImports, l.target.Imports) {
		return empty, ErrRecoveryWorkerFenceLost
	}
	cmd := l.target.importCommand()
	wire := guidedFrame(l.y, "launch")
	wire.Items, wire.Launch, wire.Expected, wire.ExpectedPublishedIdentity = l.allocation.Database, &cmd, &l.inspection.Identity, &l.publication.Identity
	frame, err := guidedPrepareFrame(wire)
	if err != nil {
		return empty, err
	}
	effect := guidedImportEffect(l.x.IntentDigest, cmd.PGImports)
	if err := callbacks.BeginEffect(ctx, effect); err != nil {
		return empty, err
	}
	permit := l.authorizeImport
	openingCtx := guidedOpeningContext(ctx)
	helper, err := guidedOpen(openingCtx, t, permit, l.y, frame, "launch")
	if err != nil {
		return empty, guidedDispatchFailure(effect, err)
	}
	defer guidedClose(helper, &resultErr)
	resp, err := guidedRun(openingCtx, helper, permit, l.y, frame, wire)
	if err != nil {
		if resp.Launch != nil {
			return empty, ErrGuidedDeliveryUnknown
		}
		return empty, guidedDispatchFailure(effect, err)
	}
	receipt, err = splitImportResult(resp, cmd.PGImports, effect)
	if err != nil {
		return empty, err
	}
	if err := callbacks.RecordReceipt(ctx, receipt); err != nil {
		return empty, &guidedEffectFailure{effect: effect, cause: ErrGuidedDeliveryUnknown, recording: true}
	}
	return receipt, nil
}

func (l *splitLaunch) verifyBeforeStart(ctx context.Context, pg GuidedLaunchEffectReceipt, publication GuidedPublicationReceipt, wire recoverytarget.Request, dispatch func(recoveryhelpertransport.Frame, recoverytarget.LaunchCommand) (*recoverytarget.LaunchResult, error)) (recoverytarget.LaunchCommand, error) {
	var empty recoverytarget.LaunchCommand
	if err := l.verifyTargets(ctx, publication, pg.PGContainers); err != nil {
		return empty, GuidedDeliveryFailure{Code: "unavailable"}
	}
	cmd := l.target.verifyCommand(pg, nil)
	wire.Launch = &cmd
	frame, err := guidedPrepareFrame(wire)
	if err != nil {
		return empty, err
	}
	// Loading a cold image and running a temporary client are real effects.
	// Persist the dispatch before either can occur, including on cancellation.
	if err := l.beginConnection(ctx, pg); err != nil {
		return empty, err
	}
	result, err := dispatch(frame, cmd)
	verified := err == nil && verifiedSplitConnection(result, pg.PGIdentities)
	if !verified {
		if err != nil {
			if _, unknown := guidedFailureCode(err); unknown {
				return empty, ErrGuidedDeliveryUnknown
			}
		} else if result == nil || result.Status != recoverydocker.NotReady || result.Ready || result.PGIdentities != nil {
			return empty, ErrGuidedDeliveryUnknown
		}
	}
	if err := l.confirmConnection(ctx, pg, verified); err != nil {
		return empty, ErrGuidedDeliveryUnknown
	}
	if !verified {
		return empty, GuidedDeliveryFailure{Code: "launch_failed"}
	}
	// The last member check belongs in the SSH beforeStart callback, after
	// the pending CAS and final source revalidation, not before either one.
	return l.target.applicationCommand(pg), nil
}

func (l *splitLaunch) beginProbe(ctx context.Context, pg GuidedLaunchEffectReceipt) error {
	return l.transaction(ctx, true, func(r *guidedReceipts, d model.BackupAssetRecoveryDelivery) error {
		return r.beginSplitProbe(d.Phase, pg, guidedDispatchClaimDigest(l.claim, l.x))
	})
}
func (r *guidedReceipts) beginSplitProbe(phase string, pg GuidedLaunchEffectReceipt, claim string) error {
	if phase != "starting" || r.Split == nil || r.PendingEffect != nil || r.Split.Verified || r.Database == nil || len(r.Effects) != 0 || !slices.Equal(r.Database.PGContainers, pg.PGContainers) || !slices.Equal(r.Database.PGIdentities, pg.PGIdentities) {
		return ErrRecoveryWorkerFenceLost
	}
	return r.Split.begin("pg_verify", claim)
}
func (l *splitLaunch) recordConnection(ctx context.Context, pg GuidedLaunchEffectReceipt, verified bool) error {
	return l.transaction(ctx, true, func(r *guidedReceipts, d model.BackupAssetRecoveryDelivery) error {
		if d.Phase != "starting" || r.PendingEffect != nil || r.Split.Verified || r.Database == nil || !slices.Equal(r.Database.PGContainers, pg.PGContainers) || !slices.Equal(r.Database.PGIdentities, pg.PGIdentities) {
			return ErrRecoveryWorkerFenceLost
		}
		if err := r.Split.finish("pg_verify", guidedDispatchClaimDigest(l.claim, l.x)); err != nil {
			return err
		}
		r.Split.Verified = verified
		return nil
	})
}

func expectedSplitSSHClose(err error) bool {
	return err == nil || errors.Is(err, io.EOF) || errors.Is(err, net.ErrClosed) || errors.Is(err, syscall.ECONNRESET) || errors.Is(err, syscall.EPIPE)
}

func closeSplitSSH(client io.Closer) {
	if err := client.Close(); !expectedSplitSSHClose(err) {
		logger.Module("backupasset.recovery").Debug().Msg("恢复 SSH 连接关闭失败")
	}
}

func closeSplitHelper(helper guidedHelper) {
	ctx, cancel := context.WithTimeout(context.Background(), guidedCloseTimeout)
	defer cancel()
	helper.Close(ctx)
}

// Network discovery and post-completion connection checks use the same
// deadline before staging, even when the HTTP caller supplied none.
func runSplitRead(ctx context.Context, c guidedCredentialCandidate, e splitEndpoint, req recoverytarget.Request, validate func(context.Context) error) (recoverytarget.Response, error) {
	var empty recoverytarget.Response
	ctx, cancel := context.WithTimeout(ctx, guidedCommandTimeout)
	defer cancel()
	frame, err := guidedPrepareFrame(req)
	if err != nil {
		return empty, err
	}
	if err := validate(ctx); err != nil {
		return empty, err
	}
	client, authenticated, err := dialGuidedDirectSSHWithIdentity(ctx, c)
	if err != nil {
		return empty, err
	}
	if guidedDirectRootRevision(e.LocatorDigest, e.Parent, authenticated) != e.RootRevision {
		closeSplitSSH(client)
		return empty, ErrSplitTargetUnavailable
	}
	// Stage takes ownership of the connection, including on failure.
	staged, err := recoveryhelpertransport.Stage(ctx, client, frame)
	if err != nil {
		return empty, err
	}
	helper := &productionGuidedHelper{staged: staged}
	defer closeSplitHelper(helper)
	request := e.request(req.JobID)
	return guidedRun(ctx, helper, GuidedDeliveryPermit{request: request, validate: validate}, request, frame, req)
}
