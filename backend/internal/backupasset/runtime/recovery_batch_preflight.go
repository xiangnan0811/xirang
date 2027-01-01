package runtime

import (
	"context"
	"net"
	"path"
	"slices"
	"strings"
	"time"

	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/backupasset/catalog"
	"xirang/backend/internal/backupasset/content"
	"xirang/backend/internal/backupasset/recovery"
	"xirang/backend/internal/backupasset/repository"
	"xirang/backend/internal/model"
	"xirang/backend/internal/task"
)

// Each item references an existing guided preflight. The batch grants no write authority.
type RecoveryBatchItem struct {
	TaskID            uint   `json:"task_id"`
	RecoveryPointID   string `json:"recovery_point_id"`
	PlanID            string `json:"plan_id"`
	PreflightID       string `json:"preflight_id"`
	Destination       string `json:"destination"`
	StartAfterRestore *bool  `json:"start_after_restore"`
	DatabaseScope     string `json:"database_scope,omitempty"`
	Management        string `json:"management,omitempty"`
}

type RecoveryBatchRequest struct {
	SchemaVersion int                 `json:"schema_version"`
	Items         []RecoveryBatchItem `json:"items"`
}

func (r RecoveryBatchRequest) Valid() bool {
	if r.SchemaVersion != 1 || len(r.Items) == 0 || len(r.Items) > 50 {
		return false
	}
	tasks := make(map[uint]bool, len(r.Items))
	plans := make(map[string]bool, len(r.Items))
	for _, i := range r.Items {
		if i.TaskID == 0 || tasks[i.TaskID] || plans[i.PlanID] || i.StartAfterRestore == nil || !recovery.ValidGuidedRecoveryDestination(i.Destination) || backupasset.ValidateOpaqueID(i.PlanID) != nil || backupasset.ValidateOpaqueID(i.PreflightID) != nil || backupasset.ValidateOpaqueID(i.RecoveryPointID) != nil {
			return false
		}
		if i.Management != "" && (i.Management != "compose" && i.Management != "engine" || !*i.StartAfterRestore) || i.DatabaseScope != "" && i.DatabaseScope != "cluster" && (i.DatabaseScope != "database" || !*i.StartAfterRestore) {
			return false
		}
		tasks[i.TaskID], plans[i.PlanID] = true, true
	}
	return true
}

type RecoveryBatchIssue struct {
	Code   string `json:"code"`
	TaskID uint   `json:"task_id,omitempty"`
}

type RecoveryBatchResult struct {
	TaskID               uint                 `json:"task_id"`
	PlanID               string               `json:"plan_id"`
	TargetNodeID         uint                 `json:"target_node_id"`
	DatabaseTargetNodeID uint                 `json:"database_target_node_id,omitempty"`
	TaskRevision         string               `json:"task_revision"`
	Blocked              bool                 `json:"blocked"`
	Issues               []RecoveryBatchIssue `json:"issues"`
}

type RecoveryBatchView struct {
	SchemaVersion int                   `json:"schema_version"`
	Items         []RecoveryBatchResult `json:"items"`
}

type batchObservation struct {
	node, upstream                    uint
	revision, destination, filesystem string
	captured                          *time.Time
	required, available               uint64
	ports                             []recovery.GuidedPreviewPort
	containers                        []string
	databases                         []batchDatabase
	database                          *batchObservation
	network                           string
}

// Unnamed Compose containers live in distinct per-job projects. Only a fixed
// instance name can collide across those projects, even for identical DB names.
type batchDatabase struct{ instance, name string }

func (r *Runtime) RecoveryBatchPreflight(ctx context.Context, actor content.DeliveryActor, session content.DeliverySession, request RecoveryBatchRequest) (RecoveryBatchView, error) {
	if !request.Valid() {
		return RecoveryBatchView{}, recovery.ErrRecoveryAPIConflict
	}
	if r.guidedReadDB() == nil || r.contentSession == nil || r.catalogService == nil || r.recoveryAuthorization == nil || r.recoveryAuthorization.publication == nil {
		return RecoveryBatchView{}, recovery.ErrRecoveryAPIUnavailable
	}
	if actor.UserID == 0 || actor.Role != "admin" || actor.UserID != session.UserID || actor.Role != session.Role || r.contentSession.Validate(ctx, session) != nil {
		return RecoveryBatchView{}, backupasset.ErrForbidden
	}
	results := make([]RecoveryBatchResult, len(request.Items))
	observations := make([]batchObservation, len(results))
	for n, item := range request.Items {
		if err := ctx.Err(); err != nil {
			return RecoveryBatchView{}, err
		}
		facts, reason := r.observeBatchItem(ctx, actor, session, item)
		observations[n] = facts
		results[n] = RecoveryBatchResult{TaskID: item.TaskID, PlanID: item.PlanID, TargetNodeID: facts.node, TaskRevision: facts.revision, Issues: []RecoveryBatchIssue{}}
		if facts.database != nil {
			results[n].DatabaseTargetNodeID = facts.database.node
		}
		if reason != "" {
			results[n].block(reason, 0)
		}
	}
	compareBatchItems(results, observations)
	return RecoveryBatchView{SchemaVersion: 1, Items: results}, nil
}

func (r *Runtime) observeBatchItem(ctx context.Context, actor content.DeliveryActor, session content.DeliverySession, item RecoveryBatchItem) (batchObservation, string) {
	var f batchObservation
	db := r.guidedReadDB().WithContext(ctx)
	status, err := recovery.ReadGuidedPreflight(ctx, db, actor.UserID, item.PlanID, time.Now().UTC())
	if err != nil || status.Status != "ready" || status.PreflightID != item.PreflightID {
		return f, "unavailable"
	}
	var plan model.BackupAssetRecoveryPlan
	if err := db.Where("id = ? AND requester_id = ? AND endpoint = ? AND recovery_point_id = ?", item.PlanID, actor.UserID, recovery.GuidedPlanEndpoint, item.RecoveryPointID).Take(&plan).Error; err != nil {
		return f, "unavailable"
	}
	point, err := r.catalogService.GetRecoveryPoint(ctx, item.RecoveryPointID, catalog.AuthorizationScope{Role: actor.Role, UserID: actor.UserID})
	if err != nil || point.ID != item.RecoveryPointID || point.RepositoryID != plan.RepositoryID {
		return f, "unavailable"
	}
	var source model.RecoveryPoint
	if err := db.Select("captured_at, committed_at").Where("id = ? AND repository_id = ? AND producing_task_id = ?", item.RecoveryPointID, plan.RepositoryID, item.TaskID).Take(&source).Error; err != nil {
		return f, "unavailable"
	}
	var t model.Task
	if err := db.Select("id, updated_at, depends_on_task_id").Where("id = ?", item.TaskID).Take(&t).Error; err != nil {
		return f, "unavailable"
	}
	snapshot, err := loadGuidedPlanSnapshot(ctx, db, actor.UserID, item.PlanID)
	if err != nil || !r.wholeBatchSelection(ctx, actor, plan, point, snapshot) {
		return f, "unavailable"
	}
	if _, err := recovery.GuidedAbsoluteDestination(ctx, db, plan, item.Destination); err != nil || !path.IsAbs(plan.EncryptedTargetRootLocator) || plan.EstimatedBytes < 0 || plan.FilesystemRevision == "" {
		return f, "unavailable"
	}
	f.node, f.revision = plan.TargetNodeID, task.TaskRevision(t)
	f.destination = path.Join(plan.EncryptedTargetRootLocator, item.Destination)
	f.captured = source.CapturedAt
	if f.captured == nil {
		f.captured = source.CommittedAt
	}
	if t.DependsOnTaskID != nil {
		f.upstream = *t.DependsOnTaskID
	}
	f.required = uint64(plan.EstimatedBytes)
	if plan.DatabaseTargetNodeID != 0 {
		if !splitBatchScope(item, plan, point.ComposedSource) || status.DatabaseTargetNodeID != plan.DatabaseTargetNodeID {
			return f, "database_target_unavailable"
		}
		// A plain HTTP request need not carry a deadline. Bound all remaining
		// remote observations to the original preflight, never extend its life.
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadline(ctx, plan.PreflightExpiresAt)
		defer cancel()
		db = db.WithContext(ctx)
		split, err := recovery.LoadGuidedSplit(ctx, db, plan, "")
		if err != nil || !f.bindSplit(plan.DatabaseTargetNodeID, split) || f.database.destination != status.DatabaseAbsoluteDestination {
			return f, "database_target_unavailable"
		}
	}
	probe := recovery.GuidedPreviewInput{Images: []string{}, Ports: []recovery.GuidedPreviewPort{}}
	if reason := batchStandaloneScope(item, plan, point); reason != "" {
		return f, reason
	}
	if *item.StartAfterRestore || item.DatabaseScope == "cluster" {
		detection, err := r.guidedPlanLaunchDetection(ctx, actor, session, item.PlanID)
		if err != nil || !batchLaunchMatches(item, detection.Method, point.ComposedSource) {
			if item.DatabaseScope != "" {
				return f, "database_scope_invalid"
			}
			return f, "launch_unavailable"
		}
		if *item.StartAfterRestore {
			if !r.batchScopeAllowed(ctx, actor, item, point, snapshot) {
				return f, "database_scope_invalid"
			}
			for _, svc := range detection.previewServices {
				f.observeService(&probe, svc, item.DatabaseScope)
			}
			f.ports = probe.Ports
		}
	}
	graph, release, ok := r.recoveryAuthorization.publication.acquireAdmission()
	if !ok {
		return f, "unavailable"
	}
	defer release()
	preview, err := recovery.PreviewGuidedLaunchTarget(ctx, db, graph.target, actor.UserID, item.PlanID, &probe)
	if err != nil || preview.AvailableBytes == nil {
		return f, "unavailable"
	}
	if !f.mergePreviewCapacity(preview) {
		return f, "unavailable"
	}
	if preview.PlatformCompatible != nil && !*preview.PlatformCompatible {
		return f, "launch_unavailable"
	}
	if len(f.ports) > 0 {
		if preview.PortsAvailable == nil {
			return f, "launch_unavailable"
		}
		if !*preview.PortsAvailable {
			return f, "port_conflict"
		}
	}
	if f.database != nil {
		latest, err := recovery.ReadGuidedPreflight(ctx, db, actor.UserID, plan.ID, time.Now().UTC())
		if err != nil || !sameSplitPreflight(status, latest) {
			return f, "database_target_unavailable"
		}
	}
	return f, ""
}

func batchStandaloneScope(item RecoveryBatchItem, plan model.BackupAssetRecoveryPlan, point catalog.RecoveryPointView) string {
	if !*item.StartAfterRestore && item.DatabaseScope == "cluster" && !repository.OfflineRsyncEligible(plan, point.ComposedSource, point.SourceProofStored, point.ProducingNodeID) {
		return "database_scope_invalid"
	}
	return ""
}

func batchLaunchMatches(item RecoveryBatchItem, method string, composed bool) bool {
	if method == "postgres_cluster" {
		return !composed && !*item.StartAfterRestore && item.DatabaseScope == "cluster"
	}
	return composed && *item.StartAfterRestore && method == "docker_compose"
}

func (r *RecoveryBatchResult) block(code string, other uint) {
	r.Blocked = true
	issue := RecoveryBatchIssue{Code: code, TaskID: other}
	if !slices.Contains(r.Issues, issue) {
		r.Issues = append(r.Issues, issue)
	}
}

func batchPortsOverlap(a, b recovery.GuidedPreviewPort) bool {
	if a.HostPort != b.HostPort || a.Protocol != b.Protocol {
		return false
	}
	if a.HostIP == "" || b.HostIP == "" {
		return true
	}
	x, y := net.ParseIP(a.HostIP), net.ParseIP(b.HostIP)
	return x.Equal(y) || (x.To4() != nil) == (y.To4() != nil) && (x.IsUnspecified() || y.IsUnspecified())
}

func compareBatchItems(rows []RecoveryBatchResult, obs []batchObservation) {
	type volume struct {
		node       uint
		filesystem string
	}
	type capacity struct {
		available, required uint64
		exceeded            bool
	}
	volumes := map[volume]capacity{}
	type claim struct {
		owner  int
		target *batchObservation
	}
	claims := make([]claim, 0, len(obs))
	selected := map[uint]int{}
	for i, f := range obs {
		if f.node == 0 {
			continue
		}
		selected[rows[i].TaskID] = i
		if rows[i].Blocked {
			continue
		}
		claims = append(claims, claim{i, &obs[i]})
		if f.database != nil {
			claims = append(claims, claim{i, f.database})
		}
	}
	for _, c := range claims {
		f := c.target
		key := volume{f.node, f.filesystem}
		cap, seen := volumes[key]
		if !seen || f.available < cap.available {
			cap.available = f.available
		}
		if cap.required > cap.available || f.required > cap.available-cap.required {
			cap.exceeded = true
		} else {
			cap.required += f.required
		}
		volumes[key] = cap
	}
	for i, a := range obs {
		if a.node == 0 {
			continue
		}
		if a.upstream != 0 {
			code := "dependency_missing"
			if _, ok := selected[a.upstream]; ok {
				code = "dependency_selected"
			}
			rows[i].Issues = append(rows[i].Issues, RecoveryBatchIssue{Code: code, TaskID: a.upstream})
		}
		different := false
		for j, b := range obs {
			if j == i || b.node == 0 {
				continue
			}
			if a.captured == nil || b.captured == nil || !a.captured.Equal(*b.captured) {
				different = true
			}
			if j < i && a.network != "" && a.network == b.network {
				rows[i].block("database_target_unavailable", rows[j].TaskID)
				rows[j].block("database_target_unavailable", rows[i].TaskID)
			}
		}
		if different {
			rows[i].Issues = append(rows[i].Issues, RecoveryBatchIssue{Code: "point_time_differs"})
		}
	}
	for n, c := range claims {
		i, a := c.owner, c.target
		if volumes[volume{a.node, a.filesystem}].exceeded {
			rows[i].block("capacity", 0)
		}
		for _, other := range claims[:n] {
			j, b := other.owner, other.target
			if i == j || a.node != b.node {
				continue
			}
			conflict := func(code string) { rows[i].block(code, rows[j].TaskID); rows[j].block(code, rows[i].TaskID) }
			if a.destination == b.destination || strings.HasPrefix(a.destination, b.destination+"/") || strings.HasPrefix(b.destination, a.destination+"/") {
				conflict("path_conflict")
			}
			for _, name := range a.containers {
				if slices.Contains(b.containers, name) {
					conflict("container_conflict")
					break
				}
			}
			for _, db := range a.databases {
				if slices.ContainsFunc(b.databases, func(other batchDatabase) bool {
					return other.instance == db.instance && (other.name == "" || db.name == "" || db.name == other.name)
				}) {
					conflict("database_conflict")
					break
				}
			}
			for _, p := range a.ports {
				if slices.ContainsFunc(b.ports, func(q recovery.GuidedPreviewPort) bool { return batchPortsOverlap(p, q) }) {
					conflict("port_conflict")
					break
				}
			}
		}
	}
}
