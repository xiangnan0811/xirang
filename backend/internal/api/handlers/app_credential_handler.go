package handlers

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"xirang/backend/internal/model"
	"xirang/backend/internal/profile"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// knownAppCredentialTypes 允许的凭据类型。
var knownAppCredentialTypes = map[string]bool{
	"mysql": true, "postgres": true, "mongodb": true, "redis": true,
	"docker-mysql": true, "docker-postgres": true, "docker-mongodb": true, "docker-redis": true,
}

// hostFirstCredentialTypes 容器类 type 需提供 container_name 而不提供 host/port。
var containerCredentialTypes = map[string]bool{
	"docker-mysql": true, "docker-postgres": true, "docker-mongodb": true, "docker-redis": true,
}

type AppCredentialHandler struct {
	db *gorm.DB
}

func NewAppCredentialHandler(db *gorm.DB) *AppCredentialHandler {
	return &AppCredentialHandler{db: db}
}

type appCredentialRequest struct {
	Type        string `json:"type" binding:"required"`
	Name        string `json:"name" binding:"required"`
	Description string `json:"description"`
	Host        string `json:"host"`
	Port        string `json:"port"`
	User        string `json:"user"`
	Password    string `json:"password"`
	// ContainerName 容器类必须。
	ContainerName string `json:"container_name"`
}

type appCredentialResponse struct {
	ID                     uint                   `json:"id"`
	Name                   string                 `json:"name"`
	Type                   string                 `json:"type"`
	Description            string                 `json:"description"`
	Config                 map[string]interface{} `json:"config"`
	HasPassword            bool                   `json:"has_password"`
	ReferenceCount         int64                  `json:"reference_count"`
	ComposedReferenceCount int64                  `json:"composed_reference_count"`
	CreatedAt              string                 `json:"created_at"`
	UpdatedAt              string                 `json:"updated_at"`
}

type appCredentialReferenceResponse struct {
	ID   uint   `json:"id"`
	Name string `json:"name"`
}

type appCredentialIdentity struct {
	ID uint `gorm:"column:id"`
}

func sanitizeAppCredential(item *model.AppCredential, refCount int64, composedCounts ...int64) appCredentialResponse {
	createdAt := ""
	updatedAt := ""
	if !item.CreatedAt.IsZero() {
		createdAt = item.CreatedAt.Format("2006-01-02 15:04:05")
	}
	if !item.UpdatedAt.IsZero() {
		updatedAt = item.UpdatedAt.Format("2006-01-02 15:04:05")
	}
	var composedCount int64
	if len(composedCounts) > 0 {
		composedCount = composedCounts[0]
	}
	return appCredentialResponse{
		ID:                     item.ID,
		Name:                   item.Name,
		Type:                   item.Type,
		Description:            item.Description,
		Config:                 item.SanitizedConfig(),
		HasPassword:            item.HasPassword,
		ReferenceCount:         refCount,
		ComposedReferenceCount: composedCount,
		CreatedAt:              createdAt,
		UpdatedAt:              updatedAt,
	}
}

func buildConfigJSON(req appCredentialRequest) string {
	cfg := map[string]interface{}{}
	if req.Host != "" {
		cfg["host"] = req.Host
	}
	if req.Port != "" {
		cfg["port"] = req.Port
	}
	if req.User != "" {
		cfg["user"] = req.User
	}
	if req.Password != "" {
		cfg["password"] = req.Password
	}
	if req.ContainerName != "" {
		cfg["container_name"] = req.ContainerName
	}
	b, _ := json.Marshal(cfg)
	return string(b)
}

func validateCredentialRequest(req appCredentialRequest) error {
	req.Type = strings.TrimSpace(strings.ToLower(req.Type))
	req.Name = strings.TrimSpace(req.Name)
	if req.Type == "" || req.Name == "" {
		return fmt.Errorf("type 和 name 为必填项")
	}
	if !knownAppCredentialTypes[req.Type] {
		return fmt.Errorf("不支持的凭据类型: %s", req.Type)
	}
	isContainer := containerCredentialTypes[req.Type]
	if isContainer && strings.TrimSpace(req.ContainerName) == "" {
		return fmt.Errorf("容器化类型 (%s) 必须提供 container_name", req.Type)
	}
	return nil
}

func setHasPassword(item *model.AppCredential) {
	item.HasPassword = profile.ResolveAppProfileAccessFromRawOrEmpty(item.Config).HasPassword()
}

func countCredentialReferences(db *gorm.DB, credentialID uint) (int64, error) {
	var count int64
	err := db.Model(&model.Policy{}).Where("app_credential_id = ?", credentialID).Count(&count).Error
	return count, err
}

func countComposedCredentialReferences(db *gorm.DB, credentialID uint) (int64, error) {
	var count int64
	err := db.Table("task_backup_source_credentials").Where("credential_id = ?", credentialID).Count(&count).Error
	return count, err
}

var errSourceCredentialTypeInUse = errors.New("credential type is used by a composed source")

// List godoc
// @Summary      列出凭据
// @Description  返回所有应用凭据列表（password 已脱敏）
// @Tags         app-credentials
// @Security     Bearer
// @Produce      json
// @Success      200  {object}  handlers.Response{data=[]appCredentialResponse}
// @Failure      401  {object}  handlers.Response
// @Router       /app-credentials [get]
func (h *AppCredentialHandler) List(c *gin.Context) {
	db := h.db.WithContext(c.Request.Context())
	var items []model.AppCredential
	if err := db.Order("id asc").Find(&items).Error; err != nil {
		respondInternalError(c, err)
		return
	}
	out := make([]appCredentialResponse, 0, len(items))
	for i := range items {
		setHasPassword(&items[i])
		refCount, err := countCredentialReferences(db, items[i].ID)
		if err != nil {
			respondInternalError(c, err)
			return
		}
		composedCount, err := countComposedCredentialReferences(db, items[i].ID)
		if err != nil {
			respondInternalError(c, err)
			return
		}
		out = append(out, sanitizeAppCredential(&items[i], refCount, composedCount))
	}
	respondOK(c, out)
}

// Get godoc
// @Summary      获取凭据详情
// @Description  返回单个凭据的详细信息（password 已脱敏）
// @Tags         app-credentials
// @Security     Bearer
// @Produce      json
// @Param        id   path      int  true  "凭据 ID"
// @Success      200  {object}  handlers.Response{data=appCredentialResponse}
// @Failure      401  {object}  handlers.Response
// @Failure      404  {object}  handlers.Response
// @Router       /app-credentials/{id} [get]
func (h *AppCredentialHandler) Get(c *gin.Context) {
	id, ok := parseID(c, "id")
	if !ok {
		return
	}
	db := h.db.WithContext(c.Request.Context())
	var item model.AppCredential
	if err := db.First(&item, id).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			respondNotFound(c, "凭据不存在")
		} else {
			respondInternalError(c, err)
		}
		return
	}
	setHasPassword(&item)
	refCount, err := countCredentialReferences(db, id)
	if err != nil {
		respondInternalError(c, err)
		return
	}
	composedCount, err := countComposedCredentialReferences(db, id)
	if err != nil {
		respondInternalError(c, err)
		return
	}
	respondOK(c, sanitizeAppCredential(&item, refCount, composedCount))
}

// References godoc
// @Summary      列出引用凭据的策略
// @Description  返回引用指定应用凭据的策略 ID 和名称，不读取凭据配置或策略秘密字段。
// @Tags         app-credentials
// @Security     Bearer
// @Produce      json
// @Param        id          path      int  true  "凭据 ID"
// @Param        page        query     int  false "页码"
// @Param        page_size   query     int  false "每页数量"
// @Param        sort_by     query     string false "排序字段（仅支持 id）"
// @Param        sort_order  query     string false "排序方向（asc 或 desc）"
// @Success      200  {object} handlers.PaginatedResponse{data=[]appCredentialReferenceResponse}
// @Failure      400  {object} handlers.Response
// @Failure      401  {object} handlers.Response
// @Failure      404  {object} handlers.Response
// @Failure      500  {object} handlers.Response
// @Router       /app-credentials/{id}/references [get]
func (h *AppCredentialHandler) References(c *gin.Context) {
	id, ok := parseID(c, "id")
	if !ok {
		return
	}
	if id == 0 {
		respondBadRequest(c, "ID 格式错误")
		return
	}

	db := h.db.WithContext(c.Request.Context())
	var identity appCredentialIdentity
	if err := db.Table("app_credentials").
		Select("id").
		Where("id = ?", id).
		Take(&identity).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			respondNotFound(c, "凭据不存在")
		} else {
			respondInternalError(c, err)
		}
		return
	}

	pagination := parsePagination(c, 20, "id", map[string]bool{"id": true})
	if pagination.Page <= 0 || pagination.PageSize <= 0 {
		respondBadRequest(c, "分页参数不合法")
		return
	}
	if pagination.Page > 1 {
		maxInt := int(^uint(0) >> 1)
		if pagination.Page-1 > maxInt/pagination.PageSize {
			respondBadRequest(c, "分页参数不合法")
			return
		}
	}

	var total int64
	countQuery := db.Table("policies").Where("app_credential_id = ?", id)
	if err := countQuery.Count(&total).Error; err != nil {
		respondInternalError(c, err)
		return
	}

	references := make([]appCredentialReferenceResponse, 0, pagination.PageSize)
	listQuery := db.Table("policies").
		Select("policies.id, policies.name").
		Where("app_credential_id = ?", id)
	if err := applyPagination(listQuery, pagination).Find(&references).Error; err != nil {
		respondInternalError(c, err)
		return
	}
	if references == nil {
		references = make([]appCredentialReferenceResponse, 0)
	}
	respondPaginated(c, references, total, pagination.Page, pagination.PageSize)
}

// Create godoc
// @Summary      创建凭据
// @Description  创建新的应用凭据（password 加密入库）
// @Tags         app-credentials
// @Security     Bearer
// @Accept       json
// @Produce      json
// @Param        body  body      appCredentialRequest  true  "创建凭据请求"
// @Success      201   {object}  handlers.Response{data=appCredentialResponse}
// @Failure      400   {object}  handlers.Response
// @Failure      401   {object}  handlers.Response
// @Router       /app-credentials [post]
func (h *AppCredentialHandler) Create(c *gin.Context) {
	var req appCredentialRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		respondBadRequest(c, "请求参数不合法")
		return
	}
	req.Type = strings.TrimSpace(strings.ToLower(req.Type))
	req.Name = strings.TrimSpace(req.Name)
	if err := validateCredentialRequest(req); err != nil {
		respondBadRequest(c, err.Error())
		return
	}

	item := model.AppCredential{
		Name:        req.Name,
		Type:        req.Type,
		Description: strings.TrimSpace(req.Description),
		Config:      buildConfigJSON(req),
	}
	// A new credential can make a pending recovery's target ambiguous.
	// Use the same automation guard as update, delete and schedule transfer.
	db := h.db.WithContext(c.Request.Context())
	var err error
	if item.Type == "docker-postgres" {
		err = referenceWriteTransaction(db, func(tx *gorm.DB) error { return tx.Create(&item).Error })
	} else {
		err = db.Create(&item).Error
	}
	if err != nil {
		respondInternalError(c, err)
		return
	}
	item.HasPassword = req.Password != ""
	respondCreated(c, sanitizeAppCredential(&item, 0))
}

// Update godoc
// @Summary      更新凭据
// @Description  完整更新凭据配置（password 为空字符串则不修改）
// @Tags         app-credentials
// @Security     Bearer
// @Accept       json
// @Produce      json
// @Param        id    path      int                   true  "凭据 ID"
// @Param        body  body      appCredentialRequest  true  "更新凭据请求"
// @Success      200   {object}  handlers.Response{data=appCredentialResponse}
// @Failure      400   {object}  handlers.Response
// @Failure      401   {object}  handlers.Response
// @Failure      404   {object}  handlers.Response
// @Router       /app-credentials/{id} [put]
func (h *AppCredentialHandler) Update(c *gin.Context) {
	id, ok := parseID(c, "id")
	if !ok {
		return
	}
	var req appCredentialRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		respondBadRequest(c, "请求参数不合法")
		return
	}
	req.Type = strings.TrimSpace(strings.ToLower(req.Type))
	req.Name = strings.TrimSpace(req.Name)
	if err := validateCredentialRequest(req); err != nil {
		respondBadRequest(c, err.Error())
		return
	}

	db := h.db.WithContext(c.Request.Context())
	var item model.AppCredential
	var refCount, composedCount int64
	err := referenceWriteTransaction(db, func(tx *gorm.DB) error {
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&item, id).Error; err != nil {
			return err
		}
		// Password retention and historical hook matching must both use the
		// version locked by this update, even during concurrent rotations.
		oldAccess, err := profile.ResolveAppProfileAccessFromRaw(item.Config)
		if err != nil {
			return err
		}
		if req.Password == "" && oldAccess.HasPassword() {
			value, _ := oldAccess.Value("password")
			password, ok := value.(string)
			if !ok {
				return profile.ErrInvalidAppProfileAccess
			}
			req.Password = password
		}
		item.Name = req.Name
		item.Type = req.Type
		item.Description = strings.TrimSpace(req.Description)
		item.Config = buildConfigJSON(req)
		composedCount, err = countComposedCredentialReferences(tx, id)
		if err != nil {
			return err
		}
		if composedCount > 0 && req.Type != "postgres" && req.Type != "docker-postgres" {
			return errSourceCredentialTypeInUse
		}
		if err := tx.Save(&item).Error; err != nil {
			return err
		}
		// 清理旧版已持久化的自动生成 hook；当前版本在任务运行时即时渲染。
		if err := cascadePolicyHooks(tx, id, oldAccess.Config()); err != nil {
			return err
		}
		refCount, err = countCredentialReferences(tx, id)
		return err
	})
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			respondNotFound(c, "凭据不存在")
			return
		}
		if errors.Is(err, errSourceCredentialTypeInUse) {
			respondConflict(c, "该凭据被组合备份引用，不能更改为此类型")
			return
		}
		respondInternalError(c, err)
		return
	}
	item.HasPassword = req.Password != ""
	respondOK(c, sanitizeAppCredential(&item, refCount, composedCount))
}

// cascadePolicyHooks 查询所有引用 credentialID 的 Policy，对其中 app_profile 非空的，
// 用旧 config 重新渲染 hook 并与当前存储的 hook 比对。若当前 hook 与旧渲染值一致（说明
// 是历史版本自动持久化的 hook），则清空该字段，后续由任务运行时按最新凭据即时渲染；
// 否则保留管理员手动编辑的内容。
func cascadePolicyHooks(db *gorm.DB, credentialID uint, oldConfig map[string]interface{}) error {
	var policies []model.Policy
	if err := db.Clauses(clause.Locking{Strength: "UPDATE"}).Where("app_credential_id = ? AND app_profile != ''", credentialID).Order("id").Find(&policies).Error; err != nil {
		return err
	}
	for _, p := range policies {
		// 用旧 config 重新渲染，判断当前 hook 是否匹配旧渲染值
		oldPre, oldPost, err := profile.RenderHooks(p.AppProfile, oldConfig)
		if err != nil {
			continue // 渲染失败跳过，不阻塞 credential 更新
		}
		updates := map[string]interface{}{}
		if p.PreHook == oldPre {
			updates["pre_hook"] = ""
		}
		if p.PostHook == oldPost {
			updates["post_hook"] = ""
		}
		if len(updates) != 0 {
			if err := db.Model(&model.Policy{}).Where("id = ?", p.ID).Updates(updates).Error; err != nil {
				return err
			}
		}
	}
	return nil
}

// ListProfiles godoc
// @Summary      列出应用感知备份 profile
// @Description  返回所有 8 个内置 profile 的公开信息（schema 供前端动态渲染表单，不含 hook 模板）
// @Tags         app-credentials
// @Security     Bearer
// @Produce      json
// @Success      200  {object}  handlers.Response{data=[]profile.ProfileDefinition}
// @Failure      401  {object}  handlers.Response
// @Router       /app-credentials/profiles [get]
func (h *AppCredentialHandler) ListProfiles(c *gin.Context) {
	respondOK(c, profile.ListProfiles())
}

// Delete godoc
// @Summary      删除凭据
// @Description  删除指定凭据（有 Policy 引用时阻止删除）
// @Tags         app-credentials
// @Security     Bearer
// @Produce      json
// @Param        id   path      int  true  "凭据 ID"
// @Success      200  {object}  handlers.Response
// @Failure      401  {object}  handlers.Response
// @Failure      404  {object}  handlers.Response
// @Failure      409  {object}  handlers.Response
// @Router       /app-credentials/{id} [delete]
func (h *AppCredentialHandler) Delete(c *gin.Context) {
	id, ok := parseID(c, "id")
	if !ok {
		return
	}
	var refCount int64
	err := referenceWriteTransaction(h.db.WithContext(c.Request.Context()), func(tx *gorm.DB) error {
		if tx.Name() == "sqlite" {
			if err := tx.Exec("UPDATE app_credentials SET id = id WHERE 1 = 0").Error; err != nil {
				return err
			}
		}
		var item model.AppCredential
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&item, id).Error; err != nil {
			return err
		}
		var err error
		refCount, err = countCredentialReferences(tx, id)
		if err != nil {
			return err
		}
		composedCount, err := countComposedCredentialReferences(tx, id)
		refCount += composedCount
		if err != nil || refCount > 0 {
			return err
		}
		return tx.Delete(&item).Error
	})
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			respondNotFound(c, "凭据不存在")
		} else {
			respondInternalError(c, err)
		}
		return
	}
	if refCount > 0 {
		respondConflict(c, fmt.Sprintf("该凭据被 %d 个备份策略或任务引用，无法删除", refCount))
		return
	}
	respondMessage(c, "deleted")
}
