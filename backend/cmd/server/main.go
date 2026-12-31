package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"mediasync/internal/api"
	"mediasync/internal/config"
	"mediasync/internal/emby"
	"mediasync/internal/proxy302"
	"mediasync/internal/store"
	"mediasync/internal/strm"
	"mediasync/internal/v115"
)

func main() {
	logger := slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{
		Level: slog.LevelInfo,
	}))
	slog.SetDefault(logger)

	cfg := config.Load()
	st, err := store.Open(cfg.DBPath())
	if err != nil {
		slog.Error("初始化数据库失败", "path", cfg.DBPath(), "err", err)
		os.Exit(1)
	}
	defer st.Close()

	linkResolver := v115.NewLinkResolver()
	accountMgr := v115.NewAccountManager(st, linkResolver)
	strmEngine := strm.NewEngine(st, accountMgr)

	var embyCoord *emby.Coordinator
	scheduler := strm.NewScheduler(st, accountMgr, strmEngine, func(summary strm.SyncSummary) {
		if embyCoord != nil {
			embyCoord.ScheduleRefresh(summary.SyncPath.EmbyLibraryID, summary.SyncPath.EmbyLibraryName)
		}
	})
	embyCoord = emby.NewCoordinator(st, scheduler)
	proxyMgr := proxy302.NewManager(st, accountMgr)

	ctx := context.Background()
	if err := scheduler.Start(ctx); err != nil {
		slog.Error("启动同步定时调度器失败", "err", err)
		os.Exit(1)
	}
	embyCoord.Start()

	if settings, sErr := st.GetSettings(ctx); sErr == nil && settings.Proxy302Enabled {
		if pErr := proxyMgr.Apply(settings); pErr != nil {
			slog.Warn("启动时应用 Emby 302 代理配置未就绪", "err", pErr)
		}
	}

	apiServer := api.NewServer(st, accountMgr, scheduler, embyCoord, proxyMgr, cfg.WebDistDir)
	httpSrv := &http.Server{
		Addr:              cfg.ListenAddr,
		Handler:           apiServer.Handler(),
		ReadHeaderTimeout: 15 * time.Second,
	}

	go func() {
		slog.Info("MediaSync 主服务已启动", "listen", cfg.ListenAddr, "db", cfg.DBPath())
		if err := httpSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			slog.Error("HTTP 主服务异常退出", "err", err)
			os.Exit(1)
		}
	}()

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	<-sigCh

	slog.Info("收到停止信号，正在优雅关闭服务...")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	_ = httpSrv.Shutdown(shutdownCtx)
	proxyMgr.Stop()
	embyCoord.Stop()
	scheduler.Stop()
	slog.Info("MediaSync 已安全退出")
}
