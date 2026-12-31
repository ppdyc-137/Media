package strm

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"

	"github.com/robfig/cron/v3"

	"mediasync/internal/store"
	"mediasync/internal/v115"
)

var ErrSyncAlreadyRunning = errors.New("该同步目录正在执行中")

// SyncChangedHook 在同步目录成功结束且本地 STRM 有新增、更新或删除时回调（用于触发 Emby 刷新）。
type SyncChangedHook func(summary SyncSummary)

// Scheduler 管理 STRM 同步任务的并发互斥执行、手动取消以及 Cron 定时计划（含 115 Token 定时续期）。
type Scheduler struct {
	store      *store.Store
	accountMgr *v115.AccountManager
	engine     *Engine
	onChanged  SyncChangedHook

	baseCtx    context.Context
	baseCancel context.CancelFunc

	mu          sync.Mutex
	running     map[uint]context.CancelFunc
	wg          sync.WaitGroup
	cronRunner  *cron.Cron
	syncEntries []cron.EntryID
}

// NewScheduler 创建同步与定时调度器。
func NewScheduler(
	st *store.Store,
	accountMgr *v115.AccountManager,
	engine *Engine,
	onChanged SyncChangedHook,
) *Scheduler {
	ctx, cancel := context.WithCancel(context.Background())
	c := cron.New()
	return &Scheduler{
		store:      st,
		accountMgr: accountMgr,
		engine:     engine,
		onChanged:  onChanged,
		baseCtx:    ctx,
		baseCancel: cancel,
		running:     make(map[uint]context.CancelFunc),
		cronRunner:  c,
	}
}

// Start 启动定时任务调度器（包含每 5 分钟一次的 115 Token 自动续期和所有已启用的 STRM 同步计划）。
func (s *Scheduler) Start(ctx context.Context) error {
	// 固定注册 115 访问凭证续期任务
	_, err := s.cronRunner.AddFunc("@every 5m", func() {
		s.accountMgr.RefreshExpiringTokens(s.baseCtx)
	})
	if err != nil {
		return fmt.Errorf("注册 115 Token 自动刷新定时任务失败: %w", err)
	}

	if err := s.ReloadCron(ctx); err != nil {
		slog.Warn("初始化加载 STRM 定时计划存在异常", "err", err)
	}
	s.cronRunner.Start()
	return nil
}

// Stop 优雅停止定时器和所有运行中的同步任务。
func (s *Scheduler) Stop() {
	stopCtx := s.cronRunner.Stop()
	<-stopCtx.Done()

	s.baseCancel()
	s.mu.Lock()
	for _, cancel := range s.running {
		cancel()
	}
	s.mu.Unlock()
	s.wg.Wait()
}

// ValidateCron 校验标准 5 段 Cron 或 @every/@daily 等描述符。
func ValidateCron(expr string) error {
	expr = strings.TrimSpace(expr)
	if expr == "" {
		return nil
	}
	parser := cron.NewParser(cron.Minute | cron.Hour | cron.Dom | cron.Month | cron.Dow | cron.Descriptor)
	_, err := parser.Parse(expr)
	return err
}

// ReloadCron 在系统全局 Cron 或同步目录定时配置保存后热重载定时计划。
func (s *Scheduler) ReloadCron(ctx context.Context) error {
	settings, err := s.store.GetSettings(ctx)
	if err != nil {
		return err
	}
	paths, err := s.store.ListSyncPaths(ctx)
	if err != nil {
		return err
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	for _, id := range s.syncEntries {
		s.cronRunner.Remove(id)
	}
	s.syncEntries = s.syncEntries[:0]

	if globalExpr := strings.TrimSpace(settings.GlobalCron); globalExpr != "" {
		entryID, err := s.cronRunner.AddFunc(globalExpr, func() {
			s.triggerGlobalCron()
		})
		if err != nil {
			return fmt.Errorf("无效的全局 Cron 表达式 %q: %w", globalExpr, err)
		}
		s.syncEntries = append(s.syncEntries, entryID)
	}

	for _, sp := range paths {
		customExpr := strings.TrimSpace(sp.CronExpr)
		if !sp.CronEnabled || customExpr == "" {
			continue
		}
		pathID := sp.ID
		entryID, err := s.cronRunner.AddFunc(customExpr, func() {
			if err := s.TriggerSync(pathID, "cron"); err != nil && !errors.Is(err, ErrSyncAlreadyRunning) {
				slog.Warn("定时启动同步目录失败", "sync_path_id", pathID, "err", err)
			}
		})
		if err != nil {
			slog.Warn("跳过无效的目录 Cron 表达式", "sync_path_id", sp.ID, "cron", customExpr, "err", err)
			continue
		}
		s.syncEntries = append(s.syncEntries, entryID)
	}
	return nil
}

func (s *Scheduler) triggerGlobalCron() {
	paths, err := s.store.ListSyncPaths(s.baseCtx)
	if err != nil {
		slog.Error("全局 Cron 读取同步目录失败", "err", err)
		return
	}
	for _, sp := range paths {
		// 全局与自定义互斥：开启了定时且未单独设置自定义 Cron 的目录跟随全局 Cron 执行。
		if !sp.CronEnabled || strings.TrimSpace(sp.CronExpr) != "" {
			continue
		}
		_ = s.TriggerSync(sp.ID, "cron")
	}
}

// TriggerSync 异步启动单个同步目录任务；若已在运行则返回 ErrSyncAlreadyRunning。
func (s *Scheduler) TriggerSync(syncPathID uint, trigger string) error {
	s.mu.Lock()
	if s.baseCtx.Err() != nil {
		s.mu.Unlock()
		return errors.New("服务正在停止")
	}
	if _, exists := s.running[syncPathID]; exists {
		s.mu.Unlock()
		return ErrSyncAlreadyRunning
	}
	runCtx, cancel := context.WithCancel(s.baseCtx)
	s.running[syncPathID] = cancel
	s.wg.Add(1)
	s.mu.Unlock()

	go func() {
		defer s.wg.Done()
		defer func() {
			s.mu.Lock()
			delete(s.running, syncPathID)
			s.mu.Unlock()
		}()

		summary, err := s.engine.RunSync(runCtx, syncPathID, trigger)
		if err != nil {
			slog.Warn("STRM 同步执行未成功结束", "sync_path_id", syncPathID, "trigger", trigger, "err", err)
			return
		}
		if summary != nil && summary.Changed() && s.onChanged != nil {
			s.onChanged(*summary)
		}
	}()
	return nil
}

// TriggerAll 异步启动全部保存的同步目录（跳过已在运行的目录），返回本次成功提交的数量。
func (s *Scheduler) TriggerAll(ctx context.Context) (int, error) {
	paths, err := s.store.ListSyncPaths(ctx)
	if err != nil {
		return 0, err
	}
	started := 0
	for _, sp := range paths {
		if err := s.TriggerSync(sp.ID, "manual"); err == nil {
			started++
		}
	}
	return started, nil
}

// StopSync 请求取消正在运行的同步目录任务。
func (s *Scheduler) StopSync(syncPathID uint) bool {
	s.mu.Lock()
	cancel, ok := s.running[syncPathID]
	s.mu.Unlock()
	if ok {
		cancel()
		return true
	}
	return false
}

// RunningPathIDs 返回当前正在执行同步的目录 ID 列表。
func (s *Scheduler) RunningPathIDs() []uint {
	s.mu.Lock()
	defer s.mu.Unlock()
	ids := make([]uint, 0, len(s.running))
	for id := range s.running {
		ids = append(ids, id)
	}
	return ids
}

// HasRunningSyncForLibrary 检查是否有绑定到指定 Emby 媒体库的同步目录仍处于运行中（供刷新防抖协调器等待稳定）。
func (s *Scheduler) HasRunningSyncForLibrary(libraryID string) bool {
	s.mu.Lock()
	runningIDs := make([]uint, 0, len(s.running))
	for id := range s.running {
		runningIDs = append(runningIDs, id)
	}
	s.mu.Unlock()

	if len(runningIDs) == 0 {
		return false
	}
	if libraryID == "" {
		return true
	}
	for _, id := range runningIDs {
		sp, err := s.store.GetSyncPath(context.Background(), id)
		if err != nil {
			continue
		}
		if sp.EmbyLibraryID == "" || sp.EmbyLibraryID == libraryID {
			return true
		}
	}
	return false
}
