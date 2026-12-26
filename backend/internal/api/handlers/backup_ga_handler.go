package handlers

import (
	"context"
	"errors"
	"strings"
	"time"

	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/backupasset/ga"
	assetruntime "xirang/backend/internal/backupasset/runtime"

	"github.com/gin-gonic/gin"
)

const backupGASchemaVersion = 2

type BackupGAService interface {
	RunInventory(context.Context) (ga.AdminReport, error)
	Readiness(context.Context) (ga.AdminReport, error)
}

type BackupGAHandler struct {
	service BackupGAService
}

type backupGACountsResponse struct {
	Candidates     int `json:"candidates"`
	Conflicts      int `json:"conflicts"`
	Unsupported    int `json:"unsupported"`
	CapabilityGaps int `json:"capability_gaps"`
}

type backupGAConflictResponse struct {
	Kind             string `json:"kind"`
	TaskIDs          []uint `json:"task_ids"`
	RepositoryID     string `json:"repository_id,omitempty"`
	StableReasonCode string `json:"stable_reason_code"`
}

type backupGAReportResponse struct {
	SchemaVersion     int                        `json:"schema_version"`
	Class             string                     `json:"class"`
	Status            string                     `json:"status"`
	InventoryComplete bool                       `json:"inventory_complete"`
	InventoryDigest   string                     `json:"inventory_digest"`
	ExportRootValid   bool                       `json:"export_root_valid"`
	KeyDomainsReady   bool                       `json:"key_domains_ready"`
	WorkerOptional    bool                       `json:"worker_optional"`
	Counts            backupGACountsResponse     `json:"counts"`
	Conflicts         []backupGAConflictResponse `json:"conflicts"`
	Requested         bool                       `json:"requested"`
	Source            string                     `json:"source"`
	State             string                     `json:"state"`
	Capabilities      ga.Capabilities            `json:"capabilities"`
	OptionalDisabled  []string                   `json:"optional_disabled"`
	Issues            []ga.Issue                 `json:"issues"`
	LastCheckedAt     *time.Time                 `json:"last_checked_at"`
	Retrying          bool                       `json:"retrying"`
	Actions           []string                   `json:"actions"`
}

func NewBackupGAHandler(service BackupGAService) *BackupGAHandler {
	return &BackupGAHandler{service: service}
}

func (handler *BackupGAHandler) Inventory(c *gin.Context) {
	if !handler.prepare(c) {
		return
	}
	report, err := handler.service.RunInventory(c.Request.Context())
	if err != nil {
		respondBackupGAError(c, err)
		return
	}
	respondOK(c, publicBackupGAReport(report))
}

func (handler *BackupGAHandler) Readiness(c *gin.Context) {
	if !handler.prepare(c) {
		return
	}
	report, err := handler.service.Readiness(c.Request.Context())
	if err != nil {
		respondBackupGAError(c, err)
		return
	}
	respondOK(c, publicBackupGAReport(report))
}

func (handler *BackupGAHandler) prepare(c *gin.Context) bool {
	if handler == nil || handler.service == nil {
		respondServiceUnavailable(c, "备份资产就绪状态暂不可用")
		return false
	}
	return true
}

func publicBackupGAReport(report ga.AdminReport) backupGAReportResponse {
	conflicts := make([]backupGAConflictResponse, 0, len(report.Inventory.Conflicts))
	for _, conflict := range report.Inventory.Conflicts {
		taskIDs := append([]uint(nil), conflict.TaskIDs...)
		if taskIDs == nil {
			taskIDs = []uint{}
		}
		conflicts = append(conflicts, backupGAConflictResponse{
			Kind:             string(conflict.Kind),
			TaskIDs:          taskIDs,
			RepositoryID:     strings.TrimSpace(conflict.RepositoryID),
			StableReasonCode: conflict.StableReasonCode,
		})
	}
	digest := strings.TrimSpace(report.Snapshot.InventoryDigest)
	if digest == "" {
		digest = strings.TrimSpace(report.Inventory.Digest)
	}
	class := string(report.Snapshot.Class)
	if class == "" {
		class = string(report.Inventory.Class)
	}
	issues := make([]ga.Issue, 0, len(report.Issues))
	for _, issue := range report.Issues {
		issue.TaskIDs = append([]uint{}, issue.TaskIDs...)
		issues = append(issues, issue)
	}
	actions := append([]string{}, report.Actions...)
	return backupGAReportResponse{
		SchemaVersion:     backupGASchemaVersion,
		Class:             class,
		Status:            string(report.Snapshot.Status),
		InventoryComplete: report.Snapshot.InventoryComplete,
		InventoryDigest:   digest,
		ExportRootValid:   report.Snapshot.ExportRootValid,
		KeyDomainsReady:   report.Snapshot.KeyDomainsReady,
		WorkerOptional:    true,
		Counts: backupGACountsResponse{
			Candidates:     report.Inventory.Counts.Candidates,
			Conflicts:      report.Inventory.Counts.Conflicts,
			Unsupported:    report.Inventory.Counts.Unsupported,
			CapabilityGaps: report.Inventory.Counts.CapabilityGaps,
		},
		Conflicts:        conflicts,
		Requested:        report.Requested,
		Source:           report.Source,
		State:            report.State,
		Capabilities:     report.Capabilities,
		OptionalDisabled: append([]string{}, report.OptionalDisabled...),
		Issues:           issues,
		LastCheckedAt:    report.LastCheckedAt,
		Retrying:         report.Retrying,
		Actions:          actions,
	}
}

func respondBackupAssetEnablementConflict(c *gin.Context, err error) bool {
	if errors.Is(err, assetruntime.ErrFeatureTransitionCompensation) {
		return false
	}
	if errors.Is(err, ga.ErrEnablementBlocked) {
		respondConflict(c, "就绪检查未完成")
		return true
	}
	return false
}

func respondBackupGAError(c *gin.Context, err error) {
	if errors.Is(err, assetruntime.ErrFeatureTransitionCompensation) {
		respondInternalError(c, err)
		return
	}
	if respondBackupAssetEnablementConflict(c, err) {
		return
	}
	switch {
	case errors.Is(err, backupasset.ErrInvalidState):
		respondServiceUnavailable(c, "备份资产就绪状态暂不可用")
	default:
		respondInternalError(c, err)
	}
}
