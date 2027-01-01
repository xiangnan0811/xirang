package api

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"xirang/backend/internal/api/handlers"
	"xirang/backend/internal/auth"
	"xirang/backend/internal/backupasset/content"
	"xirang/backend/internal/config"
	"xirang/backend/internal/database"
	"xirang/backend/internal/model"
	"xirang/backend/internal/secure"

	"github.com/gin-gonic/gin"
	"github.com/pquerna/otp/totp"
	"golang.org/x/crypto/ssh"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

type routerBackupContentSchemeService struct {
	issueRequests []content.IssueRequest
}

func (service *routerBackupContentSchemeService) Issue(
	_ context.Context,
	request content.IssueRequest,
) (content.IssuedTicket, error) {
	service.issueRequests = append(service.issueRequests, request)
	expiresAt := time.Now().UTC().Add(time.Minute)
	cookie, err := content.NewDeliveryCookie(
		strings.Repeat("d", 32), "v1."+strings.Repeat("A", 43), expiresAt, request.SecureCookie,
	)
	if err != nil {
		return content.IssuedTicket{}, err
	}
	renderer, profile := request.Renderer, request.Profile
	mediaType, rangePolicy := "image/png", content.RangeSingle
	if request.PreviewIntent == content.PreviewIntentSafePreviewV1 {
		renderer, profile = content.RendererPlainText, content.ProfileTextV2
		mediaType, rangePolicy = "text/plain; charset=utf-8", content.RangeNone
	}
	return content.IssuedTicket{
		Descriptor: content.TicketDescriptor{
			SchemaVersion: 1, ContentURL: cookie.Path, Action: request.Action, Renderer: renderer,
			Profile: profile, ContentType: mediaType, ContentLength: 1, ETag: `"router-test"`,
			Range: rangePolicy, Classification: content.ClassificationNonSecret, ExpiresAt: expiresAt,
			IdleExpiresAt: expiresAt, FallbackActions: []content.DeliveryAction{},
		},
		Cookie: cookie,
	}, nil
}

func (*routerBackupContentSchemeService) Serve(context.Context, content.GatewayRequest, http.ResponseWriter) error {
	return content.ErrContentNotFound
}

func (*routerBackupContentSchemeService) RevokeSession(context.Context, string, string) error {
	return nil
}

type routerActivationResponseBarrier struct {
	*httptest.ResponseRecorder
	entered chan<- struct{}
	release <-chan struct{}
	once    sync.Once
}

func (w *routerActivationResponseBarrier) signalAndWait() {
	w.once.Do(func() { close(w.entered) })
	<-w.release
}

func (w *routerActivationResponseBarrier) Write(data []byte) (int, error) {
	w.signalAndWait()
	return w.ResponseRecorder.Write(data)
}

func (w *routerActivationResponseBarrier) WriteString(data string) (int, error) {
	w.signalAndWait()
	return w.ResponseRecorder.WriteString(data)
}

func TestBackupAssetRuntimeUsesEffectiveAuditSettings(t *testing.T) {
	contents, err := os.ReadFile("../backupasset/runtime/runtime.go")
	if err != nil {
		t.Fatalf("read runtime.go: %v", err)
	}
	source := string(contents)
	if !strings.Contains(source, "backupasset.NewAuditWriterWithConfigSource") || !strings.Contains(source, "foundation.AuditConfig") {
		t.Fatal("backup asset runtime does not keep effective asset-audit settings dynamic")
	}
	if strings.Contains(source, "backupasset.NewAuditWriter(dep.DB, keyring") {
		t.Fatal("backup asset runtime silently hard-codes asset-audit settings")
	}
}

func TestRouterUsesInjectedSharedBackupAssetRuntime(t *testing.T) {
	contents, err := os.ReadFile("router.go")
	if err != nil {
		t.Fatalf("read router.go: %v", err)
	}
	source := string(contents)
	if !strings.Contains(source, "BackupAssets") || !strings.Contains(source, "dep.BackupAssets.RepositoryService()") {
		t.Fatal("router does not consume the injected backup asset runtime")
	}
	if !strings.Contains(source, "dep.BackupAssets.FeatureTransitioner()") ||
		!strings.Contains(source, "WithBackupAssetTransitioner") {
		t.Fatal("router does not inject the backup asset feature transitioner into settings/config handlers")
	}
	for _, forbidden := range []string{
		"NewSSHCommandTransportWithConcurrencySource",
		"NewRsyncAdapterWithLimitsSource",
		"NewResticAdapterWithLimitsSource",
		"NewResticAdapterWithPublication",
		"NewRcloneAdapterWithLimitsSource",
		"newBackupRepositoryHandler",
	} {
		if strings.Contains(source, forbidden) {
			t.Fatalf("router constructed a fallback provider runtime: %s", forbidden)
		}
	}
}

func TestBackupAssetRuntimeKeepsProviderSettingsDynamic(t *testing.T) {
	contents, err := os.ReadFile("../backupasset/runtime/runtime.go")
	if err != nil {
		t.Fatalf("read runtime.go: %v", err)
	}
	source := string(contents)
	for _, required := range []string{
		"foundation.ProviderConfig()",
		"NewSSHCommandTransportWithConcurrencySource",
		"NewRsyncAdapterWithLimitsSource",
		"NewResticAdapterWithPublication",
		"NewRcloneAdapterWithLimitsSource",
	} {
		if !strings.Contains(source, required) {
			t.Fatalf("backup asset runtime freezes dynamic Provider setting: missing %s", required)
		}
	}
}

func TestResolveAllowedOrigin(t *testing.T) {
	if got := resolveAllowedOrigin("https://xirang.example.com", "xirang.example.com:8080", []string{"https://xirang.example.com"}); got != "https://xirang.example.com" {
		t.Fatalf("期望返回匹配域名，实际: %s", got)
	}

	if got := resolveAllowedOrigin("https://bad.example.com", "xirang.example.com:8080", []string{"https://xirang.example.com"}); got != "" {
		t.Fatalf("期望返回空，实际: %s", got)
	}

	if got := resolveAllowedOrigin("https://foo.example.com", "xirang.example.com:8080", []string{"*"}); got != "https://foo.example.com" {
		t.Fatalf("通配符应回显 origin，实际: %s", got)
	}

	if got := resolveAllowedOrigin("", "xirang.example.com:8080", []string{"*"}); got != "" {
		t.Fatalf("空 origin 不应回退通配符，实际: %s", got)
	}

	if got := resolveAllowedOrigin("", "xirang.example.com:8080", []string{"https://xirang.example.com"}); got != "" {
		t.Fatalf("空 origin 应返回空字符串，实际: %s", got)
	}

	if got := resolveAllowedOrigin("http://192.168.1.20:5173", "192.168.1.20:8080", nil); got != "http://192.168.1.20:5173" {
		t.Fatalf("同主机 Origin 应自动放行，实际: %s", got)
	}

	if got := resolveAllowedOrigin("null", "192.168.1.20:8080", nil); got != "" {
		t.Fatalf("非法 Origin 应拒绝，实际: %s", got)
	}

	if got := resolveAllowedOrigin("http://evil.com:5173", "192.168.1.20:8080", nil); got != "" {
		t.Fatalf("不同主机 Origin 应拒绝，实际: %s", got)
	}
}

func TestNewRouterRegisterRoutes(t *testing.T) {
	g := NewRouter(Dependencies{})
	routes := g.Routes()
	if !hasRoute(routes, http.MethodGet, "/readyz") {
		t.Fatalf("未注册就绪检查接口")
	}
	for _, route := range []struct {
		method string
		path   string
	}{
		{http.MethodGet, "/api/v1/recovery-points/:id/entries/:entryId/versions"},
		{http.MethodPost, "/api/v1/recovery-points/:id/entries/:entryId/preview-jobs"},
		{http.MethodGet, "/api/v1/recovery-points/:id/entries/:entryId/preview-jobs/:jobId"},
		{http.MethodPost, "/api/v1/recovery-points/:id/entries/:entryId/preview-jobs/:jobId/cancel"},
		{http.MethodGet, "/api/v1/recovery-points/:id/entries/:entryId/processing"},
	} {
		if !hasRoute(routes, route.method, route.path) {
			t.Fatalf("backup asset route is missing: %s %s", route.method, route.path)
		}
	}

	if !hasRoute(routes, http.MethodGet, "/api/v1/admin/backup-asset-processing") {
		t.Fatalf("未注册备份资产处理管理摘要接口")
	}

	if !hasRoute(routes, http.MethodGet, "/api/v1/tasks") {
		t.Fatalf("未注册任务列表接口")
	}
	if !hasRoute(routes, http.MethodGet, "/api/v1/tasks/:id/logs") {
		t.Fatalf("未注册任务日志接口")
	}
	if !hasRoute(routes, http.MethodGet, "/api/v1/alerts/:id/deliveries") {
		t.Fatalf("未注册告警投递记录接口")
	}
	if !hasRoute(routes, http.MethodGet, "/api/v1/alerts/delivery-stats") {
		t.Fatalf("未注册告警投递统计接口")
	}
	if !hasRoute(routes, http.MethodGet, "/api/v1/overview/traffic") {
		t.Fatalf("未注册概览流量趋势接口")
	}
	if !hasRoute(routes, http.MethodGet, "/api/v1/overview/backup-confidence") {
		t.Fatalf("未注册备份可信度接口")
	}
	if !hasRoute(routes, http.MethodPost, "/api/v1/integrations/:id/test") {
		t.Fatalf("未注册通知通道测试接口")
	}
	if !hasRoute(routes, http.MethodGet, "/api/v1/audit-logs") {
		t.Fatalf("未注册审计日志接口")
	}
	if !hasRoute(routes, http.MethodGet, "/api/v1/audit-logs/export") {
		t.Fatalf("未注册审计导出接口")
	}
	if !hasRoute(routes, http.MethodGet, "/api/v1/credential-audit-events") {
		t.Fatalf("未注册凭据审计事件列表接口")
	}
	if !hasRoute(routes, http.MethodGet, "/api/v1/credential-audit-events/export") {
		t.Fatalf("未注册凭据审计事件导出接口")
	}
	if !hasRoute(routes, http.MethodGet, "/api/v1/credential-access-grants") {
		t.Fatalf("未注册凭据临时授权列表接口")
	}
	if !hasRoute(routes, http.MethodPost, "/api/v1/credential-access-grants/terminal") {
		t.Fatalf("未注册终端凭据临时授权接口")
	}
	if !hasRoute(routes, http.MethodPost, "/api/v1/credential-access-grants/config-import") {
		t.Fatalf("未注册配置导入凭据临时授权接口")
	}
	if !hasRoute(routes, http.MethodPost, "/api/v1/credential-access-grants/config-export") {
		t.Fatalf("未注册配置导出凭据临时授权接口")
	}
	if !hasRoute(routes, http.MethodPost, "/api/v1/credential-access-grants/system-backup-download") {
		t.Fatalf("未注册系统数据库备份下载临时授权接口")
	}
	if !hasRoute(routes, http.MethodPost, "/api/v1/credential-access-grants/snapshot-restore") {
		t.Fatalf("未注册快照恢复凭据临时授权接口")
	}
	if !hasRoute(routes, http.MethodPost, "/api/v1/credential-access-grants/task-restore") {
		t.Fatalf("未注册任务恢复凭据临时授权接口")
	}
	if !hasRoute(routes, http.MethodPost, "/api/v1/credential-access-grants/task-manual-trigger") {
		t.Fatalf("未注册任务手动触发凭据临时授权接口")
	}
	if !hasRoute(routes, http.MethodPost, "/api/v1/credential-access-grants/task-batch-trigger") {
		t.Fatalf("未注册任务批量触发凭据临时授权接口")
	}
	if !hasRoute(routes, http.MethodPost, "/api/v1/credential-access-grants/batch-command") {
		t.Fatalf("未注册批量命令凭据临时授权接口")
	}
	if !hasRoute(routes, http.MethodPost, "/api/v1/credential-access-grants/batch-command-retry") {
		t.Fatalf("未注册批量命令重试凭据临时授权接口")
	}
	if !hasRoute(routes, http.MethodPost, "/api/v1/batch-commands/:batch_id/retry") {
		t.Fatalf("未注册批量命令重试接口")
	}
	if !hasRoute(routes, http.MethodPost, "/api/v1/tasks/batch-trigger") {
		t.Fatalf("未注册任务批量触发接口")
	}
	if !hasRoute(routes, http.MethodPost, "/api/v1/alerts/:id/retry-delivery") {
		t.Fatalf("未注册告警投递重发接口")
	}
	if !hasRoute(routes, http.MethodPost, "/api/v1/alerts/:id/retry-failed-deliveries") {
		t.Fatalf("未注册失败投递批量重发接口")
	}
	if !hasRoute(routes, http.MethodPost, "/api/v1/alerts/bulk-resolve") {
		t.Fatalf("未注册告警批量解决接口")
	}
	if hasRoute(routes, http.MethodPost, "/api/v1/nodes/:id/exec") {
		t.Fatalf("不应注册节点远程执行接口")
	}
	if !hasRoute(routes, http.MethodPost, "/api/v1/nodes/batch-delete") {
		t.Fatalf("未注册节点批量删除接口")
	}
	if !hasRoute(routes, http.MethodPost, "/api/v1/nodes/:id/doctor") {
		t.Fatalf("未注册节点 Doctor 接口")
	}
	if !hasRoute(routes, http.MethodGet, "/api/v1/settings/security-risk-summary") {
		t.Fatalf("未注册安全风险摘要接口")
	}
	if !hasRoute(routes, http.MethodGet, "/api/v1/app-credentials/profiles") {
		t.Fatalf("未注册应用感知备份 profile 接口")
	}
	for _, route := range []struct {
		method string
		path   string
	}{
		{http.MethodPost, "/api/v1/tasks/:id/rsync-versioning/preflights"},
		{http.MethodPost, "/api/v1/tasks/:id/rsync-versioning/activate"},
		{http.MethodPost, "/api/v1/tasks/:id/rsync-versioning/rollback-preparations"},
		{http.MethodPost, "/api/v1/tasks/:id/rclone-versioning/portable-binding-setups"},
		{http.MethodPut, "/api/v1/tasks/:id/rclone-versioning/portable-binding"},
		{http.MethodPost, "/api/v1/tasks/:id/rclone-versioning/native-binding-setups"},
		{http.MethodPut, "/api/v1/tasks/:id/rclone-versioning/native-binding"},
		{http.MethodPost, "/api/v1/tasks/:id/rclone-versioning/preflights"},
		{http.MethodPost, "/api/v1/tasks/:id/rclone-versioning/activate"},
		{http.MethodPost, "/api/v1/tasks/:id/rclone-versioning/clean-rollbacks"},
		{http.MethodPost, "/api/v1/tasks/:id/rclone-versioning/rollback-preparations"},
		{http.MethodPost, "/api/v1/backup-repositories/connect"},
		{http.MethodGet, "/api/v1/backup-repositories"},
		{http.MethodGet, "/api/v1/backup-repositories/:id"},
		{http.MethodPost, "/api/v1/backup-repositories/:id/reconcile"},
		{http.MethodPost, "/api/v1/backup-repositories/:id/disconnect"},
	} {
		if !hasRoute(routes, route.method, route.path) {
			t.Fatalf("backup repository route missing: %s %s", route.method, route.path)
		}
	}
	if hasRoute(routes, http.MethodPost, "/api/v1/backup-repositories/probe") {
		t.Fatal("standalone backup repository probe route must not be registered")
	}
}

func TestRetiredRoutesReturnNotFound(t *testing.T) {
	router := NewRouter(Dependencies{})
	for _, route := range []struct {
		method string
		path   string
	}{
		{http.MethodGet, "/api/v1/service-monitors"},
		{http.MethodPost, "/api/v1/service-monitors"},
		{http.MethodGet, "/api/v1/service-monitors/1"},
		{http.MethodPut, "/api/v1/service-monitors/1"},
		{http.MethodDelete, "/api/v1/service-monitors/1"},
		{http.MethodGet, "/api/v1/status-page"},
		{http.MethodPost, "/api/v1/nodes/1/exec"},
	} {
		response := httptest.NewRecorder()
		router.ServeHTTP(response, httptest.NewRequest(route.method, route.path, nil))
		if response.Code != http.StatusNotFound {
			t.Fatalf("retired route %s %s returned %d, want %d", route.method, route.path, response.Code, http.StatusNotFound)
		}
	}
	routes := router.Routes()
	for _, route := range []struct {
		method string
		path   string
	}{
		{http.MethodGet, "/api/v1/overview/backup-health"},
		{http.MethodGet, "/api/v1/recovery-plans/:id"},
	} {
		if !hasRoute(routes, route.method, route.path) {
			t.Fatalf("retained backup/recovery route is missing: %s %s", route.method, route.path)
		}
	}
}

func TestHealthAndReadyEndpoints(t *testing.T) {
	gin.SetMode(gin.TestMode)
	dsn := "file:" + strings.ReplaceAll(t.Name(), "/", "_") + "?mode=memory&cache=shared"
	db, err := gorm.Open(sqlite.Open(dsn), &gorm.Config{})
	if err != nil {
		t.Fatalf("open test database: %v", err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatalf("open SQL database: %v", err)
	}
	defer func() { _ = sqlDB.Close() }()

	router := NewRouter(Dependencies{DB: db})
	healthReq := httptest.NewRequest(http.MethodGet, "/healthz", nil)
	healthResp := httptest.NewRecorder()
	router.ServeHTTP(healthResp, healthReq)
	if healthResp.Code != http.StatusOK {
		t.Fatalf("healthz status = %d, want %d", healthResp.Code, http.StatusOK)
	}

	readyReq := httptest.NewRequest(http.MethodGet, "/readyz", nil)
	readyResp := httptest.NewRecorder()
	router.ServeHTTP(readyResp, readyReq)
	if readyResp.Code != http.StatusOK {
		t.Fatalf("readyz status = %d, want %d", readyResp.Code, http.StatusOK)
	}

	if err := sqlDB.Close(); err != nil {
		t.Fatalf("close SQL database: %v", err)
	}
	readyAfterClose := httptest.NewRecorder()
	router.ServeHTTP(readyAfterClose, httptest.NewRequest(http.MethodGet, "/readyz", nil))
	if readyAfterClose.Code != http.StatusServiceUnavailable {
		t.Fatalf("readyz after database close = %d, want %d", readyAfterClose.Code, http.StatusServiceUnavailable)
	}

	healthAfterClose := httptest.NewRecorder()
	router.ServeHTTP(healthAfterClose, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if healthAfterClose.Code != http.StatusOK {
		t.Fatalf("healthz after database close = %d, want %d", healthAfterClose.Code, http.StatusOK)
	}

	nilReady := httptest.NewRecorder()
	NewRouter(Dependencies{}).ServeHTTP(nilReady, httptest.NewRequest(http.MethodGet, "/readyz", nil))
	if nilReady.Code != http.StatusServiceUnavailable {
		t.Fatalf("readyz without database = %d, want %d", nilReady.Code, http.StatusServiceUnavailable)
	}
}

func TestBackupLifecycleRoutes(t *testing.T) {
	routes := NewRouter(Dependencies{}).Routes()
	for _, route := range []struct {
		method string
		path   string
	}{
		{http.MethodGet, "/api/v1/backup-retention-policies"},
		{http.MethodPost, "/api/v1/backup-retention-policies"},
		{http.MethodPatch, "/api/v1/backup-retention-policies/:id"},
		{http.MethodDelete, "/api/v1/backup-retention-policies/:id"},
		{http.MethodPost, "/api/v1/backup-retention-policies/:id/impact"},
		{http.MethodGet, "/api/v1/recovery-points/:id/holds"},
		{http.MethodPost, "/api/v1/recovery-points/:id/holds"},
		{http.MethodPost, "/api/v1/recovery-points/:id/holds/:holdId/release"},
		{http.MethodPost, "/api/v1/backup-repositories/:id/import-scans"},
		{http.MethodGet, "/api/v1/backup-repositories/:id/import-candidates"},
		{http.MethodPost, "/api/v1/backup-repositories/:id/import-candidates/:candidateId/reviews"},
		{http.MethodPost, "/api/v1/backup-repositories/:id/rebuilds"},
		{http.MethodPost, "/api/v1/backup-repositories/:id/purge-preview"},
		{http.MethodPost, "/api/v1/backup-repositories/:id/purge-plans"},
		{http.MethodPost, "/api/v1/backup-repositories/:id/purges"},
	} {
		if !hasRoute(routes, route.method, route.path) {
			t.Fatalf("backup lifecycle route missing: %s %s", route.method, route.path)
		}
	}
	if hasRoute(routes, http.MethodPost, "/api/v1/backup-repositories/probe") {
		t.Fatal("standalone backup repository probe route must not be registered")
	}
	source, err := os.ReadFile("router.go")
	if err != nil {
		t.Fatalf("read router.go: %v", err)
	}
	combined := string(source)
	for _, action := range []string{
		"auth.StepUpActionRetentionHoldRelease",
		"auth.StepUpActionRepositoryPurge",
	} {
		if !strings.Contains(combined, action) {
			t.Fatalf("lifecycle routes missing explicit %s", action)
		}
	}
	deprecatedHookTemplatesPath := "/api/v1/" + "hook" + "-templates"
	if hasRoute(routes, http.MethodGet, deprecatedHookTemplatesPath) {
		t.Fatalf("不应继续注册已废弃的 hook templates 接口")
	}
}

func TestBackupGARouterRegistersAdminManageRoutes(t *testing.T) {
	routes := NewRouter(Dependencies{}).Routes()
	for _, route := range []struct {
		method string
		path   string
	}{
		{http.MethodPost, "/api/v1/settings/backup-assets/ga/inventory"},
		{http.MethodGet, "/api/v1/settings/backup-assets/ga/readiness"},
	} {
		if !hasRoute(routes, route.method, route.path) {
			t.Errorf("GA route missing: %s %s", route.method, route.path)
		}
	}
	if hasRoute(routes, http.MethodPost, "/api/v1/settings/backup-assets/ga/acknowledge") {
		t.Fatal("obsolete GA acknowledgment route must not be registered")
	}
}

func TestRecoveryRBACRouterRegistersTaskNineRouteMatrix(t *testing.T) {
	routes := NewRouter(Dependencies{}).Routes()
	for _, route := range []struct {
		method string
		path   string
	}{
		{http.MethodPost, "/api/v1/recovery-plans"},
		{http.MethodPost, "/api/v1/recovery-plans/guided"},
		{http.MethodPost, "/api/v1/recovery-plans/guided/launch-options"},
		{http.MethodPost, "/api/v1/recovery-batches/preflight"},
		{http.MethodPost, "/api/v1/recovery-jobs/:id/followup"},
		{http.MethodGet, "/api/v1/recovery-jobs/:id/followup"},
		{http.MethodPost, "/api/v1/recovery-plans/:id/guided-intent"},
		{http.MethodPost, "/api/v1/recovery-plans/:id/guided-start"},
		{http.MethodPost, "/api/v1/recovery-plans/:id/launch-preview"},
		{http.MethodGet, "/api/v1/recovery-plans/:id/guided-preflight"},
		{http.MethodGet, "/api/v1/recovery-plans/:id/guided-job"},
		{http.MethodGet, "/api/v1/recovery-plans/:id/controlled-job"},
		{http.MethodGet, "/api/v1/recovery-plan-receipts/:kind/:id"},
		{http.MethodGet, "/api/v1/recovery-plans/:id"},
		{http.MethodPost, "/api/v1/recovery-plans/:id/preflights"},
		{http.MethodPost, "/api/v1/recovery-plans/:id/security-overrides"},
		{http.MethodPost, "/api/v1/recovery-plans/:id/write-authorizations"},
		{http.MethodPost, "/api/v1/recovery-plans/:id/execute"},
		{http.MethodPost, "/api/v1/recovery-plans/:id/cancel"},
		{http.MethodGet, "/api/v1/recovery-jobs"},
		{http.MethodGet, "/api/v1/recovery-jobs/notifications"},
		{http.MethodPost, "/api/v1/recovery-jobs/:id/notification-read"},
		{http.MethodPost, "/api/v1/recovery-jobs/:id/recheck"},
		{http.MethodGet, "/api/v1/recovery-jobs/:id"},
		{http.MethodGet, "/api/v1/recovery-jobs/:id/delivery"},
		{http.MethodGet, "/api/v1/recovery-jobs/:id/items"},
		{http.MethodGet, "/api/v1/recovery-jobs/:id/results"},
		{http.MethodPost, "/api/v1/recovery-jobs/:id/cancel"},
		{http.MethodPost, "/api/v1/recovery-jobs/:id/exact-mirror-delete-authorizations"},
		{http.MethodPost, "/api/v1/recovery-jobs/:id/results/:resultId/download-ticket"},
		{http.MethodPost, "/api/v1/recovery-jobs/:id/results/retain"},
		{http.MethodPost, "/api/v1/recovery-jobs/:id/results/cleanup"},
		{http.MethodPost, "/api/v1/settings/backup-assets/recovery/target-roots"},
		{http.MethodPut, "/api/v1/settings/backup-assets/recovery/target-roots/:nodeId/:rootId"},
		{http.MethodDelete, "/api/v1/settings/backup-assets/recovery/target-roots/:nodeId/:rootId"},
		{http.MethodGet, "/api/v1/settings/backup-assets/recovery/target-roots"},
		{http.MethodPost, "/api/v1/settings/backup-assets/recovery/downgrade-readiness"},
	} {
		if !hasRoute(routes, route.method, route.path) {
			t.Errorf("Task 9 Recovery route missing: %s %s", route.method, route.path)
		}
	}
	for _, path := range []string{
		"/api/v1/recovery-plans/:id/authorizations",
		"/api/v1/recovery-jobs/:id/authorizations",
		"/api/v1/recovery-authorizations",
	} {
		if hasRoute(routes, http.MethodPost, path) {
			t.Errorf("undifferentiated Recovery authority route registered: POST %s", path)
		}
	}
}

func TestRecoveryRouteMatrixEnforcesAuthenticatedAdminRecoverRBACWithClosedEnvelope(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db, err := gorm.Open(sqlite.Open("file:"+strings.ReplaceAll(t.Name(), "/", "_")+"?mode=memory&cache=shared"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&model.User{}, &model.AuditLog{}, &model.TokenRevocation{}); err != nil {
		t.Fatal(err)
	}
	jwtManager := auth.NewJWTManager("FAKE_RECOVERY_ROUTE_MATRIX_SIGNING_KEY_FOR_TEST_ONLY", time.Hour)
	jwtManager.SetDB(db)
	tokens := map[string]string{}
	for _, role := range []string{"admin", "operator"} {
		user := model.User{
			Username: "recovery-route-matrix-" + role, PasswordHash: "FAKE_HASH_FOR_TEST_ONLY",
			Role: role, TokenVersion: 1,
		}
		if err := db.Create(&user).Error; err != nil {
			t.Fatal(err)
		}
		token, err := jwtManager.GenerateToken(user)
		if err != nil {
			t.Fatal(err)
		}
		tokens[role] = token
	}
	router := NewRouter(Dependencies{DB: db, JWTManager: jwtManager})
	id := strings.Repeat("a", 32)
	routes := []struct {
		method string
		path   string
	}{
		{http.MethodPost, "/api/v1/recovery-plans"},
		{http.MethodPost, "/api/v1/recovery-plans/guided"},
		{http.MethodPost, "/api/v1/recovery-plans/guided/launch-options"},
		{http.MethodPost, "/api/v1/recovery-batches/preflight"},
		{http.MethodPost, "/api/v1/recovery-jobs/" + id + "/followup"},
		{http.MethodGet, "/api/v1/recovery-jobs/" + id + "/followup"},
		{http.MethodPost, "/api/v1/recovery-plans/" + id + "/guided-intent"},
		{http.MethodPost, "/api/v1/recovery-plans/" + id + "/guided-start"},
		{http.MethodPost, "/api/v1/recovery-plans/" + id + "/launch-preview"},
		{http.MethodGet, "/api/v1/recovery-plans/" + id + "/guided-preflight"},
		{http.MethodGet, "/api/v1/recovery-plans/" + id + "/guided-job"},
		{http.MethodGet, "/api/v1/recovery-plans/" + id + "/controlled-job"},
		{http.MethodGet, "/api/v1/recovery-plan-receipts/controlled/" + id},
		{http.MethodGet, "/api/v1/recovery-plan-receipts/guided/" + id},
		{http.MethodGet, "/api/v1/recovery-plans/" + id},
		{http.MethodPost, "/api/v1/recovery-plans/" + id + "/preflights"},
		{http.MethodPost, "/api/v1/recovery-plans/" + id + "/security-overrides"},
		{http.MethodPost, "/api/v1/recovery-plans/" + id + "/write-authorizations"},
		{http.MethodPost, "/api/v1/recovery-plans/" + id + "/execute"},
		{http.MethodPost, "/api/v1/recovery-plans/" + id + "/cancel"},
		{http.MethodGet, "/api/v1/recovery-jobs"},
		{http.MethodGet, "/api/v1/recovery-jobs/notifications"},
		{http.MethodPost, "/api/v1/recovery-jobs/" + id + "/notification-read"},
		{http.MethodPost, "/api/v1/recovery-jobs/" + id + "/recheck"},
		{http.MethodGet, "/api/v1/recovery-jobs/" + id},
		{http.MethodGet, "/api/v1/recovery-jobs/" + id + "/delivery"},
		{http.MethodGet, "/api/v1/recovery-jobs/" + id + "/items?page=1&page_size=25"},
		{http.MethodGet, "/api/v1/recovery-jobs/" + id + "/results?page=1&page_size=25"},
		{http.MethodPost, "/api/v1/recovery-jobs/" + id + "/cancel"},
		{http.MethodPost, "/api/v1/recovery-jobs/" + id + "/exact-mirror-delete-authorizations"},
		{http.MethodPost, "/api/v1/recovery-jobs/" + id + "/results/" + id + "/download-ticket"},
		{http.MethodPost, "/api/v1/recovery-jobs/" + id + "/results/retain"},
		{http.MethodPost, "/api/v1/recovery-jobs/" + id + "/results/cleanup"},
		{http.MethodPost, "/api/v1/settings/backup-assets/recovery/target-roots"},
		{http.MethodPut, "/api/v1/settings/backup-assets/recovery/target-roots/1/root-a"},
		{http.MethodDelete, "/api/v1/settings/backup-assets/recovery/target-roots/1/root-a"},
		{http.MethodGet, "/api/v1/settings/backup-assets/recovery/target-roots?node_id=1"},
		{http.MethodPost, "/api/v1/settings/backup-assets/recovery/downgrade-readiness"},
	}
	for _, route := range routes {
		for _, authority := range []struct {
			name       string
			token      string
			wantStatus int
		}{
			{name: "unauthenticated", wantStatus: http.StatusUnauthorized},
			{name: "operator_without_recover", token: tokens["operator"], wantStatus: http.StatusForbidden},
			{name: "admin_with_recover", token: tokens["admin"]},
		} {
			t.Run(authority.name+"_"+route.method+"_"+strings.ReplaceAll(route.path, "/", "_"), func(t *testing.T) {
				var body *strings.Reader
				if route.method != http.MethodGet {
					body = strings.NewReader(`{}`)
				} else {
					body = strings.NewReader("")
				}
				request := httptest.NewRequest(route.method, route.path, body)
				if route.method != http.MethodGet {
					request.Header.Set("Content-Type", "application/json")
				}
				if authority.token != "" {
					request.Header.Set("Authorization", "Bearer "+authority.token)
				}
				response := httptest.NewRecorder()
				router.ServeHTTP(response, request)
				if authority.wantStatus != 0 && response.Code != authority.wantStatus {
					t.Fatalf("status=%d want=%d body=%s", response.Code, authority.wantStatus, response.Body.String())
				}
				if authority.wantStatus == 0 && (response.Code == http.StatusUnauthorized || response.Code == http.StatusForbidden) {
					t.Fatalf("admin+recover rejected status=%d body=%s", response.Code, response.Body.String())
				}
				if authority.wantStatus == 0 {
					var envelope map[string]any
					if err := json.Unmarshal(response.Body.Bytes(), &envelope); err != nil || len(envelope) != 3 ||
						envelope["code"] == nil || envelope["message"] == nil {
						t.Fatalf("non-standard closed handler envelope status=%d body=%s err=%v", response.Code, response.Body.String(), err)
					}
				}
				for _, forbidden := range []string{authority.token, "Idempotency-Key", "proof", "secret", "ticket"} {
					if forbidden != "" && strings.Contains(response.Body.String(), forbidden) {
						t.Fatalf("RBAC envelope leaked authority %q: %s", forbidden, response.Body.String())
					}
				}
			})
		}
	}
}

func TestRecoveryRouteRateLimitReturnsClosed429WithoutAuthorityEvidence(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db, err := gorm.Open(sqlite.Open("file:"+strings.ReplaceAll(t.Name(), "/", "_")+"?mode=memory&cache=shared"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&model.User{}, &model.AuditLog{}, &model.TokenRevocation{}); err != nil {
		t.Fatal(err)
	}
	jwtManager := auth.NewJWTManager("FAKE_RECOVERY_RATE_LIMIT_SIGNING_KEY_FOR_TEST_ONLY", time.Hour)
	jwtManager.SetDB(db)
	user := model.User{
		Username: "recovery-rate-limit-admin", PasswordHash: "FAKE_HASH_FOR_TEST_ONLY",
		Role: "admin", TokenVersion: 1,
	}
	if err := db.Create(&user).Error; err != nil {
		t.Fatal(err)
	}
	token, err := jwtManager.GenerateToken(user)
	if err != nil {
		t.Fatal(err)
	}
	router := NewRouter(Dependencies{DB: db, JWTManager: jwtManager})
	const origin = "http://192.168.1.20:5173"
	const recoveryClient, globalClient = "192.0.2.1:1234", "192.0.2.2:1234"
	path := "/api/v1/recovery-plans/" + strings.Repeat("a", 32)
	var response *httptest.ResponseRecorder
	for range 31 {
		request := httptest.NewRequest(http.MethodGet, path, nil)
		request.RemoteAddr = recoveryClient
		request.Header.Set("Authorization", "Bearer "+token)
		response = httptest.NewRecorder()
		router.ServeHTTP(response, request)
	}
	if response == nil || response.Code != http.StatusTooManyRequests || response.Header().Get("Retry-After") == "" {
		t.Fatalf("rate limit status=%d retry-after=%q body=%s", response.Code, response.Header().Get("Retry-After"), response.Body.String())
	}
	var envelope map[string]any
	if err := json.Unmarshal(response.Body.Bytes(), &envelope); err != nil || len(envelope) != 3 ||
		envelope["code"] != float64(http.StatusTooManyRequests) {
		t.Fatalf("rate-limit envelope=%v body=%s err=%v", envelope, response.Body.String(), err)
	}
	for _, forbidden := range []string{token, "proof", "secret", "ticket", strings.Repeat("a", 32)} {
		if strings.Contains(response.Body.String(), forbidden) {
			t.Fatalf("rate-limit response leaked authority %q: %s", forbidden, response.Body.String())
		}
	}
	// The recovery limiter is shared across routes. A valid cancellation is
	// refused before reaching the unavailable lifecycle handler.
	cancel := func(client string) {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, path+"/cancel", strings.NewReader(`{"schema_version":1,"expected_revision":"2"}`))
		req.RemoteAddr = client
		req.Host = "192.168.1.20:8080"
		req.Header.Set("Origin", origin)
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		out := httptest.NewRecorder()
		router.ServeHTTP(out, req)
		var body struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
			Data    struct {
				Seconds int `json:"retry_after"`
			} `json:"data"`
		}
		decoder := json.NewDecoder(out.Body)
		decoder.DisallowUnknownFields()
		if out.Code != http.StatusTooManyRequests || !strings.HasPrefix(out.Header().Get("Content-Type"), "application/json") ||
			decoder.Decode(&body) != nil || body.Code != out.Code || body.Message == "" || body.Data.Seconds <= 0 ||
			out.Header().Get("Retry-After") != fmt.Sprint(body.Data.Seconds) {
			t.Fatalf("missing pre-handler rate limit evidence on cancellation: status=%d", out.Code)
		}
		if out.Header().Get("Access-Control-Allow-Origin") != origin ||
			out.Header().Get("Access-Control-Expose-Headers") != "Content-Disposition, ETag, Retry-After" {
			t.Fatalf("cross-origin cancellation cannot read Retry-After for %s", client)
		}
	}
	cancel(recoveryClient)
	// Exhaust only the global limit for a fresh client. Its first recovery
	// request cannot be rejected by the recovery-specific limiter.
	for range 200 {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/me", nil)
		req.RemoteAddr = globalClient
		req.Header.Set("Authorization", "Bearer "+token)
		out := httptest.NewRecorder()
		router.ServeHTTP(out, req)
		if out.Code != http.StatusOK {
			t.Fatalf("global limit setup: /me returned %d", out.Code)
		}
	}
	cancel(globalClient)
}

func TestBackupContentRoutesSplitAuthorizationFromCookieGateway(t *testing.T) {
	t.Setenv("APP_ENV", "development")
	gin.SetMode(gin.TestMode)
	router := NewRouter(Dependencies{})
	deliveryID := strings.Repeat("d", 32)
	routes := router.Routes()
	for _, route := range []struct {
		method string
		path   string
	}{
		{http.MethodPost, "/api/v1/recovery-points/:id/entries/:entryId/delivery-tickets"},
		{http.MethodGet, "/api/v1/asset-content/:deliveryId"},
		{http.MethodHead, "/api/v1/asset-content/:deliveryId"},
	} {
		if !hasRoute(routes, route.method, route.path) {
			t.Fatalf("missing backup content route %s %s", route.method, route.path)
		}
	}

	contentPath := "/api/v1/asset-content/" + deliveryID
	for _, requestCase := range []struct {
		method string
		path   string
	}{
		{http.MethodGet, contentPath},
		{http.MethodHead, contentPath},
		{http.MethodOptions, contentPath},
		{http.MethodPost, contentPath},
		{http.MethodGet, contentPath + "/"},
	} {
		request := httptest.NewRequest(requestCase.method, requestCase.path, nil)
		request.Header.Set("Authorization", "Bearer FAKE_CONTENT_AUTHORIZATION_FOR_TEST_ONLY")
		request.Header.Set("Origin", "https://evil.example")
		response := httptest.NewRecorder()
		router.ServeHTTP(response, request)
		if response.Code == http.StatusNoContent || response.Code == http.StatusMovedPermanently ||
			response.Code == http.StatusTemporaryRedirect || response.Code == http.StatusPermanentRedirect {
			t.Fatalf("content-shaped request bypassed safe chain: %s %s -> %d", requestCase.method, requestCase.path, response.Code)
		}
		if response.Header().Get("Cross-Origin-Resource-Policy") != "same-origin" ||
			response.Header().Get("Access-Control-Allow-Origin") != "" {
			t.Fatalf("unsafe content headers for %s %s: %v", requestCase.method, requestCase.path, response.Header())
		}
	}
}

func TestRouterInjectsTrustedProxySchemePolicyIntoBackupContent(t *testing.T) {
	t.Setenv("APP_ENV", "development")
	gin.SetMode(gin.TestMode)
	dsn := filepath.Join(t.TempDir(), "content-scheme.db") + "?_loc=UTC"
	db, err := gorm.Open(sqlite.Open(dsn), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&model.User{}, &model.AuditLog{}, &model.TokenRevocation{}); err != nil {
		t.Fatal(err)
	}
	admin := model.User{
		Username: "content-scheme-admin", PasswordHash: "FAKE_PASSWORD_HASH_FOR_TEST_ONLY", Role: "admin",
	}
	if err := db.Create(&admin).Error; err != nil {
		t.Fatal(err)
	}
	jwtManager := auth.NewJWTManager("FAKE_CONTENT_SCHEME_JWT_SECRET_FOR_TEST_ONLY", time.Hour)
	jwtManager.SetDB(db)
	token, err := jwtManager.GenerateToken(admin)
	if err != nil {
		t.Fatal(err)
	}
	service := &routerBackupContentSchemeService{}
	router := NewRouter(Dependencies{
		DB: db, JWTManager: jwtManager, BackupContent: service, TrustedProxies: []string{"127.0.0.1"},
		BackupContentConfig: func(context.Context) (handlers.BackupContentHandlerConfig, error) {
			return handlers.BackupContentHandlerConfig{TicketTimeout: 5 * time.Second}, nil
		},
	})
	pointID, entryID := strings.Repeat("1", 32), strings.Repeat("a", 64)
	target := "http://xirang.example/api/v1/recovery-points/" + pointID + "/entries/" + entryID + "/delivery-tickets"
	body := `{"schema_version":1,"action":"preview","preview_intent":"safe_preview_v1"}`

	request := httptest.NewRequest(http.MethodPost, target, strings.NewReader(body))
	request.RemoteAddr = "127.0.0.1:43210"
	request.Header.Set("Authorization", "Bearer "+token)
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-Forwarded-Proto", "https")
	request.Header.Set("X-Forwarded-For", "198.51.100.77")
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)
	if response.Code != http.StatusOK || len(service.issueRequests) != 1 || !service.issueRequests[0].SecureCookie ||
		service.issueRequests[0].PreviewIntent != content.PreviewIntentSafePreviewV1 ||
		service.issueRequests[0].Renderer != "" || service.issueRequests[0].Profile != "" ||
		!strings.Contains(response.Body.String(), `"renderer":"plain_text"`) ||
		!strings.Contains(response.Body.String(), `"truncated":false`) ||
		strings.Contains(response.Body.String(), "safe_preview_v1") {
		t.Fatalf("trusted status=%d calls=%d body=%s", response.Code, len(service.issueRequests), response.Body.String())
	}

	request = httptest.NewRequest(http.MethodPost, target, strings.NewReader(body))
	request.RemoteAddr = "192.0.2.10:43210"
	request.Header.Set("Authorization", "Bearer "+token)
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-Forwarded-Proto", "https")
	response = httptest.NewRecorder()
	router.ServeHTTP(response, request)
	if response.Code != http.StatusServiceUnavailable || len(service.issueRequests) != 1 {
		t.Fatalf("untrusted status=%d calls=%d body=%s", response.Code, len(service.issueRequests), response.Body.String())
	}
}

func TestSettingsSecurityRiskSummaryRouteRBAC(t *testing.T) {
	gin.SetMode(gin.TestMode)

	dsn := fmt.Sprintf("file:%s?mode=memory&cache=shared&_loc=UTC", strings.ReplaceAll(t.Name(), "/", "_"))
	db, err := gorm.Open(sqlite.Open(dsn), &gorm.Config{})
	if err != nil {
		t.Fatalf("打开测试数据库失败: %v", err)
	}
	if err := db.AutoMigrate(&model.User{}, &model.Node{}, &model.SSHKey{}, &model.SystemSetting{}, &model.CredentialAuditEvent{}, &model.AuditLog{}, &model.Policy{}, &model.PolicyNode{}, &model.Task{}, &model.TaskRun{}, &model.RestoreDrillEvidence{}, &model.Alert{}, &model.TokenRevocation{}); err != nil {
		t.Fatalf("初始化测试数据表失败: %v", err)
	}

	jwtManager := auth.NewJWTManager("settings-risk-route-signing-marker", time.Hour)
	jwtManager.SetDB(db)
	tokens := make(map[string]string, 2)
	for _, role := range []string{"admin", "viewer"} {
		user := model.User{
			Username:     "settings-risk-rbac-" + role,
			PasswordHash: "hash-redacted",
			Role:         role,
		}
		if err := db.Create(&user).Error; err != nil {
			t.Fatalf("创建 %s 用户失败: %v", role, err)
		}
		token, err := jwtManager.GenerateToken(user)
		if err != nil {
			t.Fatalf("生成 %s token 失败: %v", role, err)
		}
		tokens[role] = token
	}

	router := NewRouter(Dependencies{DB: db, JWTManager: jwtManager})
	viewerReq := httptest.NewRequest(http.MethodGet, "/api/v1/settings/security-risk-summary", nil)
	viewerReq.Header.Set("Authorization", "Bearer "+tokens["viewer"])
	viewerResp := httptest.NewRecorder()
	router.ServeHTTP(viewerResp, viewerReq)
	if viewerResp.Code != http.StatusForbidden {
		t.Fatalf("viewer 应被 settings risk summary RBAC 拒绝，实际状态码: %d，body=%s", viewerResp.Code, viewerResp.Body.String())
	}

	adminReq := httptest.NewRequest(http.MethodGet, "/api/v1/settings/security-risk-summary", nil)
	adminReq.Header.Set("Authorization", "Bearer "+tokens["admin"])
	adminResp := httptest.NewRecorder()
	router.ServeHTTP(adminResp, adminReq)
	if adminResp.Code != http.StatusOK {
		t.Fatalf("admin 应能访问安全风险摘要接口，实际状态码: %d，body=%s", adminResp.Code, adminResp.Body.String())
	}
}

func TestTaskBatchTriggerStaticRouteUsesBatchHandler(t *testing.T) {
	gin.SetMode(gin.TestMode)

	dsn := fmt.Sprintf("file:%s?mode=memory&cache=shared&_loc=UTC", strings.ReplaceAll(t.Name(), "/", "_"))
	db, err := gorm.Open(sqlite.Open(dsn), &gorm.Config{})
	if err != nil {
		t.Fatalf("打开测试数据库失败: %v", err)
	}
	if err := db.AutoMigrate(&model.User{}, &model.Node{}, &model.NodeOwner{}, &model.Task{}, &model.TaskRun{}, &model.TaskLog{}, &model.TaskTrafficSample{}, &model.CredentialAccessGrant{}, &model.CredentialAuditEvent{}, &model.AuditLog{}, &model.SystemSetting{}, &model.TokenRevocation{}); err != nil {
		t.Fatalf("初始化测试数据表失败: %v", err)
	}
	jwtManager := auth.NewJWTManager("task-batch-static-route-signing-marker", time.Hour)
	jwtManager.SetDB(db)
	admin := model.User{Username: "task-batch-static-admin", PasswordHash: "hash-redacted", Role: "admin", TOTPEnabled: true}
	if err := db.Create(&admin).Error; err != nil {
		t.Fatalf("创建 admin 失败: %v", err)
	}
	token, err := jwtManager.GenerateToken(admin)
	if err != nil {
		t.Fatalf("生成 token 失败: %v", err)
	}
	router := NewRouter(Dependencies{DB: db, JWTManager: jwtManager})

	req := httptest.NewRequest(http.MethodPost, "/api/v1/tasks/batch-trigger", strings.NewReader(`{"task_ids":[999999]}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	resp := httptest.NewRecorder()
	router.ServeHTTP(resp, req)
	if resp.Code != http.StatusOK {
		t.Fatalf("静态批量触发路由应命中 BatchTrigger 而非动态 task id 路由，实际状态码: %d，body=%s", resp.Code, resp.Body.String())
	}
	var payload struct {
		Data struct {
			Results []struct {
				TaskID uint   `json:"task_id"`
				Error  string `json:"error"`
			} `json:"results"`
			Total        int `json:"total"`
			SuccessCount int `json:"success_count"`
		} `json:"data"`
	}
	if err := json.Unmarshal(resp.Body.Bytes(), &payload); err != nil {
		t.Fatalf("解析批量触发响应失败: %v", err)
	}
	if payload.Data.Total != 1 || payload.Data.SuccessCount != 0 || len(payload.Data.Results) != 1 || payload.Data.Results[0].Error != "任务不存在" {
		t.Fatalf("批量触发静态路由响应不符合预期: %+v", payload.Data)
	}
}

func TestCredentialAccessGrantTerminalRouteRBACAndStepUp(t *testing.T) {
	gin.SetMode(gin.TestMode)

	dsn := fmt.Sprintf("file:%s?mode=memory&cache=shared&_loc=UTC", strings.ReplaceAll(t.Name(), "/", "_"))
	db, err := gorm.Open(sqlite.Open(dsn), &gorm.Config{})
	if err != nil {
		t.Fatalf("打开测试数据库失败: %v", err)
	}
	if err := db.AutoMigrate(&model.User{}, &model.Node{}, &model.CredentialAccessGrant{}, &model.CredentialAuditEvent{}, &model.AuditLog{}, &model.TokenRevocation{}); err != nil {
		t.Fatalf("初始化测试数据表失败: %v", err)
	}

	jwtManager := auth.NewJWTManager("grant-route-signing-marker", time.Hour)
	jwtManager.SetDB(db)
	tokens := make(map[string]string, 2)
	proofs := make(map[string]string, 2)
	for _, role := range []string{"admin", "viewer"} {
		user := model.User{
			Username:     "grant-route-rbac-" + role,
			PasswordHash: "hash-redacted",
			Role:         role,
			TOTPEnabled:  true,
		}
		if err := db.Create(&user).Error; err != nil {
			t.Fatalf("创建 %s 用户失败: %v", role, err)
		}
		token, err := jwtManager.GenerateToken(user)
		if err != nil {
			t.Fatalf("生成 %s token 失败: %v", role, err)
		}
		proof, _, err := jwtManager.GenerateStepUpToken(user, auth.StepUpActionTerminalOpen)
		if err != nil {
			t.Fatalf("生成 %s step-up proof 失败: %v", role, err)
		}
		tokens[role] = token
		proofs[role] = proof
	}
	node := model.Node{Name: "grant-route-node", Host: "10.0.0.51", Port: 22, Username: "root", AuthType: "password", BackupDir: "grant-route-node"}
	if err := db.Create(&node).Error; err != nil {
		t.Fatalf("创建节点失败: %v", err)
	}

	router := NewRouter(Dependencies{DB: db, JWTManager: jwtManager})
	body := fmt.Sprintf(`{"node_id":%d,"reason":"维护","requested_ttl_seconds":600}`, node.ID)

	viewerReq := httptest.NewRequest(http.MethodPost, "/api/v1/credential-access-grants/terminal", strings.NewReader(body))
	viewerReq.Header.Set("Content-Type", "application/json")
	viewerReq.Header.Set("Authorization", "Bearer "+tokens["viewer"])
	viewerReq.Header.Set("X-Xirang-Step-Up", proofs["viewer"])
	viewerResp := httptest.NewRecorder()
	router.ServeHTTP(viewerResp, viewerReq)
	if viewerResp.Code != http.StatusForbidden {
		t.Fatalf("viewer 应被终端授权接口 RBAC 拒绝，实际状态码: %d，body=%s", viewerResp.Code, viewerResp.Body.String())
	}

	adminNoProofReq := httptest.NewRequest(http.MethodPost, "/api/v1/credential-access-grants/terminal", strings.NewReader(body))
	adminNoProofReq.Header.Set("Content-Type", "application/json")
	adminNoProofReq.Header.Set("Authorization", "Bearer "+tokens["admin"])
	adminNoProofResp := httptest.NewRecorder()
	router.ServeHTTP(adminNoProofResp, adminNoProofReq)
	if adminNoProofResp.Code != http.StatusForbidden || !strings.Contains(adminNoProofResp.Body.String(), "STEP_UP_REQUIRED") {
		t.Fatalf("admin 缺少 step-up proof 应被拒绝并返回机器可读字段，实际: %d，body=%s", adminNoProofResp.Code, adminNoProofResp.Body.String())
	}

	adminReq := httptest.NewRequest(http.MethodPost, "/api/v1/credential-access-grants/terminal", strings.NewReader(body))
	adminReq.Header.Set("Content-Type", "application/json")
	adminReq.Header.Set("Authorization", "Bearer "+tokens["admin"])
	adminReq.Header.Set("X-Xirang-Step-Up", proofs["admin"])
	adminResp := httptest.NewRecorder()
	router.ServeHTTP(adminResp, adminReq)
	if adminResp.Code != http.StatusCreated {
		t.Fatalf("admin 带 step-up proof 应能申请终端授权，实际状态码: %d，body=%s", adminResp.Code, adminResp.Body.String())
	}
}
func TestBatchCommandRetryGrantRouteRBACAndDedicatedProof(t *testing.T) {
	gin.SetMode(gin.TestMode)
	dsn := fmt.Sprintf("file:%s?mode=memory&cache=shared&_loc=UTC", strings.ReplaceAll(t.Name(), "/", "_"))
	db, err := gorm.Open(sqlite.Open(dsn), &gorm.Config{})
	if err != nil {
		t.Fatalf("打开测试数据库失败: %v", err)
	}
	if err := db.AutoMigrate(&model.User{}, &model.Node{}, &model.NodeOwner{}, &model.CredentialAccessGrant{}, &model.CredentialAuditEvent{}, &model.AuditLog{}, &model.TokenRevocation{}); err != nil {
		t.Fatalf("初始化批量命令重试授权测试表失败: %v", err)
	}
	jwtManager := auth.NewJWTManager("retry-grant-route-signing-marker", time.Hour)
	jwtManager.SetDB(db)
	users := make(map[string]model.User, 3)
	tokens := make(map[string]string, 3)
	retryProofs := make(map[string]string, 3)
	createProofs := make(map[string]string, 3)
	for _, role := range []string{"admin", "operator", "viewer"} {
		user := model.User{
			Username:     "retry-grant-route-" + role,
			PasswordHash: "hash-redacted",
			Role:         role,
			TOTPEnabled:  true,
		}
		if err := db.Create(&user).Error; err != nil {
			t.Fatalf("创建 %s 用户失败: %v", role, err)
		}
		token, err := jwtManager.GenerateToken(user)
		if err != nil {
			t.Fatalf("生成 %s token 失败: %v", role, err)
		}
		retryProof, _, err := jwtManager.GenerateStepUpToken(user, auth.StepUpActionBatchCommandRetry)
		if err != nil {
			t.Fatalf("生成 %s retry proof 失败: %v", role, err)
		}
		createProof, _, err := jwtManager.GenerateStepUpToken(user, auth.StepUpActionBatchCommandCreate)
		if err != nil {
			t.Fatalf("生成 %s create proof 失败: %v", role, err)
		}
		users[role], tokens[role], retryProofs[role], createProofs[role] = user, token, retryProof, createProof
	}
	node := model.Node{Name: "retry-grant-route-node", Host: "10.0.0.52", Port: 22, Username: "root", AuthType: "password", BackupDir: "retry-grant-route-node"}
	if err := db.Create(&node).Error; err != nil {
		t.Fatalf("创建重试授权节点失败: %v", err)
	}
	if err := db.Create(&model.NodeOwner{NodeID: node.ID, UserID: users["operator"].ID}).Error; err != nil {
		t.Fatalf("创建重试授权 ownership 失败: %v", err)
	}
	router := NewRouter(Dependencies{DB: db, JWTManager: jwtManager})
	body := fmt.Sprintf(`{"node_ids":[%d],"reason":"失败后复核","requested_ttl_seconds":600}`, node.ID)

	viewerReq := httptest.NewRequest(http.MethodPost, "/api/v1/credential-access-grants/batch-command-retry", strings.NewReader(body))
	viewerReq.Header.Set("Content-Type", "application/json")
	viewerReq.Header.Set("Authorization", "Bearer "+tokens["viewer"])
	viewerReq.Header.Set("X-Xirang-Step-Up", retryProofs["viewer"])
	viewerResp := httptest.NewRecorder()
	router.ServeHTTP(viewerResp, viewerReq)
	if viewerResp.Code != http.StatusForbidden {
		t.Fatalf("viewer 应被批量命令重试授权路由 RBAC 拒绝，实际: %d，body=%s", viewerResp.Code, viewerResp.Body.String())
	}

	wrongProofReq := httptest.NewRequest(http.MethodPost, "/api/v1/credential-access-grants/batch-command-retry", strings.NewReader(body))
	wrongProofReq.Header.Set("Content-Type", "application/json")
	wrongProofReq.Header.Set("Authorization", "Bearer "+tokens["operator"])
	wrongProofReq.Header.Set("X-Xirang-Step-Up", createProofs["operator"])
	wrongProofResp := httptest.NewRecorder()
	router.ServeHTTP(wrongProofResp, wrongProofReq)
	if wrongProofResp.Code != http.StatusForbidden || !strings.Contains(wrongProofResp.Body.String(), "STEP_UP_REQUIRED") {
		t.Fatalf("batch command create proof 不得通过 retry 授权路由，实际: %d，body=%s", wrongProofResp.Code, wrongProofResp.Body.String())
	}

	retryReq := httptest.NewRequest(http.MethodPost, "/api/v1/credential-access-grants/batch-command-retry", strings.NewReader(body))
	retryReq.Header.Set("Content-Type", "application/json")
	retryReq.Header.Set("Authorization", "Bearer "+tokens["operator"])
	retryReq.Header.Set("X-Xirang-Step-Up", retryProofs["operator"])
	retryResp := httptest.NewRecorder()
	router.ServeHTTP(retryResp, retryReq)
	if retryResp.Code != http.StatusCreated || !strings.Contains(retryResp.Body.String(), `"action":"batch_command.retry"`) ||
		!strings.Contains(retryResp.Body.String(), `"purpose":"batch_command"`) {
		t.Fatalf("operator 带专用 retry proof 应创建授权，实际: %d，body=%s", retryResp.Code, retryResp.Body.String())
	}
}

func TestCredentialAccessGrantListRouteRBAC(t *testing.T) {
	gin.SetMode(gin.TestMode)

	dsn := fmt.Sprintf("file:%s?mode=memory&cache=shared&_loc=UTC", strings.ReplaceAll(t.Name(), "/", "_"))
	db, err := gorm.Open(sqlite.Open(dsn), &gorm.Config{})
	if err != nil {
		t.Fatalf("打开测试数据库失败: %v", err)
	}
	if err := db.AutoMigrate(&model.User{}, &model.CredentialAccessGrant{}, &model.CredentialAuditEvent{}, &model.AuditLog{}, &model.TokenRevocation{}); err != nil {
		t.Fatalf("初始化测试数据表失败: %v", err)
	}

	jwtManager := auth.NewJWTManager("grant-list-route-signing-marker", time.Hour)
	jwtManager.SetDB(db)
	tokens := make(map[string]string, 3)
	for _, role := range []string{"admin", "operator", "viewer"} {
		user := model.User{
			Username:     "grant-list-rbac-" + role,
			PasswordHash: "hash-redacted",
			Role:         role,
		}
		if err := db.Create(&user).Error; err != nil {
			t.Fatalf("创建 %s 用户失败: %v", role, err)
		}
		token, err := jwtManager.GenerateToken(user)
		if err != nil {
			t.Fatalf("生成 %s token 失败: %v", role, err)
		}
		tokens[role] = token
	}

	if err := db.Create(&model.CredentialAccessGrant{
		RequesterUserID:     1,
		RequesterUsername:   "admin",
		RequesterRole:       "admin",
		Action:              "config.import",
		Purpose:             "config_import",
		Reason:              "例行导入",
		Status:              "active",
		RequestedTTLSeconds: 600,
		RequestedAt:         time.Now().UTC(),
		ExpiresAt:           time.Now().UTC().Add(10 * time.Minute),
	}).Error; err != nil {
		t.Fatalf("创建凭据临时授权失败: %v", err)
	}

	router := NewRouter(Dependencies{DB: db, JWTManager: jwtManager})
	for _, role := range []string{"operator", "viewer"} {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/credential-access-grants", nil)
		req.Header.Set("Authorization", "Bearer "+tokens[role])
		resp := httptest.NewRecorder()
		router.ServeHTTP(resp, req)
		if resp.Code != http.StatusForbidden {
			t.Fatalf("%s 应被凭据临时授权列表 RBAC 拒绝，实际状态码: %d，body=%s", role, resp.Code, resp.Body.String())
		}
	}

	adminReq := httptest.NewRequest(http.MethodGet, "/api/v1/credential-access-grants", nil)
	adminReq.Header.Set("Authorization", "Bearer "+tokens["admin"])
	adminResp := httptest.NewRecorder()
	router.ServeHTTP(adminResp, adminReq)
	if adminResp.Code != http.StatusOK {
		t.Fatalf("admin 应能访问凭据临时授权列表，实际状态码: %d，body=%s", adminResp.Code, adminResp.Body.String())
	}
}

func TestCredentialAuditEventsRouteRBAC(t *testing.T) {
	gin.SetMode(gin.TestMode)

	dsn := fmt.Sprintf("file:%s?mode=memory&cache=shared&_loc=UTC", strings.ReplaceAll(t.Name(), "/", "_"))
	db, err := gorm.Open(sqlite.Open(dsn), &gorm.Config{})
	if err != nil {
		t.Fatalf("打开测试数据库失败: %v", err)
	}
	if err := db.AutoMigrate(&model.User{}, &model.CredentialAuditEvent{}, &model.AuditLog{}, &model.TokenRevocation{}); err != nil {
		t.Fatalf("初始化测试数据表失败: %v", err)
	}

	jwtManager := auth.NewJWTManager("credential-audit-route-signing-marker", time.Hour)
	jwtManager.SetDB(db)
	tokens := make(map[string]string, 3)
	for _, role := range []string{"admin", "operator", "viewer"} {
		user := model.User{
			Username:     "credential-audit-rbac-" + role,
			PasswordHash: "hash-redacted",
			Role:         role,
		}
		if err := db.Create(&user).Error; err != nil {
			t.Fatalf("创建 %s 用户失败: %v", role, err)
		}
		token, err := jwtManager.GenerateToken(user)
		if err != nil {
			t.Fatalf("生成 %s token 失败: %v", role, err)
		}
		tokens[role] = token
	}

	if err := db.Create(&model.CredentialAuditEvent{
		UserID:           1,
		Username:         "admin",
		Role:             "admin",
		Action:           "ssh_key.export",
		Purpose:          "ssh_key_export",
		CredentialKind:   "ssh_key",
		CredentialSource: "ssh_key_id=1",
		Outcome:          "success",
		Metadata:         `{"format":"json"}`,
		CreatedAt:        time.Now().UTC(),
	}).Error; err != nil {
		t.Fatalf("创建凭据审计事件失败: %v", err)
	}

	router := NewRouter(Dependencies{DB: db, JWTManager: jwtManager})
	for _, path := range []string{"/api/v1/credential-audit-events", "/api/v1/credential-audit-events/export"} {
		for _, role := range []string{"operator", "viewer"} {
			req := httptest.NewRequest(http.MethodGet, path, nil)
			req.Header.Set("Authorization", "Bearer "+tokens[role])
			resp := httptest.NewRecorder()
			router.ServeHTTP(resp, req)
			if resp.Code != http.StatusForbidden {
				t.Fatalf("%s 应被凭据审计 RBAC 拒绝访问 %s，实际状态码: %d，body=%s", role, path, resp.Code, resp.Body.String())
			}
		}

		adminReq := httptest.NewRequest(http.MethodGet, path, nil)
		adminReq.Header.Set("Authorization", "Bearer "+tokens["admin"])
		adminResp := httptest.NewRecorder()
		router.ServeHTTP(adminResp, adminReq)
		if adminResp.Code != http.StatusOK {
			t.Fatalf("admin 应能访问 %s，实际状态码: %d，body=%s", path, adminResp.Code, adminResp.Body.String())
		}
	}
}

func TestBackupConfidenceRouteRBAC(t *testing.T) {
	gin.SetMode(gin.TestMode)

	dsn := fmt.Sprintf("file:%s?mode=memory&cache=shared&_loc=UTC", strings.ReplaceAll(t.Name(), "/", "_"))
	db, err := gorm.Open(sqlite.Open(dsn), &gorm.Config{})
	if err != nil {
		t.Fatalf("打开测试数据库失败: %v", err)
	}
	if err := db.AutoMigrate(&model.User{}, &model.Node{}, &model.Policy{}, &model.PolicyNode{}, &model.Task{}, &model.TaskRun{}, &model.RestoreDrillEvidence{}, &model.Alert{}, &model.AuditLog{}, &model.TokenRevocation{}); err != nil {
		t.Fatalf("初始化测试数据表失败: %v", err)
	}

	jwtManager := auth.NewJWTManager("backup-confidence-route-signing-marker", time.Hour)
	jwtManager.SetDB(db)
	tokens := make(map[string]string, 2)
	for _, role := range []string{"admin", "viewer"} {
		user := model.User{
			Username:     "backup-confidence-rbac-" + role,
			PasswordHash: "hash-redacted",
			Role:         role,
		}
		if err := db.Create(&user).Error; err != nil {
			t.Fatalf("创建 %s 用户失败: %v", role, err)
		}
		token, err := jwtManager.GenerateToken(user)
		if err != nil {
			t.Fatalf("生成 %s token 失败: %v", role, err)
		}
		tokens[role] = token
	}

	router := NewRouter(Dependencies{DB: db, JWTManager: jwtManager})
	viewerReq := httptest.NewRequest(http.MethodGet, "/api/v1/overview/backup-confidence", nil)
	viewerReq.Header.Set("Authorization", "Bearer "+tokens["viewer"])
	viewerResp := httptest.NewRecorder()
	router.ServeHTTP(viewerResp, viewerReq)
	if viewerResp.Code != http.StatusOK {
		t.Fatalf("viewer 应能读取备份可信度接口，实际状态码: %d，body=%s", viewerResp.Code, viewerResp.Body.String())
	}

	noTokenReq := httptest.NewRequest(http.MethodGet, "/api/v1/overview/backup-confidence", nil)
	noTokenResp := httptest.NewRecorder()
	router.ServeHTTP(noTokenResp, noTokenReq)
	if noTokenResp.Code != http.StatusUnauthorized {
		t.Fatalf("缺少 token 应返回 401，实际状态码: %d，body=%s", noTokenResp.Code, noTokenResp.Body.String())
	}
}

func TestNodeDoctorRouteRBAC(t *testing.T) {
	gin.SetMode(gin.TestMode)

	dsn := fmt.Sprintf("file:%s?mode=memory&cache=shared&_loc=UTC", strings.ReplaceAll(t.Name(), "/", "_"))
	db, err := gorm.Open(sqlite.Open(dsn), &gorm.Config{})
	if err != nil {
		t.Fatalf("打开测试数据库失败: %v", err)
	}
	if err := db.AutoMigrate(&model.User{}, &model.Node{}, &model.NodeOwner{}, &model.AuditLog{}, &model.TokenRevocation{}); err != nil {
		t.Fatalf("初始化测试数据表失败: %v", err)
	}

	jwtManager := auth.NewJWTManager("node-doctor-route-signing-marker", time.Hour)
	jwtManager.SetDB(db)
	tokens := make(map[string]string, 3)
	userIDs := make(map[string]uint, 3)
	for _, role := range []string{"admin", "operator", "viewer"} {
		user := model.User{
			Username:     "node-doctor-rbac-" + role,
			PasswordHash: "hash-redacted",
			Role:         role,
		}
		if err := db.Create(&user).Error; err != nil {
			t.Fatalf("创建 %s 用户失败: %v", role, err)
		}
		token, err := jwtManager.GenerateToken(user)
		if err != nil {
			t.Fatalf("生成 %s token 失败: %v", role, err)
		}
		tokens[role] = token
		userIDs[role] = user.ID
	}

	node := model.Node{
		Name:      "node-doctor-rbac",
		Host:      "10.0.0.41",
		Port:      22,
		Username:  "root",
		AuthType:  "password",
		Password:  "",
		BackupDir: "node-doctor-rbac",
	}
	if err := db.Create(&node).Error; err != nil {
		t.Fatalf("创建节点失败: %v", err)
	}

	router := NewRouter(Dependencies{DB: db, JWTManager: jwtManager})
	path := fmt.Sprintf("/api/v1/nodes/%d/doctor", node.ID)

	viewerReq := httptest.NewRequest(http.MethodPost, path, nil)
	viewerReq.Header.Set("Authorization", "Bearer "+tokens["viewer"])
	viewerResp := httptest.NewRecorder()
	router.ServeHTTP(viewerResp, viewerReq)
	if viewerResp.Code != http.StatusForbidden {
		t.Fatalf("viewer 应被 nodes:test 拒绝，实际状态码: %d，body=%s", viewerResp.Code, viewerResp.Body.String())
	}

	operatorReq := httptest.NewRequest(http.MethodPost, path, nil)
	operatorReq.Header.Set("Authorization", "Bearer "+tokens["operator"])
	operatorResp := httptest.NewRecorder()
	router.ServeHTTP(operatorResp, operatorReq)
	if operatorResp.Code != http.StatusForbidden {
		t.Fatalf("operator 未拥有节点时应被 ownership 拒绝，实际状态码: %d，body=%s", operatorResp.Code, operatorResp.Body.String())
	}

	if err := db.Create(&model.NodeOwner{NodeID: node.ID, UserID: userIDs["operator"]}).Error; err != nil {
		t.Fatalf("创建节点 owner 失败: %v", err)
	}
	ownedOperatorReq := httptest.NewRequest(http.MethodPost, path, nil)
	ownedOperatorReq.Header.Set("Authorization", "Bearer "+tokens["operator"])
	ownedOperatorResp := httptest.NewRecorder()
	router.ServeHTTP(ownedOperatorResp, ownedOperatorReq)
	if ownedOperatorResp.Code != http.StatusOK {
		t.Fatalf("operator 拥有节点时应能访问 Doctor 接口，实际状态码: %d，body=%s", ownedOperatorResp.Code, ownedOperatorResp.Body.String())
	}

	adminReq := httptest.NewRequest(http.MethodPost, path, nil)
	adminReq.Header.Set("Authorization", "Bearer "+tokens["admin"])
	adminResp := httptest.NewRecorder()
	router.ServeHTTP(adminResp, adminReq)
	if adminResp.Code != http.StatusOK {
		t.Fatalf("admin 应能访问 Doctor 接口，实际状态码: %d，body=%s", adminResp.Code, adminResp.Body.String())
	}
}

func TestNodeInitialFilesRouteAuthenticationAndOwnership(t *testing.T) {
	gin.SetMode(gin.TestMode)
	t.Setenv("APP_ENV", "development")
	t.Setenv("SSH_STRICT_HOST_KEY_CHECKING", "false")
	t.Setenv("SSH_AUTO_ACCEPT_NEW_HOSTS", "false")

	listener, err := net.ListenTCP("tcp", &net.TCPAddr{IP: net.ParseIP("127.0.0.1")})
	if err != nil {
		t.Fatalf("listen on loopback: %v", err)
	}
	t.Cleanup(func() { _ = listener.Close() })

	dsn := "file:" + strings.ReplaceAll(t.Name(), "/", "_") + "?mode=memory&cache=shared"
	db, err := gorm.Open(sqlite.Open(dsn), &gorm.Config{})
	if err != nil {
		t.Fatalf("open database: %v", err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatalf("get database connection: %v", err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })
	if err := db.AutoMigrate(&model.User{}, &model.Node{}, &model.NodeOwner{}, &model.Task{}, &model.AuditLog{}, &model.TokenRevocation{}, &model.CredentialAuditEvent{}); err != nil {
		t.Fatalf("migrate database: %v", err)
	}

	jwtManager := auth.NewJWTManager("FAKE_INITIAL_FILES_JWT_SIGNING_KEY_FOR_TEST_ONLY", time.Hour)
	jwtManager.SetDB(db)
	tokens := make(map[string]string)
	users := make(map[string]model.User)
	for _, actor := range []struct{ name, role string }{
		{name: "viewer", role: "viewer"},
		{name: "non_owner", role: "operator"},
		{name: "owner", role: "operator"},
	} {
		user := model.User{Username: "initial-files-" + actor.name, PasswordHash: "FAKE_HASH_FOR_TEST_ONLY", Role: actor.role, TokenVersion: 1}
		if err := db.Create(&user).Error; err != nil {
			t.Fatalf("create %s: %v", actor.name, err)
		}
		token, err := jwtManager.GenerateToken(user)
		if err != nil {
			t.Fatalf("generate token for %s: %v", actor.name, err)
		}
		tokens[actor.name] = token
		users[actor.name] = user
	}
	address := listener.Addr().(*net.TCPAddr)
	node := model.Node{
		Name: "initial-files-route", Host: address.IP.String(), Port: address.Port,
		Username: "test", AuthType: "password", Password: "FAKE_SSH_PASSWORD_FOR_TEST_ONLY",
		BasePath: "/srv/backups", BackupDir: "initial-files-route",
	}
	if err := db.Session(&gorm.Session{SkipHooks: true}).Create(&node).Error; err != nil {
		t.Fatalf("create node: %v", err)
	}
	if err := db.Create(&model.NodeOwner{NodeID: node.ID, UserID: users["owner"].ID}).Error; err != nil {
		t.Fatalf("create ownership: %v", err)
	}

	router := NewRouter(Dependencies{DB: db, JWTManager: jwtManager})
	path := fmt.Sprintf("/api/v1/nodes/%d/files?initial=1", node.ID)
	request := func(token string) *httptest.ResponseRecorder {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		req := httptest.NewRequest(http.MethodGet, path, nil).WithContext(ctx)
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		response := httptest.NewRecorder()
		router.ServeHTTP(response, req)
		return response
	}
	for _, tc := range []struct {
		name       string
		token      string
		wantStatus int
	}{
		{name: "unauthenticated", wantStatus: http.StatusUnauthorized},
		{name: "viewer", token: tokens["viewer"], wantStatus: http.StatusForbidden},
		{name: "non_owning_operator", token: tokens["non_owner"], wantStatus: http.StatusForbidden},
	} {
		t.Run(tc.name, func(t *testing.T) {
			response := request(tc.token)
			if response.Code != tc.wantStatus {
				t.Fatalf("status=%d want=%d body=%s", response.Code, tc.wantStatus, response.Body.String())
			}
			var envelope struct {
				Code    int             `json:"code"`
				Message string          `json:"message"`
				Data    json.RawMessage `json:"data"`
			}
			if err := json.Unmarshal(response.Body.Bytes(), &envelope); err != nil || envelope.Code != tc.wantStatus || envelope.Message == "" || string(envelope.Data) != "null" {
				t.Fatalf("invalid denial envelope: body=%s err=%v", response.Body.String(), err)
			}
			if err := listener.SetDeadline(time.Now().Add(100 * time.Millisecond)); err != nil {
				t.Fatalf("set listener deadline: %v", err)
			}
			conn, err := listener.Accept()
			if err == nil {
				_ = conn.Close()
				t.Fatal("denied request connected to SSH transport")
			}
			if netErr, ok := err.(net.Error); !ok || !netErr.Timeout() {
				t.Fatalf("check for denied SSH connection: %v", err)
			}
		})
	}

	if err := listener.SetDeadline(time.Now().Add(2 * time.Second)); err != nil {
		t.Fatalf("set listener deadline: %v", err)
	}
	accepted := make(chan error, 1)
	go func() {
		conn, err := listener.Accept()
		if err == nil {
			_ = conn.Close()
		}
		accepted <- err
	}()
	response := request(tokens["owner"])
	if err := <-accepted; err != nil {
		t.Fatalf("owning operator did not reach SSH transport: %v", err)
	}
	if response.Code != http.StatusBadGateway {
		t.Fatalf("owning operator status=%d want=%d body=%s", response.Code, http.StatusBadGateway, response.Body.String())
	}
}

func TestNodeTrustHostKeyRouteRequiresAdmin(t *testing.T) {
	gin.SetMode(gin.TestMode)
	t.Setenv("SSH_STRICT_HOST_KEY_CHECKING", "true")
	t.Setenv("SSH_KNOWN_HOSTS_PATH", filepath.Join(t.TempDir(), "known_hosts"))

	db, err := database.Open(config.Config{DBType: "sqlite", SQLitePath: filepath.Join(t.TempDir(), "node-trust.sqlite")})
	if err != nil {
		t.Fatalf("打开测试数据库失败: %v", err)
	}
	pool, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pool.Close() })
	if err := database.RunMigrations(db, "sqlite"); err != nil {
		t.Fatalf("初始化测试数据表失败: %v", err)
	}

	jwtManager := auth.NewJWTManager("node-trust-host-key-route-signing-marker", time.Hour)
	jwtManager.SetDB(db)
	tokens := make(map[string]string, 3)
	userIDs := make(map[string]uint, 3)
	for _, role := range []string{"admin", "operator", "viewer"} {
		user := model.User{Username: "node-trust-host-key-" + role, PasswordHash: "hash-redacted", Role: role}
		if err := db.Create(&user).Error; err != nil {
			t.Fatalf("创建 %s 用户失败: %v", role, err)
		}
		token, err := jwtManager.GenerateToken(user)
		if err != nil {
			t.Fatalf("生成 %s token 失败: %v", role, err)
		}
		tokens[role] = token
		userIDs[role] = user.ID
	}

	// A closed local port keeps the admin request on the handler's unreachable path.
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	closedPort := listener.Addr().(*net.TCPAddr).Port
	_ = listener.Close()
	node := model.Node{Name: "node-trust-host-key", Host: "127.0.0.1", Port: closedPort, Username: "root", AuthType: "password", BackupDir: "node-trust-host-key"}
	if err := db.Create(&node).Error; err != nil {
		t.Fatalf("创建节点失败: %v", err)
	}
	if err := db.Create(&model.NodeOwner{NodeID: node.ID, UserID: userIDs["operator"]}).Error; err != nil {
		t.Fatalf("创建节点 owner 失败: %v", err)
	}

	router := NewRouter(Dependencies{DB: db, JWTManager: jwtManager})
	do := func(role, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+tokens[role])
		req.Header.Set("Content-Type", "application/json")
		resp := httptest.NewRecorder()
		router.ServeHTTP(resp, req)
		return resp
	}
	trustPath := fmt.Sprintf("/api/v1/nodes/%d/trust-host-key", node.ID)
	trustBody := `{"fingerprint_sha256":"SHA256:AAAA"}`
	for _, role := range []string{"viewer", "operator"} {
		if resp := do(role, trustPath, trustBody); resp.Code != http.StatusForbidden {
			t.Fatalf("%s 不应能信任主机指纹，实际状态码: %d，body=%s", role, resp.Code, resp.Body.String())
		}
	}
	if resp := do("admin", trustPath, trustBody); resp.Code != http.StatusBadGateway {
		t.Fatalf("admin 应通过权限校验并得到不可达结果，实际状态码: %d，body=%s", resp.Code, resp.Body.String())
	}

	testPath := fmt.Sprintf("/api/v1/nodes/%d/test-connection", node.ID)
	if resp := do("operator", testPath, ""); resp.Code != http.StatusOK {
		t.Fatalf("拥有节点的 operator 应仍能测试连接，实际状态码: %d，body=%s", resp.Code, resp.Body.String())
	}
	if resp := do("viewer", testPath, ""); resp.Code != http.StatusForbidden {
		t.Fatalf("viewer 测试连接权限不应变化，实际状态码: %d，body=%s", resp.Code, resp.Body.String())
	}
}

func TestSSHKeyPreviewRouteRequiresAuthenticatedAdmin(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "preview.db")), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&model.User{}, &model.SSHKey{}, &model.AuditLog{}, &model.CredentialAuditEvent{}, &model.TokenRevocation{}, &model.SystemSetting{}); err != nil {
		t.Fatal(err)
	}
	manager := auth.NewJWTManager("FAKE_PREVIEW_ROUTE_SIGNING_KEY_FOR_TEST_ONLY", time.Hour)
	manager.SetDB(db)
	public, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	block, err := ssh.MarshalPrivateKey(private, "FAKE_PREVIEW_TEST_ONLY")
	if err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(map[string]string{"private_key": string(pem.EncodeToMemory(block)), "key_type": "ed25519"})
	if err != nil {
		t.Fatal(err)
	}
	publicKey, err := ssh.NewPublicKey(public)
	if err != nil {
		t.Fatal(err)
	}
	router := NewRouter(Dependencies{DB: db, JWTManager: manager})
	for _, role := range []string{"", "viewer", "operator", "admin"} {
		t.Run(role, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/api/v1/ssh-keys/preview", strings.NewReader(string(body)))
			req.Header.Set("Content-Type", "application/json")
			wantStatus := http.StatusUnauthorized
			if role != "" {
				user := model.User{Username: "preview-" + role, PasswordHash: "FAKE_HASH_FOR_TEST_ONLY", Role: role}
				if err := db.Create(&user).Error; err != nil {
					t.Fatal(err)
				}
				token, err := manager.GenerateToken(user)
				if err != nil {
					t.Fatal(err)
				}
				req.Header.Set("Authorization", "Bearer "+token)
				wantStatus = http.StatusForbidden
				if role == "admin" {
					wantStatus = http.StatusOK
				}
			}
			response := httptest.NewRecorder()
			router.ServeHTTP(response, req)
			if response.Code != wantStatus {
				t.Fatalf("status=%d, want %d", response.Code, wantStatus)
			}
			if role == "admin" {
				var envelope struct {
					Data struct {
						KeyType     string `json:"key_type"`
						PublicKey   string `json:"public_key"`
						Fingerprint string `json:"public_key_fingerprint"`
					} `json:"data"`
				}
				if err := json.Unmarshal(response.Body.Bytes(), &envelope); err != nil {
					t.Fatal(err)
				}
				if envelope.Data.KeyType != "ed25519" || envelope.Data.PublicKey != strings.TrimSpace(string(ssh.MarshalAuthorizedKey(publicKey))) || envelope.Data.Fingerprint != ssh.FingerprintSHA256(publicKey) {
					t.Fatal("preview does not describe the supplied public key")
				}
				if !strings.Contains(response.Header().Get("Cache-Control"), "no-store") || strings.Contains(response.Body.String(), "PRIVATE KEY") {
					t.Fatal("preview cache or private-key disclosure boundary failed")
				}
			}
		})
	}
	var count int64
	if err := db.Model(&model.SSHKey{}).Count(&count).Error; err != nil || count != 0 {
		t.Fatalf("preview persisted an SSH key: count=%d err=%v", count, err)
	}
}

func TestCronBackupStatusRouteRequiresAdminAndUsesRuntimeDialect(t *testing.T) {
	gin.SetMode(gin.TestMode)
	t.Setenv("DB_TYPE", "postgres")
	t.Setenv("CRON_DB_BACKUP_DIR", "")
	t.Setenv("CRON_DB_BACKUP_STATE_DIR", "")
	t.Setenv("CRON_DB_BACKUP_MAX_AGE_HOURS", "26")
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "observer.db")), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&model.User{}, &model.AuditLog{}, &model.TokenRevocation{}, &model.SystemSetting{}); err != nil {
		t.Fatal(err)
	}
	manager := auth.NewJWTManager("FAKE_CRON_OBSERVER_SIGNING_KEY_FOR_TEST_ONLY", time.Hour)
	manager.SetDB(db)
	router := NewRouter(Dependencies{DB: db, JWTManager: manager})
	for _, role := range []string{"", "viewer", "operator", "admin"} {
		t.Run(role, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/api/v1/system/cron-backup-status", nil)
			want := http.StatusUnauthorized
			if role != "" {
				user := model.User{Username: "observer-" + role, PasswordHash: "FAKE_HASH_FOR_TEST_ONLY", Role: role}
				if err := db.Create(&user).Error; err != nil {
					t.Fatal(err)
				}
				token, err := manager.GenerateToken(user)
				if err != nil {
					t.Fatal(err)
				}
				req.Header.Set("Authorization", "Bearer "+token)
				want = http.StatusForbidden
				if role == "admin" {
					want = http.StatusOK
				}
			}
			response := httptest.NewRecorder()
			router.ServeHTTP(response, req)
			if response.Code != want {
				t.Fatalf("status=%d want=%d", response.Code, want)
			}
			if role == "admin" {
				var envelope struct {
					Data struct {
						Status          string `json:"status"`
						Engine          string `json:"engine"`
						ContentVerified bool   `json:"content_verified"`
						Evidence        string `json:"evidence"`
						Job             struct {
							Status   string `json:"status"`
							Evidence string `json:"evidence"`
						} `json:"job"`
					} `json:"data"`
				}
				if err := json.Unmarshal(response.Body.Bytes(), &envelope); err != nil {
					t.Fatal(err)
				}
				if envelope.Data.Status != "not_configured" || envelope.Data.Engine != "sqlite" ||
					envelope.Data.ContentVerified || envelope.Data.Evidence != "artifact_pair" {
					t.Fatalf("unexpected runtime evidence: %+v", envelope.Data)
				}
				if envelope.Data.Job.Status != "not_configured" || envelope.Data.Job.Evidence != "job_record" {
					t.Fatalf("missing independent job evidence: %+v", envelope.Data.Job)
				}
				webReq := httptest.NewRequest(http.MethodGet, "/api/v1/system/backups", nil)
				webReq.Header.Set("Authorization", req.Header.Get("Authorization"))
				webResponse := httptest.NewRecorder()
				router.ServeHTTP(webResponse, webReq)
				if webResponse.Code != http.StatusNotImplemented {
					t.Fatalf("expected independent Web backup 501, got %d", webResponse.Code)
				}
			}
		})
	}
}

func TestFailedDeliveriesRouteRBAC(t *testing.T) {
	fixture := setupConfigImportPreviewRouterFixture(t)
	alert, _ := escalationSeed(t, fixture.db)
	row := model.AlertDelivery{AlertID: alert.ID, IntegrationID: 1, Status: model.AlertDeliveryStatusFailed,
		DeliveryKey: "direct", AttemptCount: 1, LastError: "PRIVATE_DELIVERY_ERROR", CreatedAt: time.Now().UTC()}
	if err := fixture.db.Create(&row).Error; err != nil {
		t.Fatal(err)
	}
	request := func(role string, status, count int) {
		t.Helper()
		rec := configImportPreviewRouterRequest(t, fixture.router, http.MethodGet, "/api/v1/alerts/failed-deliveries", fixture.tokens[role], nil, nil)
		if rec.Code != status || strings.Count(rec.Body.String(), `"alert_id":`) != count || strings.Contains(rec.Body.String(), "PRIVATE_") {
			t.Fatalf("%q: %d %s", role, rec.Code, rec.Body.String())
		}
	}
	for _, role := range []string{"", "invalid", "revoked"} {
		request(role, http.StatusUnauthorized, 0)
	}
	request("viewer", http.StatusOK, 1)
	request("admin", http.StatusOK, 1)
	request("operator", http.StatusOK, 0)
	claims, err := fixture.jwt.ParseToken(fixture.tokens["operator"])
	if err != nil {
		t.Fatal(err)
	}
	if err := fixture.db.Create(&model.NodeOwner{UserID: claims.UserID, NodeID: alert.NodeID}).Error; err != nil {
		t.Fatal(err)
	}
	request("operator", http.StatusOK, 1)
}

func TestAlertBulkResolveRouteRBAC(t *testing.T) {
	gin.SetMode(gin.TestMode)

	dsn := fmt.Sprintf("file:%s?mode=memory&cache=shared&_loc=UTC", strings.ReplaceAll(t.Name(), "/", "_"))
	db, err := gorm.Open(sqlite.Open(dsn), &gorm.Config{})
	if err != nil {
		t.Fatalf("打开测试数据库失败: %v", err)
	}
	if err := db.AutoMigrate(&model.User{}, &model.Alert{}, &model.AuditLog{}, &model.TokenRevocation{}); err != nil {
		t.Fatalf("初始化测试数据表失败: %v", err)
	}

	jwtManager := auth.NewJWTManager("alert-bulk-resolve-route-signing-marker", time.Hour)
	jwtManager.SetDB(db)
	tokens := make(map[string]string, 3)
	for _, role := range []string{"admin", "operator", "viewer"} {
		user := model.User{
			Username:     "alert-bulk-rbac-" + role,
			PasswordHash: "hash-redacted",
			Role:         role,
		}
		if err := db.Create(&user).Error; err != nil {
			t.Fatalf("创建 %s 用户失败: %v", role, err)
		}
		token, err := jwtManager.GenerateToken(user)
		if err != nil {
			t.Fatalf("生成 %s token 失败: %v", role, err)
		}
		tokens[role] = token
	}

	alert := model.Alert{
		NodeID:      1,
		NodeName:    "node-a",
		Severity:    "critical",
		Status:      "open",
		ErrorCode:   "XR-RBAC",
		Message:     "rbac",
		Retryable:   true,
		TriggeredAt: time.Now(),
	}
	if err := db.Create(&alert).Error; err != nil {
		t.Fatalf("创建告警失败: %v", err)
	}

	router := NewRouter(Dependencies{DB: db, JWTManager: jwtManager})
	body := fmt.Sprintf(`{"alert_ids":[%d]}`, alert.ID)

	viewerReq := httptest.NewRequest(http.MethodPost, "/api/v1/alerts/bulk-resolve", strings.NewReader(body))
	viewerReq.Header.Set("Content-Type", "application/json")
	viewerReq.Header.Set("Authorization", "Bearer "+tokens["viewer"])
	viewerResp := httptest.NewRecorder()
	router.ServeHTTP(viewerResp, viewerReq)
	if viewerResp.Code != http.StatusForbidden {
		t.Fatalf("viewer 应被 RBAC 拒绝，实际状态码: %d，body=%s", viewerResp.Code, viewerResp.Body.String())
	}

	adminReq := httptest.NewRequest(http.MethodPost, "/api/v1/alerts/bulk-resolve", strings.NewReader(body))
	adminReq.Header.Set("Content-Type", "application/json")
	adminReq.Header.Set("Authorization", "Bearer "+tokens["admin"])
	adminResp := httptest.NewRecorder()
	router.ServeHTTP(adminResp, adminReq)
	if adminResp.Code != http.StatusOK {
		t.Fatalf("admin 应能访问批量解决接口，实际状态码: %d，body=%s", adminResp.Code, adminResp.Body.String())
	}
}

func TestNewRouterCORSHeaders(t *testing.T) {
	gin.SetMode(gin.TestMode)
	g := NewRouter(Dependencies{
		AllowedOrigins: []string{"https://xirang.example.com"},
	})

	req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
	req.Header.Set("Origin", "https://xirang.example.com")
	resp := httptest.NewRecorder()
	g.ServeHTTP(resp, req)
	if resp.Code != http.StatusOK {
		t.Fatalf("期望状态码 200，实际: %d", resp.Code)
	}
	if got := resp.Header().Get("Access-Control-Allow-Origin"); got != "https://xirang.example.com" {
		t.Fatalf("期望允许 origin 被回写，实际: %s", got)
	}
	if got := resp.Header().Get("Access-Control-Allow-Credentials"); got != "true" {
		t.Fatalf("期望允许凭证头，实际: %s", got)
	}
	if got := resp.Header().Get("Access-Control-Allow-Headers"); !strings.Contains(got, "Idempotency-Key") || !strings.Contains(got, "X-Xirang-Step-Up") {
		t.Fatalf("备份资产搜索/覆盖请求头未被 CORS 允许: %s", got)
	}

	req = httptest.NewRequest(http.MethodGet, "/healthz", nil)
	resp = httptest.NewRecorder()
	g.ServeHTTP(resp, req)
	if resp.Code != http.StatusOK {
		t.Fatalf("空 origin 场景期望状态码 200，实际: %d", resp.Code)
	}
	if got := resp.Header().Get("Access-Control-Allow-Origin"); got != "" {
		t.Fatalf("空 origin 不应写入 Allow-Origin，实际: %s", got)
	}
	if got := resp.Header().Get("Access-Control-Allow-Credentials"); got != "" {
		t.Fatalf("空 origin 不应写入 Allow-Credentials，实际: %s", got)
	}

	req = httptest.NewRequest(http.MethodGet, "http://192.168.1.20:8080/healthz", nil)
	req.Header.Set("Origin", "http://192.168.1.20:5173")
	resp = httptest.NewRecorder()
	g.ServeHTTP(resp, req)
	if resp.Code != http.StatusOK {
		t.Fatalf("同主机跨端口 Origin 应返回 200，实际: %d", resp.Code)
	}
	if got := resp.Header().Get("Access-Control-Allow-Origin"); got != "http://192.168.1.20:5173" {
		t.Fatalf("同主机 Origin 应被回写，实际: %s", got)
	}

	req = httptest.NewRequest(http.MethodGet, "/healthz", nil)
	req.Header.Set("Origin", "https://evil.example.com")
	resp = httptest.NewRecorder()
	g.ServeHTTP(resp, req)
	if resp.Code != http.StatusForbidden {
		t.Fatalf("非法 origin 应返回 403，实际: %d", resp.Code)
	}
	if resp.Header().Get("Access-Control-Allow-Origin") != "" || resp.Header().Get("Access-Control-Expose-Headers") != "" {
		t.Fatal("非法 origin 不应获得跨源读取权限")
	}
}

func TestRouterRegistersAssetSearchAndOverlayRoutes(t *testing.T) {
	gin.SetMode(gin.TestMode)
	routes := NewRouter(Dependencies{}).Routes()
	for _, route := range []struct {
		method string
		path   string
	}{
		{http.MethodPost, "/api/v1/asset-search"},
		{http.MethodGet, "/api/v1/asset-saved-searches"},
		{http.MethodPost, "/api/v1/asset-saved-searches"},
		{http.MethodGet, "/api/v1/asset-saved-searches/:id"},
		{http.MethodPatch, "/api/v1/asset-saved-searches/:id"},
		{http.MethodDelete, "/api/v1/asset-saved-searches/:id"},
		{http.MethodGet, "/api/v1/asset-favorites"},
		{http.MethodPost, "/api/v1/asset-favorites"},
		{http.MethodDelete, "/api/v1/asset-favorites/:recoveryPointId/:entryId"},
		{http.MethodGet, "/api/v1/asset-tags"},
		{http.MethodPost, "/api/v1/asset-tags"},
		{http.MethodPatch, "/api/v1/asset-tags/:id"},
		{http.MethodDelete, "/api/v1/asset-tags/:id"},
		{http.MethodPost, "/api/v1/asset-tags/:id/assignments"},
		{http.MethodDelete, "/api/v1/asset-tags/:id/assignments/:recoveryPointId/:entryId"},
		{http.MethodGet, "/api/v1/asset-recent"},
		{http.MethodPost, "/api/v1/asset-recent/clear"},
	} {
		if !hasRoute(routes, route.method, route.path) {
			t.Fatalf("missing backup asset route %s %s", route.method, route.path)
		}
	}
}

func TestRouterRegistersBackupAssetExportAndArchiveMemberRoutes(t *testing.T) {
	routes := NewRouter(Dependencies{}).Routes()
	for _, route := range []struct {
		method string
		path   string
	}{
		{http.MethodPost, "/api/v1/asset-exports"},
		{http.MethodGet, "/api/v1/asset-exports/:id"},
		{http.MethodPost, "/api/v1/asset-exports/:id/cancel"},
		{http.MethodPost, "/api/v1/asset-exports/:id/download-ticket"},
		{http.MethodGet, "/api/v1/recovery-points/:id/entries/:entryId/archive-members"},
		{http.MethodPost, "/api/v1/recovery-points/:id/entries/:entryId/archive-member-jobs"},
		{http.MethodGet, "/api/v1/recovery-points/:id/entries/:entryId/archive-member-jobs/:jobId"},
		{http.MethodPost, "/api/v1/recovery-points/:id/entries/:entryId/archive-member-jobs/:jobId/cancel"},
		{http.MethodPost, "/api/v1/recovery-points/:id/entries/:entryId/archive-member-jobs/:jobId/delivery-ticket"},
	} {
		if !hasRoute(routes, route.method, route.path) {
			t.Fatalf("missing backup asset Export/archive route %s %s", route.method, route.path)
		}
	}
}

func TestRouterTOTPActivationResponseBarrierAllowsOriginalLogoutAndKeepsReplacementRevoked(t *testing.T) {
	t.Setenv("APP_ENV", "development")
	t.Setenv("DATA_ENCRYPTION_KEY", "dGVzdC1rZXktZGF0YS1lbmNyeXB0aW9uLWtleS0zMmEh")
	secure.ResetForTesting()
	t.Cleanup(secure.ResetForTesting)

	dsn := fmt.Sprintf("file:%s?mode=memory&cache=shared&_loc=UTC", strings.ReplaceAll(t.Name(), "/", "_"))
	db, err := gorm.Open(sqlite.Open(dsn), &gorm.Config{})
	if err != nil {
		t.Fatalf("open router auth database: %v", err)
	}
	if err := db.AutoMigrate(&model.User{}, &model.LoginFailure{}, &model.PendingAuthToken{}, &model.TokenRevocation{}, &model.AuditLog{}); err != nil {
		t.Fatalf("migrate router auth database: %v", err)
	}
	passwordHash, err := auth.HashPassword("FAKE_RouterAdminPass2026!_FOR_TEST_ONLY")
	if err != nil {
		t.Fatalf("hash router test password: %v", err)
	}
	user := model.User{
		Username: "router-totp-admin", PasswordHash: passwordHash, Role: "admin", TokenVersion: 1,
	}
	if err := db.Create(&user).Error; err != nil {
		t.Fatalf("create router auth user: %v", err)
	}
	manager := auth.NewJWTManager("FAKE_ROUTER_TOTP_JWT_SECRET_FOR_TEST_ONLY", time.Hour)
	manager.SetDB(db)
	service := auth.NewService(db, manager, nil, auth.LoginSecurityConfig{
		FailLockThreshold: 5, FailLockDuration: time.Minute,
	})
	router := NewRouter(Dependencies{DB: db, AuthService: service, JWTManager: manager})

	serve := func(method, path, token, body string, writer http.ResponseWriter) {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		if strings.TrimSpace(token) != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		router.ServeHTTP(writer, req)
	}
	token, err := manager.GenerateToken(user)
	if err != nil {
		t.Fatalf("generate router auth token: %v", err)
	}
	setupResp := httptest.NewRecorder()
	serve(http.MethodPost, "/api/v1/auth/2fa/setup", token, "", setupResp)
	if setupResp.Code != http.StatusOK {
		t.Fatalf("setup failed: %d %s", setupResp.Code, setupResp.Body.String())
	}
	var setup struct {
		Data struct {
			EnrollmentID string `json:"enrollment_id"`
		} `json:"data"`
	}
	if err := json.Unmarshal(setupResp.Body.Bytes(), &setup); err != nil {
		t.Fatalf("decode setup response: %v", err)
	}
	if setup.Data.EnrollmentID == "" {
		t.Fatal("setup did not return enrollment id")
	}
	var pending model.User
	if err := db.First(&pending, user.ID).Error; err != nil {
		t.Fatalf("load pending user: %v", err)
	}
	code, err := totp.GenerateCode(pending.TOTPSecret, time.Now())
	if err != nil {
		t.Fatalf("generate TOTP code: %v", err)
	}
	oldClaims, err := manager.ParseToken(token)
	if err != nil || oldClaims.ExpiresAt == nil {
		t.Fatalf("parse original token: claims=%+v err=%v", oldClaims, err)
	}

	entered := make(chan struct{})
	release := make(chan struct{})
	activationResponse := httptest.NewRecorder()
	barrierWriter := &routerActivationResponseBarrier{
		ResponseRecorder: activationResponse,
		entered:          entered,
		release:          release,
	}
	activationDone := make(chan struct{})
	go func() {
		defer close(activationDone)
		serve(http.MethodPost, "/api/v1/auth/2fa/verify", token,
			fmt.Sprintf(`{"code":%q,"enrollment_id":%q}`, code, setup.Data.EnrollmentID),
			barrierWriter)
	}()

	waitCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	select {
	case <-entered:
	case <-waitCtx.Done():
		close(release)
		t.Fatalf("activation did not reach committed response barrier: %v", waitCtx.Err())
	}

	staleMeResp := httptest.NewRecorder()
	serve(http.MethodGet, "/api/v1/me", token, "", staleMeResp)
	if staleMeResp.Code != http.StatusUnauthorized {
		close(release)
		t.Fatalf("original token unexpectedly remained valid on normal route after activation: %d %s", staleMeResp.Code, staleMeResp.Body.String())
	}
	logoutResp := httptest.NewRecorder()
	serve(http.MethodPost, "/api/v1/auth/logout", token, `{}`, logoutResp)
	if logoutResp.Code != http.StatusOK {
		close(release)
		t.Fatalf("original token logout during response barrier failed: %d %s", logoutResp.Code, logoutResp.Body.String())
	}
	close(release)
	select {
	case <-activationDone:
	case <-waitCtx.Done():
		t.Fatalf("activation did not finish after response release: %v", waitCtx.Err())
	}

	var verify struct {
		Data struct {
			Token string `json:"token"`
		} `json:"data"`
	}
	if err := json.Unmarshal(activationResponse.Body.Bytes(), &verify); err != nil {
		t.Fatalf("decode activation response: %v", err)
	}
	if verify.Data.Token == "" {
		t.Fatalf("activation response did not contain replacement token: %s", activationResponse.Body.String())
	}
	replacementManager := auth.NewJWTManager("FAKE_ROUTER_TOTP_JWT_SECRET_FOR_TEST_ONLY", time.Hour)
	replacementClaims, err := replacementManager.ParseToken(verify.Data.Token)
	if err != nil || replacementClaims.ExpiresAt == nil ||
		replacementClaims.ID != oldClaims.ID ||
		!replacementClaims.ExpiresAt.Equal(oldClaims.ExpiresAt.Time) ||
		replacementClaims.TokenVersion != oldClaims.TokenVersion+1 {
		t.Fatalf("replacement claims changed across response/logout ordering: old=%+v replacement=%+v err=%v", oldClaims, replacementClaims, err)
	}

	oldMe := httptest.NewRecorder()
	replacementMe := httptest.NewRecorder()
	serve(http.MethodGet, "/api/v1/me", token, "", oldMe)
	serve(http.MethodGet, "/api/v1/me", verify.Data.Token, "", replacementMe)
	if oldMe.Code != http.StatusUnauthorized || replacementMe.Code != http.StatusUnauthorized {
		t.Fatalf("activation session logout statuses: old=%d replacement=%d", oldMe.Code, replacementMe.Code)
	}
	var revocation model.TokenRevocation
	if err := db.Where("token_hash = ?", "jti:"+oldClaims.ID).First(&revocation).Error; err != nil {
		t.Fatalf("load durable logout revocation: %v", err)
	}
	if !revocation.ExpiresAt.Equal(oldClaims.ExpiresAt.Time) {
		t.Fatalf("logout changed durable session expiry: got=%s want=%s", revocation.ExpiresAt, oldClaims.ExpiresAt.Time)
	}
}

func hasRoute(routes []gin.RouteInfo, method string, path string) bool {
	for _, route := range routes {
		if route.Method == method && route.Path == path {
			return true
		}
	}
	return false
}

func TestSwaggerUIEnabledDefaultsAndOverride(t *testing.T) {
	t.Run("production default off", func(t *testing.T) {
		t.Setenv("APP_ENV", "production")
		t.Setenv("SWAGGER_ENABLED", "")
		t.Setenv("GIN_MODE", "")
		if swaggerUIEnabled() {
			t.Fatal("生产环境默认应关闭 Swagger UI")
		}
	})
	t.Run("production force on", func(t *testing.T) {
		t.Setenv("APP_ENV", "production")
		t.Setenv("SWAGGER_ENABLED", "true")
		if !swaggerUIEnabled() {
			t.Fatal("SWAGGER_ENABLED=true 应强制开启")
		}
	})
	t.Run("development default on", func(t *testing.T) {
		t.Setenv("APP_ENV", "development")
		t.Setenv("SWAGGER_ENABLED", "")
		if !swaggerUIEnabled() {
			t.Fatal("开发环境默认应开启 Swagger UI")
		}
	})
	t.Run("development force off", func(t *testing.T) {
		t.Setenv("APP_ENV", "development")
		t.Setenv("SWAGGER_ENABLED", "false")
		if swaggerUIEnabled() {
			t.Fatal("SWAGGER_ENABLED=false 应强制关闭")
		}
	})
	t.Run("gin release without app env defaults off", func(t *testing.T) {
		t.Setenv("APP_ENV", "")
		t.Setenv("ENVIRONMENT", "")
		t.Setenv("GIN_MODE", "release")
		t.Setenv("SWAGGER_ENABLED", "")
		if swaggerUIEnabled() {
			t.Fatal("仅 GIN_MODE=release 视为生产时 Swagger 应默认关闭")
		}
	})
	t.Run("prod alias defaults off without gin release", func(t *testing.T) {
		t.Setenv("APP_ENV", "prod")
		t.Setenv("ENVIRONMENT", "")
		t.Setenv("GIN_MODE", "")
		t.Setenv("SWAGGER_ENABLED", "")
		if swaggerUIEnabled() {
			t.Fatal("APP_ENV=prod 应关闭 Swagger 默认开启")
		}
	})
	t.Run("staging alias defaults off without gin release", func(t *testing.T) {
		t.Setenv("APP_ENV", "staging")
		t.Setenv("ENVIRONMENT", "")
		t.Setenv("GIN_MODE", "debug")
		t.Setenv("SWAGGER_ENABLED", "")
		if swaggerUIEnabled() {
			t.Fatal("APP_ENV=staging 即使 GIN_MODE=debug 也应关闭 Swagger 默认开启")
		}
	})
}

func TestSystemBackupDownloadCredentialGrantRouteUsesDedicatedProofAndAdminGate(t *testing.T) {
	gin.SetMode(gin.TestMode)
	t.Setenv("APP_ENV", "development")
	dsn := "file:" + strings.ReplaceAll(t.Name(), "/", "_") + "?mode=memory&cache=shared&_loc=UTC"
	db, err := gorm.Open(sqlite.Open(dsn), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&model.User{}, &model.TokenRevocation{}, &model.AuditLog{}, &model.CredentialAuditEvent{}, &model.CredentialAccessGrant{}); err != nil {
		t.Fatal(err)
	}
	manager := auth.NewJWTManager("FAKE_BACKUP_GRANT_ROUTE_SIGNING_KEY_FOR_TEST_ONLY", time.Hour)
	manager.SetDB(db)
	users := map[string]model.User{}
	tokens := map[string]string{}
	proofs := map[string]string{}
	for _, role := range []string{"admin", "operator", "viewer"} {
		user := model.User{
			Username: "backup-grant-route-" + role, PasswordHash: "FAKE_HASH_FOR_TEST_ONLY",
			Role: role, TokenVersion: 1, TOTPEnabled: true,
		}
		if err := db.Create(&user).Error; err != nil {
			t.Fatal(err)
		}
		users[role] = user
		token, err := manager.GenerateToken(user)
		if err != nil {
			t.Fatal(err)
		}
		tokens[role] = token
		proof, _, err := manager.GenerateStepUpToken(user, auth.StepUpActionSystemBackupDownload)
		if err != nil {
			t.Fatal(err)
		}
		proofs[role] = proof
	}
	configProof, _, err := manager.GenerateStepUpToken(users["admin"], auth.StepUpActionConfigExport)
	if err != nil {
		t.Fatal(err)
	}
	router := NewRouter(Dependencies{DB: db, JWTManager: manager})
	for _, testCase := range []struct {
		name  string
		token string
		proof string
		want  int
		code  string
	}{
		{name: "unauthenticated", proof: proofs["admin"], want: http.StatusUnauthorized},
		{name: "operator", token: tokens["operator"], proof: proofs["operator"], want: http.StatusForbidden},
		{name: "viewer", token: tokens["viewer"], proof: proofs["viewer"], want: http.StatusForbidden},
		{name: "missing_proof", token: tokens["admin"], want: http.StatusForbidden, code: "STEP_UP_REQUIRED"},
		{name: "config_export_proof", token: tokens["admin"], proof: configProof, want: http.StatusForbidden, code: "STEP_UP_REQUIRED"},
		{name: "dedicated_proof", token: tokens["admin"], proof: proofs["admin"], want: http.StatusCreated},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodPost, "/api/v1/credential-access-grants/system-backup-download",
				strings.NewReader(`{"reason":"离线恢复演练"}`))
			request.Header.Set("Content-Type", "application/json")
			if testCase.token != "" {
				request.Header.Set("Authorization", "Bearer "+testCase.token)
			}
			if testCase.proof != "" {
				request.Header.Set(handlers.StepUpHeaderName, testCase.proof)
			}
			response := httptest.NewRecorder()
			router.ServeHTTP(response, request)
			if response.Code != testCase.want {
				t.Fatalf("status=%d want=%d body=%s", response.Code, testCase.want, response.Body.String())
			}
			var payload struct {
				Code int `json:"code"`
				Data struct {
					ErrorCode string `json:"error_code"`
					ID        uint   `json:"id"`
					Action    string `json:"action"`
					Purpose   string `json:"purpose"`
				} `json:"data"`
			}
			if err := json.Unmarshal(response.Body.Bytes(), &payload); err != nil {
				t.Fatal(err)
			}
			if payload.Code != testCase.want || payload.Data.ErrorCode != testCase.code {
				t.Fatalf("unexpected response envelope: %+v", payload)
			}
			if testCase.want == http.StatusCreated {
				var grant model.CredentialAccessGrant
				if err := db.First(&grant, payload.Data.ID).Error; err != nil {
					t.Fatal(err)
				}
				if payload.Data.Action != "system.backup_download" || payload.Data.Purpose != "system_backup_download" ||
					grant.RequesterUserID != users["admin"].ID || grant.RequesterRole != "admin" ||
					grant.NodeID != nil || grant.TaskID != nil || grant.PolicyID != nil || grant.RequestedTTLSeconds != 600 {
					t.Fatalf("route created incorrect grant: %+v", grant)
				}
			}
		})
	}
	var count int64
	if err := db.Model(&model.CredentialAccessGrant{}).Count(&count).Error; err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("only the dedicated admin request may create a grant: %d", count)
	}
}

func TestSystemBackupDownloadRouterRecoverySetsNoStoreBeforeRejection(t *testing.T) {
	gin.SetMode(gin.TestMode)
	router := NewRouter(Dependencies{})
	for _, testCase := range []struct {
		method string
		path   string
		status int
	}{
		{http.MethodGet, "/api/v1/system/backups", http.StatusUnauthorized},
		{http.MethodGet, "/api/v1/system/backups/web/xirang-20261017-120000.db/download", http.StatusUnauthorized},
		{http.MethodPost, "/api/v1/credential-access-grants/system-backup-download", http.StatusUnauthorized},
		{http.MethodOptions, "/api/v1/system/backups", http.StatusNoContent},
		{http.MethodGet, "/api/v1/system/backups/unknown/shape", http.StatusNotFound},
	} {
		t.Run(testCase.method+testCase.path, func(t *testing.T) {
			response := httptest.NewRecorder()
			request := httptest.NewRequest(testCase.method, testCase.path, nil)
			router.ServeHTTP(response, request)
			// A recorder cannot accept transport deadlines, so the actual
			// download-shaped route fails closed even before authentication.
			wantStatus := testCase.status
			if strings.HasSuffix(testCase.path, "/download") {
				wantStatus = http.StatusServiceUnavailable
			}
			if response.Code != wantStatus || response.Header().Get("Cache-Control") != "private, no-store" {
				t.Fatalf("status=%d headers=%v, want status=%d and no-store", response.Code, response.Header(), wantStatus)
			}
		})
	}
}

func TestSystemBackupDownloadRouterRecoveryProtectsRealAuthFailures(t *testing.T) {
	output := captureSystemBackupRecoveryLogs(t)
	manager := auth.NewJWTManager("FAKE_R14_RECOVERY_SIGNING_KEY_FOR_TEST_ONLY", time.Hour)
	router := NewRouter(Dependencies{JWTManager: manager})
	for _, h2 := range []bool{false, true} {
		t.Run(fmt.Sprintf("h2=%t", h2), func(t *testing.T) {
			server := systemBackupRecoveryServer(t, router, h2, output)
			for _, path := range []string{
				"/api/v1/system/backups",
				"/api/v1/system/backups/web/xirang-20261017-120000.db/download",
				"/api/v1/credential-access-grants/system-backup-download",
			} {
				method := http.MethodGet
				if strings.Contains(path, "credential-access-grants") {
					method = http.MethodPost
				}
				response, err := systemBackupRecoveryRequest(t, server, method, path)
				if err != nil {
					t.Fatal(err)
				}
				if err := response.Body.Close(); err != nil {
					t.Error(err)
				}
				if response.StatusCode != http.StatusUnauthorized || response.Header.Get("Cache-Control") != "private, no-store" {
					t.Fatalf("%s: status=%d headers=%v", path, response.StatusCode, response.Header)
				}
			}
		})
	}
	assertSystemBackupRecoverySecretsAbsent(t, output.String())
}

func TestOverviewAndTaskSortRoutesThroughRealRouter(t *testing.T) {
	gin.SetMode(gin.TestMode)

	dbPath := filepath.Join(t.TempDir(), "overview-router.db")
	db, err := gorm.Open(sqlite.Open(dbPath+"?_loc=UTC"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open test db: %v", err)
	}
	t.Cleanup(func() {
		if sqlDB, err := db.DB(); err == nil {
			_ = sqlDB.Close()
		}
	})
	if err := db.AutoMigrate(
		&model.User{},
		&model.Node{},
		&model.NodeOwner{},
		&model.Policy{},
		&model.PolicyNode{},
		&model.Task{},
		&model.TaskRun{},
		&model.TaskBackupSourceNode{},
		&model.TaskRunSourceNode{},
		&model.TaskCacheSourceNode{},
		&model.RestoreDrillEvidence{},
		&model.BackupCompletion{},
		&model.TaskTrafficSample{},
		&model.AuditLog{},
		&model.TokenRevocation{},
	); err != nil {
		t.Fatalf("migrate test db: %v", err)
	}

	jwtManager := auth.NewJWTManager("FAKE_OVERVIEW_ROUTER_SIGNING_KEY_FOR_TEST_ONLY", time.Hour)
	jwtManager.SetDB(db)
	users := map[string]*model.User{
		"admin":    {Username: "overview-admin", PasswordHash: "hash", Role: "admin"},
		"viewer":   {Username: "overview-viewer", PasswordHash: "hash", Role: "viewer"},
		"operator": {Username: "overview-operator", PasswordHash: "hash", Role: "operator"},
	}
	tokens := make(map[string]string, len(users))
	for role, u := range users {
		if err := db.Create(u).Error; err != nil {
			t.Fatalf("create %s user: %v", role, err)
		}
		tok, err := jwtManager.GenerateToken(*u)
		if err != nil {
			t.Fatalf("generate %s token: %v", role, err)
		}
		tokens[role] = tok
	}

	ownedNode := model.Node{Name: "owned-node", Host: "10.1.0.1", Port: 22, Username: "root", AuthType: "key", Status: "online", BackupDir: "/backup/owned-node"}
	otherNode := model.Node{Name: "other-node", Host: "10.1.0.2", Port: 22, Username: "root", AuthType: "key", Status: "online", BackupDir: "/backup/other-node"}
	if err := db.Create(&ownedNode).Error; err != nil {
		t.Fatalf("create owned node: %v", err)
	}
	if err := db.Create(&otherNode).Error; err != nil {
		t.Fatalf("create other node: %v", err)
	}
	if err := db.Create(&model.NodeOwner{NodeID: ownedNode.ID, UserID: users["operator"].ID}).Error; err != nil {
		t.Fatalf("assign node owner: %v", err)
	}

	activePolicy := model.Policy{Name: "active-non-template", SourcePath: "/src", TargetPath: "/dst", CronSpec: "0 2 * * *", Enabled: true, IsTemplate: false}
	templatePolicy := model.Policy{Name: "enabled-template", SourcePath: "/src", TargetPath: "/dst2", CronSpec: "0 2 * * *", Enabled: true, IsTemplate: true}
	if err := model.CreatePolicyWithExplicitValues(db, &activePolicy, model.PolicyCreateExplicitColumns()...); err != nil {
		t.Fatalf("create active policy: %v", err)
	}
	if err := model.CreatePolicyWithExplicitValues(db, &templatePolicy, model.PolicyCreateExplicitColumns()...); err != nil {
		t.Fatalf("create template policy: %v", err)
	}
	if err := db.Create(&model.PolicyNode{PolicyID: activePolicy.ID, NodeID: otherNode.ID}).Error; err != nil {
		t.Fatalf("link active policy to other node: %v", err)
	}

	oldTask := model.Task{Name: "older-config-newer-finish", NodeID: ownedNode.ID, PolicyID: &activePolicy.ID, ExecutorType: "rsync", Status: "success", CreatedAt: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
	neverRunTask := model.Task{Name: "newer-config-never-run", NodeID: ownedNode.ID, PolicyID: &activePolicy.ID, Status: "pending", CreatedAt: time.Date(2026, 5, 1, 0, 0, 0, 0, time.UTC)}
	if err := db.Create(&oldTask).Error; err != nil {
		t.Fatalf("create old task: %v", err)
	}
	if err := db.Create(&neverRunTask).Error; err != nil {
		t.Fatalf("create never-run task: %v", err)
	}
	finishedAt := time.Date(2026, 5, 2, 12, 0, 0, 0, time.UTC)
	if err := db.Create(&model.TaskRun{
		TaskID:         oldTask.ID,
		NodeIDSnapshot: ownedNode.ID,
		Status:         model.TaskRunStatusSuccess,
		FinishedAt:     &finishedAt,
		DurationMs:     42000,
	}).Error; err != nil {
		t.Fatalf("create task run: %v", err)
	}
	for attempt := 1; attempt <= 3; attempt++ {
		previousFinish := finishedAt.Add(-time.Duration(attempt) * time.Hour)
		if err := db.Create(&model.TaskRun{
			TaskID:               oldTask.ID,
			NodeIDSnapshot:       ownedNode.ID,
			ExecutorTypeSnapshot: "rsync",
			Status:               model.TaskRunStatusFailed,
			FinishedAt:           &previousFinish,
		}).Error; err != nil {
			t.Fatalf("create historical backup failure: %v", err)
		}
	}

	router := NewRouter(Dependencies{DB: db, JWTManager: jwtManager})

	for _, path := range []string{"/api/v1/overview", "/api/v1/overview/backup-health", "/api/v1/overview/traffic?window=24h", "/api/v1/tasks?sort=-recent_activity"} {
		resp := httptest.NewRecorder()
		router.ServeHTTP(resp, httptest.NewRequest(http.MethodGet, path, nil))
		if resp.Code != http.StatusUnauthorized {
			t.Fatalf("unauthenticated %s status=%d, want 401", path, resp.Code)
		}
	}

	// Admin and viewer see only the 1 non-template active policy; operator owns no node attached to it so sees 0.
	for _, tc := range []struct {
		role string
		want int64
	}{
		{role: "admin", want: 1},
		{role: "viewer", want: 1},
		{role: "operator", want: 0},
	} {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/overview", nil)
		req.Header.Set("Authorization", "Bearer "+tokens[tc.role])
		resp := httptest.NewRecorder()
		router.ServeHTTP(resp, req)
		if resp.Code != http.StatusOK {
			t.Fatalf("%s /overview status=%d body=%s", tc.role, resp.Code, resp.Body.String())
		}
		var payload struct {
			Data map[string]any `json:"data"`
		}
		if err := json.Unmarshal(resp.Body.Bytes(), &payload); err != nil {
			t.Fatalf("decode %s /overview: %v", tc.role, err)
		}
		if len(payload.Data) != 1 || int64(payload.Data["activePolicies"].(float64)) != tc.want {
			t.Fatalf("%s /overview data=%v, want strictly {activePolicies:%d}", tc.role, payload.Data, tc.want)
		}

		req = httptest.NewRequest(http.MethodGet, "/api/v1/overview/backup-health", nil)
		req.Header.Set("Authorization", "Bearer "+tokens[tc.role])
		resp = httptest.NewRecorder()
		router.ServeHTTP(resp, req)
		if resp.Code != http.StatusOK {
			t.Fatalf("%s backup health status=%d body=%s", tc.role, resp.Code, resp.Body.String())
		}
		var health struct {
			Data struct {
				DegradedCount int64 `json:"degraded_count"`
				Summary       struct {
					TotalPolicies int64 `json:"total_policies"`
				} `json:"summary"`
			} `json:"data"`
		}
		if err := json.Unmarshal(resp.Body.Bytes(), &health); err != nil {
			t.Fatalf("decode %s backup health: %v", tc.role, err)
		}
		if health.Data.Summary.TotalPolicies != tc.want || health.Data.DegradedCount != tc.want {
			t.Fatalf("%s backup health=%+v, want %d total and degraded policies", tc.role, health.Data, tc.want)
		}
	}

	// Operator /tasks?sort=-recent_activity returns owned tasks ordered by latest terminal finish with NULLs last.
	taskReq := httptest.NewRequest(http.MethodGet, "/api/v1/tasks?sort=-recent_activity", nil)
	taskReq.Header.Set("Authorization", "Bearer "+tokens["operator"])
	taskResp := httptest.NewRecorder()
	router.ServeHTTP(taskResp, taskReq)
	if taskResp.Code != http.StatusOK {
		t.Fatalf("operator /tasks status=%d body=%s", taskResp.Code, taskResp.Body.String())
	}
	var taskList struct {
		Data []struct {
			ID             uint    `json:"id"`
			LastFinishedAt *string `json:"last_finished_at"`
			LastDurationMs *int64  `json:"last_duration_ms"`
		} `json:"data"`
	}
	if err := json.Unmarshal(taskResp.Body.Bytes(), &taskList); err != nil {
		t.Fatalf("decode /tasks: %v", err)
	}
	if len(taskList.Data) != 2 || taskList.Data[0].ID != oldTask.ID || taskList.Data[1].ID != neverRunTask.ID {
		t.Fatalf("unexpected task order: %+v", taskList.Data)
	}
	if taskList.Data[0].LastFinishedAt == nil || taskList.Data[0].LastDurationMs == nil || *taskList.Data[0].LastDurationMs != 42000 {
		t.Fatalf("expected finish metadata on finished task: %+v", taskList.Data[0])
	}
	if taskList.Data[1].LastFinishedAt != nil || taskList.Data[1].LastDurationMs != nil {
		t.Fatalf("never-run task must omit finish metadata: %+v", taskList.Data[1])
	}
}
