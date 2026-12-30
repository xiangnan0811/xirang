package reporting

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strings"
	"sync"
	"time"

	"xirang/backend/internal/alerting"
	"xirang/backend/internal/backuphealth"
	"xirang/backend/internal/model"
	"xirang/backend/internal/util"

	"gorm.io/gorm"
)

// FailureEntry 失败热点条目（Top N）
type FailureEntry struct {
	NodeName string `json:"node_name"`
	TaskName string `json:"task_name"`
	Count    int    `json:"count"`
	LastErr  string `json:"last_err"`
}

// Generate 生成一份 SLA 报告并持久化。
func Generate(db *gorm.DB, cfg model.ReportConfig, start, end time.Time) (*model.Report, error) {
	// 1. 确定作用域节点 ID 列表
	nodeIDs, err := resolveScopeNodeIDs(db, cfg)
	if err != nil {
		return nil, fmt.Errorf("解析作用域失败: %w", err)
	}

	// 2. 聚合 TaskRun 数据
	stats, err := aggregateRuns(db, nodeIDs, start, end)
	if err != nil {
		return nil, err
	}

	// 3. 失败热点 Top 5
	topFailures, err := buildTopFailures(db, nodeIDs, start, end)
	if err != nil {
		return nil, err
	}
	topFailuresJSON, _ := json.Marshal(topFailures)

	successRate := 0.0
	if stats.Total > 0 {
		successRate = float64(stats.Success) / float64(stats.Total) * 100
	}

	// 4. RPO/RTO 实际值及达标计算
	actualRPO, actualRTO, rpoCompliant, rtoCompliant, err := computeRPOAndRTO(db, nodeIDs)
	if err != nil {
		return nil, fmt.Errorf("计算报告恢复目标失败: %w", err)
	}

	report := &model.Report{
		ConfigID:         cfg.ID,
		PeriodStart:      start,
		PeriodEnd:        end,
		TotalRuns:        stats.Total,
		SuccessRuns:      stats.Success,
		FailedRuns:       stats.Failed,
		SuccessRate:      successRate,
		AvgDurationMs:    stats.AvgMs,
		ActualRPOMinutes: actualRPO,
		ActualRTOMinutes: actualRTO,
		RPOCompliant:     rpoCompliant,
		RTOCompliant:     rtoCompliant,
		TopFailures:      string(topFailuresJSON),
		GeneratedAt:      time.Now(),
	}

	if err := db.Create(report).Error; err != nil {
		return nil, fmt.Errorf("保存报告失败: %w", err)
	}

	// 5. 发送到通知渠道。
	//
	// Wave 2 (PR-C C1) 之前：裸 `go sendReport(...)`，Scheduler.Stop() 时
	// in-flight goroutine 被丢弃，进程退出时强制中断 SMTP/HTTP，可能让接收端
	// 看到半途投递。
	//
	// 现在：使用包级 dispatcher（默认 globalDispatcher）跟踪 in-flight 计数
	// 并在 Shutdown 时阻塞等其完成；测试可注入 nilDispatcher 跳过。
	getDispatcher().Dispatch(context.Background(), db, cfg, report)

	return report, nil
}

func resolveScopeNodeIDs(db *gorm.DB, cfg model.ReportConfig) ([]uint, error) {
	switch cfg.ScopeType {
	case "all":
		var ids []uint
		if err := db.Model(&model.Node{}).Pluck("id", &ids).Error; err != nil {
			return nil, err
		}
		return ids, nil
	case "tag":
		tag := strings.TrimSpace(cfg.ScopeValue)
		var nodes []model.Node
		if err := db.Where("tags LIKE ?", "%"+tag+"%").Find(&nodes).Error; err != nil {
			return nil, err
		}
		ids := make([]uint, 0, len(nodes))
		for _, n := range nodes {
			ids = append(ids, n.ID)
		}
		return ids, nil
	case "node_ids":
		var ids []uint
		if err := json.Unmarshal([]byte(cfg.ScopeValue), &ids); err != nil {
			return nil, fmt.Errorf("node_ids JSON 解析失败: %w", err)
		}
		return ids, nil
	default:
		return nil, fmt.Errorf("未知作用域类型: %s", cfg.ScopeType)
	}
}

type runAgg struct {
	Total   int
	Success int
	Failed  int
	AvgMs   int64
}

func aggregateRuns(db *gorm.DB, nodeIDs []uint, start, end time.Time) (runAgg, error) {
	if len(nodeIDs) == 0 {
		return runAgg{}, nil
	}
	type row struct {
		Total   int     `gorm:"column:total"`
		Success int     `gorm:"column:success_count"`
		Failed  int     `gorm:"column:failed_count"`
		AvgMs   float64 `gorm:"column:avg_ms"`
	}
	var r row
	query := db.Table("task_runs").
		Select(`COUNT(*) as total,
			SUM(CASE WHEN EXISTS (
				SELECT 1 FROM backup_completions bc
				WHERE bc.task_run_id = task_runs.id AND bc.evidence_status = 'verified'
			) THEN 1 ELSE 0 END) as success_count,
			SUM(CASE WHEN task_runs.status='failed' THEN 1 ELSE 0 END) as failed_count,
			AVG(task_runs.duration_ms) as avg_ms`).
		Where("task_runs.node_id_snapshot IN ? AND task_runs.started_at >= ? AND task_runs.started_at < ?", nodeIDs, start, end).
		Where(backuphealth.ClassifiedAttemptPredicate("task_runs"))
	if err := query.Scan(&r).Error; err != nil {
		return runAgg{}, fmt.Errorf("聚合 TaskRun 失败: %w", err)
	}
	return runAgg{
		Total:   r.Total,
		Success: r.Success,
		Failed:  r.Failed,
		AvgMs:   int64(r.AvgMs),
	}, nil
}

func buildTopFailures(db *gorm.DB, nodeIDs []uint, start, end time.Time) ([]FailureEntry, error) {
	if len(nodeIDs) == 0 {
		return nil, nil
	}
	// Rank only in-scope failures. Fetch the error from that exact run even
	// when it is empty, keeping large error strings out of the window sort.
	startedOrder := "started_at"
	if db.Name() == "sqlite" {
		startedOrder = model.SQLiteTaskTimeOrder(startedOrder)
	}
	query := `SELECT nodes.name AS node_name, tasks.name AS task_name,
		ranked.cnt AS count, latest.last_error AS last_err
		FROM (
			SELECT id, node_id_snapshot, task_id,
				COUNT(*) OVER (PARTITION BY node_id_snapshot, task_id) AS cnt,
				ROW_NUMBER() OVER (PARTITION BY node_id_snapshot, task_id ORDER BY ` + startedOrder + ` DESC, id DESC) AS pos
			FROM task_runs
			WHERE node_id_snapshot IN ? AND status = 'failed' AND started_at >= ? AND started_at < ?
				AND ` + backuphealth.ClassifiedAttemptPredicate("task_runs") + `
		) AS ranked
		JOIN tasks ON tasks.id = ranked.task_id
		JOIN nodes ON nodes.id = ranked.node_id_snapshot
		JOIN task_runs AS latest ON latest.id = ranked.id
		WHERE ranked.pos = 1
		ORDER BY ranked.cnt DESC, ranked.node_id_snapshot ASC, ranked.task_id ASC
		LIMIT 5`
	entries := []FailureEntry{}
	if err := db.Raw(query, nodeIDs, start, end).Scan(&entries).Error; err != nil {
		return nil, fmt.Errorf("查询失败热点失败: %w", err)
	}
	return entries, nil
}

// computeRPOAndRTO 计算报告中所有相关策略的 RPO/RTO 实际值及达标状态。
//
// RPO 实际值：对于每个设置了 rpo_minutes 目标的策略，找到其持久化的、已验证备份完成事实，
// 取最近 20 次事实，计算相邻两次 completed_at 的最大间隔（分钟）。
//
// RTO 实际值：对于每个设置了 rto_minutes 目标的策略，找到最近一次 restore TaskRun 的 duration_ms / 60000，
// 取所有策略中的最差值。
//
// 达标：所有策略都达标时 rpoCompliant/rtoCompliant 为 true；若任一策略不达标则为 false。
// 若没有任何策略设置了该目标，返回 nil。
func computeRPOAndRTO(db *gorm.DB, nodeIDs []uint) (actualRPO *int, actualRTO *int, rpoCompliant *bool, rtoCompliant *bool, err error) {
	if len(nodeIDs) == 0 {
		return nil, nil, nil, nil, nil
	}

	// 查找与报告作用域节点关联的所有策略
	var policyIDs []uint
	if err := db.Table("policy_nodes").
		Where("node_id IN ?", nodeIDs).
		Pluck("DISTINCT policy_id", &policyIDs).Error; err != nil {
		return nil, nil, nil, nil, fmt.Errorf("读取策略关联失败: %w", err)
	}
	if len(policyIDs) == 0 {
		return nil, nil, nil, nil, nil
	}

	var policies []model.Policy
	if err := db.Where("id IN ?", policyIDs).Find(&policies).Error; err != nil {
		return nil, nil, nil, nil, fmt.Errorf("读取策略失败: %w", err)
	}

	var (
		maxRPO          *int
		allRPOCompliant = true
		hasRPOTarget    bool

		maxRTO          *int
		allRTOCompliant = true
		hasRTOTarget    bool
	)

	for _, policy := range policies {
		if policy.RPOMinutes <= 0 && policy.RTOMinutes <= 0 {
			continue
		}
		var taskIDs []uint
		if err := db.Model(&model.Task{}).Where("policy_id = ?", policy.ID).Pluck("id", &taskIDs).Error; err != nil {
			return nil, nil, nil, nil, fmt.Errorf("读取策略 %d 的任务失败: %w", policy.ID, err)
		}

		// ---- RPO 计算 ----
		if policy.RPOMinutes > 0 {
			hasRPOTarget = true
			if len(taskIDs) > 0 {
				rpo, err := computePolicyRPO(db, taskIDs)
				if err != nil {
					return nil, nil, nil, nil, fmt.Errorf("读取策略 %d 的 RPO 证据失败: %w", policy.ID, err)
				}
				if rpo != nil {
					if maxRPO == nil || *rpo > *maxRPO {
						maxRPO = rpo
					}
					if *rpo > policy.RPOMinutes {
						allRPOCompliant = false
					}
				} else {
					// 无成功备份数据 → 视为不达标
					allRPOCompliant = false
				}
			} else {
				// 无关联任务 → 视为不达标
				allRPOCompliant = false
			}
		}

		// ---- RTO 计算 ----
		if policy.RTOMinutes > 0 {
			hasRTOTarget = true
			if len(taskIDs) > 0 {
				rto, err := computePolicyRTO(db, taskIDs)
				if err != nil {
					return nil, nil, nil, nil, fmt.Errorf("读取策略 %d 的 RTO 证据失败: %w", policy.ID, err)
				}
				if rto != nil {
					if maxRTO == nil || *rto > *maxRTO {
						maxRTO = rto
					}
					if *rto > policy.RTOMinutes {
						allRTOCompliant = false
					}
				} else {
					// 无 restore 数据 → 视为不达标
					allRTOCompliant = false
				}
			} else {
				// 无关联任务 → 视为不达标
				allRTOCompliant = false
			}
		}
	}

	if hasRPOTarget {
		rpoCompliant = &allRPOCompliant
		actualRPO = maxRPO
	}
	if hasRTOTarget {
		rtoCompliant = &allRTOCompliant
		actualRTO = maxRTO
	}
	return
}

// computePolicyRPO 计算单个策略的 RPO 实际值：
// 取该策略下所有 task 的最近 20 次已验证备份完成事实，
// 按 completed_at DESC 排序，计算相邻两次之间的最大间隔（分钟）。
func computePolicyRPO(db *gorm.DB, taskIDs []uint) (*int, error) {
	facts, err := backuphealth.VerifiedForTasks(context.Background(), db, taskIDs, nil, nil, 20)
	if err != nil || len(facts) < 2 {
		return nil, err
	}

	maxIntervalMin := 0
	for i := range len(facts) - 1 {
		intervalMin := int(facts[i].CompletedAt.Sub(facts[i+1].CompletedAt).Minutes())
		if intervalMin > maxIntervalMin {
			maxIntervalMin = intervalMin
		}
	}
	return &maxIntervalMin, nil
}

// computePolicyRTO 计算单个策略的 RTO 实际值：
// 取最近一次 restore TaskRun 的 duration_ms / 60000。
func computePolicyRTO(db *gorm.DB, taskIDs []uint) (*int, error) {
	var run model.TaskRun
	if err := db.Where("task_id IN ? AND status = ? AND trigger_type = ?",
		taskIDs, "success", "restore").
		Order("started_at DESC").
		Limit(1).
		First(&run).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, nil
		}
		return nil, err
	}
	rto := int(run.DurationMs / 60000)
	return &rto, nil
}

// sendReport 真正完成一份 SLA 报告的对外通知。
//
// ctx 控制循环的提前退出（dispatcher.Shutdown 时取消）。每个 channel send()
// 之前先检查 ctx.Err()，一旦 dispatcher 在收尾就停止剩余通道，避免进程退出
// 阶段还在拨 SMTP / 推 webhook（接收端会看到截断的请求）。
func sendReport(ctx context.Context, db *gorm.DB, cfg model.ReportConfig, report *model.Report) {
	defer func() {
		if r := recover(); r != nil {
			log.Printf("报告发送 panic（config=%d, report=%d）: %v", cfg.ID, report.ID, r)
		}
	}()
	var integrationIDs []uint
	if err := json.Unmarshal([]byte(cfg.IntegrationIDs), &integrationIDs); err != nil || len(integrationIDs) == 0 {
		return
	}

	body := buildReportMessage(cfg, report)
	alertMsg := model.Alert{
		NodeName:    "XiRang SLA Report",
		Severity:    "info",
		Status:      "open",
		ErrorCode:   fmt.Sprintf("XR-REPORT-%d", report.ID),
		Message:     body,
		TriggeredAt: time.Now(),
	}

	for _, intID := range integrationIDs {
		// Wave 2 (PR-C C1): 在每个外发动作前检查 ctx，让 Shutdown 能立即停止
		// 剩余的 SMTP/HTTP 投递，避免进程退出时投递半截。
		if ctx.Err() != nil {
			log.Printf("报告发送中断（config=%d, report=%d）: %v", cfg.ID, report.ID, ctx.Err())
			return
		}
		var integration model.Integration
		if err := db.First(&integration, intID).Error; err != nil {
			log.Printf("报告发送：通知渠道 %d 不存在", intID)
			continue
		}
		if !integration.Enabled {
			continue
		}
		if err := alerting.SendAlert(integration, alertMsg); err != nil {
			// Wave 2 (PR-C C2): err.Error() 可能含 webhook URL（带 access_token）
			// 或 SMTP 异常文本中的内部凭证。SLA 报告会广播给配置的所有渠道，
			// 走 alerting 同一个 sanitize 函数避免泄露给外部接收端的日志或下次
			// 报警去重 key。
			log.Printf("报告发送失败（渠道 %d）: %s", intID, util.SanitizeError(err))
		}
	}
}

func buildReportMessage(cfg model.ReportConfig, report *model.Report) string {
	header := fmt.Sprintf("【SLA 报告】%s\n期间：%s ~ %s\n", cfg.Name,
		report.PeriodStart.Format("2006-01-02"), report.PeriodEnd.Format("2006-01-02"))
	if report.TotalRuns == 0 {
		return header + "期间内无运行样本，无法计算成功率和平均耗时。"
	}
	return header + fmt.Sprintf(
		"成功率：%.1f%%（%d/%d）\n平均耗时：%dms",
		report.SuccessRate,
		report.SuccessRuns,
		report.TotalRuns,
		report.AvgDurationMs,
	)
}

// Scheduler 定时报告调度器，在应用启动时启动。
//
// Wave 2 (PR-C C1): Scheduler 拥有一个 reportDispatcher，所有由 cron 触发以及
// 由 API GenerateNow 路径产生的"发通知"goroutine 都通过它启动并被 wg 跟踪。
// Shutdown 会先取消 dispatcher 内部 ctx 让在飞 sendReport 提前退出，再等所有
// goroutine 完成才返回，确保进程退出时不会丢失/截断对外通知。
type Scheduler struct {
	db         *gorm.DB
	done       chan struct{}
	dispatcher *reportDispatcher
}

func NewScheduler(db *gorm.DB) *Scheduler {
	return &Scheduler{
		db:         db,
		done:       make(chan struct{}),
		dispatcher: newReportDispatcher(),
	}
}

// Run drives the scheduler until ctx is done. Implements lifecycle.Worker.
func (s *Scheduler) Run(ctx context.Context) {
	// 为本 Scheduler 实例期间安装其专属 dispatcher，让 Generate() 调用走这条
	// 路径完成跟踪；Shutdown 之后恢复全局 default。
	prev := swapDispatcher(s.dispatcher)
	defer swapDispatcher(prev)

	ticker := time.NewTicker(time.Minute)
	defer close(s.done) // fires last
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case t := <-ticker.C:
			s.checkAndGenerate(t)
		}
	}
}

// Shutdown blocks until Run returns or stopCtx expires. Implements
// lifecycle.Worker.
//
// 在等 Run 退出之后，会再 Shutdown 内嵌 dispatcher：取消其 ctx 让 in-flight
// sendReport 看到 ctx.Err() 并尽早返回，再等所有通知 goroutine 完成。这避免
// "进程退出时 SMTP STARTTLS 协商一半被截断"的体验。
func (s *Scheduler) Shutdown(ctx context.Context) error {
	select {
	case <-s.done:
	case <-ctx.Done():
		return ctx.Err()
	}
	return s.dispatcher.Shutdown(ctx)
}

func (s *Scheduler) checkAndGenerate(now time.Time) {
	var configs []model.ReportConfig
	if err := s.db.Where("enabled = ?", true).Find(&configs).Error; err != nil {
		return
	}
	for _, cfg := range configs {
		if shouldGenerate(cfg, now) {
			var start time.Time
			if cfg.Period == "monthly" {
				start = now.AddDate(0, -1, 0)
			} else {
				start = now.AddDate(0, 0, -7)
			}
			if _, err := Generate(s.db, cfg, start, now); err != nil {
				log.Printf("定时报告生成失败（config=%d）: %v", cfg.ID, err)
			}
		}
	}
}

// shouldGenerate 简单 cron 匹配：解析 "分 时 * * 星期几" 格式。
// 标准 cron 解析可用 robfig/cron，此处用简单检查避免引入依赖。
func shouldGenerate(cfg model.ReportConfig, now time.Time) bool {
	parts := strings.Fields(cfg.Cron)
	if len(parts) != 5 {
		return false
	}
	minute := now.Minute()
	hour := now.Hour()
	weekday := int(now.Weekday()) // 0=Sunday
	dayOfMonth := now.Day()

	if !matchField(parts[0], minute) {
		return false
	}
	if !matchField(parts[1], hour) {
		return false
	}
	// parts[2] = day of month, parts[3] = month, parts[4] = day of week
	if parts[2] != "*" && !matchField(parts[2], dayOfMonth) {
		return false
	}
	if parts[3] != "*" {
		return false
	}
	if parts[4] != "*" && !matchField(parts[4], weekday) {
		return false
	}
	return true
}

func matchField(expr string, value int) bool {
	n, wildcard, ok := parseReportField(expr)
	return wildcard || (ok && n == value)
}

// parseReportField preserves the scheduler's numeric-prefix parsing, including
// tokens that are not valid standard cron fields.
func parseReportField(expr string) (value int, wildcard bool, ok bool) {
	if expr == "*" {
		return 0, true, true
	}
	var n int
	_, err := fmt.Sscanf(expr, "%d", &n)
	return n, false, err == nil
}

// reportDispatcher 跟踪所有 sendReport goroutine 的生命周期。
//
// Wave 2 (PR-C C1) 引入。原来 Generate() 直接 `go sendReport(...)` 导致：
//   - Scheduler.Shutdown 时 in-flight 通知被丢弃
//   - 进程退出时 SMTP/HTTP 半途中断
//
// 现在所有外发都通过 dispatcher.Dispatch：内部 wg.Add 并启动一个监听 ctx 的
// goroutine。Shutdown 取消 ctx 让循环看到 ctx.Err() 提前退出，然后 wg.Wait
// 等 goroutine 完成。
type reportDispatcher struct {
	wg     sync.WaitGroup
	ctx    context.Context
	cancel context.CancelFunc
}

func newReportDispatcher() *reportDispatcher {
	ctx, cancel := context.WithCancel(context.Background())
	return &reportDispatcher{ctx: ctx, cancel: cancel}
}

// Dispatch 启动一个跟踪计数的 sendReport goroutine。parentCtx 仅用于在它
// 比 dispatcher.ctx 更早结束时直接放弃；通常调用方传 context.Background()。
func (d *reportDispatcher) Dispatch(parentCtx context.Context, db *gorm.DB, cfg model.ReportConfig, report *model.Report) {
	if d == nil {
		return
	}
	d.wg.Add(1)
	go func() {
		defer d.wg.Done()
		// 合并 parentCtx 与 dispatcher.ctx：任一取消都让 sendReport 提前退出。
		ctx, cancel := context.WithCancel(d.ctx)
		defer cancel()
		if parentCtx != nil && parentCtx != context.Background() {
			go func() {
				select {
				case <-parentCtx.Done():
					cancel()
				case <-ctx.Done():
				}
			}()
		}
		sendReport(ctx, db, cfg, report)
	}()
}

// Shutdown 触发取消并等所有 in-flight 完成或 stopCtx 过期。
func (d *reportDispatcher) Shutdown(stopCtx context.Context) error {
	if d == nil {
		return nil
	}
	d.cancel()
	done := make(chan struct{})
	go func() {
		d.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-stopCtx.Done():
		return stopCtx.Err()
	}
}

// 全局 dispatcher 是 fallback，用于未被 Scheduler 接管的调用路径（例如 API
// GenerateNow 在 Scheduler 启动前发起）。同时也是测试默认值。
var (
	dispatcherMu      sync.RWMutex
	currentDispatcher = newReportDispatcher()
)

// getDispatcher 返回当前活跃的 dispatcher。Scheduler.Run 期间会把它换为
// Scheduler 的本地实例，让 Shutdown 能精确等到本次任务的所有通知完成。
func getDispatcher() *reportDispatcher {
	dispatcherMu.RLock()
	defer dispatcherMu.RUnlock()
	return currentDispatcher
}

// swapDispatcher 替换当前 dispatcher，返回旧的。Scheduler.Run 在启动时调用以
// 接管全局；Run 退出（Shutdown 等返回）后用 defer 恢复 prev。
func swapDispatcher(d *reportDispatcher) *reportDispatcher {
	dispatcherMu.Lock()
	defer dispatcherMu.Unlock()
	prev := currentDispatcher
	if d != nil {
		currentDispatcher = d
	}
	return prev
}
