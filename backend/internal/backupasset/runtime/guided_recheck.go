package runtime

import (
	"context"
	"reflect"

	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/backupasset/content"
	"xirang/backend/internal/backupasset/recovery"
)

type GuidedRecoveryCheckView = recovery.GuidedCheck
type GuidedLaunchPreviewView = recovery.GuidedLaunchPreview

func (s guidedPreviewService) addPreviewImage(input *recovery.GuidedPreviewInput) {
	ref := s.image
	if s.imageID != "" {
		ref = s.imageID
		input.Bundled++
	}
	input.Images = append(input.Images, ref)
	if s.platform != "" {
		input.Platforms = append(input.Platforms, s.platform)
	}
}

func (runtime *Runtime) guidedPlanLaunchDetection(ctx context.Context, actor content.DeliveryActor, session content.DeliverySession, planID string) (GuidedRecoveryLaunchDetection, error) {
	ctx = nonNilRecoveryRuntimeContext(ctx)
	if runtime == nil || runtime.contentAuthorizer == nil || runtime.contentAuthorizer.db == nil || runtime.contentSession == nil {
		return GuidedRecoveryLaunchDetection{}, guidedLaunchUnavailable()
	}
	if actor.UserID == 0 || actor.Role != "admin" || session.UserID != actor.UserID || session.Role != actor.Role || runtime.contentSession.Validate(ctx, session) != nil {
		if ctx.Err() != nil {
			return GuidedRecoveryLaunchDetection{}, ctx.Err()
		}
		return GuidedRecoveryLaunchDetection{}, backupasset.ErrForbidden
	}
	if runtime.foundation == nil {
		return GuidedRecoveryLaunchDetection{}, guidedLaunchUnavailable()
	}
	config, err := runtime.foundation.RecoveryConfig()
	if err != nil || !config.Enabled || config.MaxSelectionItems <= 0 {
		return GuidedRecoveryLaunchDetection{}, guidedLaunchUnavailable()
	}
	var detection GuidedRecoveryLaunchDetection
	_, err = planLaunchDigest(ctx, runtime.contentAuthorizer.db, actor, session, planID, min(config.MaxSelectionItems, recovery.MaxRecoverySelectionItems),
		func(ctx context.Context, actor content.DeliveryActor, session content.DeliverySession, repositoryID, pointID, generationID string, ids []string) (GuidedRecoveryLaunchDetection, error) {
			value, err := runtime.DetectGuidedRecoveryLaunch(ctx, actor, session, repositoryID, pointID, generationID, ids)
			if err == nil {
				detection = value
			}
			return value, err
		})
	if err != nil {
		return GuidedRecoveryLaunchDetection{}, err
	}
	return detection, nil
}

// PreviewGuidedLaunch checks the exact owner-scoped source and target selected
// by the plan before exposing the target's read-only observation.
func (runtime *Runtime) PreviewGuidedLaunch(ctx context.Context, actor content.DeliveryActor, session content.DeliverySession, planID string) (GuidedLaunchPreviewView, error) {
	ctx = nonNilRecoveryRuntimeContext(ctx)
	detection, err := runtime.guidedPlanLaunchDetection(ctx, actor, session, planID)
	if err != nil {
		return GuidedLaunchPreviewView{}, err
	}
	input := &recovery.GuidedPreviewInput{Images: []string{}, Ports: []recovery.GuidedPreviewPort{}}
	services := make([]string, 0, len(detection.previewServices))
	for _, service := range detection.previewServices {
		services = append(services, service.name)
		service.addPreviewImage(input)
		if service.importedPG {
			continue
		}
		for _, port := range service.ports {
			input.Ports = append(input.Ports, recovery.GuidedPreviewPort{HostIP: port.HostIP, HostPort: port.HostPort, Protocol: port.Protocol})
		}
	}
	if runtime == nil || runtime.recoveryAuthorization == nil || runtime.recoveryAuthorization.publication == nil {
		return GuidedLaunchPreviewView{}, recovery.ErrRecoveryAPIUnavailable
	}
	graph, release, ok := runtime.recoveryAuthorization.publication.acquireAdmission()
	if !ok {
		return GuidedLaunchPreviewView{}, recovery.ErrRecoveryAPIUnavailable
	}
	defer release()
	result, err := recovery.PreviewGuidedLaunchTarget(ctx, runtime.guidedReadDB(), graph.target, actor.UserID, planID, input)
	if err != nil {
		return GuidedLaunchPreviewView{}, err
	}
	current, err := runtime.guidedPlanLaunchDetection(ctx, actor, session, planID)
	if err != nil {
		return GuidedLaunchPreviewView{}, err
	}
	if !reflect.DeepEqual(detection, current) {
		return GuidedLaunchPreviewView{}, recovery.ErrRecoverySourceChanged
	}
	result.Services = services
	return result, nil
}

func (runtime *Runtime) RecheckGuidedRecovery(ctx context.Context, requesterID uint, jobID string) (GuidedRecoveryCheckView, error) {
	ctx = nonNilRecoveryRuntimeContext(ctx)
	if runtime == nil || runtime.recoveryAuthorization == nil || runtime.recoveryAuthorization.publication == nil {
		return GuidedRecoveryCheckView{}, recovery.ErrRecoveryAPIUnavailable
	}
	graph, release, ok := runtime.recoveryAuthorization.publication.acquireAdmission()
	if !ok {
		return GuidedRecoveryCheckView{}, recovery.ErrRecoveryAPIUnavailable
	}
	defer release()
	return recovery.RecheckGuidedRecovery(ctx, runtime.guidedReadDB(), graph.target, requesterID, jobID)
}
