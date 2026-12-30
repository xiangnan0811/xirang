package handlers

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"

	"xirang/backend/internal/auth"
	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/backupasset/catalog"
	"xirang/backend/internal/backupasset/content"
	backuprepository "xirang/backend/internal/backupasset/repository"
	"xirang/backend/internal/middleware"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

const maxBackupContentTicketBytes = 4 << 10

const (
	maxBackupContentForwardedProtoBytes = 16
	maxBackupContentForwardedForBytes   = 1024
	maxBackupContentForwardedForHops    = 16
)

var errInvalidBackupContentTrustedProxy = errors.New("invalid backup content trusted proxy")

type BackupContentSchemePolicy struct {
	trustedProxies []netip.Prefix
}

type BackupContentTransportOptions struct {
	AllowInsecureLoopback       bool
	AllowInsecurePrivateNetwork bool
}

type backupContentTransportEvidence struct {
	scheme             string
	client             netip.Addr
	hasForwardedIP     bool
	hasForwardedScheme bool
}

func NewBackupContentSchemePolicy(entries []string) (BackupContentSchemePolicy, error) {
	policy := BackupContentSchemePolicy{trustedProxies: make([]netip.Prefix, 0, len(entries))}
	for _, entry := range entries {
		value := strings.TrimSpace(entry)
		if value == "" {
			return BackupContentSchemePolicy{}, errInvalidBackupContentTrustedProxy
		}
		prefix, err := netip.ParsePrefix(value)
		if err != nil {
			address, addressErr := netip.ParseAddr(value)
			if addressErr != nil || address.Zone() != "" {
				return BackupContentSchemePolicy{}, errInvalidBackupContentTrustedProxy
			}
			address = address.Unmap()
			prefix = netip.PrefixFrom(address, address.BitLen())
		}
		if !prefix.IsValid() || prefix.Addr().Zone() != "" {
			return BackupContentSchemePolicy{}, errInvalidBackupContentTrustedProxy
		}
		policy.trustedProxies = append(policy.trustedProxies, prefix.Masked())
	}
	return policy, nil
}

func (policy BackupContentSchemePolicy) SecureCookie(
	request *http.Request,
	options BackupContentTransportOptions,
) (bool, error) {
	evidence, ok := policy.transportEvidence(request)
	if !ok {
		return false, content.ErrContentUnavailable
	}
	if evidence.scheme == "https" {
		return true, nil
	}
	if options.AllowInsecurePrivateNetwork && backupContentPrivateOrLoopback(evidence.client) {
		return false, nil
	}
	if options.AllowInsecureLoopback && request != nil && request.URL != nil && request.TLS == nil &&
		!evidence.hasForwardedIP && !evidence.hasForwardedScheme && evidence.client.IsLoopback() &&
		backupContentLocalhost(request.Host) {
		return false, nil
	}
	return false, content.ErrContentUnavailable
}

func (policy BackupContentSchemePolicy) effectiveScheme(request *http.Request) (string, bool) {
	evidence, ok := policy.transportEvidence(request)
	return evidence.scheme, ok
}

func (policy BackupContentSchemePolicy) transportEvidence(request *http.Request) (backupContentTransportEvidence, bool) {
	if request == nil || len(request.Header.Values("Forwarded")) != 0 {
		return backupContentTransportEvidence{}, false
	}
	remote, ok := backupContentRemoteAddr(request.RemoteAddr)
	if !ok {
		return backupContentTransportEvidence{}, false
	}
	evidence := backupContentTransportEvidence{client: remote}
	forwardedScheme := request.Header.Values("X-Forwarded-Proto")
	if len(forwardedScheme) == 0 {
		if request.TLS != nil {
			evidence.scheme = "https"
		} else {
			evidence.scheme = "http"
		}
	} else {
		if len(forwardedScheme) != 1 || !policy.trustsAddr(remote) {
			return backupContentTransportEvidence{}, false
		}
		if len(forwardedScheme[0]) > maxBackupContentForwardedProtoBytes {
			return backupContentTransportEvidence{}, false
		}
		evidence.scheme = strings.TrimSpace(forwardedScheme[0])
		if evidence.scheme != "http" && evidence.scheme != "https" {
			return backupContentTransportEvidence{}, false
		}
		if request.TLS != nil && evidence.scheme != "https" {
			return backupContentTransportEvidence{}, false
		}
		evidence.hasForwardedScheme = true
	}

	forwardedFor := request.Header.Values("X-Forwarded-For")
	if len(forwardedFor) != 0 {
		if len(forwardedFor) != 1 || !policy.trustsAddr(remote) {
			return backupContentTransportEvidence{}, false
		}
		client, clientOK := policy.forwardedClient(forwardedFor[0], remote)
		if !clientOK {
			return backupContentTransportEvidence{}, false
		}
		evidence.client = client
		evidence.hasForwardedIP = true
	} else if request.TLS == nil && evidence.hasForwardedScheme {
		return backupContentTransportEvidence{}, false
	}
	return evidence, true
}

func (policy BackupContentSchemePolicy) trustsAddr(address netip.Addr) bool {
	if !address.IsValid() || address.Zone() != "" {
		return false
	}
	address = address.Unmap()
	for _, prefix := range policy.trustedProxies {
		if prefix.Contains(address) {
			return true
		}
	}
	return false
}

func (policy BackupContentSchemePolicy) forwardedClient(raw string, remote netip.Addr) (netip.Addr, bool) {
	if raw == "" || len(raw) > maxBackupContentForwardedForBytes {
		return netip.Addr{}, false
	}
	parts := strings.Split(raw, ",")
	if len(parts) == 0 || len(parts) > maxBackupContentForwardedForHops {
		return netip.Addr{}, false
	}
	hops := make([]netip.Addr, 0, len(parts)+1)
	for _, part := range parts {
		value := strings.TrimSpace(part)
		address, err := netip.ParseAddr(value)
		if value == "" || err != nil || address.Zone() != "" {
			return netip.Addr{}, false
		}
		hops = append(hops, address.Unmap())
	}
	hops = append(hops, remote.Unmap())
	for index := len(hops) - 1; index >= 0; index-- {
		if policy.trustsAddr(hops[index]) {
			continue
		}
		return hops[index], true
	}
	return netip.Addr{}, false
}

func backupContentRemoteAddr(remote string) (netip.Addr, bool) {
	host, _, err := net.SplitHostPort(remote)
	if err != nil {
		host = remote
	}
	address, err := netip.ParseAddr(host)
	if err != nil || address.Zone() != "" {
		return netip.Addr{}, false
	}
	return address.Unmap(), true
}

func backupContentPrivateOrLoopback(address netip.Addr) bool {
	return address.IsValid() && (address.IsPrivate() || address.IsLoopback())
}

type BackupContentService interface {
	Issue(context.Context, content.IssueRequest) (content.IssuedTicket, error)
	Serve(context.Context, content.GatewayRequest, http.ResponseWriter) error
	RevokeSession(context.Context, string, string) error
}

// BackupPreviewSourcePreparer validates an authorized source and schedules
// Catalog refresh without issuing a content capability or reconnecting access.
type BackupPreviewSourcePreparer interface {
	PreparePreviewSource(context.Context, content.DeliveryActor, backupasset.AssetRef) (catalog.StatusDTO, error)
}

type BackupComposedSourcesReader interface {
	ComposedSources(context.Context, content.DeliveryActor, content.DeliverySession, string, string) (backuprepository.ComposedSourcesResponse, error)
}

type BackupContentHandlerConfig struct {
	TicketTimeout               time.Duration
	AllowInsecureLoopback       bool
	AllowInsecurePrivateNetwork bool
}

type BackupContentHandlerConfigSource func(context.Context) (BackupContentHandlerConfig, error)

type BackupContentHandler struct {
	service         BackupContentService
	previewSource   BackupPreviewSourcePreparer
	composedSources BackupComposedSourcesReader
	db              *gorm.DB
	jwtManager      *auth.JWTManager
	configSource    BackupContentHandlerConfigSource
	schemePolicy    BackupContentSchemePolicy
}

type backupContentTicketPayload struct {
	SchemaVersion int                      `json:"schema_version" minimum:"1" maximum:"1" example:"1"`
	Action        content.DeliveryAction   `json:"action" enums:"preview,download"`
	PreviewIntent *content.PreviewIntent   `json:"preview_intent,omitempty" enums:"safe_preview_v1"`
	Renderer      *content.Renderer        `json:"renderer,omitempty" enums:"escaped_text,plain_text,safe_raster,same_origin_pdf,native_audio,native_video,metadata_hex,attachment"`
	Profile       *content.RendererProfile `json:"profile,omitempty" enums:"text_v1,text_v2,raster_v1,pdf_v1,audio_v1,video_v1,hex_v1,original_v1"`
	// When true, action must be preview with renderer safe_raster and profile raster_v1, without preview_intent. False is accepted for other valid requests; null is not accepted.
	RequireDerived    *bool `json:"require_derived,omitempty"`
	hasIntent         bool
	hasRenderer       bool
	hasProfile        bool
	hasRequireDerived bool
}

func (payload *backupContentTicketPayload) UnmarshalJSON(value []byte) error {
	if payload == nil {
		return io.ErrUnexpectedEOF
	}
	type wirePayload backupContentTicketPayload
	var decoded wirePayload
	decoder := json.NewDecoder(bytes.NewReader(value))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&decoded); err != nil {
		return err
	}
	if err := decoder.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return io.ErrUnexpectedEOF
	}
	var members map[string]json.RawMessage
	if err := json.Unmarshal(value, &members); err != nil {
		return err
	}
	*payload = backupContentTicketPayload(decoded)
	_, payload.hasIntent = members["preview_intent"]
	_, payload.hasRenderer = members["renderer"]
	_, payload.hasProfile = members["profile"]
	_, payload.hasRequireDerived = members["require_derived"]
	return nil
}

type backupRecoveryResultTicketPayload struct {
	SchemaVersion int `json:"schema_version" binding:"required" minimum:"1" maximum:"1" example:"1"`
}

func NewBackupContentHandler(
	service BackupContentService,
	db *gorm.DB,
	jwtManager *auth.JWTManager,
	configSource BackupContentHandlerConfigSource,
) *BackupContentHandler {
	return &BackupContentHandler{service: service, db: db, jwtManager: jwtManager, configSource: configSource}
}

func (handler *BackupContentHandler) WithSchemePolicy(policy BackupContentSchemePolicy) *BackupContentHandler {
	if handler != nil {
		handler.schemePolicy = policy
	}
	return handler
}

func (handler *BackupContentHandler) WithPreviewSourcePreparer(preparer BackupPreviewSourcePreparer) *BackupContentHandler {
	if handler != nil {
		handler.previewSource = preparer
	}
	return handler
}

func (handler *BackupContentHandler) WithComposedSourcesReader(reader BackupComposedSourcesReader) *BackupContentHandler {
	if handler != nil {
		handler.composedSources = reader
	}
	return handler
}

type featureDisabledBackupContentService struct{}

func NewFeatureDisabledBackupContentService() BackupContentService {
	return featureDisabledBackupContentService{}
}

func (featureDisabledBackupContentService) Issue(context.Context, content.IssueRequest) (content.IssuedTicket, error) {
	return content.IssuedTicket{}, content.ErrContentFeatureDisabled
}

func (featureDisabledBackupContentService) Serve(context.Context, content.GatewayRequest, http.ResponseWriter) error {
	return content.ErrContentNotFound
}

func (featureDisabledBackupContentService) RevokeSession(context.Context, string, string) error {
	return nil
}

func NewFeatureDisabledBackupContentHandlerConfigSource() BackupContentHandlerConfigSource {
	return func(context.Context) (BackupContentHandlerConfig, error) {
		return BackupContentHandlerConfig{TicketTimeout: 20 * time.Second}, nil
	}
}

type backupPreviewSourcePayload struct {
	SchemaVersion int `json:"schema_version" minimum:"1" maximum:"1" example:"1"`
}

type backupComposedSourcesPayload struct {
	SchemaVersion       int    `json:"schema_version" binding:"required" minimum:"1" maximum:"1"`
	CatalogGenerationID string `json:"catalog_generation_id" binding:"required"`
}

func (payload *backupComposedSourcesPayload) UnmarshalJSON(value []byte) error {
	var members map[string]json.RawMessage
	if err := json.Unmarshal(value, &members); err != nil {
		return err
	}
	if len(members) != 2 || members["schema_version"] == nil || members["catalog_generation_id"] == nil {
		return io.ErrUnexpectedEOF
	}
	type wirePayload backupComposedSourcesPayload
	var decoded wirePayload
	if err := json.Unmarshal(value, &decoded); err != nil {
		return err
	}
	*payload = backupComposedSourcesPayload(decoded)
	return nil
}

// ComposedSources godoc
// @Summary      查看恢复点捕获的来源
// @Description  验证保留恢复点的来源清单并返回当前 Catalog generation 的精确引用
// @Tags         backup-assets
// @Security     Bearer
// @Accept       json
// @Produce      json
// @Param        id path string true "恢复点 opaque ID"
// @Param        body body backupComposedSourcesPayload true "闭合版本与 generation 请求"
// @Success      200 {object} handlers.Response{data=backuprepository.ComposedSourcesResponse}
// @Failure      400 {object} handlers.Response
// @Failure      401 {object} handlers.Response
// @Failure      403 {object} handlers.Response
// @Failure      404 {object} handlers.Response
// @Failure      409 {object} handlers.Response
// @Failure      429 {object} handlers.Response
// @Failure      503 {object} handlers.Response
// @Router       /recovery-points/{id}/composed-sources [post]
func (handler *BackupContentHandler) ComposedSources(c *gin.Context) {
	c.Header("Cache-Control", "private, no-store")
	if c.Request == nil || c.Request.URL == nil || c.Request.URL.RawQuery != "" {
		respondBadRequest(c, "请求参数不合法")
		return
	}
	config, ok := handler.loadConfig(c.Request.Context())
	if !ok {
		respondServiceUnavailable(c, "备份内容服务暂不可用")
		return
	}
	var payload backupComposedSourcesPayload
	pointID, validPoint := backupAssetOpaqueParam(c, "id")
	if !validPoint || decodeStrictBackupContentJSON(c, &payload) != nil || payload.SchemaVersion != 1 || backupasset.ValidateOpaqueID(payload.CatalogGenerationID) != nil {
		respondBadRequest(c, "请求参数不合法")
		return
	}
	actor := content.DeliveryActor{UserID: middleware.CurrentUserID(c), Username: c.GetString(middleware.CtxUsername), Role: middleware.CurrentRole(c)}
	session, exists := backupAssetExportSession(c, actor)
	if !exists || actor.UserID == 0 {
		respondUnauthorized(c, "会话无效")
		return
	}
	if _, err := handler.schemePolicy.SecureCookie(c.Request, config.transportOptions()); err != nil {
		respondBackupContentSecureTransportRequired(c)
		return
	}
	if handler.composedSources == nil {
		respondServiceUnavailable(c, "备份内容服务暂不可用")
		return
	}
	readCtx, cancel := context.WithTimeout(c.Request.Context(), config.TicketTimeout)
	defer cancel()
	result, err := handler.composedSources.ComposedSources(readCtx, actor, session, pointID, payload.CatalogGenerationID)
	if err != nil {
		status, _ := backupAssetErrorStatus(err)
		if status == http.StatusInternalServerError || status == http.StatusNotImplemented {
			respondServiceUnavailable(c, "备份内容服务暂不可用")
			return
		}
		respondBackupAssetError(c, err, status)
		return
	}
	respondOK(c, result)
}

// PreparePreviewSource verifies exact source readiness before ticket issuance.
// @Summary      准备备份文件预览内容源
// @Description  校验已授权条目的当前内容源；可变 Rsync 源过期时只刷新已有来源的目录，不创建或重连仓库。返回当前 Catalog 状态；building 状态应通过 catalog-status 等待，目录就绪后重新获取精确条目再申请票据。
// @Tags         backup-assets
// @Security     Bearer
// @Accept       json
// @Produce      json
// @Param        id       path      string                      true  "恢复点 opaque ID"
// @Param        entryId  path      string                      true  "Catalog entry opaque ID"
// @Param        body     body      backupPreviewSourcePayload  true  "闭合版本请求，不接受 locator 或仓库配置"
// @Success      200      {object}  handlers.Response{data=catalog.StatusDTO}
// @Failure      400      {object}  handlers.Response
// @Failure      401      {object}  handlers.Response
// @Failure      403      {object}  handlers.Response
// @Failure      404      {object}  handlers.Response
// @Failure      429      {object}  handlers.Response
// @Failure      503      {object}  handlers.Response
// @Router       /recovery-points/{id}/entries/{entryId}/preview-source [post]
func (handler *BackupContentHandler) PreparePreviewSource(c *gin.Context) {
	if c == nil || c.Request == nil || c.Request.URL == nil || c.Request.URL.RawQuery != "" {
		respondBadRequest(c, "请求参数不合法")
		return
	}
	c.Header("Cache-Control", "private, no-store")
	config, ok := handler.loadConfig(c.Request.Context())
	if !ok {
		respondServiceUnavailable(c, "备份内容服务暂不可用")
		return
	}
	var payload backupPreviewSourcePayload
	if decodeStrictBackupContentJSON(c, &payload) != nil || payload.SchemaVersion != 1 {
		respondBadRequest(c, "请求参数不合法")
		return
	}
	ref := backupasset.AssetRef{RecoveryPointID: strings.TrimSpace(c.Param("id")), EntryID: strings.TrimSpace(c.Param("entryId"))}
	if backupasset.ValidateAssetRef(ref) != nil {
		respondBadRequest(c, "请求参数不合法")
		return
	}
	binding, exists := middleware.CurrentSessionBinding(c)
	actor := content.DeliveryActor{UserID: middleware.CurrentUserID(c), Username: c.GetString(middleware.CtxUsername), Role: middleware.CurrentRole(c)}
	if !exists || actor.UserID == 0 || binding.UserID != actor.UserID || binding.Role != actor.Role ||
		backupasset.ValidateOpaqueID(binding.JTI) != nil || !binding.ExpiresAt.After(time.Now()) {
		respondUnauthorized(c, "会话无效")
		return
	}
	if _, err := handler.schemePolicy.SecureCookie(c.Request, config.transportOptions()); err != nil {
		respondBackupContentSecureTransportRequired(c)
		return
	}
	if handler.previewSource == nil {
		respondServiceUnavailable(c, "备份内容服务暂不可用")
		return
	}
	prepareCtx, cancel := context.WithTimeout(c.Request.Context(), config.TicketTimeout)
	defer cancel()
	status, err := handler.previewSource.PreparePreviewSource(prepareCtx, actor, ref)
	if err != nil {
		respondBackupContentIssueError(c, err)
		return
	}
	if status.Validate() != nil {
		respondServiceUnavailable(c, "备份内容服务暂不可用")
		return
	}
	respondOK(c, status)
}

// Issue creates a secured, cookie-scoped backup asset delivery ticket.
// @Summary      创建备份资产内容交付票据
// @Description  只接受 URI 中的精确 backup AssetRef；预览请求必须是 safe_preview_v1 选择意图（无 renderer/profile）或现有精确 renderer/profile，下载保持 attachment/original_v1。普通非敏感预览无需二次验证，secret/unknown 预览与原件下载分别要求精确 step-up。成功响应只包含解析后的精确交付产品和无授权能力的同源 content_url，Cookie secret 仅通过精确 Path 的 HttpOnly Strict Cookie 返回。
// @Tags         backup-assets
// @Security     Bearer
// @Accept       json
// @Produce      json
// @Param        id               path      string                      true   "恢复点 opaque ID"
// @Param        entryId          path      string                      true   "Catalog entry opaque ID"
// @Param        X-Xirang-Step-Up header    string                      false  "asset.secret_reveal 或 asset.download 精确 proof"
// @Param        body             body      backupContentTicketPayload  true   "闭合 safe_preview_v1 意图或精确 renderer/profile；不接受资源 locator"
// @Success      200              {object}  handlers.Response{data=content.TicketDescriptor}
// @Failure      400              {object}  handlers.Response
// @Failure      401              {object}  handlers.Response
// @Failure      403              {object}  handlers.Response
// @Failure      404              {object}  handlers.Response
// @Failure      409              {object}  handlers.Response
// @Failure      413              {object}  handlers.Response
// @Failure      422              {object}  handlers.Response
// @Failure      501              {object}  handlers.Response
// @Failure      503              {object}  handlers.Response
// @Router       /recovery-points/{id}/entries/{entryId}/delivery-tickets [post]
func (handler *BackupContentHandler) Issue(c *gin.Context) {
	if c == nil || c.Request == nil || c.Request.URL == nil || c.Request.URL.RawQuery != "" {
		respondBadRequest(c, "请求参数不合法")
		return
	}
	config, ok := handler.loadConfig(c.Request.Context())
	if !ok {
		respondServiceUnavailable(c, "备份内容服务暂不可用")
		return
	}
	var payload backupContentTicketPayload
	if decodeStrictBackupContentJSON(c, &payload) != nil || !validBackupContentTicketPayload(payload) {
		respondBadRequest(c, "请求参数不合法")
		return
	}
	ref := backupasset.AssetRef{
		RecoveryPointID: strings.TrimSpace(c.Param("recoveryPointId")),
		EntryID:         strings.TrimSpace(c.Param("entryId")),
	}
	if ref.RecoveryPointID == "" {
		ref.RecoveryPointID = strings.TrimSpace(c.Param("id"))
	}
	if backupasset.ValidateAssetRef(ref) != nil {
		respondBadRequest(c, "请求参数不合法")
		return
	}
	binding, exists := middleware.CurrentSessionBinding(c)
	actor := content.DeliveryActor{
		UserID: middleware.CurrentUserID(c), Username: c.GetString(middleware.CtxUsername), Role: middleware.CurrentRole(c),
	}
	if !exists || actor.UserID == 0 || binding.UserID != actor.UserID || binding.Role != actor.Role ||
		backupasset.ValidateOpaqueID(binding.JTI) != nil || !binding.ExpiresAt.After(time.Now()) {
		respondUnauthorized(c, "会话无效")
		return
	}
	proof, proofOK := handler.deliveryProof(c, payload, actor)
	if !proofOK {
		return
	}
	secureCookie, err := handler.schemePolicy.SecureCookie(c.Request, config.transportOptions())
	if err != nil {
		respondBackupContentSecureTransportRequired(c)
		return
	}
	if handler == nil || handler.service == nil {
		respondServiceUnavailable(c, "备份内容服务暂不可用")
		return
	}
	ticketCtx, cancel := context.WithTimeout(c.Request.Context(), config.TicketTimeout)
	defer cancel()
	previewIntent, renderer, profile := backupContentTicketPayloadValues(payload)
	ticket, err := handler.service.Issue(ticketCtx, content.IssueRequest{
		Actor: actor,
		Session: content.DeliverySession{
			JTI: binding.JTI, UserID: binding.UserID, Role: binding.Role,
			TokenVersion: binding.TokenVersion, ExpiresAt: binding.ExpiresAt.UTC(),
		},
		Ref: ref, Action: payload.Action, PreviewIntent: previewIntent, Renderer: renderer, Profile: profile,
		RequireDerived: payload.RequireDerived != nil && *payload.RequireDerived,
		Proof:          proof, SecureCookie: secureCookie,
	})
	if err != nil {
		respondBackupContentIssueError(c, err)
		return
	}
	if !validIssuedBackupContentTicket(ticket, payload, secureCookie) {
		respondServiceUnavailable(c, "备份内容服务暂不可用")
		return
	}
	http.SetCookie(c.Writer, ticket.Cookie)
	respondOK(c, ticket.Descriptor)
}

// IssueRecoveryResult creates an attachment-only ticket for one owned,
// published Recovery result. The broker/Recovery resolver retains ownership,
// classification, deadline, and cleanup-fence validation.
// @Summary      创建恢复结果下载票据
// @Tags         backup-assets-recovery
// @Security     Bearer
// @Accept       json
// @Produce      json
// @Param        id path string true "恢复作业 opaque ID"
// @Param        resultId path string true "恢复结果 opaque ID"
// @Param        X-Xirang-Step-Up header string true "recovery.result_download 精确 proof"
// @Param        body body backupRecoveryResultTicketPayload true "schema version"
// @Success      200 {object} handlers.Response{data=content.TicketDescriptor}
// @Failure      400 {object} handlers.Response
// @Failure      401 {object} handlers.Response
// @Failure      403 {object} handlers.Response
// @Failure      404 {object} handlers.Response
// @Failure      409 {object} handlers.Response
// @Failure      413 {object} handlers.Response
// @Failure      429 {object} handlers.Response
// @Failure      500 {object} handlers.Response
// @Failure      503 {object} handlers.Response
// @Router       /recovery-jobs/{id}/results/{resultId}/download-ticket [post]
func (handler *BackupContentHandler) IssueRecoveryResult(c *gin.Context) {
	if c == nil || c.Request == nil || c.Request.URL == nil || c.Request.URL.RawQuery != "" ||
		c.Request.Method != http.MethodPost ||
		c.FullPath() != "/api/v1/recovery-jobs/:id/results/:resultId/download-ticket" ||
		!backupRecoveryAuthorizationJSONContentType(c.Request) {
		if c != nil {
			respondBadRequest(c, "请求参数不合法")
		}
		return
	}
	var body backupRecoveryResultTicketPayload
	if decodeStrictBackupContentJSON(c, &body) != nil || body.SchemaVersion != 1 {
		respondBadRequest(c, "请求参数不合法")
		return
	}
	jobID, jobIDOK := backupAssetOpaqueParam(c, "id")
	resultID, resultIDOK := backupAssetOpaqueParam(c, "resultId")
	if !jobIDOK || !resultIDOK {
		respondBadRequest(c, "请求参数不合法")
		return
	}
	config, ok := handler.loadConfig(c.Request.Context())
	if !ok {
		respondServiceUnavailable(c, "备份内容服务暂不可用")
		return
	}
	binding, exists := middleware.CurrentSessionBinding(c)
	actor := content.DeliveryActor{
		UserID: middleware.CurrentUserID(c), Username: c.GetString(middleware.CtxUsername), Role: middleware.CurrentRole(c),
	}
	if !exists || actor.UserID == 0 || actor.Role != "admin" || binding.UserID != actor.UserID ||
		binding.Role != actor.Role || backupasset.ValidateOpaqueID(binding.JTI) != nil ||
		!binding.ExpiresAt.After(time.Now()) {
		respondUnauthorized(c, "会话无效")
		return
	}
	proof, proofOK := handler.exactDeliveryProof(c, actor, auth.StepUpActionRecoveryResultDownload)
	if !proofOK {
		return
	}
	secureCookie, err := handler.schemePolicy.SecureCookie(c.Request, config.transportOptions())
	if err != nil {
		respondBackupContentSecureTransportRequired(c)
		return
	}
	if handler == nil || handler.service == nil {
		respondServiceUnavailable(c, "备份内容服务暂不可用")
		return
	}
	renderer, profile := content.RendererAttachment, content.ProfileOriginalV1
	payload := backupContentTicketPayload{
		SchemaVersion: 1, Action: content.DeliveryDownload, Renderer: &renderer, Profile: &profile,
	}
	ticketCtx, cancel := context.WithTimeout(c.Request.Context(), config.TicketTimeout)
	defer cancel()
	ticket, err := handler.service.Issue(ticketCtx, content.IssueRequest{
		Actor: actor,
		Session: content.DeliverySession{
			JTI: binding.JTI, UserID: binding.UserID, Role: binding.Role,
			TokenVersion: binding.TokenVersion, ExpiresAt: binding.ExpiresAt.UTC(),
		},
		Resource: content.DeliveryResource{
			Kind:           content.DeliveryResourceRecoveryResult,
			RecoveryResult: &content.RecoveryResultRef{RecoveryJobID: jobID, ResultID: resultID},
		},
		Action: payload.Action, Renderer: renderer, Profile: profile,
		Proof: proof, SecureCookie: secureCookie,
	})
	if err != nil {
		respondBackupContentIssueError(c, err)
		return
	}
	if !validIssuedBackupContentTicket(ticket, payload, secureCookie) {
		respondServiceUnavailable(c, "备份内容服务暂不可用")
		return
	}
	http.SetCookie(c.Writer, ticket.Cookie)
	respondOK(c, ticket.Descriptor)
}

// Serve is the explicit binary-response exception to JSON response helpers.
// @Summary      读取备份资产票据内容
// @Description  Cookie-only 同源内容路由；禁止 Authorization 与 query。支持 HEAD、完整 GET、单个 normal/open/suffix Range 和 If-Range；multipart Range 返回 416。content_url 中的 delivery ID 本身不授权。
// @Tags         backup-assets
// @Produce      octet-stream
// @Param        deliveryId  path    string  true   "无授权能力的 opaque delivery ID"
// @Param        Cookie      header  string  true   "精确 Path 的 xirang_asset_delivery HttpOnly Cookie"
// @Param        Range       header  string  false  "单个 bytes Range；multipart 不支持"
// @Param        If-Range    header  string  false  "强 ETag 或 HTTP date"
// @Success      200         {file}  binary
// @Success      206         {file}  binary
// @Failure      404         {string} string
// @Failure      412         {string} string
// @Failure      413         {string} string
// @Failure      416         {string} string
// @Failure      429         {string} string
// @Failure      503         {string} string
// @Router       /asset-content/{deliveryId} [get]
// @Router       /asset-content/{deliveryId} [head]
func (handler *BackupContentHandler) Serve(c *gin.Context) {
	if c == nil || c.Request == nil {
		return
	}
	setBackupContentSecurityHeaders(c.Writer.Header())
	request := c.Request
	deliveryID := strings.TrimSpace(c.Param("deliveryId"))
	canonicalPath := "/api/v1/asset-content/" + deliveryID
	if (request.Method != http.MethodGet && request.Method != http.MethodHead) || request.URL == nil ||
		request.URL.Path != canonicalPath || request.URL.RawQuery != "" || len(request.Header.Values("Authorization")) != 0 ||
		!handler.schemePolicy.validBrowserRequest(request) {
		c.Status(http.StatusForbidden)
		return
	}
	if backupasset.ValidateOpaqueID(deliveryID) != nil || handler == nil || handler.service == nil {
		c.Status(http.StatusNotFound)
		return
	}
	config, ok := handler.loadConfig(request.Context())
	if !ok {
		c.Status(http.StatusServiceUnavailable)
		return
	}
	if _, err := handler.schemePolicy.SecureCookie(request, config.transportOptions()); err != nil {
		c.Status(http.StatusServiceUnavailable)
		return
	}
	rawCookie := strings.Join(request.Header.Values("Cookie"), "; ")
	err := handler.service.Serve(request.Context(), content.GatewayRequest{
		DeliveryID: deliveryID, Method: request.Method, RawCookie: rawCookie,
		RangeHeaders: request.Header.Values("Range"), IfRangeHeaders: request.Header.Values("If-Range"),
	}, c.Writer)
	if err == nil || c.Writer.Written() {
		return
	}
	switch {
	case errors.Is(err, content.ErrContentBudgetExceeded):
		c.Header("Retry-After", "1")
		c.Status(http.StatusTooManyRequests)
	case errors.Is(err, content.ErrContentUnavailable), errors.Is(err, content.ErrContentAuditUnavailable):
		c.Status(http.StatusServiceUnavailable)
	default:
		c.Status(http.StatusNotFound)
	}
}

func (handler *BackupContentHandler) Reject(c *gin.Context) {
	if c == nil {
		return
	}
	setBackupContentSecurityHeaders(c.Writer.Header())
	c.Status(http.StatusNotFound)
}

func (handler *BackupContentHandler) loadConfig(ctx context.Context) (BackupContentHandlerConfig, bool) {
	if handler == nil || handler.configSource == nil {
		return BackupContentHandlerConfig{}, false
	}
	config, err := handler.configSource(ctx)
	return config, err == nil && config.TicketTimeout >= time.Second && config.TicketTimeout <= 25*time.Second
}

func (config BackupContentHandlerConfig) transportOptions() BackupContentTransportOptions {
	return BackupContentTransportOptions{
		AllowInsecureLoopback:       config.AllowInsecureLoopback,
		AllowInsecurePrivateNetwork: config.AllowInsecurePrivateNetwork,
	}
}

func (handler *BackupContentHandler) deliveryProof(
	c *gin.Context,
	payload backupContentTicketPayload,
	actor content.DeliveryActor,
) (*content.StepUpProof, bool) {
	rawProof := strings.TrimSpace(c.GetHeader(StepUpHeaderName))
	expected := auth.StepUpActionAssetSecretReveal
	required := false
	if payload.Action == content.DeliveryDownload {
		expected = auth.StepUpActionAssetDownload
		required = true
	}
	if rawProof == "" {
		if required {
			respondStepUpRequired(c, expected)
			return nil, false
		}
		return nil, true
	}
	if expected == auth.StepUpActionAssetSecretReveal && actor.Role != "admin" {
		respondForbidden(c, "权限不足")
		return nil, false
	}
	sessionIDs := []string(nil)
	if expected == auth.StepUpActionAssetSecretReveal {
		session, ok := middleware.CurrentSessionBinding(c)
		if !ok || session.UserID != actor.UserID || session.Role != actor.Role {
			respondSecretRevealRequired(c)
			return nil, false
		}
		sessionIDs = []string{session.JTI}
	}
	claims, err := validateStepUpProof(handler.db, handler.jwtManager, rawProof, actor.UserID, actor.Role, expected, sessionIDs...)
	if err != nil || claims == nil || claims.ExpiresAt == nil || backupasset.ValidateOpaqueID(claims.ID) != nil {
		if errors.Is(err, ErrStepUpVerifierUnavailable) {
			respondServiceUnavailable(c, "二次验证服务暂不可用")
		} else if expected == auth.StepUpActionAssetSecretReveal {
			respondSecretRevealRequired(c)
		} else {
			respondStepUpRequired(c, expected)
		}
		return nil, false
	}
	return &content.StepUpProof{Action: claims.StepUpAction, ID: claims.ID, ExpiresAt: claims.ExpiresAt.UTC()}, true
}

func (handler *BackupContentHandler) exactDeliveryProof(
	c *gin.Context,
	actor content.DeliveryActor,
	expected auth.StepUpAction,
) (*content.StepUpProof, bool) {
	rawProof, ok := backupRecoveryAuthorizationStepUpProof(c.Request)
	if !ok {
		respondStepUpRequired(c, expected)
		return nil, false
	}
	claims, err := validateStepUpProof(handler.db, handler.jwtManager, rawProof, actor.UserID, actor.Role, expected)
	if err != nil || claims == nil || claims.ExpiresAt == nil || backupasset.ValidateOpaqueID(claims.ID) != nil {
		if errors.Is(err, ErrStepUpVerifierUnavailable) {
			respondServiceUnavailable(c, "二次验证服务暂不可用")
		} else {
			respondStepUpRequired(c, expected)
		}
		return nil, false
	}
	return &content.StepUpProof{Action: claims.StepUpAction, ID: claims.ID, ExpiresAt: claims.ExpiresAt.UTC()}, true
}

func decodeStrictBackupContentJSON(c *gin.Context, target any) error {
	if c == nil || c.Request == nil || c.Request.Body == nil {
		return io.ErrUnexpectedEOF
	}
	payload, err := io.ReadAll(io.LimitReader(c.Request.Body, maxBackupContentTicketBytes+1))
	if err != nil || len(payload) == 0 || len(payload) > maxBackupContentTicketBytes {
		return io.ErrUnexpectedEOF
	}
	if err := rejectDuplicateBackupContentJSON(payload); err != nil {
		return err
	}
	decoder := json.NewDecoder(bytes.NewReader(payload))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return err
	}
	if err := decoder.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return io.ErrUnexpectedEOF
	}
	return nil
}

func rejectDuplicateBackupContentJSON(payload []byte) error {
	decoder := json.NewDecoder(bytes.NewReader(payload))
	token, err := decoder.Token()
	if err != nil {
		return err
	}
	if err := walkBackupContentJSON(decoder, token, 0); err != nil {
		return err
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return io.ErrUnexpectedEOF
	}
	return nil
}

func walkBackupContentJSON(decoder *json.Decoder, token json.Token, depth int) error {
	if depth > 16 {
		return io.ErrUnexpectedEOF
	}
	delimiter, composite := token.(json.Delim)
	if !composite {
		return nil
	}
	var closing json.Delim
	switch delimiter {
	case '{':
		closing = '}'
		members := make(map[string]bool)
		for decoder.More() {
			nameToken, err := decoder.Token()
			if err != nil {
				return err
			}
			name, ok := nameToken.(string)
			if !ok || members[name] {
				return io.ErrUnexpectedEOF
			}
			members[name] = true
			value, err := decoder.Token()
			if err != nil {
				return err
			}
			if err := walkBackupContentJSON(decoder, value, depth+1); err != nil {
				return err
			}
		}
	case '[':
		closing = ']'
		for decoder.More() {
			value, err := decoder.Token()
			if err != nil {
				return err
			}
			if err := walkBackupContentJSON(decoder, value, depth+1); err != nil {
				return err
			}
		}
	default:
		return io.ErrUnexpectedEOF
	}
	end, err := decoder.Token()
	if err != nil || end != closing {
		return io.ErrUnexpectedEOF
	}
	return nil
}

func validBackupContentTicketPayload(payload backupContentTicketPayload) bool {
	if payload.SchemaVersion != 1 || payload.hasRequireDerived && payload.RequireDerived == nil {
		return false
	}
	if payload.RequireDerived != nil && *payload.RequireDerived && (payload.Action != content.DeliveryPreview || payload.hasIntent ||
		payload.Renderer == nil || *payload.Renderer != content.RendererSafeRaster || payload.Profile == nil || *payload.Profile != content.ProfileRasterV1) {
		return false
	}
	switch payload.Action {
	case content.DeliveryPreview:
		if payload.hasIntent {
			return payload.PreviewIntent != nil && *payload.PreviewIntent == content.PreviewIntentSafePreviewV1 &&
				!payload.hasRenderer && !payload.hasProfile
		}
		return payload.hasRenderer && payload.hasProfile && payload.Renderer != nil && payload.Profile != nil &&
			*payload.Renderer != content.RendererAttachment &&
			validBackupContentRendererProfile(*payload.Renderer, *payload.Profile)
	case content.DeliveryDownload:
		return !payload.hasIntent && payload.hasRenderer && payload.hasProfile && payload.Renderer != nil && payload.Profile != nil &&
			*payload.Renderer == content.RendererAttachment && *payload.Profile == content.ProfileOriginalV1
	default:
		return false
	}
}

func validBackupContentRendererProfile(renderer content.Renderer, profile content.RendererProfile) bool {
	switch renderer {
	case content.RendererEscapedText:
		return profile == content.ProfileTextV1
	case content.RendererPlainText:
		return profile == content.ProfileTextV2
	case content.RendererSafeRaster:
		return profile == content.ProfileRasterV1
	case content.RendererSameOriginPDF:
		return profile == content.ProfilePDFV1
	case content.RendererNativeAudio:
		return profile == content.ProfileAudioV1
	case content.RendererNativeVideo:
		return profile == content.ProfileVideoV1
	case content.RendererMetadataHex:
		return profile == content.ProfileHexV1
	default:
		return false
	}
}

func backupContentTicketPayloadValues(payload backupContentTicketPayload) (
	content.PreviewIntent,
	content.Renderer,
	content.RendererProfile,
) {
	var previewIntent content.PreviewIntent
	if payload.PreviewIntent != nil {
		previewIntent = *payload.PreviewIntent
	}
	var renderer content.Renderer
	if payload.Renderer != nil {
		renderer = *payload.Renderer
	}
	var profile content.RendererProfile
	if payload.Profile != nil {
		profile = *payload.Profile
	}
	return previewIntent, renderer, profile
}

func validIssuedBackupContentTicket(
	ticket content.IssuedTicket,
	payload backupContentTicketPayload,
	secure bool,
) bool {
	if ticket.Cookie == nil || ticket.Descriptor.SchemaVersion != 1 || ticket.Descriptor.Action != payload.Action ||
		ticket.Descriptor.ContentURL != ticket.Cookie.Path || ticket.Cookie.Name != content.DeliveryCookieName ||
		ticket.Cookie.Domain != "" || !ticket.Cookie.HttpOnly || ticket.Cookie.Secure != secure ||
		ticket.Cookie.SameSite != http.SameSiteStrictMode || !ticket.Cookie.Expires.Equal(ticket.Descriptor.ExpiresAt) ||
		!ticket.Descriptor.ExpiresAt.After(time.Now()) || ticket.Descriptor.IdleExpiresAt.After(ticket.Descriptor.ExpiresAt) {
		return false
	}
	if payload.PreviewIntent != nil {
		if *payload.PreviewIntent != content.PreviewIntentSafePreviewV1 ||
			!validBackupContentRendererProfile(ticket.Descriptor.Renderer, ticket.Descriptor.Profile) ||
			ticket.Descriptor.Renderer == content.RendererAttachment {
			return false
		}
		if backupContentNativeRenderer(ticket.Descriptor.Renderer) && ticket.Descriptor.Range != content.RangeSingle {
			return false
		}
	} else if payload.Renderer == nil || payload.Profile == nil ||
		ticket.Descriptor.Renderer != *payload.Renderer || ticket.Descriptor.Profile != *payload.Profile {
		return false
	}
	transformed := ticket.Descriptor.Renderer == content.RendererEscapedText ||
		ticket.Descriptor.Renderer == content.RendererPlainText || ticket.Descriptor.Renderer == content.RendererMetadataHex
	if transformed && ticket.Descriptor.Range != content.RangeNone || !transformed && ticket.Descriptor.Truncated {
		return false
	}
	parsed, err := url.Parse(ticket.Descriptor.ContentURL)
	if err != nil || parsed.IsAbs() || parsed.Host != "" || parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" ||
		!strings.HasPrefix(parsed.Path, "/api/v1/asset-content/") || parsed.Path != ticket.Cookie.Path {
		return false
	}
	_, err = content.ParseDeliveryCookie(ticket.Cookie.Name + "=" + ticket.Cookie.Value)
	return err == nil
}

func backupContentNativeRenderer(renderer content.Renderer) bool {
	return renderer == content.RendererSafeRaster || renderer == content.RendererSameOriginPDF ||
		renderer == content.RendererNativeAudio || renderer == content.RendererNativeVideo
}

func backupContentLocalhost(hostport string) bool {
	host := hostport
	if parsed, _, err := net.SplitHostPort(hostport); err == nil {
		host = parsed
	}
	host = strings.Trim(strings.ToLower(host), "[]")
	return host == "localhost" || host == "127.0.0.1" || host == "::1"
}

func (policy BackupContentSchemePolicy) validBrowserRequest(request *http.Request) bool {
	if request == nil {
		return false
	}
	if values := request.Header.Values("Sec-Fetch-Site"); len(values) > 1 ||
		len(values) == 1 && values[0] != "same-origin" && values[0] != "none" {
		return false
	}
	origins := request.Header.Values("Origin")
	if len(origins) > 1 {
		return false
	}
	if len(origins) == 0 {
		return true
	}
	scheme, ok := policy.effectiveScheme(request)
	if !ok {
		return false
	}
	origin, err := url.Parse(origins[0])
	return err == nil && origin.Scheme == scheme && origin.Host == request.Host && origin.User == nil &&
		(origin.Path == "" || origin.Path == "/") && origin.RawQuery == "" && origin.Fragment == "" &&
		origins[0] == scheme+"://"+request.Host
}

func setBackupContentSecurityHeaders(header http.Header) {
	for _, name := range []string{
		"Access-Control-Allow-Origin", "Access-Control-Allow-Credentials", "Access-Control-Allow-Headers", "Access-Control-Allow-Methods",
	} {
		header.Del(name)
	}
	header.Set("X-Content-Type-Options", "nosniff")
	header.Set("Cross-Origin-Resource-Policy", "same-origin")
	header.Set("Referrer-Policy", "no-referrer")
	header.Set("Content-Security-Policy", "sandbox; default-src 'none'; frame-ancestors 'self'; object-src 'none'")
	header.Set("X-Frame-Options", "SAMEORIGIN")
	header.Set("Cache-Control", "private, no-store")
	header.Set("Content-Encoding", "identity")
}

func respondBackupContentIssueError(c *gin.Context, err error) {
	if stage, ok := content.SourceFailureStageFromError(err); ok {
		respondBackupContentSourceFailure(c, stage, c.GetString(middleware.RequestIDKey))
		return
	}
	if reason, correlationID, ok := backuprepository.CapabilityFromError(err); ok {
		if len(reason.Params) != 0 {
			respondServiceUnavailable(c, "备份内容服务暂不可用")
			return
		}
		if correlationID == "" {
			correlationID = c.GetString(middleware.RequestIDKey)
		}
		respondBackupContentCapabilityError(c, reason, correlationID)
		return
	}
	if reason, ok := content.CapabilityFromError(err); ok {
		respondBackupContentCapabilityError(c, reason, c.GetString(middleware.RequestIDKey))
		return
	}
	switch {
	case errors.Is(err, backupasset.ErrForbidden):
		respondForbidden(c, "权限不足")
	case errors.Is(err, backupasset.ErrNotFound), errors.Is(err, content.ErrContentNotFound):
		respondNotFound(c, "备份资产不存在")
	case errors.Is(err, content.ErrSecretRevealRequired):
		respondSecretRevealRequired(c)
	case errors.Is(err, content.ErrRendererUnsupported), errors.Is(err, content.ErrMIMEConfusion):
		respondUnprocessableEntityData(c, "无法安全预览此文件", map[string]any{
			"reason": map[string]any{"code": "preview_renderer_unsupported", "params": map[string]string{}},
		})
	case errors.Is(err, content.ErrInvalidDeliveryProduct), errors.Is(err, content.ErrInvalidBrokerRequest):
		respondBadRequest(c, "请求参数不合法")
	case errors.Is(err, content.ErrContentFeatureDisabled), errors.Is(err, content.ErrContentAuditUnavailable),
		errors.Is(err, content.ErrContentAuditBacklogFull), errors.Is(err, content.ErrContentUnavailable),
		errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled):
		respondServiceUnavailable(c, "备份内容服务暂不可用")
	default:
		respondServiceUnavailable(c, "备份内容服务暂不可用")
	}
}

func respondBackupContentSourceFailure(c *gin.Context, stage content.SourceFailureStage, correlationID string) {
	code := ""
	switch stage {
	case content.SourceFailureOpen:
		code = "preview_source_open_failed"
	case content.SourceFailureRead:
		code = "preview_source_read_failed"
	case content.SourceFailureChanged:
		code = "preview_source_changed"
	case content.SourceFailureTimeout:
		code = "preview_source_timeout"
	case content.SourceFailureCancellation:
		code = "preview_source_canceled"
	case content.SourceFailureCapability:
		code = "preview_source_capability"
	default:
		respondServiceUnavailable(c, "备份内容服务暂不可用")
		return
	}
	respondBackupContentSourceError(c, code, correlationID)
}

func respondBackupContentCapabilityError(c *gin.Context, reason backupasset.CapabilityReason, correlationID string) {
	status := http.StatusNotImplemented
	switch reason.Code {
	case backupasset.CapabilityFeatureDisabled, backupasset.CapabilityRepositoryOffline,
		backupasset.CapabilityRepositoryDisconnected, backupasset.CapabilityProviderUnavailable,
		backupasset.CapabilityProviderOperationTimeout, backupasset.CapabilityProviderResourceLimit:
		status = http.StatusServiceUnavailable
	case backupasset.CapabilityTaskArtifactContractMissing, backupasset.CapabilityRepositoryIdentityUnavailable,
		backupasset.CapabilityProviderProtocolIncompatible, backupasset.CapabilityPointNotCommitted,
		backupasset.CapabilityMutableSourceChanged, backupasset.CapabilityCatalogUnavailable,
		backupasset.CapabilitySequentialReadUnavailable, backupasset.CapabilityRangeUnavailable,
		backupasset.CapabilityDownloadUnavailable:
	default:
		respondServiceUnavailable(c, "备份内容服务暂不可用")
		return
	}
	// Keep the typed error product exact for the strict frontend boundary. A nil
	// map would be omitted by CapabilityReason's JSON tag and become indistinguishable
	// from a malformed/future reason instead of the closed parameter-free product.
	reason.Params = map[string]string{}
	respondBackupCapabilityError(c, status, reason, correlationID)
}
