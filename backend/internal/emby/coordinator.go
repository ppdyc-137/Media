package emby

import (
	"context"
	"log/slog"
	"strings"
	"sync"
	"time"

	"mediasync/internal/store"
)

const maxExtractionRetries = 3

// SyncBusyChecker 用于判断某个媒体库关联的 STRM 同步是否仍在写入文件。
type SyncBusyChecker interface {
	HasRunningSyncForLibrary(libraryID string) bool
}

type pendingRefresh struct {
	libraryID   string
	libraryName string
	dueAt       time.Time
}

type pollSession struct {
	libraryID     string
	libraryName   string
	startedAt     time.Time
	nextPollAt    time.Time
	attempts      int
	maxAttempts   int
	interval      time.Duration
	emptyStreak   int
	totalEnqueued int
}

// RuntimeStatus 暴露给前端展示 Emby 协调器实时活动状态。
type RuntimeStatus struct {
	PendingRefreshes  int    `json:"pending_refreshes"`
	ActivePolls       int    `json:"active_polls"`
	ScanningFull      bool   `json:"scanning_full"`
	LastRefreshAt     int64  `json:"last_refresh_at"`
	LastRefreshTarget string `json:"last_refresh_target"`
	LastRefreshError  string `json:"last_refresh_error"`
}

// Coordinator 统一编排：
// 1) STRM 同步完成后的滚动防抖媒体库刷新；
// 2) 刷新触发后的主动轮询检测新增缺失媒体流条目；
// 3) 可选 Emby Webhook (library.new) 即时入队与手动全库补提；
// 4) PlaybackInfo 媒体信息提取后台消费 worker。
type Coordinator struct {
	store       *store.Store
	busyChecker SyncBusyChecker

	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup

	mu                sync.Mutex
	refreshes         map[string]*pendingRefresh
	polls             map[string]*pollSession
	scanningFull      bool
	lastRefreshAt     int64
	lastRefreshTarget string
	lastRefreshError  string

	wakeCoordinator chan struct{}
	wakeExtractor   chan struct{}
}

// NewCoordinator 创建 Emby 联动协调器。
func NewCoordinator(st *store.Store, busyChecker SyncBusyChecker) *Coordinator {
	ctx, cancel := context.WithCancel(context.Background())
	return &Coordinator{
		store:           st,
		busyChecker:     busyChecker,
		ctx:             ctx,
		cancel:          cancel,
		refreshes:       make(map[string]*pendingRefresh),
		polls:           make(map[string]*pollSession),
		wakeCoordinator: make(chan struct{}, 1),
		wakeExtractor:   make(chan struct{}, 1),
	}
}

// Start 启动刷新/轮询循环与媒体信息提取队列消费 worker。
func (c *Coordinator) Start() {
	c.wg.Add(2)
	go c.coordinatorLoop()
	go c.extractorLoop()
	c.notifyExtractor()
}

// Stop 停止所有后台循环并等待正在进行的请求退出。
func (c *Coordinator) Stop() {
	c.cancel()
	c.wg.Wait()
}

// Status 返回协调器当前运行状态快照。
func (c *Coordinator) Status() RuntimeStatus {
	c.mu.Lock()
	defer c.mu.Unlock()
	return RuntimeStatus{
		PendingRefreshes:  len(c.refreshes),
		ActivePolls:       len(c.polls),
		ScanningFull:      c.scanningFull,
		LastRefreshAt:     c.lastRefreshAt,
		LastRefreshTarget: c.lastRefreshTarget,
		LastRefreshError:  c.lastRefreshError,
	}
}

// ScheduleRefresh 在 STRM 同步产生增删改后登记一次滚动防抖刷新任务。
func (c *Coordinator) ScheduleRefresh(libraryID, libraryName string) {
	settings, err := c.store.GetSettings(c.ctx)
	if err != nil || !settings.EmbyEnabled || !settings.RefreshAfterSync {
		return
	}
	if strings.TrimSpace(settings.EmbyURL) == "" || strings.TrimSpace(settings.EmbyAPIKey) == "" {
		return
	}

	key := strings.TrimSpace(libraryID)
	name := strings.TrimSpace(libraryName)
	if key == "" {
		key = "all"
		name = "全部媒体库"
	} else if name == "" {
		name = "媒体库 " + key
	}

	debounce := time.Duration(settings.RefreshDebounceSec) * time.Second
	if debounce < time.Second {
		debounce = 10 * time.Second
	}
	due := time.Now().Add(debounce)

	c.mu.Lock()
	// 如果已有全库刷新待执行，无需再排队单个子库；如果新来的是全库刷新，吸收已排队的子库。
	if key == "all" {
		clear(c.refreshes)
	} else if allTask, hasAll := c.refreshes["all"]; hasAll {
		allTask.dueAt = due
		c.mu.Unlock()
		c.notifyCoordinator()
		return
	}
	c.refreshes[key] = &pendingRefresh{
		libraryID:   key,
		libraryName: name,
		dueAt:       due,
	}
	c.mu.Unlock()

	slog.Info("已安排 Emby 防抖刷新任务", "target", name, "debounce_sec", int(debounce.Seconds()))
	c.notifyCoordinator()
}

// TriggerImmediateRefresh 供用户在 Web 界面手动立即请求一次 Emby 刷新（并按配置衔接轮询提取）。
func (c *Coordinator) TriggerImmediateRefresh(ctx context.Context, libraryID, libraryName string) error {
	settings, err := c.store.GetSettings(ctx)
	if err != nil {
		return err
	}
	client, err := NewClient(settings.EmbyURL, settings.EmbyAPIKey)
	if err != nil {
		return err
	}
	targetID := strings.TrimSpace(libraryID)
	targetName := strings.TrimSpace(libraryName)
	if targetID == "" {
		targetID = "all"
		targetName = "全部媒体库"
	}
	if err := client.RefreshLibrary(ctx, targetID); err != nil {
		c.recordRefreshOutcome(targetName, err)
		return err
	}
	c.recordRefreshOutcome(targetName, nil)
	if settings.AutoExtractMediaInfo && settings.PollAfterRefresh {
		c.schedulePollSession(targetID, targetName, settings)
	}
	return nil
}

// HandleWebhookItem 处理来自可选 Emby Webhook 的 library.new 事件，直接将新条目推入提取队列。
func (c *Coordinator) HandleWebhookItem(ctx context.Context, itemID, itemName, itemType, libraryID string) (bool, error) {
	settings, err := c.store.GetSettings(ctx)
	if err != nil {
		return false, err
	}
	if !settings.EmbyEnabled || !settings.AutoExtractMediaInfo {
		return false, nil
	}
	if !strings.EqualFold(itemType, "Movie") && !strings.EqualFold(itemType, "Episode") && !strings.EqualFold(itemType, "Video") {
		return false, nil
	}
	_, added, err := c.store.EnqueueMediaTask(ctx, itemID, itemName, itemType, libraryID, "webhook")
	if err == nil && added {
		c.notifyExtractor()
	}
	return added, err
}

// TriggerFullMissingScan 异步全量扫描 Emby 所有媒体库中缺少媒体流信息的条目并批量入队提取。
func (c *Coordinator) TriggerFullMissingScan() bool {
	c.mu.Lock()
	if c.scanningFull || c.ctx.Err() != nil {
		c.mu.Unlock()
		return false
	}
	c.scanningFull = true
	c.wg.Add(1)
	c.mu.Unlock()

	go func() {
		defer c.wg.Done()
		defer func() {
			c.mu.Lock()
			c.scanningFull = false
			c.mu.Unlock()
		}()

		settings, err := c.store.GetSettings(c.ctx)
		if err != nil || strings.TrimSpace(settings.EmbyURL) == "" || strings.TrimSpace(settings.EmbyAPIKey) == "" {
			return
		}
		client, err := NewClient(settings.EmbyURL, settings.EmbyAPIKey)
		if err != nil {
			return
		}

		items, err := client.ListMissingMediaInfo(c.ctx, "", time.Time{})
		if err != nil {
			slog.Warn("全库扫描缺失媒体信息的条目失败", "err", err)
			return
		}
		enqueued := 0
		for _, item := range items {
			if c.ctx.Err() != nil {
				return
			}
			if _, added, eErr := c.store.EnqueueMediaTask(c.ctx, item.ID, item.Name, item.Type, "", "manual"); eErr == nil && added {
				enqueued++
			}
		}
		slog.Info("全库缺失媒体信息扫描完成", "found_missing", len(items), "enqueued", enqueued)
		if enqueued > 0 {
			c.notifyExtractor()
		}
	}()
	return true
}

func (c *Coordinator) coordinatorLoop() {
	defer c.wg.Done()
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-c.ctx.Done():
			return
		case <-c.wakeCoordinator:
			c.processDueWork()
		case <-ticker.C:
			c.processDueWork()
		}
	}
}

func (c *Coordinator) processDueWork() {
	now := time.Now()

	// 1. 收集已到防抖时间的刷新任务
	var dueRefreshes []*pendingRefresh
	c.mu.Lock()
	for key, task := range c.refreshes {
		if now.Before(task.dueAt) {
			continue
		}
		libCheck := task.libraryID
		if libCheck == "all" {
			libCheck = ""
		}
		if c.busyChecker != nil && c.busyChecker.HasRunningSyncForLibrary(libCheck) {
			// 同库仍有 STRM 同步在运行，顺延 5 秒等待生成稳定。
			task.dueAt = now.Add(5 * time.Second)
			continue
		}
		dueRefreshes = append(dueRefreshes, task)
		delete(c.refreshes, key)
	}
	c.mu.Unlock()

	if len(dueRefreshes) > 0 {
		settings, err := c.store.GetSettings(c.ctx)
		if err == nil && settings.EmbyEnabled {
			if client, cErr := NewClient(settings.EmbyURL, settings.EmbyAPIKey); cErr == nil {
				for _, task := range dueRefreshes {
					if c.ctx.Err() != nil {
						return
					}
					rCtx, cancel := context.WithTimeout(c.ctx, 20*time.Second)
					err := client.RefreshLibrary(rCtx, task.libraryID)
					cancel()
					c.recordRefreshOutcome(task.libraryName, err)
					if err != nil {
						slog.Warn("触发 Emby 媒体库刷新失败", "target", task.libraryName, "err", err)
						continue
					}
					slog.Info("已触发 Emby 媒体库刷新", "target", task.libraryName)
					if settings.AutoExtractMediaInfo && settings.PollAfterRefresh {
						c.schedulePollSession(task.libraryID, task.libraryName, settings)
					}
				}
			}
		}
	}

	// 2. 处理到期的刷新后主动轮询会话（发现新入库条目并入队提取媒体流信息）
	var duePolls []*pollSession
	c.mu.Lock()
	for _, ps := range c.polls {
		if !now.Before(ps.nextPollAt) {
			duePolls = append(duePolls, ps)
		}
	}
	c.mu.Unlock()

	if len(duePolls) == 0 {
		return
	}

	settings, err := c.store.GetSettings(c.ctx)
	if err != nil || !settings.EmbyEnabled || !settings.AutoExtractMediaInfo {
		c.mu.Lock()
		clear(c.polls)
		c.mu.Unlock()
		return
	}
	client, err := NewClient(settings.EmbyURL, settings.EmbyAPIKey)
	if err != nil {
		return
	}

	for _, ps := range duePolls {
		if c.ctx.Err() != nil {
			return
		}
		pCtx, cancel := context.WithTimeout(c.ctx, 25*time.Second)
		items, pErr := client.ListMissingMediaInfo(pCtx, ps.libraryID, ps.startedAt)
		cancel()

		enqueuedThisRound := 0
		if pErr == nil {
			libID := ps.libraryID
			if libID == "all" {
				libID = ""
			}
			for _, item := range items {
				if _, added, eErr := c.store.EnqueueMediaTask(c.ctx, item.ID, item.Name, item.Type, libID, "poll"); eErr == nil && added {
					enqueuedThisRound++
				}
			}
		} else {
			slog.Warn("刷新后轮询 Emby 新增条目失败", "target", ps.libraryName, "err", pErr)
		}

		if enqueuedThisRound > 0 {
			slog.Info("主动轮询发现新入库待提取条目", "target", ps.libraryName, "enqueued", enqueuedThisRound)
			c.notifyExtractor()
		}

		c.mu.Lock()
		current, stillActive := c.polls[ps.libraryID]
		if stillActive && current == ps {
			ps.attempts++
			ps.totalEnqueued += enqueuedThisRound
			if len(items) == 0 {
				ps.emptyStreak++
			} else {
				ps.emptyStreak = 0
			}
			// 给 Emby 扫库留出前 2 轮缓冲期；若已入队过新条目且后续连续 2 轮无新缺失项，或已达最大轮次则提前收敛结束。
			settled := ps.attempts >= 3 && ps.totalEnqueued > 0 && ps.emptyStreak >= 2
			idleDone := ps.attempts >= 4 && ps.totalEnqueued == 0 && ps.emptyStreak >= 4
			if ps.attempts >= ps.maxAttempts || settled || idleDone {
				delete(c.polls, ps.libraryID)
				slog.Info("Emby 刷新后轮询会话结束", "target", ps.libraryName, "attempts", ps.attempts, "total_enqueued", ps.totalEnqueued)
			} else {
				ps.nextPollAt = time.Now().Add(ps.interval)
			}
		}
		c.mu.Unlock()
	}
}

func (c *Coordinator) schedulePollSession(libraryID, libraryName string, settings store.SystemSettings) {
	interval := time.Duration(settings.PollIntervalSec) * time.Second
	if interval < 5*time.Second {
		interval = 15 * time.Second
	}
	maxAttempts := settings.PollMaxAttempts
	if maxAttempts <= 0 {
		maxAttempts = 12
	}
	now := time.Now()

	c.mu.Lock()
	if existing, ok := c.polls[libraryID]; ok {
		// 延长已有轮询窗口
		existing.attempts = 0
		existing.emptyStreak = 0
		existing.maxAttempts = maxAttempts
		existing.interval = interval
		existing.nextPollAt = now.Add(interval / 2)
	} else {
		c.polls[libraryID] = &pollSession{
			libraryID:   libraryID,
			libraryName: libraryName,
			startedAt:   now,
			// 首次轮询在刷新请求发出 8 秒后启动，给 Emby 留出基础扫库入库时间。
			nextPollAt:  now.Add(8 * time.Second),
			maxAttempts: maxAttempts,
			interval:    interval,
		}
	}
	c.mu.Unlock()
	c.notifyCoordinator()
}

func (c *Coordinator) extractorLoop() {
	defer c.wg.Done()
	idleTicker := time.NewTicker(10 * time.Second)
	defer idleTicker.Stop()

	for {
		select {
		case <-c.ctx.Done():
			return
		case <-c.wakeExtractor:
			c.drainMediaTasks()
		case <-idleTicker.C:
			c.drainMediaTasks()
		}
	}
}

func (c *Coordinator) drainMediaTasks() {
	var cachedUserID string
	var cachedEmbyIdentity string

	for {
		if c.ctx.Err() != nil {
			return
		}
		settings, err := c.store.GetSettings(c.ctx)
		if err != nil || !settings.EmbyEnabled || strings.TrimSpace(settings.EmbyURL) == "" || strings.TrimSpace(settings.EmbyAPIKey) == "" {
			return
		}

		task, err := c.store.ClaimNextMediaTask(c.ctx)
		if err != nil || task == nil {
			return
		}

		client, err := NewClient(settings.EmbyURL, settings.EmbyAPIKey)
		if err != nil {
			_ = c.store.FailOrRetryMediaTask(c.ctx, task.ID, task.Attempts, maxExtractionRetries, err.Error())
			return
		}

		identity := settings.EmbyURL + "|" + settings.EmbyAPIKey
		if cachedUserID == "" || cachedEmbyIdentity != identity {
			uCtx, cancel := context.WithTimeout(c.ctx, 15*time.Second)
			uid, uErr := client.FindPlaybackUserID(uCtx)
			cancel()
			if uErr != nil {
				_ = c.store.FailOrRetryMediaTask(c.ctx, task.ID, task.Attempts, maxExtractionRetries, uErr.Error())
				time.Sleep(2 * time.Second)
				continue
			}
			cachedUserID = uid
			cachedEmbyIdentity = identity
		}

		eCtx, cancel := context.WithTimeout(c.ctx, 60*time.Second)
		codecInfo, eErr := client.ExtractMediaInfo(eCtx, task.EmbyItemID, cachedUserID)
		cancel()

		if eErr != nil {
			slog.Warn("提取 Emby 媒体流信息失败", "item_id", task.EmbyItemID, "name", task.ItemName, "attempt", task.Attempts, "err", eErr)
			_ = c.store.FailOrRetryMediaTask(c.ctx, task.ID, task.Attempts, maxExtractionRetries, eErr.Error())
			// 间隔 1.5 秒温和请求，避免连续触发 115 CDN 频控。
			select {
			case <-c.ctx.Done():
				return
			case <-time.After(1500 * time.Millisecond):
			}
			continue
		}

		_ = c.store.CompleteMediaTask(c.ctx, task.ID, codecInfo)
		slog.Info("Emby 媒体信息提取成功", "item_id", task.EmbyItemID, "name", task.ItemName, "codec", codecInfo)

		select {
		case <-c.ctx.Done():
			return
		case <-time.After(800 * time.Millisecond):
		}
	}
}

func (c *Coordinator) recordRefreshOutcome(target string, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.lastRefreshAt = time.Now().Unix()
	c.lastRefreshTarget = target
	if err != nil {
		c.lastRefreshError = err.Error()
	} else {
		c.lastRefreshError = ""
	}
}

func (c *Coordinator) notifyCoordinator() {
	select {
	case c.wakeCoordinator <- struct{}{}:
	default:
	}
}

// NotifyExtractor 唤醒媒体提取 worker（例如手动清空重入队后）。
func (c *Coordinator) NotifyExtractor() {
	c.notifyExtractor()
}

func (c *Coordinator) notifyExtractor() {
	select {
	case c.wakeExtractor <- struct{}{}:
	default:
	}
}
