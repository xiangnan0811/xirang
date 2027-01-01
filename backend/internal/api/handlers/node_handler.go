package handlers

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/mattn/go-sqlite3"
	"gorm.io/gorm"
	"xirang/backend/internal/apperr"
	"xirang/backend/internal/backupasset/authoritylock"
	"xirang/backend/internal/credentialaudit"
	"xirang/backend/internal/database"
	"xirang/backend/internal/middleware"
	"xirang/backend/internal/model"
	"xirang/backend/internal/node"
	"xirang/backend/internal/nodeprobe"
	"xirang/backend/internal/repository"
	"xirang/backend/internal/settings"
	"xirang/backend/internal/sshutil"
	"xirang/backend/internal/util"
)

// NodeTaskTrigger 用于紧急备份触发任务执行及节点迁移时的调度管理。
type NodeTaskTrigger interface {
	TriggerManual(taskID uint) (uint, error)
	Cancel(taskID uint) error
	RemoveSchedule(taskID uint)
	SyncSchedule(task model.Task) error
}

type NodeHandler struct {
	db          *gorm.DB
	trigger     NodeTaskTrigger
	settingsSvc *settings.Service
	svc         *node.NodeService
}

func NewNodeHandler(db *gorm.DB, trigger NodeTaskTrigger, svc *node.NodeService) *NodeHandler {
	return &NodeHandler{db: db, trigger: trigger, svc: svc}
}

func (h *NodeHandler) WithSettingsService(settingsSvc *settings.Service) *NodeHandler {
	h.settingsSvc = settingsSvc
	return h
}

type nodeRequest struct {
	Name       string `json:"name" binding:"required"`
	Host       string `json:"host" binding:"required"`
	Port       int    `json:"port"`
	Username   string `json:"username" binding:"required"`
	AuthType   string `json:"auth_type"`
	Password   string `json:"password"`
	PrivateKey string `json:"private_key"`
	SSHKeyID   *uint  `json:"ssh_key_id"`
	Tags       string `json:"tags"`
	// BasePath is empty or an absolute POSIX path with no NUL, complete .. component, or leading/trailing Unicode whitespace. Create accepts empty as unset; update retains the existing value when omitted, null, empty, or repeated unchanged.
	BasePath         string  `json:"base_path" extensions:"x-nullable"`
	BackupDir        string  `json:"backup_dir"`
	MaintenanceStart *string `json:"maintenance_start" extensions:"x-nullable"`
	MaintenanceEnd   *string `json:"maintenance_end" extensions:"x-nullable"`
	ExpiryDate       *string `json:"expiry_date" extensions:"x-nullable"`
	Archived         *bool   `json:"archived"`
	UseSudo          *bool   `json:"use_sudo"`
	// Status accepts exactly online, warning, or offline. Other nonempty values return 400. Omitted, null, or empty values default to offline on create and preserve the stored status on update.
	Status string `json:"status" extensions:"x-nullable"`
	// ExpectedRevision is optional or null for legacy updates; a supplied value must be 32 lowercase hexadecimal characters.
	ExpectedRevision *string `json:"expected_revision" extensions:"x-nullable"`
}
type nodeUpdateResponse struct {
	Node    model.Node `json:"node"`
	Warning string     `json:"warning,omitempty"`
}

type nodeGetResponse struct {
	model.Node
	ProbeToken string `json:"probe_token,omitempty"`
}

type nodeBatchDeleteRequest struct {
	IDs []uint `json:"ids"`
}

// List godoc
// @Summary      列出节点
// @Description  返回所有节点列表，operator 仅返回自己负责的节点；connection_test 描述最近完成的探测及其是否适用于当前连接配置。
// @Tags         nodes
// @Security     Bearer
// @Produce      json
// @Param        include_archived  query     bool  false  "是否包含已归档节点"
// @Success      200               {object}  handlers.Response{data=[]model.Node}
// @Failure      401               {object}  handlers.Response
// @Router       /nodes [get]
func (h *NodeHandler) List(c *gin.Context) {
	nodes := make([]model.Node, 0)
	err := database.WithReadonlySnapshot(c.Request.Context(), h.db, func(tx *gorm.DB) error {
		query := tx.Omit("password", "private_key")
		if c.Query("include_archived") != "true" {
			query = query.Where("archived = ?", false)
		}
		switch middleware.CurrentRole(c) {
		case "admin", "viewer":
		case "operator":
			owned := tx.Model(&model.NodeOwner{}).Select("node_id").Where("user_id = ?", middleware.CurrentUserID(c))
			query = query.Where("id IN (?)", owned)
		default:
			return errUnknownRole
		}
		if err := query.Order("id asc").Find(&nodes).Error; err != nil {
			return err
		}
		if err := nodeprobe.LoadKeys(tx, nodes); err != nil {
			return err
		}
		_, err := loadNodeProbeEvidence(tx, nodes)
		return err
	})
	if err != nil {
		respondInternalError(c, err)
		return
	}
	for i := range nodes {
		nodes[i] = nodes[i].Sanitized()
	}
	respondOK(c, nodes)
}

// Get godoc
// @Summary      获取节点详情
// @Description  返回节点详情，connection_test 描述最近完成的探测及其是否适用于当前连接配置；当前配置仍匹配最近生效探测且没有更新受理的探测时附带 probe_token。
// @Tags         nodes
// @Security     Bearer
// @Produce      json
// @Param        id   path      int  true  "节点 ID"
// @Success      200  {object}  handlers.Response{data=nodeGetResponse}
// @Failure      401  {object}  handlers.Response
// @Failure      404  {object}  handlers.Response
// @Router       /nodes/{id} [get]
func (h *NodeHandler) Get(c *gin.Context) {
	id, ok := parseID(c, "id")
	if !ok {
		return
	}
	node, token, err := readNodeWithProbeToken(c.Request.Context(), h.db, id)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		respondNotFound(c, "节点不存在")
		return
	}
	if err != nil {
		respondInternalError(c, err)
		return
	}
	respondOK(c, nodeGetResponse{Node: node.Sanitized(), ProbeToken: token})
}

// Create godoc
// @Summary      创建节点
// @Description  添加新的服务器节点。maintenance_start、maintenance_end 和 expiry_date 可省略或为 null；空字符串表示清除，其他值必须是 RFC3339。维护时间必须同时存在或同时为空，结束时间须晚于开始时间（按微秒精度比较）；无效输入返回 400。expiry_date 可早于当前时间。
// @Tags         nodes
// @Security     Bearer
// @Accept       json
// @Produce      json
// @Param        body  body      nodeRequest  true  "创建节点请求"
// @Success      201   {object}  handlers.Response{data=model.Node}
// @Failure      400   {object}  handlers.Response
// @Failure      401   {object}  handlers.Response
// @Router       /nodes [post]
func (h *NodeHandler) Create(c *gin.Context) {
	var req nodeRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		respondBadRequest(c, "请求参数不合法")
		return
	}

	nodeObj, err := h.svc.Create(c.Request.Context(), node.CreateNodeInput{
		Name:             req.Name,
		Host:             req.Host,
		Port:             req.Port,
		Username:         req.Username,
		AuthType:         req.AuthType,
		Password:         req.Password,
		PrivateKey:       req.PrivateKey,
		SSHKeyID:         req.SSHKeyID,
		Tags:             req.Tags,
		Status:           req.Status,
		BasePath:         req.BasePath,
		BackupDir:        req.BackupDir,
		MaintenanceStart: req.MaintenanceStart,
		MaintenanceEnd:   req.MaintenanceEnd,
		ExpiryDate:       req.ExpiryDate,
		Archived:         req.Archived,
		UseSudo:          req.UseSudo,
	})
	if err != nil {
		handleNodeServiceError(c, err, req.BackupDir)
		return
	}

	respondCreated(c, nodeObj.Sanitized())
}

// Update godoc
// @Summary      更新节点
// @Description  更新节点配置信息。expected_revision 省略或为 null 时兼容旧客户端；提供时必须为 32 位小写十六进制，版本冲突返回 409 node_revision_conflict。maintenance_start、maintenance_end 和 expiry_date 省略或为 null 时保留原值；空字符串表示清除，其他值必须是 RFC3339。更改维护时间时合并已有值，须同时存在或同时为空，结束时间须晚于开始时间（按微秒精度比较）；无效输入返回 400。未更改的旧无效维护时间可保留，expiry_date 可早于当前时间。
// @Tags         nodes
// @Security     Bearer
// @Accept       json
// @Produce      json
// @Param        id    path      int          true  "节点 ID"
// @Param        body  body      nodeRequest  true  "更新节点请求"
// @Success      200   {object}  handlers.Response{data=nodeUpdateResponse}
// @Failure      400   {object}  handlers.Response
// @Failure      401   {object}  handlers.Response
// @Failure      404   {object}  handlers.Response
// @Failure      409   {object}  handlers.Response
// @Router       /nodes/{id} [put]
func (h *NodeHandler) Update(c *gin.Context) {
	id, ok := parseID(c, "id")
	if !ok {
		return
	}
	var req nodeRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		respondBadRequest(c, "请求参数不合法")
		return
	}

	nodeObj, oldBackupDir, err := h.svc.Update(c.Request.Context(), id, node.CreateNodeInput{
		Name:             req.Name,
		Host:             req.Host,
		Port:             req.Port,
		Username:         req.Username,
		AuthType:         req.AuthType,
		Password:         req.Password,
		PrivateKey:       req.PrivateKey,
		SSHKeyID:         req.SSHKeyID,
		Tags:             req.Tags,
		Status:           req.Status,
		BasePath:         req.BasePath,
		BackupDir:        req.BackupDir,
		MaintenanceStart: req.MaintenanceStart,
		MaintenanceEnd:   req.MaintenanceEnd,
		ExpiryDate:       req.ExpiryDate,
		Archived:         req.Archived,
		UseSudo:          req.UseSudo,
		ExpectedRevision: req.ExpectedRevision,
	})
	if err != nil {
		handleNodeServiceError(c, err, req.BackupDir)
		return
	}

	resp := nodeUpdateResponse{Node: nodeObj.Sanitized()}
	if strings.TrimSpace(req.BackupDir) != "" && oldBackupDir != nodeObj.BackupDir {
		resp.Warning = "备份目录标识已更改，已有备份数据不会自动迁移"
	}
	respondOK(c, resp)
}

// handleNodeServiceError maps errors from NodeService to appropriate HTTP responses.
func handleNodeServiceError(c *gin.Context, err error, backupDir string) {
	if errors.Is(err, repository.ErrNodeRevisionConflict) {
		respondConflictData(c, "节点配置已变更，请重新加载", gin.H{"error_code": "node_revision_conflict"})
		return
	}
	if errors.Is(err, apperr.ErrValidation) {
		msg := err.Error()
		prefix := apperr.ErrValidation.Error() + ": "
		if after, ok := strings.CutPrefix(msg, prefix); ok {
			msg = after
		}
		respondBadRequest(c, msg)
		return
	}
	if errors.Is(err, apperr.ErrDuplicate) {
		if backupDir != "" {
			respondConflict(c, fmt.Sprintf("备份目录标识 '%s' 已被其他节点使用，请更换", backupDir))
		} else {
			respondConflict(c, "资源已存在")
		}
		return
	}
	if errors.Is(err, gorm.ErrRecordNotFound) {
		respondNotFound(c, "节点不存在")
		return
	}
	respondInternalError(c, err)
}

func handleNodeDeleteConflict(c *gin.Context, err error) bool {
	if errors.Is(err, repository.ErrNodeDrillTargetInUse) {
		respondConflict(c, "节点正被已启用的恢复演练使用")
		return true
	}
	var dependency *repository.NodeDeletionDependency
	if errors.As(err, &dependency) {
		if middleware.CurrentRole(c) != "admin" {
			respondConflict(c, "节点存在备份或恢复依赖，请联系管理员处理后重试")
			return true
		}
		data := gin.H{"node_id": dependency.NodeID, "kind": dependency.Kind}
		reason := "仍有关联的恢复记录"
		switch dependency.Kind {
		case "task_source":
			reason = "仍是任务的备份来源节点"
		case "recovery_point":
			reason = "仍有备份依赖此节点的任务记录"
		case "repository_binding":
			reason = "仍为保留的备份提供仓库访问权限"
		case "active_task_run", "active_drill":
			reason = "仍有任务或恢复演练正在执行"
		}
		message := fmt.Sprintf("无法删除节点 %d，%s", dependency.NodeID, reason)
		if dependency.TaskID != 0 {
			data["task_id"] = dependency.TaskID
			message += fmt.Sprintf("，任务 %d", dependency.TaskID)
		}
		if dependency.PointID != "" {
			data["recovery_point_id"] = dependency.PointID
			message += fmt.Sprintf("，恢复点 %s", dependency.PointID)
		}
		respondConflictData(c, message, data)
		return true
	}
	var state interface{ SQLState() string }
	var sqliteErr sqlite3.Error
	var sqliteCode sqlite3.ErrNo
	if (errors.As(err, &state) && state.SQLState() == "55P03") ||
		(errors.As(err, &sqliteErr) && (sqliteErr.Code == sqlite3.ErrBusy || sqliteErr.Code == sqlite3.ErrLocked)) ||
		(errors.As(err, &sqliteCode) && (sqliteCode == sqlite3.ErrBusy || sqliteCode == sqlite3.ErrLocked)) {
		respondConflict(c, "节点关联任务正在变更，请稍后重试")
		return true
	}
	return false
}

// BatchDelete godoc
// @Summary      批量删除节点
// @Description  批量删除多个节点及其策略关联、任务、告警；存在任务来源或其他备份、恢复依赖时拒绝整批删除。
// @Tags         nodes
// @Security     Bearer
// @Accept       json
// @Produce      json
// @Param        body  body      nodeBatchDeleteRequest  true  "节点 ID 列表"
// @Success      200   {object}  handlers.Response
// @Failure      400   {object}  handlers.Response
// @Failure      401   {object}  handlers.Response
// @Failure      409   {object}  handlers.Response
// @Router       /nodes/batch-delete [post]
func (h *NodeHandler) BatchDelete(c *gin.Context) {
	var req nodeBatchDeleteRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		respondBadRequest(c, "请求参数不合法")
		return
	}

	nodeIDs := make([]uint, 0, len(req.IDs))
	seen := make(map[uint]struct{}, len(req.IDs))
	for _, id := range req.IDs {
		if id == 0 {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		nodeIDs = append(nodeIDs, id)
	}

	if len(nodeIDs) == 0 {
		respondBadRequest(c, "ids 不能为空")
		return
	}
	if len(nodeIDs) > 200 {
		respondBadRequest(c, "单次最多删除 200 个节点")
		return
	}

	// operator 只能删除自己拥有的节点
	ownedIDs, needFilter, err := ownershipNodeFilter(c, h.db)
	if err != nil {
		respondInternalError(c, err)
		return
	}
	if needFilter {
		ownedSet := make(map[uint]struct{}, len(ownedIDs))
		for _, id := range ownedIDs {
			ownedSet[id] = struct{}{}
		}
		filtered := make([]uint, 0, len(nodeIDs))
		for _, id := range nodeIDs {
			if _, ok := ownedSet[id]; ok {
				filtered = append(filtered, id)
			}
		}
		nodeIDs = filtered
		if len(nodeIDs) == 0 {
			respondForbidden(c, "无权删除这些节点")
			return
		}
	}

	deleted, notFoundIDs, err := h.svc.BatchDelete(c.Request.Context(), nodeIDs)
	if err != nil {
		if handleNodeDeleteConflict(c, err) {
			return
		}
		respondInternalError(c, err)
		return
	}

	if deleted == 0 {
		respondOK(c, gin.H{
			"deleted":       0,
			"not_found_ids": notFoundIDs,
			"message":       "no nodes deleted",
		})
		return
	}

	respondOK(c, gin.H{
		"deleted":       deleted,
		"not_found_ids": notFoundIDs,
		"message":       "deleted",
	})
}

// Delete godoc
// @Summary      删除节点
// @Description  删除指定节点及其策略关联、任务、告警；存在任务来源或其他备份、恢复依赖时拒绝删除。
// @Tags         nodes
// @Security     Bearer
// @Produce      json
// @Param        id   path      int  true  "节点 ID"
// @Success      200  {object}  handlers.Response
// @Failure      401  {object}  handlers.Response
// @Failure      404  {object}  handlers.Response
// @Failure      409  {object}  handlers.Response
// @Router       /nodes/{id} [delete]
func (h *NodeHandler) Delete(c *gin.Context) {
	id, ok := parseID(c, "id")
	if !ok {
		return
	}

	if err := h.svc.Delete(c.Request.Context(), id); err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			respondNotFound(c, "节点不存在")
			return
		}
		if handleNodeDeleteConflict(c, err) {
			return
		}
		respondInternalError(c, err)
		return
	}

	respondMessage(c, "deleted")
}

// TestConnection godoc
// @Summary      测试节点 SSH 连接
// @Description  测试 SSH 连通性；最新受理且配置未变的结果返回 probe_token 和 probe_at，过时结果返回 stale=true。expected_revision 不匹配时不受理或连接；无效值返回 400。
// @Tags         nodes
// @Security     Bearer
// @Produce      json
// @Param        id   path      int  true  "节点 ID"
// @Param        expected_revision  query  string  false  "保存后的节点版本，32 位小写十六进制"
// @Success      200  {object}  handlers.Response
// @Failure      400  {object}  handlers.Response
// @Failure      401  {object}  handlers.Response
// @Failure      404  {object}  handlers.Response
// @Router       /nodes/{id}/test-connection [post]
func (h *NodeHandler) TestConnection(c *gin.Context) {
	id, ok := parseID(c, "id")
	if !ok {
		return
	}
	var expected *string
	if value, present := c.GetQuery("expected_revision"); present {
		expected = &value
	}
	if err := node.ValidateExpectedRevision(expected); err != nil {
		handleNodeServiceError(c, err, "")
		return
	}
	ctx := c.Request.Context()
	snap, err := admitNodeProbeExpected(ctx, h.db, id, expected)
	if errors.Is(err, errNodeProbeStale) {
		respondOK(c, gin.H{"ok": false, "stale": true, "message": staleNodeProbeMessage})
		return
	}
	if errors.Is(err, gorm.ErrRecordNotFound) {
		respondNotFound(c, "节点不存在")
		return
	}
	if err != nil {
		if ctx.Err() == nil {
			respondInternalError(c, err)
		}
		return
	}
	node := snap.node
	credential := snap.credential
	stage := "auth_build"
	outcome := credentialaudit.OutcomeBlocked
	probeErr := snap.authErr
	start := time.Now()
	latency := 0
	if probeErr == nil {
		dialCtx, cancelDial := context.WithTimeout(ctx, 5*time.Second)
		stage = "host_key"
		outcome = credentialaudit.OutcomeFailure
		callback, callbackErr := sshutil.ResolveSSHHostKeyCallbackWithGuard(func(prepare, write func() error) error {
			return guardNodeProbe(dialCtx, h.db, snap, false, prepare, write)
		})
		probeErr = callbackErr
		if probeErr == nil {
			stage = "dial"
			address := net.JoinHostPort(node.Host, strconv.Itoa(node.Port))
			client, dialErr := sshutil.DialSSH(dialCtx, address, node.Username, snap.auth, callback)
			probeErr = dialErr
			if client != nil {
				_ = client.Close()
			}
			if probeErr == nil {
				latency = int(time.Since(start).Milliseconds())
				if latency <= 0 {
					latency = 1
				}
			}
		}
		cancelDial()
	}
	if ctx.Err() != nil {
		return
	}
	if errors.Is(probeErr, errNodeProbeStale) {
		respondOK(c, gin.H{"ok": false, "stale": true, "message": staleNodeProbeMessage})
		return
	}
	testedAt := time.Now().UTC()
	status := "offline"
	if probeErr == nil {
		status = "online"
		outcome = credentialaudit.OutcomeSuccess
		stage = "success"
	}
	lastUsed, err := applyNodeProbe(ctx, h.db, snap, status, latency, testedAt)
	if ctx.Err() != nil {
		return
	}
	if errors.Is(err, errNodeProbeStale) {
		respondOK(c, gin.H{"ok": false, "stale": true, "message": staleNodeProbeMessage})
		return
	}
	if err != nil {
		respondInternalError(c, err)
		return
	}
	metadata := map[string]any{"stage": stage}
	if stage == "dial" || stage == "success" {
		metadata["latency_ms"] = int(time.Since(start).Milliseconds())
	}
	if stage == "success" {
		metadata["last_used_at_updated"] = lastUsed
	}
	var hostKeyErr *sshutil.HostKeyError
	if errors.As(probeErr, &hostKeyErr) {
		metadata["host_key_issue"] = string(hostKeyErr.Kind)
	}
	event := credentialaudit.Event{Action: "node.credential.test_connection", Purpose: sshutil.PurposeNodeTest, CredentialKind: credential.Kind, CredentialSource: credential.Source, SSHKeyID: credential.KeyID, NodeID: credentialaudit.PtrUint(node.ID), Outcome: outcome, Metadata: metadata}
	if probeErr != nil {
		event.ErrorMessage = probeErr.Error()
	}
	if ctx.Err() != nil {
		return
	}
	writeCredentialAuditFromGin(c, h.db.WithContext(ctx), event)
	payload := gin.H{"ok": probeErr == nil, "probe_at": testedAt, "probe_token": snap.token}
	if probeErr == nil {
		payload["message"] = "SSH 连通性检测成功"
		payload["latency_ms"] = latency
	} else if hostKeyErr != nil {
		payload["message"] = hostKeyErr.Error()
		payload["error_code"] = "ssh_host_key_unknown"
		if hostKeyErr.Kind == sshutil.HostKeyMismatch {
			payload["error_code"] = "ssh_host_key_mismatch"
		}
		payload["host_key"] = gin.H{"algorithm": hostKeyErr.Algorithm(), "fingerprint_sha256": hostKeyErr.Fingerprint()}
	} else {
		payload["message"] = "SSH 连接失败，请检查主机地址、端口、认证配置"
	}
	respondOK(c, payload)
}

type trustHostKeyRequest struct {
	FingerprintSHA256 string `json:"fingerprint_sha256"`
	ProbeToken        string `json:"probe_token"`
}

// TrustHostKey godoc
// @Summary      信任节点 SSH 主机指纹
// @Description  重新读取节点当前主机密钥（不发送任何凭据），仅当 SHA256 指纹一致且 known_hosts 无冲突记录时写入。可提供 probe_token，结果过时返回 409 node_probe_stale。仅管理员可用。
// @Tags         nodes
// @Security     Bearer
// @Accept       json
// @Produce      json
// @Param        id    path      int                  true  "节点 ID"
// @Param        body  body      trustHostKeyRequest  true  "确认的主机指纹"
// @Success      200   {object}  handlers.Response
// @Failure      400   {object}  handlers.Response
// @Failure      401   {object}  handlers.Response
// @Failure      403   {object}  handlers.Response
// @Failure      404   {object}  handlers.Response
// @Failure      409   {object}  handlers.Response
// @Failure      502   {object}  handlers.Response
// @Router       /nodes/{id}/trust-host-key [post]
func (h *NodeHandler) TrustHostKey(c *gin.Context) {
	id, ok := parseID(c, "id")
	if !ok {
		return
	}
	var req trustHostKeyRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		respondBadRequest(c, "请提供有效的 SHA256 主机指纹")
		return
	}
	fingerprint := strings.TrimSpace(req.FingerprintSHA256)
	if fingerprint == "" || !strings.HasPrefix(fingerprint, "SHA256:") {
		respondBadRequest(c, "请提供有效的 SHA256 主机指纹")
		return
	}

	ctx := c.Request.Context()
	snap, err := trustProbeSnapshot(ctx, h.db, id, req.ProbeToken)
	if errors.Is(err, errNodeProbeStale) {
		respondConflictData(c, staleNodeProbeMessage, gin.H{"error_code": "node_probe_stale"})
		return
	}
	if errors.Is(err, gorm.ErrRecordNotFound) {
		respondNotFound(c, "节点不存在")
		return
	}
	if err != nil {
		if ctx.Err() == nil {
			respondInternalError(c, err)
		}
		return
	}
	node := snap.node
	address := net.JoinHostPort(node.Host, strconv.Itoa(node.Port))
	result, err := sshutil.TrustNewHostKeyWithGuard(ctx, address, fingerprint, func(prepare, write func() error) error {
		if req.ProbeToken != "" {
			return guardNodeProbe(ctx, h.db, snap, true, prepare, write)
		}
		return guardLegacyTrust(ctx, h.db, snap, prepare, write)
	})
	if ctx.Err() != nil {
		return
	}
	if errors.Is(err, errNodeProbeStale) {
		respondConflictData(c, staleNodeProbeMessage, gin.H{"error_code": "node_probe_stale"})
		return
	}

	metadata := map[string]any{"stage": "host_key_trust"}
	if result.Algorithm != "" {
		metadata["host_key_algorithm"] = result.Algorithm
	}
	if result.Fingerprint != "" {
		metadata["host_key_fingerprint"] = result.Fingerprint
	}
	event := credentialaudit.Event{
		Action:  "node.host_key.trust",
		Purpose: sshutil.PurposeNodeTest,
		NodeID:  credentialaudit.PtrUint(node.ID),
		Outcome: credentialaudit.OutcomeSuccess,
	}

	var hostKeyErr *sshutil.HostKeyError
	var conflictCode string
	switch {
	case err == nil:
		metadata["already_trusted"] = result.AlreadyTrusted
	case errors.Is(err, sshutil.ErrHostKeyFingerprintChanged):
		conflictCode = "ssh_host_key_changed"
	case errors.As(err, &hostKeyErr) && hostKeyErr.Kind == sshutil.HostKeyMismatch:
		conflictCode = "ssh_host_key_mismatch"
	case errors.Is(err, sshutil.ErrHostKeyCheckingDisabled):
		conflictCode = "ssh_host_key_checking_disabled"
	}
	if err != nil {
		event.ErrorMessage = err.Error()
		event.Outcome = credentialaudit.OutcomeFailure
		if conflictCode != "" {
			event.Outcome = credentialaudit.OutcomeBlocked
		}
	}
	event.Metadata = metadata
	writeCredentialAuditFromGin(c, h.db, event)

	switch {
	case err == nil:
		respondOK(c, gin.H{
			"trusted":            true,
			"already_trusted":    result.AlreadyTrusted,
			"algorithm":          result.Algorithm,
			"fingerprint_sha256": result.Fingerprint,
		})
	case conflictCode != "":
		respondConflictData(c, err.Error(), gin.H{"error_code": conflictCode})
	case errors.Is(err, sshutil.ErrHostKeyUnreachable):
		respondBadGateway(c, err.Error())
	default:
		respondInternalError(c, err)
	}
}

// ListOwners godoc
// @Summary      列出节点负责人
// @Description  返回节点的所有负责人列表（admin only）
// @Tags         nodes
// @Security     Bearer
// @Produce      json
// @Param        id   path      int  true  "节点 ID"
// @Success      200  {object}  handlers.Response
// @Failure      401  {object}  handlers.Response
// @Failure      403  {object}  handlers.Response
// @Router       /nodes/{id}/owners [get]
func (h *NodeHandler) ListOwners(c *gin.Context) {
	nodeID, ok := parseID(c, "id")
	if !ok {
		return
	}
	var owners []model.NodeOwner
	if err := h.db.Preload("User").Where("node_id = ?", nodeID).Find(&owners).Error; err != nil {
		respondInternalError(c, err)
		return
	}
	type item struct {
		UserID   uint   `json:"user_id"`
		Username string `json:"username"`
	}
	result := make([]item, 0, len(owners))
	for _, o := range owners {
		result = append(result, item{UserID: o.UserID, Username: o.User.Username})
	}
	respondOK(c, result)
}

// AddOwner godoc
// @Summary      添加节点负责人
// @Description  为节点添加一个负责人（admin only）
// @Tags         nodes
// @Security     Bearer
// @Accept       json
// @Produce      json
// @Param        id    path      int   true  "节点 ID"
// @Param        body  body      object  true  "user_id"
// @Success      200   {object}  handlers.Response
// @Failure      400   {object}  handlers.Response
// @Failure      401   {object}  handlers.Response
// @Failure      403   {object}  handlers.Response
// @Router       /nodes/{id}/owners [post]
func (h *NodeHandler) AddOwner(c *gin.Context) {
	nodeID, ok := parseID(c, "id")
	if !ok {
		return
	}
	var req struct {
		UserID uint `json:"user_id" binding:"required"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		respondBadRequest(c, err.Error())
		return
	}
	owner := model.NodeOwner{NodeID: nodeID, UserID: req.UserID}
	if err := h.db.WithContext(c.Request.Context()).Transaction(func(tx *gorm.DB) error {
		if err := authoritylock.LockAutomation(c.Request.Context(), tx); err != nil {
			return err
		}
		return tx.Where(owner).FirstOrCreate(&owner).Error
	}); err != nil {
		respondInternalError(c, err)
		return
	}
	respondMessage(c, "已添加负责人")
}

// RemoveOwner godoc
// @Summary      移除节点负责人
// @Description  移除节点的指定负责人（admin only）
// @Tags         nodes
// @Security     Bearer
// @Produce      json
// @Param        id       path      int  true  "节点 ID"
// @Param        user_id  path      int  true  "用户 ID"
// @Success      200      {object}  handlers.Response
// @Failure      400      {object}  handlers.Response
// @Failure      401      {object}  handlers.Response
// @Failure      403      {object}  handlers.Response
// @Router       /nodes/{id}/owners/{user_id} [delete]
func (h *NodeHandler) RemoveOwner(c *gin.Context) {
	nodeID, ok := parseID(c, "id")
	if !ok {
		return
	}
	userIDStr := c.Param("user_id")
	userID, err := strconv.ParseUint(userIDStr, 10, 64)
	if err != nil {
		respondBadRequest(c, "无效的用户 ID")
		return
	}
	if err := h.db.WithContext(c.Request.Context()).Transaction(func(tx *gorm.DB) error {
		if err := authoritylock.LockAutomation(c.Request.Context(), tx); err != nil {
			return err
		}
		return tx.Where("node_id = ? AND user_id = ?", nodeID, uint(userID)).Delete(&model.NodeOwner{}).Error
	}); err != nil {
		respondInternalError(c, err)
		return
	}
	respondMessage(c, "已移除负责人")
}

// EmergencyBackup godoc
// @Summary      紧急备份
// @Description  触发节点上所有备份任务的立即执行
// @Tags         nodes
// @Security     Bearer
// @Produce      json
// @Param        id   path      int  true  "节点 ID"
// @Success      200  {object}  handlers.Response
// @Failure      401  {object}  handlers.Response
// @Failure      404  {object}  handlers.Response
// @Router       /nodes/{id}/emergency-backup [post]
func (h *NodeHandler) EmergencyBackup(c *gin.Context) {
	id, ok := parseID(c, "id")
	if !ok {
		return
	}

	var tasks []model.Task
	if err := h.db.Where("node_id = ? AND source = ? AND executor_type IN ?",
		id, "policy", []string{"rsync", "restic", "rclone"}).
		Order("id asc").
		Find(&tasks).Error; err != nil {
		respondInternalError(c, err)
		return
	}

	if len(tasks) > 0 {
		taskIDs := make([]uint, 0, len(tasks))
		for _, taskEntity := range tasks {
			taskIDs = append(taskIDs, taskEntity.ID)
		}
		if !EnforceTaskManualTriggerCredentialGrants(c, h.db, taskIDs) {
			return
		}
	} else {
		respondOK(c, gin.H{"triggered": 0, "task_ids": []uint{}, "errors": []string{}})
		return
	}

	triggered := 0
	successfulTaskIDs := make([]uint, 0, len(tasks))
	triggerErrors := make([]string, 0)

	for _, taskEntity := range tasks {
		if _, err := h.trigger.TriggerManual(taskEntity.ID); err != nil {
			triggerErrors = append(triggerErrors, fmt.Sprintf("任务 %d 触发失败: %s", taskEntity.ID, util.SanitizeError(err)))
			continue
		}
		triggered++
		successfulTaskIDs = append(successfulTaskIDs, taskEntity.ID)
	}

	respondOK(c, gin.H{
		"triggered": triggered,
		"task_ids":  successfulTaskIDs,
		"errors":    triggerErrors,
	})
}
