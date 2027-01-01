package ws

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"xirang/backend/internal/logger"
	"xirang/backend/internal/middleware"
	"xirang/backend/internal/model"
	"xirang/backend/internal/runtimeevidence"
	"xirang/backend/internal/util"

	"github.com/gin-gonic/gin"
	"github.com/gorilla/websocket"
	"gorm.io/gorm"
)

type LogEvent struct {
	LogID     uint      `json:"log_id"`
	TaskID    uint      `json:"task_id"`
	TaskRunID *uint     `json:"task_run_id,omitempty"`
	Level     string    `json:"level"`
	Message   string    `json:"message"`
	Status    string    `json:"status,omitempty"`
	Timestamp time.Time `json:"timestamp"`
}

type client struct {
	conn          *websocket.Conn
	send          chan LogEvent
	filterTaskID  *uint
	authenticated bool
	access        AccessScope
	closedMu      sync.Mutex
	closed        bool
}

type AccessScope struct {
	Role           string
	UserID         uint
	AllowedNodeIDs map[uint]struct{}
}

type Hub struct {
	db               *gorm.DB
	clients          map[*client]struct{}
	register         chan *client
	unregister       chan *client
	broadcast        chan LogEvent
	mu               sync.RWMutex
	allowedOrigins   []string
	allowEmptyOrigin bool
	droppedCount     uint64
	nextDropWarning  atomic.Int64
	maxClients       int
	pendingClients   int
}

const (
	maxWSAuthMessageBytes  = 4 << 10
	maxWSLogMessageBytes   = 4 << 10
	wsAuthReadTimeout      = 5 * time.Second
	wsAuthenticatedReadTTL = 60 * time.Second
	dropWarningInterval    = 30 * time.Second
)

func NewHub(db *gorm.DB, allowedOrigins []string, allowEmptyOrigin bool) *Hub {
	maxClients := 100
	if v, err := strconv.Atoi(strings.TrimSpace(util.GetEnvOrDefault("WS_MAX_CONNECTIONS", "100"))); err == nil && v > 0 {
		maxClients = v
	}
	return &Hub{
		db:               db,
		clients:          make(map[*client]struct{}),
		register:         make(chan *client),
		unregister:       make(chan *client, 64),
		broadcast:        make(chan LogEvent, 256),
		allowedOrigins:   allowedOrigins,
		allowEmptyOrigin: allowEmptyOrigin,
		maxClients:       maxClients,
	}
}

// ClientCount 返回当前活跃连接数。
func (h *Hub) ClientCount() int {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return len(h.clients)
}

func (h *Hub) Run(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case c := <-h.register:
			h.mu.Lock()
			admitted := len(h.clients)+h.pendingClients < h.maxClients
			if admitted {
				h.clients[c] = struct{}{}
			}
			h.mu.Unlock()
			if !admitted {
				c.markClosed()
				_ = c.conn.Close()
			}
		case c := <-h.unregister:
			h.mu.Lock()
			if _, ok := h.clients[c]; ok {
				delete(h.clients, c)
				if c.markClosed() {
					close(c.send)
				}
			}
			h.mu.Unlock()
		case event := <-h.broadcast:
			clients := h.snapshotClients()
			users := make(map[uint]struct{})
			needViewer := false
			for _, c := range clients {
				if c.isClosed() || (c.filterTaskID != nil && event.TaskID != *c.filterTaskID) {
					continue
				}
				switch c.access.Role {
				case "operator":
					if len(c.access.AllowedNodeIDs) != 0 {
						users[c.access.UserID] = struct{}{}
					}
				case "viewer":
					needViewer = true
				}
			}
			visible := h.visibleEventOwners(ctx, event, users)
			viewerAllowed := needViewer && h.canAccessTaskContext(ctx, AccessScope{Role: "viewer"}, event.TaskID)
			for _, c := range clients {
				if c.isClosed() || (c.filterTaskID != nil && event.TaskID != *c.filterTaskID) {
					continue
				}
				switch c.access.Role {
				case "", "admin":
				case "viewer":
					if !viewerAllowed {
						continue
					}
				case "operator":
					if !c.access.includesSources(visible[c.access.UserID]) {
						continue
					}
				default:
					continue
				}
				select {
				case c.send <- event:
				default:
					select {
					case h.unregister <- c:
					default:
						if c.markClosed() {
							close(c.send)
						}
					}
				}
			}
		}
	}
}

// reserveConnection atomically accounts for an unauthenticated handshake before
// the HTTP upgrade. Pending sockets therefore cannot bypass maxClients.
func (h *Hub) reserveConnection() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.clients)+h.pendingClients >= h.maxClients {
		return false
	}
	h.pendingClients++
	return true
}

func (h *Hub) releaseConnectionReservation() {
	h.mu.Lock()
	if h.pendingClients > 0 {
		h.pendingClients--
	}
	h.mu.Unlock()
}

// admitClient atomically converts a pending handshake reservation into an
// authenticated client. It avoids the old check-then-register race.
func (h *Hub) admitClient(c *client) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.pendingClients <= 0 || len(h.clients) >= h.maxClients {
		return false
	}
	h.pendingClients--
	h.clients[c] = struct{}{}
	return true
}

func (h *Hub) snapshotClients() []*client {
	h.mu.RLock()
	defer h.mu.RUnlock()

	clients := make([]*client, 0, len(h.clients))
	for c := range h.clients {
		clients = append(clients, c)
	}
	return clients
}

func (h *Hub) Publish(event LogEvent) {
	h.publishAt(event, time.Now())
}

func (h *Hub) publishAt(event LogEvent, now time.Time) {
	select {
	case h.broadcast <- event:
	default:
		total := atomic.AddUint64(&h.droppedCount, 1)
		next := h.nextDropWarning.Load()
		// A single contender claims each warning interval; no overflow caller
		// waits for a channel consumer or a logging mutex held by another caller.
		if now.UnixNano() >= next && h.nextDropWarning.CompareAndSwap(next, now.Add(dropWarningInterval).UnixNano()) {
			logger.Module("ws").Warn().Uint64("dropped_total", total).Msg("broadcast channel full, events dropped")
		}
	}
}

// CheckOrigin 供外部组件（如 TerminalHandler）复用相同的 Origin 校验策略。
func (h *Hub) CheckOrigin(r *http.Request) bool {
	origin := strings.TrimSpace(r.Header.Get("Origin"))
	if origin == "" {
		return h.allowEmptyOrigin
	}
	for _, o := range h.allowedOrigins {
		if strings.TrimSpace(o) == "*" {
			return true
		}
	}
	for _, allowed := range h.allowedOrigins {
		if strings.EqualFold(origin, strings.TrimSpace(allowed)) {
			return true
		}
	}
	return util.IsSameHostOrigin(origin, r.Host)
}

func (h *Hub) newUpgrader() websocket.Upgrader {
	return websocket.Upgrader{
		ReadBufferSize:  1024,
		WriteBufferSize: 1024,
		CheckOrigin: func(r *http.Request) bool {
			origin := strings.TrimSpace(r.Header.Get("Origin"))
			if origin == "" {
				return h.allowEmptyOrigin
			}
			for _, o := range h.allowedOrigins {
				if strings.TrimSpace(o) == "*" {
					return true
				}
			}
			for _, allowed := range h.allowedOrigins {
				if strings.EqualFold(origin, strings.TrimSpace(allowed)) {
					return true
				}
			}
			// 安全前提：浏览器保证 Host 头真实性；生产环境应通过反向代理强制设置 Host。
			if util.IsSameHostOrigin(origin, r.Host) {
				return true
			}
			return false
		},
	}
}

type authMessage struct {
	Type  string `json:"type"`
	Token string `json:"token"`
}

func (h *Hub) ServeWS(c *gin.Context, authorize func(string) (AccessScope, error)) {
	if !h.reserveConnection() {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "WebSocket 连接数已达上限"})
		return
	}
	reservationHeld := true
	defer func() {
		if reservationHeld {
			h.releaseConnectionReservation()
		}
	}()

	upgrader := h.newUpgrader()
	conn, err := upgrader.Upgrade(c.Writer, c.Request, nil)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "升级 websocket 失败"})
		return
	}

	// Apply the limit before reading the first frame. ReadMessage otherwise
	// buffers the entire authentication frame before JSON parsing.
	conn.SetReadLimit(maxWSAuthMessageBytes)
	_ = conn.SetReadDeadline(time.Now().Add(wsAuthReadTimeout))
	_, msg, err := conn.ReadMessage()
	if err != nil {
		// Read errors can contain client-controlled close reasons. Keep only
		// a stable diagnostic and respect the configured debug level.
		logger.Module("ws").Debug().Msg("handshake read failed")
		_ = conn.Close()
		return
	}

	var authMsg authMessage
	if err := json.Unmarshal(msg, &authMsg); err != nil || authMsg.Type != "auth" {
		_ = conn.WriteMessage(websocket.CloseMessage,
			websocket.FormatCloseMessage(websocket.ClosePolicyViolation, "认证失败"))
		_ = conn.Close()
		return
	}
	access, err := authorize(authMsg.Token)
	if err != nil {
		_ = conn.WriteMessage(websocket.CloseMessage,
			websocket.FormatCloseMessage(websocket.ClosePolicyViolation, "认证失败"))
		_ = conn.Close()
		return
	}

	// Authenticated log sockets have a separate, endpoint-specific frame
	// budget. Their messages are only control/heartbeat traffic.
	conn.SetReadLimit(maxWSLogMessageBytes)
	_ = conn.SetReadDeadline(time.Now().Add(wsAuthenticatedReadTTL))

	var filterTaskID *uint
	if raw := c.Query("task_id"); raw != "" {
		id64, parseErr := strconv.ParseUint(raw, 10, 64)
		if parseErr == nil {
			id := uint(id64)
			if !h.canAccessTask(access, id) {
				_ = conn.WriteMessage(websocket.CloseMessage,
					websocket.FormatCloseMessage(websocket.ClosePolicyViolation, "无权访问该任务"))
				_ = conn.Close()
				return
			}
			filterTaskID = &id
		}
	}

	sinceID := parseUint(c.Query("since_id"))
	backfillEvents := make([]LogEvent, 0)
	if sinceID > 0 {
		events, loadErr := h.loadBackfillEvents(sinceID, filterTaskID, access)
		if loadErr != nil {
			_ = conn.WriteMessage(websocket.CloseMessage,
				websocket.FormatCloseMessage(websocket.CloseInternalServerErr, "日志回放不可用"))
			_ = conn.Close()
			return
		}
		backfillEvents = events
	}

	cl := &client{
		conn:          conn,
		send:          make(chan LogEvent, 64),
		filterTaskID:  filterTaskID,
		authenticated: true,
		access:        access,
	}
	if !h.admitClient(cl) {
		_ = conn.WriteMessage(websocket.CloseMessage,
			websocket.FormatCloseMessage(websocket.CloseTryAgainLater, "WebSocket 连接数已达上限"))
		_ = conn.Close()
		return
	}
	reservationHeld = false

	go cl.writePump(func() { h.unregister <- cl })
	go cl.readPump(func() { h.unregister <- cl })

	for _, event := range backfillEvents {
		select {
		case cl.send <- event:
		default:
			h.unregister <- cl
			return
		}
	}
}

func (h *Hub) loadBackfillEvents(sinceID uint, taskID *uint, access AccessScope) ([]LogEvent, error) {
	if h.db == nil {
		return nil, errors.New("log database unavailable")
	}

	query := h.db.Model(&model.TaskLog{}).Where("task_logs.id > ?", sinceID)
	var ceiling []uint
	switch access.Role {
	case "operator":
		ids := make([]uint, 0, len(access.AllowedNodeIDs))
		for id := range access.AllowedNodeIDs {
			ids = append(ids, id)
		}
		ceiling = ids
		if len(ids) == 0 {
			return nil, nil
		}
		visibleTasks := h.db.Model(&model.Task{}).Select("id").
			Where("node_id IN ? AND node_id IN (SELECT node_id FROM node_owners WHERE user_id = ?)", ids, access.UserID)
		visibleRuns := h.db.Model(&model.TaskRun{}).Select("task_runs.id").Where("task_runs.task_id = task_logs.task_id")
		visibleRuns = middleware.DrillRunVisibility(visibleRuns, "task_runs", access.UserID)
		condition, args := model.TaskSourceOwnership("task_logs.task_id", "task_logs.task_run_id", access.UserID)
		query = query.Where("task_logs.task_id IN (?) AND (task_logs.task_run_id IS NULL OR task_logs.task_run_id IN (?))", visibleTasks, visibleRuns).
			Where(condition, args...).
			Where("NOT EXISTS (SELECT 1 FROM task_backup_source_nodes src WHERE src.task_id = task_logs.task_id AND src.node_id NOT IN ?)", ids).
			Where("NOT EXISTS (SELECT 1 FROM task_run_source_nodes src WHERE src.run_id = task_logs.task_run_id AND src.node_id NOT IN ?)", ids)
	case "viewer":
		query = query.Where("task_logs.task_id IN (?)", h.db.Model(&model.Task{}).Select("id"))
	case "", "admin":
	default:
		return nil, nil
	}
	if taskID != nil {
		query = query.Where("task_logs.task_id = ?", *taskID)
	}

	var logs []model.TaskLog
	if err := query.Order("task_logs.id asc").Limit(500).Find(&logs).Error; err != nil {
		return nil, err
	}

	taskIDs := make(map[uint]struct{})
	for _, item := range logs {
		if item.TaskID > 0 {
			taskIDs[item.TaskID] = struct{}{}
		}
	}

	taskStatusByID := make(map[uint]string, len(taskIDs))
	taskNodeByID := make(map[uint]uint, len(taskIDs))
	if len(taskIDs) > 0 {
		ids := make([]uint, 0, len(taskIDs))
		for id := range taskIDs {
			ids = append(ids, id)
		}

		var tasks []model.Task
		statusQuery := h.db.Model(&model.Task{}).Where("tasks.id IN ?", ids)
		status := "tasks.status"
		if access.Role == "operator" {
			statusQuery = model.JoinTaskStatus(statusQuery, true, access.UserID, ceiling)
			condition, args := model.TaskSourceOwnership("tasks.id", "", access.UserID)
			statusQuery = statusQuery.Where(condition, args...).Where("tasks.node_id IN (SELECT node_id FROM node_owners WHERE user_id = ?)", access.UserID).
				Where("NOT EXISTS (SELECT 1 FROM task_backup_source_nodes src WHERE src.task_id = tasks.id AND src.node_id NOT IN ?)", ceiling)
			status = model.VisibleTaskStatus
		}
		if err := statusQuery.Select("tasks.id, " + status + " AS status, tasks.node_id").Find(&tasks).Error; err != nil {
			return nil, err
		}
		for _, item := range tasks {
			taskStatusByID[item.ID] = item.Status
			taskNodeByID[item.ID] = item.NodeID
		}
	}

	events := make([]LogEvent, 0, len(logs))
	for _, item := range logs {
		node, exists := taskNodeByID[item.TaskID]
		switch access.Role {
		case "", "admin":
		case "viewer":
			if !exists {
				continue
			}
		case "operator":
			if !exists {
				continue
			}
			if _, ok := access.AllowedNodeIDs[node]; !ok {
				continue
			}
		default:
			continue
		}
		events = append(events, LogEvent{
			LogID:     item.ID,
			TaskID:    item.TaskID,
			TaskRunID: item.TaskRunID,
			Level:     item.Level,
			Message:   runtimeevidence.SanitizeTaskLogEvent(item.Message),
			Status:    taskStatusByID[item.TaskID],
			Timestamp: item.CreatedAt,
		})
	}
	return events, nil
}

func (h *Hub) canAccessTask(access AccessScope, taskID uint) bool {
	return h.canAccessTaskContext(context.Background(), access, taskID)
}

func (h *Hub) canAccessTaskContext(ctx context.Context, access AccessScope, taskID uint) bool {
	if access.Role == "" || access.Role == "admin" {
		return true
	}
	if h.db == nil {
		return false
	}
	if access.Role == "viewer" {
		var count int64
		if err := h.db.WithContext(ctx).Model(&model.Task{}).Where("id = ?", taskID).Count(&count).Error; err != nil {
			return false
		}
		return count > 0
	}
	if access.Role != "operator" {
		return false
	}
	if len(access.AllowedNodeIDs) == 0 {
		return false
	}

	ids := make([]uint, 0, len(access.AllowedNodeIDs))
	for id := range access.AllowedNodeIDs {
		ids = append(ids, id)
	}
	condition, args := model.TaskSourceOwnership("tasks.id", "", access.UserID)
	var count int64
	err := h.db.WithContext(ctx).Model(&model.Task{}).
		Where("tasks.id = ? AND tasks.node_id IN ? AND tasks.node_id IN (SELECT node_id FROM node_owners WHERE user_id = ?)", taskID, ids, access.UserID).
		Where("NOT EXISTS (SELECT 1 FROM task_backup_source_nodes src WHERE src.task_id = tasks.id AND src.node_id NOT IN ?)", ids).
		Where(condition, args...).Count(&count).Error
	return err == nil && count > 0
}

// Two connections of the same operator may have different authorization
// ceilings. A later grant cannot expand an already authenticated connection.
func (scope AccessScope) includesSources(nodes []uint) bool {
	for _, node := range nodes {
		if _, ok := scope.AllowedNodeIDs[node]; !ok {
			return false
		}
	}
	return len(nodes) != 0
}

// visibleEventOwners evaluates all operator ownership in one statement. A failed
// scan never yields partial authorization, and results live only for this event.
func (h *Hub) visibleEventOwners(ctx context.Context, event LogEvent, users map[uint]struct{}) map[uint][]uint {
	if h.db == nil || len(users) == 0 {
		return nil
	}
	ids := make([]uint, 0, len(users))
	for id := range users {
		ids = append(ids, id)
	}
	query := h.db.WithContext(ctx).Table("tasks").Select("required_nodes.node_id, owner.user_id").
		Joins("JOIN node_owners AS owner ON owner.node_id = tasks.node_id").
		Where("tasks.id = ? AND owner.user_id IN ?", event.TaskID, ids)
	runIDExpr := ""
	nodes := `SELECT node_id FROM tasks WHERE id = ? UNION SELECT node_id FROM task_backup_source_nodes WHERE task_id = ?`
	args := []any{event.TaskID, event.TaskID}
	if event.TaskRunID != nil {
		query = query.Joins("JOIN task_runs ON task_runs.task_id = tasks.id AND task_runs.id = ?", *event.TaskRunID)
		query = middleware.DrillRunVisibilityForOwner(query, "task_runs")
		runIDExpr = "task_runs.id"
		nodes += ` UNION SELECT node_id FROM task_run_source_nodes WHERE run_id = ?`
		args = append(args, *event.TaskRunID)
	}
	query = query.Joins("CROSS JOIN ("+nodes+") AS required_nodes", args...).
		Where(model.TaskSourceOwnershipForOwner("tasks.id", runIDExpr, "owner.user_id"))
	var rows []struct {
		NodeID uint
		UserID uint
	}
	if err := query.Find(&rows).Error; err != nil {
		return nil
	}
	result := make(map[uint][]uint, len(users))
	for _, row := range rows {
		result[row.UserID] = append(result[row.UserID], row.NodeID)
	}
	return result
}

func parseUint(raw string) uint {
	value := strings.TrimSpace(raw)
	if value == "" {
		return 0
	}
	parsed, err := strconv.ParseUint(value, 10, 64)
	if err != nil {
		return 0
	}
	return uint(parsed)
}

// isClosed 检查客户端是否已被标记为关闭。
func (c *client) isClosed() bool {
	c.closedMu.Lock()
	defer c.closedMu.Unlock()
	return c.closed
}

// markClosed 标记客户端为关闭状态。必须在此之后才能安全地 close(c.send)。
func (c *client) markClosed() bool {
	c.closedMu.Lock()
	defer c.closedMu.Unlock()
	if c.closed {
		return false
	}
	c.closed = true
	return true
}

func (c *client) writePump(onClose func()) {
	ticker := time.NewTicker(30 * time.Second)
	defer func() {
		ticker.Stop()
		_ = c.conn.Close()
		onClose()
	}()
	for {
		select {
		case msg, ok := <-c.send:
			if !ok {
				_ = c.conn.WriteMessage(websocket.CloseMessage, []byte{})
				return
			}
			_ = c.conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
			if err := c.conn.WriteJSON(msg); err != nil {
				return
			}
		case <-ticker.C:
			_ = c.conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
			if err := c.conn.WriteMessage(websocket.PingMessage, nil); err != nil {
				return
			}
		}
	}
}

func (c *client) readPump(onClose func()) {
	defer func() {
		_ = c.conn.Close()
		onClose()
	}()
	c.conn.SetReadLimit(maxWSLogMessageBytes)
	_ = c.conn.SetReadDeadline(time.Now().Add(wsAuthenticatedReadTTL))
	c.conn.SetPongHandler(func(string) error {
		_ = c.conn.SetReadDeadline(time.Now().Add(wsAuthenticatedReadTTL))
		return nil
	})
	for {
		if _, _, err := c.conn.ReadMessage(); err != nil {
			return
		}
		// 任何客户端消息（含应用层心跳）都续期读超时
		_ = c.conn.SetReadDeadline(time.Now().Add(wsAuthenticatedReadTTL))
	}
}
