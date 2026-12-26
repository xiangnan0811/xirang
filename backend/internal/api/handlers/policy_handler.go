package handlers

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"xirang/backend/internal/backupasset/authoritylock"
	"xirang/backend/internal/config"
	"xirang/backend/internal/credentialaudit"
	"xirang/backend/internal/middleware"
	"xirang/backend/internal/model"
	"xirang/backend/internal/policy"
	"xirang/backend/internal/profile"
	gormrepo "xirang/backend/internal/repository/gorm"
	"xirang/backend/internal/sshutil"
	taskpkg "xirang/backend/internal/task"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

var errPolicyHasLinkedTasks = errors.New("存在关联任务，无法转换为模板")
var errStaleProfileHook = errors.New("应用凭据或自动钩子已变化，请刷新策略后重试")
var errLegacyPolicyRepairRequired = errors.New("旧版单文件数据库备份必须通过修复操作更改来源或范围")

// Only these optional arguments, in this order, were emitted by the old
// host template. A database selector or another option is a custom command.
var legacyMongoDump = regexp.MustCompile(`^mongodump( --host [^[:space:]]+)?( --port [^[:space:]]+)?( --username [^[:space:]]+)?( --password '[^']*')? --out /tmp/xirang-mongo-backup$`)

// The editor may echo a historical command when changing the profile or
// credential. Only remove exact matches against the previous locked binding.
func normalizeProfileHookUpdate(tx *gorm.DB, current model.Policy, next *model.Policy) error {
	if current.AppProfile == "" && next.AppProfile == "" {
		return nil
	}
	if current.AppCredentialID != nil && current.AppProfile != "" && (current.PreHook != "" || current.PostHook != "") {
		access, err := profile.ResolveAppProfileAccess(tx, *current.AppCredentialID)
		if err != nil {
			return errStaleProfileHook
		}
		pre, post, err := profile.RenderHooks(current.AppProfile, access.Config())
		if err != nil {
			return errStaleProfileHook
		}
		if next.PreHook == current.PreHook && current.PreHook == pre {
			next.PreHook = ""
		}
		if next.PostHook == current.PostHook && current.PostHook == post {
			next.PostHook = ""
		}
	}
	// A stale tab can resubmit cleared commands after rotation. The historical
	// MongoDB dump has no shell metacharacters, so ordinary hook validation
	// alone cannot reject it. Never silently discard a possible custom edit.
	if next.PreHook != current.PreHook && legacyMongoDump.MatchString(next.PreHook) {
		return errStaleProfileHook
	}
	if next.PostHook != "" && next.PostHook != current.PostHook {
		for _, builtin := range profile.BuiltinProfiles {
			if next.PostHook == builtin.PostHookTemplate {
				return errStaleProfileHook
			}
		}
	}
	return nil
}

func referenceWriteTransaction(db *gorm.DB, body func(*gorm.DB) error) error {
	guarded := func(tx *gorm.DB) error {
		if err := authoritylock.LockAutomation(tx.Statement.Context, tx); err != nil {
			return err
		}
		return body(tx)
	}
	if db.Name() == "postgres" {
		return db.Transaction(guarded, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	}
	return db.Transaction(guarded)
}

func lockPolicyReferences(tx *gorm.DB, nodeIDs []uint, drillTarget *uint, allowMissingDrill bool) error {
	if len(uniqueSortedUint(nodeIDs)) != len(nodeIDs) {
		return fmt.Errorf("部分节点不存在，请检查节点列表")
	}
	required := make(map[uint]bool, len(nodeIDs)+1)
	for _, id := range nodeIDs {
		required[id] = true
	}
	if drillTarget != nil && *drillTarget > 0 {
		if _, exists := required[*drillTarget]; !exists {
			required[*drillTarget] = !allowMissingDrill
		}
	}
	ids := make([]uint, 0, len(required))
	for id := range required {
		ids = append(ids, id)
	}
	for _, id := range uniqueSortedUint(ids) {
		var node model.Node
		err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Select("id").First(&node, id).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			if !required[id] {
				continue
			}
			return fmt.Errorf("部分节点不存在，请检查节点列表")
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// drillTriggerer 定义恢复演练触发接口，由 *task.Manager 实现。
// 独立接口便于测试注入，避免 handler 直接依赖 task 包。
//
// allowedSourceNodeIDs:
//   - nil → 不限制源节点（admin / 系统 cron）
//   - 非 nil（含空切片）→ 仅从这些节点上的备份任务中选源（operator）
type drillTriggerer interface {
	TriggerDrill(policyID uint, allowedSourceNodeIDs []uint) (uint, error)
}

type drillAvailability interface {
	DrillAvailable() bool
}

type PolicyHandler struct {
	db             *gorm.DB
	runner         policy.TaskRunner
	drillTriggerer drillTriggerer
	svc            *policy.PolicyService
}

func NewPolicyHandler(db *gorm.DB, runner policy.TaskRunner) *PolicyHandler {
	var dt drillTriggerer
	if t, ok := runner.(drillTriggerer); ok {
		dt = t
	}
	return &PolicyHandler{db: db, runner: runner, drillTriggerer: dt}
}

// WithPolicyService injects a PolicyService for business logic delegation.
func (h *PolicyHandler) WithPolicyService(svc *policy.PolicyService) *PolicyHandler {
	h.svc = svc
	return h
}

// service returns the injected PolicyService, or lazily creates one
// from the handler's db and runner (backward-compatible with tests).
func (h *PolicyHandler) service() *policy.PolicyService {
	if h.svc != nil {
		return h.svc
	}
	return policy.NewPolicyService(gormrepo.NewPolicyRepository(h.db), h.runner)
}

type policyRequest struct {
	Name                                                                    string `json:"name" binding:"required"`
	Description                                                             string `json:"description"`
	SourcePath                                                              string `json:"source_path"`
	BackupScope                                                             string `json:"backup_scope"`
	TargetPath                                                              string `json:"target_path"`
	CronSpec                                                                string `json:"cron_spec" binding:"required"`
	ExcludeRules                                                            string `json:"exclude_rules"`
	BwLimit                                                                 int    `json:"bwlimit"`
	RetentionDays                                                           int    `json:"retention_days"`
	MaxConcurrent                                                           int    `json:"max_concurrent"`
	Enabled                                                                 *bool  `json:"enabled"`
	VerifyEnabled                                                           *bool  `json:"verify_enabled"`
	VerifySampleRate                                                        *int   `json:"verify_sample_rate"`
	IsTemplate                                                              *bool  `json:"is_template"`
	PreHook                                                                 string `json:"pre_hook"`
	PostHook                                                                string `json:"post_hook"`
	HookTimeoutSeconds                                                      *int   `json:"hook_timeout_seconds"`
	MaxExecutionSeconds                                                     *int   `json:"max_execution_seconds"`
	MaxRetries                                                              *int   `json:"max_retries"`
	RetryBaseSeconds                                                        *int   `json:"retry_base_seconds"`
	BandwidthSchedule                                                       string `json:"bandwidth_schedule"`
	AppProfile                                                              string `json:"app_profile"`
	AppCredentialID                                                         *uint  `json:"app_credential_id"`
	EscalationPolicyID                                                      *uint  `json:"escalation_policy_id"`
	DrillEnabled                                                            *bool  `json:"drill_enabled"`
	DrillCron                                                               string `json:"drill_cron"`
	DrillTargetNodeID                                                       *uint  `json:"drill_target_node_id"`
	DrillRestorePath                                                        string `json:"drill_restore_path"`
	DrillPreVerify                                                          string `json:"drill_pre_verify"`
	DrillVerify                                                             string `json:"drill_verify"`
	DrillPostVerify                                                         string `json:"drill_post_verify"`
	DrillAutoCleanup                                                        *bool  `json:"drill_auto_cleanup"`
	RPOMinutes                                                              *int   `json:"rpo_minutes"`
	RTOMinutes                                                              *int   `json:"rto_minutes"`
	RetentionMode                                                           string `json:"retention_mode"`
	KeepDaily                                                               *int   `json:"keep_daily"`
	KeepWeekly                                                              *int   `json:"keep_weekly"`
	KeepMonthly                                                             *int   `json:"keep_monthly"`
	KeepYearly                                                              *int   `json:"keep_yearly"`
	NodeIDs                                                                 []uint `json:"node_ids"`
	sourceSet, scopeSet, profileSet, credentialSet, preHookSet, postHookSet bool
}

func (r *policyRequest) UnmarshalJSON(data []byte) error {
	type plain policyRequest
	var value plain
	if err := json.Unmarshal(data, &value); err != nil {
		return err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return err
	}
	for _, key := range []string{"source_path", "backup_scope", "app_profile", "pre_hook", "post_hook"} {
		if raw, ok := fields[key]; ok && string(raw) == "null" {
			return fmt.Errorf("%s cannot be null", key)
		}
	}
	*r = policyRequest(value)
	_, r.sourceSet = fields["source_path"]
	_, r.scopeSet = fields["backup_scope"]
	_, r.profileSet = fields["app_profile"]
	_, r.credentialSet = fields["app_credential_id"]
	_, r.preHookSet = fields["pre_hook"]
	_, r.postHookSet = fields["post_hook"]
	return nil
}

// List godoc
// @Summary      列出备份策略
// @Description  返回所有备份策略列表
// @Tags         policies
// @Security     Bearer
// @Produce      json
// @Success      200  {object}  handlers.Response{data=[]object}
// @Failure      401  {object}  handlers.Response
// @Router       /policies [get]
func (h *PolicyHandler) List(c *gin.Context) {
	query := h.db.WithContext(c.Request.Context()).Order("id asc")

	if nodeIDs, needFilter, err := ownershipNodeFilter(c, h.db); err != nil {
		respondInternalError(c, err)
		return
	} else if needFilter {
		// union 规则：策略关联的任意节点属于 operator 即可见
		query = query.Where("id IN (SELECT policy_id FROM policy_nodes WHERE node_id IN ?)", nodeIDs)
	}

	var policies []model.Policy
	if err := query.Find(&policies).Error; err != nil {
		respondInternalError(c, err)
		return
	}
	nodeIDsByPolicy, err := h.policyNodeIDsByPolicyID(c, policies)
	if err != nil {
		respondInternalError(c, err)
		return
	}
	latestDrillByPolicy, err := h.latestDrillSummaries(c, policies)
	if err != nil {
		respondInternalError(c, err)
		return
	}
	includeHooks := policyResponseIncludesHooks(c)
	result := make([]gin.H, len(policies))
	for i, p := range policies {
		result[i] = buildPolicyResponse(p, nodeIDsByPolicy[p.ID], latestDrillByPolicy[p.ID], includeHooks)
	}
	respondOK(c, result)
}

// Get godoc
// @Summary      获取备份策略详情
// @Description  返回单个备份策略的详细信息
// @Tags         policies
// @Security     Bearer
// @Produce      json
// @Param        id   path      int  true  "策略 ID"
// @Success      200  {object}  handlers.Response{data=object}
// @Failure      401  {object}  handlers.Response
// @Failure      403  {object}  handlers.Response
// @Failure      404  {object}  handlers.Response
// @Router       /policies/{id} [get]
func (h *PolicyHandler) Get(c *gin.Context) {
	id, ok := parseID(c, "id")
	if !ok {
		return
	}
	var p model.Policy
	if err := h.db.WithContext(c.Request.Context()).First(&p, id).Error; err != nil {
		respondNotFound(c, "策略不存在")
		return
	}
	nodeIDsByPolicy, err := h.policyNodeIDsByPolicyID(c, []model.Policy{p})
	if err != nil {
		respondInternalError(c, err)
		return
	}
	nodeIDs := nodeIDsByPolicy[p.ID]
	if allowed, err := authorizePolicyOwnership(c, h.db, policyWithNodeIDs(p, nodeIDs)); err != nil {
		respondInternalError(c, err)
		return
	} else if !allowed {
		respondForbidden(c, "无权访问该策略")
		return
	}
	latestDrill, err := h.latestDrillSummary(c, p.ID)
	if err != nil {
		respondInternalError(c, err)
		return
	}
	respondOK(c, buildPolicyResponse(p, nodeIDs, latestDrill, policyResponseIncludesHooks(c)))
}

// Create godoc
// @Summary      创建备份策略
// @Description  创建新的备份策略（支持应用感知备份：可通过 app_profile 选择数据库类型并关联凭据，自动生成 dump hook）
// @Tags         policies
// @Security     Bearer
// @Accept       json
// @Produce      json
// @Param        body  body      policyRequest  true  "创建策略请求"
// @Success      201   {object}  handlers.Response{data=object}
// @Failure      400   {object}  handlers.Response
// @Failure      401   {object}  handlers.Response
// @Failure      403   {object}  handlers.Response
// @Router       /policies [post]
func (h *PolicyHandler) Create(c *gin.Context) {
	var req policyRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		respondBadRequest(c, "请求参数不合法")
		return
	}

	req.Name = strings.TrimSpace(req.Name)
	req.SourcePath = strings.TrimSpace(req.SourcePath)
	req.TargetPath = strings.TrimSpace(req.TargetPath)
	req.CronSpec = strings.TrimSpace(req.CronSpec)
	req.TargetPath = config.BackupRoot

	if req.Name == "" || req.CronSpec == "" {
		respondBadRequest(c, "请求参数不合法")
		return
	}
	if err := validateCronSpec(req.CronSpec); err != nil {
		respondBadRequest(c, err.Error())
		return
	}
	if err := validatePathChars(req.SourcePath, "source_path"); err != nil {
		respondBadRequest(c, err.Error())
		return
	}

	canManageHooks := policyResponseIncludesHooks(c)

	// 非 admin 不允许设置 hook 命令
	if req.PreHook != "" || req.PostHook != "" {
		if !canManageHooks {
			respondForbidden(c, "仅管理员可配置 hook 命令")
			return
		}
	}
	if req.PreHook != "" {
		if err := policy.ValidateHookCommand(req.PreHook); err != nil {
			respondBadRequest(c, err.Error())
			return
		}
	}
	if req.PostHook != "" {
		if err := policy.ValidateHookCommand(req.PostHook); err != nil {
			respondBadRequest(c, err.Error())
			return
		}
	}

	if req.MaxConcurrent == 0 {
		req.MaxConcurrent = 1
	}
	if req.RetentionDays == 0 {
		req.RetentionDays = 7
	}
	isTemplate := false
	if req.IsTemplate != nil {
		isTemplate = *req.IsTemplate
	}
	enabled := !isTemplate
	if req.Enabled != nil {
		enabled = *req.Enabled
	}
	verifyEnabled := true
	if req.VerifyEnabled != nil {
		verifyEnabled = *req.VerifyEnabled
	}
	verifySampleRate := 0
	if req.VerifySampleRate != nil {
		verifySampleRate = *req.VerifySampleRate
	}

	// 应用感知备份：app_profile 非空时渲染 hook
	preHook := strings.TrimSpace(req.PreHook)
	postHook := strings.TrimSpace(req.PostHook)
	appProfile := strings.TrimSpace(req.AppProfile)

	if appProfile != "" {
		if _, ok := profile.GetProfile(appProfile); !ok {
			respondBadRequest(c, "不支持的应用类型: "+appProfile)
			return
		}
		if req.AppCredentialID == nil || *req.AppCredentialID == 0 {
			respondBadRequest(c, "选择应用类型后必须指定凭据")
			return
		}
		if _, err := profile.ResolveAppProfileAccess(h.db, *req.AppCredentialID); err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				respondBadRequest(c, "指定的凭据不存在")
				return
			}
			respondInternalError(c, err)
			return
		}
		// 内置 profile 自动生成的凭据 hook 在任务运行时从加密凭据即时渲染，
		// 避免将数据库密码固化到 policies.pre_hook/post_hook；管理员手动提供的 hook 保留并加密入库。
	}

	// drill 演练配置校验
	drillEnabled := false
	if req.DrillEnabled != nil {
		drillEnabled = *req.DrillEnabled
	}
	drillCron := strings.TrimSpace(req.DrillCron)
	drillRestorePath := strings.TrimSpace(req.DrillRestorePath)
	if drillRestorePath == "" {
		drillRestorePath = "/tmp/xirang-drill"
	}
	if drillEnabled {
		if drillCron == "" {
			respondBadRequest(c, "启用恢复演练后必须设置 drill_cron")
			return
		}
		if err := validateCronSpec(drillCron); err != nil {
			respondBadRequest(c, "drill_cron 格式不合法: "+err.Error())
			return
		}
		if req.DrillTargetNodeID == nil || *req.DrillTargetNodeID == 0 {
			respondBadRequest(c, "启用恢复演练后必须指定沙箱节点 drill_target_node_id")
			return
		}
		// 沙箱节点不能等于任一备份源节点
		for _, nid := range req.NodeIDs {
			if nid == *req.DrillTargetNodeID {
				respondBadRequest(c, "沙箱节点不能与备份源节点相同")
				return
			}
		}
		if sandboxOK, sandboxErr := authorizeNodeOwnership(c, h.db, *req.DrillTargetNodeID); sandboxErr != nil {
			respondInternalError(c, sandboxErr)
			return
		} else if !sandboxOK {
			respondForbidden(c, "无权将未拥有的节点指定为沙箱节点")
			return
		}
		if err := policy.ValidateDrillRestorePath(drillRestorePath); err != nil {
			respondBadRequest(c, err.Error())
			return
		}
		// 校验 drill 脚本长度
		if len(req.DrillPreVerify) > 4096 {
			respondBadRequest(c, "drill_pre_verify 长度不能超过 4096 个字符")
			return
		}
		if len(req.DrillVerify) > 4096 {
			respondBadRequest(c, "drill_verify 长度不能超过 4096 个字符")
			return
		}
		if len(req.DrillPostVerify) > 4096 {
			respondBadRequest(c, "drill_post_verify 长度不能超过 4096 个字符")
			return
		}
	}
	drillAutoCleanup := true
	if req.DrillAutoCleanup != nil {
		drillAutoCleanup = *req.DrillAutoCleanup
	}

	// GFS 保留模式校验
	retentionMode := strings.TrimSpace(req.RetentionMode)
	if retentionMode == "" {
		retentionMode = "simple"
	}
	if retentionMode != "simple" && retentionMode != "gfs" {
		respondBadRequest(c, "retention_mode 只能是 simple 或 gfs")
		return
	}
	keepDaily := 0
	if req.KeepDaily != nil {
		keepDaily = *req.KeepDaily
	}
	keepWeekly := 0
	if req.KeepWeekly != nil {
		keepWeekly = *req.KeepWeekly
	}
	keepMonthly := 0
	if req.KeepMonthly != nil {
		keepMonthly = *req.KeepMonthly
	}
	keepYearly := 0
	if req.KeepYearly != nil {
		keepYearly = *req.KeepYearly
	}
	if retentionMode == "gfs" && keepDaily == 0 && keepWeekly == 0 && keepMonthly == 0 && keepYearly == 0 {
		respondBadRequest(c, "GFS 模式下至少需要设置一个保留数量（keep_daily/weekly/monthly/yearly）")
		return
	}
	// RPO/RTO 目标
	rpoMinutes := 0
	if req.RPOMinutes != nil {
		rpoMinutes = *req.RPOMinutes
	}
	rtoMinutes := 0
	if req.RTOMinutes != nil {
		rtoMinutes = *req.RTOMinutes
	}

	p := model.Policy{
		Name:               req.Name,
		Description:        strings.TrimSpace(req.Description),
		SourcePath:         req.SourcePath,
		BackupScope:        strings.TrimSpace(req.BackupScope),
		TargetPath:         req.TargetPath,
		CronSpec:           req.CronSpec,
		ExcludeRules:       strings.TrimSpace(req.ExcludeRules),
		BwLimit:            req.BwLimit,
		RetentionDays:      req.RetentionDays,
		MaxConcurrent:      req.MaxConcurrent,
		Enabled:            enabled,
		VerifyEnabled:      verifyEnabled,
		VerifySampleRate:   verifySampleRate,
		IsTemplate:         isTemplate,
		PreHook:            preHook,
		PostHook:           postHook,
		AppProfile:         appProfile,
		AppCredentialID:    req.AppCredentialID,
		EscalationPolicyID: req.EscalationPolicyID,
		BandwidthSchedule:  strings.TrimSpace(req.BandwidthSchedule),
		DrillEnabled:       drillEnabled,
		DrillCron:          drillCron,
		DrillTargetNodeID:  req.DrillTargetNodeID,
		DrillRestorePath:   drillRestorePath,
		DrillPreVerify:     strings.TrimSpace(req.DrillPreVerify),
		DrillVerify:        strings.TrimSpace(req.DrillVerify),
		DrillPostVerify:    strings.TrimSpace(req.DrillPostVerify),
		DrillAutoCleanup:   drillAutoCleanup,
		RPOMinutes:         rpoMinutes,
		RTOMinutes:         rtoMinutes,
		RetentionMode:      retentionMode,
		KeepDaily:          keepDaily,
		KeepWeekly:         keepWeekly,
		KeepMonthly:        keepMonthly,
		KeepYearly:         keepYearly,
	}
	if err := policy.ValidateBackupScope(p); err != nil {
		respondBadRequest(c, err.Error())
		return
	}
	// Materialize model defaults before the shared struct-create boundary so
	// omitted request fields retain their historical defaults while explicit
	// false/0 values can be restored after GORM's default callback.
	if p.HookTimeoutSeconds == 0 {
		p.HookTimeoutSeconds = 300
	}
	if p.MaxRetries == 0 {
		p.MaxRetries = 2
	}
	if p.RetryBaseSeconds == 0 {
		p.RetryBaseSeconds = 30
	}
	if req.HookTimeoutSeconds != nil {
		if *req.HookTimeoutSeconds < 0 || *req.HookTimeoutSeconds > 3600 {
			respondBadRequest(c, "hook 超时时间必须在 0-3600 秒之间")
			return
		}
		p.HookTimeoutSeconds = *req.HookTimeoutSeconds
	}
	if req.MaxExecutionSeconds != nil {
		if *req.MaxExecutionSeconds < 0 || *req.MaxExecutionSeconds > 7*86400 {
			respondBadRequest(c, "任务最大执行秒数必须在 0-604800 (7 天) 之间，0=使用全局兜底")
			return
		}
		p.MaxExecutionSeconds = *req.MaxExecutionSeconds
	}
	if req.MaxRetries != nil {
		if *req.MaxRetries < 0 || *req.MaxRetries > 10 {
			respondBadRequest(c, "最大重试次数必须在 0-10 之间")
			return
		}
		p.MaxRetries = *req.MaxRetries
	}
	if req.RetryBaseSeconds != nil {
		if *req.RetryBaseSeconds < 1 || *req.RetryBaseSeconds > 3600 {
			respondBadRequest(c, "重试基础间隔必须在 1-3600 秒之间")
			return
		}
		p.RetryBaseSeconds = *req.RetryBaseSeconds
	}

	err := referenceWriteTransaction(h.db, func(tx *gorm.DB) error {
		if err := policy.LockTargetOwnershipSpace(tx); err != nil {
			return err
		}
		if err := lockPolicyReferences(tx, req.NodeIDs, p.DrillTargetNodeID, false); err != nil {
			return err
		}
		if err := policy.ValidateBackupScopeCredential(tx, p); err != nil {
			return err
		}
		if err := model.CreatePolicyWithExplicitValues(tx, &p, model.PolicyCreateExplicitColumns()...); err != nil {
			return err
		}
		if len(req.NodeIDs) > 0 {
			for _, nid := range req.NodeIDs {
				pn := model.PolicyNode{PolicyID: p.ID, NodeID: nid}
				if err := tx.Create(&pn).Error; err != nil {
					return err
				}
			}
			if !p.IsTemplate {
				if err := policy.SyncPolicyTasks(tx, h.runner, p, req.NodeIDs); err != nil {
					return err
				}
			}
		}
		actorID := uint(0)
		if middleware.CurrentRole(c) == "admin" {
			actorID = middleware.CurrentUserID(c)
		}
		return recordPolicyAutoLinks(c.Request.Context(), tx, p, actorID)
	})
	if err != nil {
		respondBadRequest(c, err.Error())
		return
	}
	if h.runner != nil && !p.IsTemplate {
		if err := policy.SyncPolicySchedules(h.db, h.runner, p.ID); err != nil {
			respondInternalError(c, err)
			return
		}
	}

	// 重新加载以获取关联节点
	h.db.Preload("Nodes").First(&p, p.ID)
	respondCreated(c, buildPolicyResponse(p, policyNodeIDsFromLoadedNodes(p), nil, policyResponseIncludesHooks(c)))
}

// Update godoc
// @Summary      更新备份策略
// @Description  更新备份策略配置（支持应用感知备份：可通过 app_profile 选择数据库类型并关联凭据，自动生成 dump hook）
// @Tags         policies
// @Security     Bearer
// @Accept       json
// @Produce      json
// @Param        id    path      int            true  "策略 ID"
// @Param        body  body      policyRequest  true  "更新策略请求"
// @Success      200   {object}  handlers.Response{data=object}
// @Failure      400   {object}  handlers.Response
// @Failure      401   {object}  handlers.Response
// @Failure      404   {object}  handlers.Response
// @Failure      409   {object}  handlers.Response
// @Router       /policies/{id} [put]
func (h *PolicyHandler) Update(c *gin.Context) {
	id, ok := parseID(c, "id")
	if !ok {
		return
	}
	var req policyRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		respondBadRequest(c, "请求参数不合法")
		return
	}

	var p model.Policy
	if err := h.db.First(&p, id).Error; err != nil {
		respondNotFound(c, "策略不存在")
		return
	}

	req.Name = strings.TrimSpace(req.Name)
	req.SourcePath = strings.TrimSpace(req.SourcePath)
	req.TargetPath = strings.TrimSpace(req.TargetPath)
	req.CronSpec = strings.TrimSpace(req.CronSpec)
	if req.Name == "" {
		req.Name = p.Name
	}
	if !req.sourceSet {
		req.SourcePath = p.SourcePath
	}
	if !req.scopeSet {
		req.BackupScope = p.BackupScope
	}
	if !req.profileSet {
		req.AppProfile = p.AppProfile
	}
	if req.TargetPath == "" {
		req.TargetPath = p.TargetPath
	}
	if req.CronSpec == "" {
		req.CronSpec = p.CronSpec
	}

	if err := validateCronSpec(req.CronSpec); err != nil {
		respondBadRequest(c, err.Error())
		return
	}
	if err := validatePathChars(req.SourcePath, "source_path"); err != nil {
		respondBadRequest(c, err.Error())
		return
	}

	canManageHooks := policyResponseIncludesHooks(c)

	// 非 admin 不允许设置 hook 命令
	if req.PreHook != "" || req.PostHook != "" {
		if !canManageHooks {
			respondForbidden(c, "仅管理员可配置 hook 命令")
			return
		}
	}
	if req.MaxConcurrent == 0 {
		req.MaxConcurrent = p.MaxConcurrent
		if req.MaxConcurrent == 0 {
			req.MaxConcurrent = 1
		}
	}
	if req.RetentionDays == 0 {
		req.RetentionDays = p.RetentionDays
		if req.RetentionDays == 0 {
			req.RetentionDays = 7
		}
	}

	// 应用感知备份：app_profile 非空时渲染 hook
	appProfile := strings.TrimSpace(req.AppProfile)
	updatePreHook := strings.TrimSpace(req.PreHook)
	updatePostHook := strings.TrimSpace(req.PostHook)
	if !req.preHookSet {
		updatePreHook = p.PreHook
	}
	if !req.postHookSet {
		updatePostHook = p.PostHook
	}
	if !canManageHooks {
		updatePreHook = p.PreHook
		updatePostHook = p.PostHook
	}

	if appProfile != "" {
		if _, ok := profile.GetProfile(appProfile); !ok {
			respondBadRequest(c, "不支持的应用类型: "+appProfile)
			return
		}
		appCredentialID := req.AppCredentialID
		if appCredentialID == nil && !req.credentialSet {
			appCredentialID = p.AppCredentialID
		}
		if appCredentialID == nil || *appCredentialID == 0 {
			respondBadRequest(c, "选择应用类型后必须指定凭据")
			return
		}
		if _, err := profile.ResolveAppProfileAccess(h.db, *appCredentialID); err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				respondBadRequest(c, "指定的凭据不存在")
				return
			}
			respondInternalError(c, err)
			return
		}
		req.AppCredentialID = appCredentialID
		// 内置 profile 自动生成的凭据 hook 在任务运行时从加密凭据即时渲染，
		// 避免将数据库密码固化到 policies.pre_hook/post_hook；管理员手动提供的 hook 保留并加密入库。
	}

	// drill 演练配置校验
	drillEnabledUpdate := p.DrillEnabled
	if req.DrillEnabled != nil {
		drillEnabledUpdate = *req.DrillEnabled
	}
	drillCronUpdate := strings.TrimSpace(req.DrillCron)
	if drillCronUpdate == "" && req.DrillEnabled == nil {
		drillCronUpdate = p.DrillCron
	}
	drillTargetNodeIDUpdate := req.DrillTargetNodeID
	if drillTargetNodeIDUpdate == nil && req.DrillEnabled == nil {
		drillTargetNodeIDUpdate = p.DrillTargetNodeID
	}
	drillPathUpdate := strings.TrimSpace(req.DrillRestorePath)
	if drillPathUpdate == "" && req.DrillEnabled == nil {
		drillPathUpdate = p.DrillRestorePath
	}
	if drillPathUpdate == "" {
		drillPathUpdate = "/tmp/xirang-drill"
	}
	drillPreVerifyUpdate := strings.TrimSpace(req.DrillPreVerify)
	if drillPreVerifyUpdate == "" && req.DrillEnabled == nil {
		drillPreVerifyUpdate = p.DrillPreVerify
	}
	drillVerifyUpdate := strings.TrimSpace(req.DrillVerify)
	if drillVerifyUpdate == "" && req.DrillEnabled == nil {
		drillVerifyUpdate = p.DrillVerify
	}
	drillPostVerifyUpdate := strings.TrimSpace(req.DrillPostVerify)
	if drillPostVerifyUpdate == "" && req.DrillEnabled == nil {
		drillPostVerifyUpdate = p.DrillPostVerify
	}
	if drillEnabledUpdate {
		if drillCronUpdate == "" {
			respondBadRequest(c, "启用恢复演练后必须设置 drill_cron")
			return
		}
		if err := validateCronSpec(drillCronUpdate); err != nil {
			respondBadRequest(c, "drill_cron 格式不合法: "+err.Error())
			return
		}
		if drillTargetNodeIDUpdate == nil || *drillTargetNodeIDUpdate == 0 {
			respondBadRequest(c, "启用恢复演练后必须指定沙箱节点 drill_target_node_id")
			return
		}
		// 沙箱节点不能等于任一备份源节点
		if req.NodeIDs != nil {
			for _, nid := range req.NodeIDs {
				if nid == *drillTargetNodeIDUpdate {
					respondBadRequest(c, "沙箱节点不能与备份源节点相同")
					return
				}
			}
		}
		if sandboxOK, sandboxErr := authorizeNodeOwnership(c, h.db, *drillTargetNodeIDUpdate); sandboxErr != nil {
			respondInternalError(c, sandboxErr)
			return
		} else if !sandboxOK {
			respondForbidden(c, "无权将未拥有的节点指定为沙箱节点")
			return
		}
		if err := policy.ValidateDrillRestorePath(drillPathUpdate); err != nil {
			respondBadRequest(c, err.Error())
			return
		}
		if len(drillPreVerifyUpdate) > 4096 {
			respondBadRequest(c, "drill_pre_verify 长度不能超过 4096 个字符")
			return
		}
		if len(drillVerifyUpdate) > 4096 {
			respondBadRequest(c, "drill_verify 长度不能超过 4096 个字符")
			return
		}
		if len(drillPostVerifyUpdate) > 4096 {
			respondBadRequest(c, "drill_post_verify 长度不能超过 4096 个字符")
			return
		}
	}
	previousEnabled := p.Enabled

	// GFS 保留模式校验
	retentionModeUpdate := strings.TrimSpace(req.RetentionMode)
	if retentionModeUpdate == "" {
		retentionModeUpdate = p.RetentionMode
		if retentionModeUpdate == "" {
			retentionModeUpdate = "simple"
		}
	}
	if retentionModeUpdate != "simple" && retentionModeUpdate != "gfs" {
		respondBadRequest(c, "retention_mode 只能是 simple 或 gfs")
		return
	}
	keepDailyUpdate := p.KeepDaily
	if req.KeepDaily != nil {
		keepDailyUpdate = *req.KeepDaily
	}
	keepWeeklyUpdate := p.KeepWeekly
	if req.KeepWeekly != nil {
		keepWeeklyUpdate = *req.KeepWeekly
	}
	keepMonthlyUpdate := p.KeepMonthly
	if req.KeepMonthly != nil {
		keepMonthlyUpdate = *req.KeepMonthly
	}
	keepYearlyUpdate := p.KeepYearly
	if req.KeepYearly != nil {
		keepYearlyUpdate = *req.KeepYearly
	}
	if retentionModeUpdate == "gfs" && keepDailyUpdate == 0 && keepWeeklyUpdate == 0 && keepMonthlyUpdate == 0 && keepYearlyUpdate == 0 {
		respondBadRequest(c, "GFS 模式下至少需要设置一个保留数量（keep_daily/weekly/monthly/yearly）")
		return
	}
	// RPO/RTO 目标
	rpoMinutesUpdate := p.RPOMinutes
	if req.RPOMinutes != nil {
		rpoMinutesUpdate = *req.RPOMinutes
	}
	rtoMinutesUpdate := p.RTOMinutes
	if req.RTOMinutes != nil {
		rtoMinutesUpdate = *req.RTOMinutes
	}

	p.Name = req.Name
	p.Description = strings.TrimSpace(req.Description)
	p.SourcePath = req.SourcePath
	p.BackupScope = strings.TrimSpace(req.BackupScope)
	p.TargetPath = req.TargetPath
	p.CronSpec = req.CronSpec
	p.ExcludeRules = strings.TrimSpace(req.ExcludeRules)
	p.BwLimit = req.BwLimit
	p.RetentionDays = req.RetentionDays
	p.MaxConcurrent = req.MaxConcurrent
	if req.Enabled != nil {
		p.Enabled = *req.Enabled
	}
	if req.VerifyEnabled != nil {
		p.VerifyEnabled = *req.VerifyEnabled
	}
	if req.VerifySampleRate != nil {
		p.VerifySampleRate = *req.VerifySampleRate
	}
	if req.IsTemplate != nil {
		p.IsTemplate = *req.IsTemplate
	}
	p.PreHook = updatePreHook
	p.PostHook = updatePostHook
	p.AppProfile = appProfile
	p.AppCredentialID = req.AppCredentialID
	p.EscalationPolicyID = req.EscalationPolicyID
	p.BandwidthSchedule = strings.TrimSpace(req.BandwidthSchedule)
	p.DrillEnabled = drillEnabledUpdate
	p.DrillCron = drillCronUpdate
	p.DrillTargetNodeID = drillTargetNodeIDUpdate
	p.DrillRestorePath = drillPathUpdate
	p.DrillPreVerify = drillPreVerifyUpdate
	p.DrillVerify = drillVerifyUpdate
	p.DrillPostVerify = drillPostVerifyUpdate
	if req.DrillAutoCleanup != nil {
		p.DrillAutoCleanup = *req.DrillAutoCleanup
	}
	p.RPOMinutes = rpoMinutesUpdate
	p.RTOMinutes = rtoMinutesUpdate
	p.RetentionMode = retentionModeUpdate
	p.KeepDaily = keepDailyUpdate
	p.KeepWeekly = keepWeeklyUpdate
	p.KeepMonthly = keepMonthlyUpdate
	p.KeepYearly = keepYearlyUpdate
	if req.HookTimeoutSeconds != nil {
		if *req.HookTimeoutSeconds < 0 || *req.HookTimeoutSeconds > 3600 {
			respondBadRequest(c, "hook 超时时间必须在 0-3600 秒之间")
			return
		}
		p.HookTimeoutSeconds = *req.HookTimeoutSeconds
	}
	if req.MaxExecutionSeconds != nil {
		if *req.MaxExecutionSeconds < 0 || *req.MaxExecutionSeconds > 7*86400 {
			respondBadRequest(c, "任务最大执行秒数必须在 0-604800 (7 天) 之间，0=使用全局兜底")
			return
		}
		p.MaxExecutionSeconds = *req.MaxExecutionSeconds
	}
	if req.MaxRetries != nil {
		if *req.MaxRetries < 0 || *req.MaxRetries > 10 {
			respondBadRequest(c, "最大重试次数必须在 0-10 之间")
			return
		}
		p.MaxRetries = *req.MaxRetries
	}
	if req.RetryBaseSeconds != nil {
		if *req.RetryBaseSeconds < 1 || *req.RetryBaseSeconds > 3600 {
			respondBadRequest(c, "重试基础间隔必须在 1-3600 秒之间")
			return
		}
		p.RetryBaseSeconds = *req.RetryBaseSeconds
	}

	err := referenceWriteTransaction(h.db, func(tx *gorm.DB) error {
		if err := policy.LockTargetOwnershipSpace(tx); err != nil {
			return err
		}
		var current model.Policy
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&current, p.ID).Error; err != nil {
			return err
		}
		p.TargetPath = current.TargetPath
		if strings.TrimSpace(p.TargetPath) == "" {
			p.TargetPath = config.BackupRoot
		}
		if !req.sourceSet {
			p.SourcePath = current.SourcePath
		}
		if !req.scopeSet {
			p.BackupScope = current.BackupScope
		}
		if !req.profileSet {
			p.AppProfile = current.AppProfile
		}
		if !req.credentialSet && p.AppProfile != "" {
			p.AppCredentialID = current.AppCredentialID
		}
		if !req.preHookSet || !canManageHooks {
			p.PreHook = current.PreHook
		}
		if !req.postHookSet || !canManageHooks {
			p.PostHook = current.PostHook
		}
		if current.BackupScope == "" && profile.LegacyExportSource(current.AppProfile, current.SourcePath) &&
			(current.SourcePath != p.SourcePath || current.BackupScope != p.BackupScope || current.AppProfile != p.AppProfile) {
			if !current.IsTemplate {
				return errLegacyPolicyRepairRequired
			}
			var count int64
			if err := tx.Model(&model.Task{}).Where("policy_id = ? AND source = ?", current.ID, "policy").Count(&count).Error; err != nil {
				return err
			}
			if count > 0 {
				return errLegacyPolicyRepairRequired
			}
		}
		if err := policy.ValidateBackupScopeTransition(tx, current, p); err != nil {
			return err
		}
		if err := normalizeProfileHookUpdate(tx, current, &p); err != nil {
			return err
		}
		if err := policy.ValidateBackupScopeCredential(tx, p); err != nil {
			return err
		}
		if canManageHooks {
			for _, cmd := range []string{p.PreHook, p.PostHook} {
				if err := policy.ValidateHookCommand(cmd); err != nil {
					return err
				}
			}
		}
		previousEnabled = current.Enabled
		if req.Enabled == nil {
			p.Enabled = current.Enabled
		}
		if req.IsTemplate == nil {
			p.IsTemplate = current.IsTemplate
		}
		if !current.IsTemplate && p.IsTemplate {
			var count int64
			if err := tx.Model(&model.Task{}).Where("policy_id = ?", p.ID).Count(&count).Error; err != nil {
				return err
			}
			if count > 0 {
				return errPolicyHasLinkedTasks
			}
		}
		// SyncPolicyTasks validates the targets of every task; schedule changes
		// lock this policy's tasks. Take those rows before node references so
		// compensation and retry writers cannot form a Task/Node lock cycle.
		if (req.NodeIDs != nil || current.SourcePath != p.SourcePath || current.BackupScope != p.BackupScope) && !p.IsTemplate {
			var tasks []model.Task
			if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Select("id").Order("id").Find(&tasks).Error; err != nil {
				return err
			}
		} else if previousEnabled != p.Enabled {
			var tasks []model.Task
			if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Select("id").Where("policy_id = ?", p.ID).Order("id").Find(&tasks).Error; err != nil {
				return err
			}
		}
		allowMissingDrill := req.DrillTargetNodeID == nil && req.DrillEnabled == nil &&
			current.DrillTargetNodeID != nil && p.DrillTargetNodeID != nil &&
			*current.DrillTargetNodeID == *p.DrillTargetNodeID
		if err := lockPolicyReferences(tx, req.NodeIDs, p.DrillTargetNodeID, allowMissingDrill); err != nil {
			return err
		}
		if err := tx.Save(&p).Error; err != nil {
			return err
		}
		// 替换策略-节点关联
		if req.NodeIDs != nil {
			if err := tx.Where("policy_id = ?", p.ID).Delete(&model.PolicyNode{}).Error; err != nil {
				return err
			}
			for _, nid := range req.NodeIDs {
				pn := model.PolicyNode{PolicyID: p.ID, NodeID: nid}
				if err := tx.Create(&pn).Error; err != nil {
					return err
				}
			}
			// 模板策略不生成任务
			if !p.IsTemplate {
				if err := policy.SyncPolicyTasks(tx, h.runner, p, req.NodeIDs); err != nil {
					return err
				}
			}
		}
		if req.NodeIDs == nil && !p.IsTemplate && (current.SourcePath != p.SourcePath || current.BackupScope != p.BackupScope) {
			var nodeIDs []uint
			if err := tx.Model(&model.PolicyNode{}).Where("policy_id = ?", p.ID).Pluck("node_id", &nodeIDs).Error; err != nil {
				return err
			}
			if err := policy.SyncPolicyTasks(tx, h.runner, p, nodeIDs); err != nil {
				return err
			}
		}
		// 策略从启用变为禁用时，暂停所有关联任务的调度
		if previousEnabled && !p.Enabled {
			if err := policy.PauseTasksForPolicy(tx, h.runner, p.ID); err != nil {
				return err
			}
		}
		// 策略从禁用变为启用时，恢复所有关联任务的调度
		if !previousEnabled && p.Enabled {
			if err := policy.ResumeTasksForPolicy(tx, h.runner, p.ID, p.CronSpec); err != nil {
				return err
			}
		}
		actorID := uint(0)
		if middleware.CurrentRole(c) == "admin" {
			actorID = middleware.CurrentUserID(c)
		}
		return recordPolicyAutoLinks(c.Request.Context(), tx, p, actorID)
	})
	if err != nil {
		if errors.Is(err, errLegacyPolicyRepairRequired) {
			respondConflictData(c, err.Error(), gin.H{"error_code": "database_repair_required"})
			return
		}
		if errors.Is(err, policy.ErrBackupScopeChangeBlocked) {
			respondConflictData(c, err.Error(), gin.H{"error_code": "backup_scope_change_blocked"})
			return
		}
		if errors.Is(err, errPolicyHasLinkedTasks) || errors.Is(err, errStaleProfileHook) {
			respondConflict(c, err.Error())
			return
		}
		respondBadRequest(c, err.Error())
		return
	}
	if h.runner != nil {
		if err := policy.SyncPolicySchedules(h.db, h.runner, p.ID); err != nil {
			respondInternalError(c, err)
			return
		}
	}

	h.db.Preload("Nodes").First(&p, p.ID)
	respondOK(c, buildPolicyResponse(p, policyNodeIDsFromLoadedNodes(p), nil, policyResponseIncludesHooks(c)))
}

// Delete godoc
// @Summary      删除备份策略
// @Description  删除指定备份策略及关联的节点绑定
// @Tags         policies
// @Security     Bearer
// @Produce      json
// @Param        id   path      int  true  "策略 ID"
// @Success      200  {object}  handlers.Response
// @Failure      401  {object}  handlers.Response
// @Failure      404  {object}  handlers.Response
// @Router       /policies/{id} [delete]
func (h *PolicyHandler) Delete(c *gin.Context) {
	id, ok := parseID(c, "id")
	if !ok {
		return
	}

	var orphanedTaskIDs []uint
	if h.runner != nil {
		if err := h.db.Model(&model.Task{}).
			Where("policy_id = ? AND source = ?", id, "policy").
			Pluck("id", &orphanedTaskIDs).Error; err != nil {
			respondInternalError(c, err)
			return
		}
	}

	err := h.db.Transaction(func(tx *gorm.DB) error {
		if err := policy.LockTargetOwnershipSpace(tx); err != nil {
			return err
		}
		// 先将关联任务标记为孤立并移除调度
		if h.runner != nil {
			if err := policy.OrphanTasksForPolicy(tx, h.runner, id); err != nil {
				return err
			}
		}
		// 删除策略-节点关联
		if err := tx.Where("policy_id = ?", id).Delete(&model.PolicyNode{}).Error; err != nil {
			return err
		}
		// 删除策略
		if err := tx.Delete(&model.Policy{}, id).Error; err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		respondInternalError(c, err)
		return
	}
	if h.runner != nil {
		policy.RemovePolicySchedules(h.runner, orphanedTaskIDs)
	}
	respondMessage(c, "deleted")
}

// TriggerDrill godoc
// @Summary      手动触发恢复演练
// @Description  立即对指定策略执行一次恢复演练（不等 cron）
// @Tags         policies
// @Security     Bearer
// @Produce      json
// @Param        id   path      int  true  "策略 ID"
// @Success      200  {object}  handlers.Response{data=object}
// @Failure      400  {object}  handlers.Response
// @Failure      404  {object}  handlers.Response
// @Failure      503  {object}  handlers.Response
// @Router       /policies/{id}/drill-trigger [post]
func (h *PolicyHandler) respondDrillUnavailable(c *gin.Context, policy model.Policy) {
	const safeMessage = "恢复演练功能暂不可用"
	writeCredentialAuditFromGin(c, h.db, credentialaudit.Event{
		Action:       "drill.trigger",
		Purpose:      sshutil.PurposeDrill,
		PolicyID:     credentialaudit.PtrUint(policy.ID),
		Outcome:      credentialaudit.OutcomeBlocked,
		ErrorMessage: safeMessage,
		Metadata: map[string]any{
			"node_count": len(policy.Nodes),
		},
	})
	respondServiceUnavailable(c, safeMessage)
}
func (h *PolicyHandler) TriggerDrill(c *gin.Context) {
	id, ok := parseID(c, "id")
	if !ok {
		return
	}

	var policy model.Policy
	if err := h.db.Preload("Nodes").First(&policy, id).Error; err != nil {
		respondNotFound(c, "策略不存在")
		return
	}
	if allowed, err := authorizePolicyOwnership(c, h.db, policy); err != nil {
		respondInternalError(c, err)
		return
	} else if !allowed {
		respondForbidden(c, "无权访问该策略")
		return
	}
	// Sandbox (drill target) must also be owned — source-node ownership alone
	// must not authorize writes on an unowned restore host.
	if policy.DrillTargetNodeID != nil && *policy.DrillTargetNodeID > 0 {
		sandboxOK, sandboxErr := authorizeNodeOwnership(c, h.db, *policy.DrillTargetNodeID)
		if sandboxErr != nil {
			respondInternalError(c, sandboxErr)
			return
		}
		if !sandboxOK {
			respondForbidden(c, "无权使用该策略的沙箱节点执行恢复演练")
			return
		}
	}
	// Shared-policy operators may only drill using backup tasks on nodes they own.
	// Nil allowed set = unrestricted (admin); non-nil filters findTaskForPolicy.
	var allowedSourceNodeIDs []uint
	if ownedIDs, needFilter, err := ownershipNodeFilter(c, h.db); err != nil {
		respondInternalError(c, err)
		return
	} else if needFilter {
		allowedSourceNodeIDs = ownedIDs
		if allowedSourceNodeIDs == nil {
			allowedSourceNodeIDs = []uint{}
		}
	}
	// Check the process-wide transport capability before inspecting any
	// policy-specific drill flag or configuration. Production deliberately
	// leaves this capability disabled until source-to-sandbox transport is
	// available, so every authorized request gets the same sanitized 503
	// without creating a doomed TaskRun.
	if availability, ok := h.drillTriggerer.(drillAvailability); ok && !availability.DrillAvailable() {
		h.respondDrillUnavailable(c, policy)
		return
	}
	if !policy.DrillEnabled {
		respondBadRequest(c, "该策略未启用恢复演练")
		return
	}
	if h.drillTriggerer == nil {
		respondInternalError(c, fmt.Errorf("恢复演练功能不可用"))
		return
	}

	taskRunID, err := h.drillTriggerer.TriggerDrill(policy.ID, allowedSourceNodeIDs)
	if err != nil {
		if errors.Is(err, taskpkg.ErrDrillUnavailable) {
			const safeMessage = "恢复演练功能暂不可用"
			writeCredentialAuditFromGin(c, h.db, credentialaudit.Event{
				Action:       "drill.trigger",
				Purpose:      sshutil.PurposeDrill,
				PolicyID:     credentialaudit.PtrUint(policy.ID),
				Outcome:      credentialaudit.OutcomeBlocked,
				ErrorMessage: safeMessage,
				Metadata: map[string]any{
					"node_count": len(policy.Nodes),
				},
			})
			respondServiceUnavailable(c, safeMessage)
			return
		}
		writeCredentialAuditFromGin(c, h.db, credentialaudit.Event{
			Action:       "drill.trigger",
			Purpose:      sshutil.PurposeDrill,
			PolicyID:     credentialaudit.PtrUint(policy.ID),
			Outcome:      credentialaudit.OutcomeFailure,
			ErrorMessage: err.Error(),
			Metadata: map[string]any{
				"node_count": len(policy.Nodes),
			},
		})
		respondBadRequest(c, err.Error())
		return
	}
	writeCredentialAuditFromGin(c, h.db, credentialaudit.Event{
		Action:    "drill.trigger",
		Purpose:   sshutil.PurposeDrill,
		PolicyID:  credentialaudit.PtrUint(policy.ID),
		TaskRunID: credentialaudit.PtrUint(taskRunID),
		Outcome:   credentialaudit.OutcomeSuccess,
		Metadata: map[string]any{
			"node_count": len(policy.Nodes),
		},
	})
	respondOK(c, gin.H{"task_run_id": taskRunID, "message": "恢复演练已触发"})
}

type latestDrillSummary struct {
	TaskRunID          uint       `json:"task_run_id"`
	Status             string     `json:"status"`
	FailedStep         string     `json:"failed_step"`
	ConfidenceEligible bool       `json:"confidence_eligible"`
	StartedAt          *time.Time `json:"started_at"`
	FinishedAt         *time.Time `json:"finished_at"`
	DurationMs         int64      `json:"duration_ms"`
}

func buildLatestDrillSummary(e model.RestoreDrillEvidence) *latestDrillSummary {
	return &latestDrillSummary{
		TaskRunID:          e.TaskRunID,
		Status:             e.Status,
		FailedStep:         e.FailedStep,
		ConfidenceEligible: e.ConfidenceEligible,
		StartedAt:          e.StartedAt,
		FinishedAt:         e.FinishedAt,
		DurationMs:         e.DurationMs,
	}
}

func (h *PolicyHandler) latestDrillSummary(c *gin.Context, policyID uint) (*latestDrillSummary, error) {
	summaries, err := h.latestDrillSummaries(c, []model.Policy{{ID: policyID}})
	if err != nil {
		return nil, err
	}
	return summaries[policyID], nil
}

func (h *PolicyHandler) latestDrillSummaries(c *gin.Context, policies []model.Policy) (map[uint]*latestDrillSummary, error) {
	result := make(map[uint]*latestDrillSummary, len(policies))
	if len(policies) == 0 {
		return result, nil
	}
	policyIDs := make([]uint, 0, len(policies))
	for _, p := range policies {
		policyIDs = append(policyIDs, p.ID)
	}

	ownedIDs, needFilter, err := ownershipNodeFilter(c, h.db)
	if err != nil {
		return nil, err
	}
	// Operators must not see drill evidence from tasks/sandboxes they do not own.
	if needFilter && len(ownedIDs) == 0 {
		return result, nil
	}

	query := h.db.WithContext(c.Request.Context()).Model(&model.RestoreDrillEvidence{}).Where("policy_id IN ?", policyIDs)
	if needFilter {
		// A migrated task's current node does not prove ownership of the
		// source node captured when the drill was run.
		userID := middleware.CurrentUserID(c)
		visibleRuns := h.db.Model(&model.TaskRun{}).Select("task_runs.id").
			Where("task_runs.id = restore_drill_evidences.task_run_id AND task_runs.task_id = restore_drill_evidences.task_id AND task_runs.trigger_type = ?", "drill")
		visibleRuns = middleware.DrillRunVisibility(visibleRuns, "task_runs", userID)
		query = query.Where(
			"task_id IN (SELECT id FROM tasks WHERE node_id IN (SELECT node_id FROM node_owners WHERE user_id = ?)) AND sandbox_node_id IN (SELECT node_id FROM node_owners WHERE user_id = ?) AND EXISTS (?)",
			userID, userID, visibleRuns,
		)
	}

	var evidences []model.RestoreDrillEvidence
	if err := query.Order("policy_id asc, created_at desc, id desc").Find(&evidences).Error; err != nil {
		return nil, err
	}
	for _, evidence := range evidences {
		if _, exists := result[evidence.PolicyID]; exists {
			continue
		}
		result[evidence.PolicyID] = buildLatestDrillSummary(evidence)
	}
	return result, nil
}

func (h *PolicyHandler) policyNodeIDsByPolicyID(c *gin.Context, policies []model.Policy) (map[uint][]uint, error) {
	result := make(map[uint][]uint, len(policies))
	if len(policies) == 0 {
		return result, nil
	}
	policyIDs := make([]uint, 0, len(policies))
	for _, p := range policies {
		policyIDs = append(policyIDs, p.ID)
	}

	ownedIDs, needFilter, err := ownershipNodeFilter(c, h.db)
	if err != nil {
		return nil, err
	}
	ownedSet := make(map[uint]struct{}, len(ownedIDs))
	if needFilter {
		for _, id := range ownedIDs {
			ownedSet[id] = struct{}{}
		}
	}

	var links []model.PolicyNode
	if err := h.db.WithContext(c.Request.Context()).Where("policy_id IN ?", policyIDs).Order("policy_id asc, node_id asc").Find(&links).Error; err != nil {
		return nil, err
	}
	for _, link := range links {
		// Shared policies: only return node IDs the operator is authorized to see.
		if needFilter {
			if _, ok := ownedSet[link.NodeID]; !ok {
				continue
			}
		}
		result[link.PolicyID] = append(result[link.PolicyID], link.NodeID)
	}
	return result, nil
}

func policyResponseIncludesHooks(c *gin.Context) bool {
	role, _ := c.Get("role")
	return role == "admin"
}

func policyNodeIDsFromLoadedNodes(p model.Policy) []uint {
	nodeIDs := make([]uint, len(p.Nodes))
	for i, n := range p.Nodes {
		nodeIDs[i] = n.ID
	}
	return nodeIDs
}

func policyWithNodeIDs(p model.Policy, nodeIDs []uint) model.Policy {
	p.Nodes = make([]model.Node, len(nodeIDs))
	for i, id := range nodeIDs {
		p.Nodes[i] = model.Node{ID: id}
	}
	return p
}

// buildPolicyResponse 构建策略响应，避免序列化 Node 中的敏感字段（Password/PrivateKey）。
func buildPolicyResponse(p model.Policy, nodeIDs []uint, latestDrill *latestDrillSummary, includeHooks bool) gin.H {
	responseNodeIDs := append([]uint(nil), nodeIDs...)
	if responseNodeIDs == nil {
		responseNodeIDs = []uint{}
	}
	preHook := ""
	postHook := ""
	drillPreVerify := ""
	drillVerify := ""
	drillPostVerify := ""
	if includeHooks {
		// Hooks and drill verify scripts may embed paths/commands/credentials.
		// Only admin (includeHooks) receives them; operator/viewer get empty strings.
		preHook = p.PreHook
		postHook = p.PostHook
		drillPreVerify = p.DrillPreVerify
		drillVerify = p.DrillVerify
		drillPostVerify = p.DrillPostVerify
	}
	return gin.H{
		"id":                    p.ID,
		"name":                  p.Name,
		"description":           p.Description,
		"source_path":           p.SourcePath,
		"backup_scope":          p.BackupScope,
		"legacy_export_source":  !p.IsTemplate && p.BackupScope == "" && profile.LegacyExportSource(p.AppProfile, p.SourcePath),
		"target_path":           p.TargetPath,
		"cron_spec":             p.CronSpec,
		"exclude_rules":         p.ExcludeRules,
		"bwlimit":               p.BwLimit,
		"retention_days":        p.RetentionDays,
		"max_concurrent":        p.MaxConcurrent,
		"enabled":               p.Enabled,
		"verify_enabled":        p.VerifyEnabled,
		"verify_sample_rate":    p.VerifySampleRate,
		"is_template":           p.IsTemplate,
		"pre_hook":              preHook,
		"post_hook":             postHook,
		"hook_timeout_seconds":  p.HookTimeoutSeconds,
		"max_execution_seconds": p.MaxExecutionSeconds,
		"max_retries":           p.MaxRetries,
		"retry_base_seconds":    p.RetryBaseSeconds,
		"bandwidth_schedule":    p.BandwidthSchedule,
		"drill_enabled":         p.DrillEnabled,
		"drill_cron":            p.DrillCron,
		"drill_target_node_id":  p.DrillTargetNodeID,
		"drill_restore_path":    p.DrillRestorePath,
		"drill_pre_verify":      drillPreVerify,
		"drill_verify":          drillVerify,
		"drill_post_verify":     drillPostVerify,
		"drill_auto_cleanup":    p.DrillAutoCleanup,
		"app_profile":           p.AppProfile,
		"app_credential_id":     p.AppCredentialID,
		"escalation_policy_id":  p.EscalationPolicyID,
		"rpo_minutes":           p.RPOMinutes,
		"rto_minutes":           p.RTOMinutes,
		"retention_mode":        p.RetentionMode,
		"keep_daily":            p.KeepDaily,
		"keep_weekly":           p.KeepWeekly,
		"keep_monthly":          p.KeepMonthly,
		"keep_yearly":           p.KeepYearly,
		"node_ids":              responseNodeIDs,
		"latest_drill":          latestDrill,
		"created_at":            p.CreatedAt,
		"updated_at":            p.UpdatedAt,
	}
}

// BatchToggle 批量启用/停用策略。
// @Summary      批量启用/停用策略
// @Description  批量启用或停用多个备份策略
// @Tags         policies
// @Security     Bearer
// @Accept       json
// @Produce      json
// @Param        body  body      object  true  "policy_ids 数组 + enabled 布尔值"
// @Success      200   {object}  handlers.Response
// @Failure      400   {object}  handlers.Response
// @Failure      401   {object}  handlers.Response
// @Router       /policies/batch-toggle [post]
func (h *PolicyHandler) BatchToggle(c *gin.Context) {
	var req struct {
		PolicyIDs []uint `json:"policy_ids" binding:"required,min=1"`
		Enabled   bool   `json:"enabled"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		respondBadRequest(c, "请求参数不合法")
		return
	}

	err := h.db.Transaction(func(tx *gorm.DB) error {
		if err := policy.LockTargetOwnershipSpace(tx); err != nil {
			return err
		}
		for _, pid := range req.PolicyIDs {
			var p model.Policy
			if err := tx.First(&p, pid).Error; err != nil {
				return fmt.Errorf("策略 %d 不存在", pid)
			}
			previousEnabled := p.Enabled
			p.Enabled = req.Enabled
			if err := tx.Model(&model.Policy{}).Where("id = ?", pid).Update("enabled", req.Enabled).Error; err != nil {
				return err
			}
			if previousEnabled && !req.Enabled {
				if err := policy.PauseTasksForPolicy(tx, h.runner, pid); err != nil {
					return err
				}
			}
			if !previousEnabled && req.Enabled {
				if err := policy.ResumeTasksForPolicy(tx, h.runner, pid, p.CronSpec); err != nil {
					return err
				}
			}
		}
		return nil
	})
	if err != nil {
		respondBadRequest(c, err.Error())
		return
	}
	if h.runner != nil {
		for _, pid := range req.PolicyIDs {
			if err := policy.SyncPolicySchedules(h.db, h.runner, pid); err != nil {
				respondInternalError(c, err)
				return
			}
		}
	}
	respondOK(c, gin.H{"count": len(req.PolicyIDs)})
}

// CloneFromTemplate 从模板策略克隆一个新策略。
// @Summary      从模板克隆策略
// @Description  从指定模板策略克隆一个新的备份策略
// @Tags         policies
// @Security     Bearer
// @Produce      json
// @Param        id   path      int  true  "模板策略 ID"
// @Success      201  {object}  handlers.Response{data=object}
// @Failure      400  {object}  handlers.Response
// @Failure      401  {object}  handlers.Response
// @Failure      404  {object}  handlers.Response
// @Router       /policies/from-template/{id} [post]
func (h *PolicyHandler) CloneFromTemplate(c *gin.Context) {
	id, ok := parseID(c, "id")
	if !ok {
		return
	}

	// Delegate to PolicyService for business logic.
	newPolicy, err := h.service().CloneFromTemplate(c.Request.Context(), id)
	if err != nil {
		switch {
		case errors.Is(err, policy.ErrTemplateNotFound):
			respondNotFound(c, err.Error())
		case errors.Is(err, policy.ErrNotTemplate):
			respondBadRequest(c, err.Error())
		default:
			respondBadRequest(c, err.Error())
		}
		return
	}

	respondCreated(c, buildPolicyResponse(*newPolicy, policyNodeIDsFromLoadedNodes(*newPolicy), nil, policyResponseIncludesHooks(c)))
}
