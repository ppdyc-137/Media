package strm

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"mediasync/internal/store"
	"mediasync/internal/v115"
)

const pageSize115 = 1150

// SyncSummary 汇总单次同步目录扫描与生成结果。
type SyncSummary struct {
	RunID        uint
	SyncPath     store.SyncPath
	ScannedCount int
	AddedCount   int
	UpdatedCount int
	DeletedCount int
	SkippedCount int
}

// Changed 判断本次同步是否对本地 STRM 文件集合产生了实际增删改（用于决定是否触发 Emby 刷新）。
func (s SyncSummary) Changed() bool {
	return s.AddedCount > 0 || s.UpdatedCount > 0 || s.DeletedCount > 0
}

// Engine 执行 115 目录扫描、本地 STRM 生成、失效文件清理及账本持久化。
type Engine struct {
	store      *store.Store
	accountMgr *v115.AccountManager
}

// NewEngine 创建 STRM 同步引擎。
func NewEngine(st *store.Store, accountMgr *v115.AccountManager) *Engine {
	return &Engine{
		store:      st,
		accountMgr: accountMgr,
	}
}

type runLogger struct {
	lines []string
}

func (l *runLogger) Infof(format string, args ...any) {
	ts := time.Now().Format("15:04:05")
	l.lines = append(l.lines, fmt.Sprintf("[%s] INFO  %s", ts, fmt.Sprintf(format, args...)))
}

func (l *runLogger) Warnf(format string, args ...any) {
	ts := time.Now().Format("15:04:05")
	l.lines = append(l.lines, fmt.Sprintf("[%s] WARN  %s", ts, fmt.Sprintf(format, args...)))
}

func (l *runLogger) Errorf(format string, args ...any) {
	ts := time.Now().Format("15:04:05")
	l.lines = append(l.lines, fmt.Sprintf("[%s] ERROR %s", ts, fmt.Sprintf(format, args...)))
}

func (l *runLogger) String() string {
	return strings.Join(l.lines, "\n")
}

// RunSync 执行指定 SyncPath 的一次完整 STRM 同步。
func (e *Engine) RunSync(ctx context.Context, syncPathID uint, trigger string) (*SyncSummary, error) {
	sp, err := e.store.GetSyncPath(ctx, syncPathID)
	if err != nil {
		return nil, fmt.Errorf("读取同步目录失败: %w", err)
	}

	run := &store.SyncRun{
		SyncPathID:   sp.ID,
		SyncPathName: sp.Name,
		Trigger:      trigger,
		Status:       store.SyncStatusRunning,
		StartedAt:    time.Now().Unix(),
	}
	if err := e.store.CreateSyncRun(ctx, run); err != nil {
		return nil, fmt.Errorf("创建同步记录失败: %w", err)
	}

	logBuf := &runLogger{}
	logBuf.Infof("开始同步目录 [%s]: 115 CID=%s (%s) -> 本地=%s", sp.Name, sp.RemoteCID, sp.RemotePath, sp.LocalDir)

	summary, runErr := e.execute(ctx, sp, run, logBuf)
	run.FinishedAt = time.Now().Unix()
	run.Logs = logBuf.String()

	if runErr != nil {
		if ctx.Err() != nil {
			run.Status = store.SyncStatusCancelled
			run.ErrorMessage = "用户已停止同步任务"
			logBuf.Warnf("同步任务已取消")
		} else {
			run.Status = store.SyncStatusFailed
			run.ErrorMessage = runErr.Error()
			logBuf.Errorf("同步失败: %v", runErr)
		}
		run.Logs = logBuf.String()
		_ = e.store.UpdateSyncRun(context.Background(), run)
		return summary, runErr
	}

	run.Status = store.SyncStatusCompleted
	run.ScannedCount = summary.ScannedCount
	run.AddedCount = summary.AddedCount
	run.UpdatedCount = summary.UpdatedCount
	run.DeletedCount = summary.DeletedCount
	run.SkippedCount = summary.SkippedCount
	logBuf.Infof("同步完成: 扫描=%d, 新增=%d, 更新=%d, 清理=%d, 跳过=%d",
		summary.ScannedCount, summary.AddedCount, summary.UpdatedCount, summary.DeletedCount, summary.SkippedCount)
	run.Logs = logBuf.String()

	bgCtx := context.Background()
	_ = e.store.UpdateSyncRun(bgCtx, run)
	_ = e.store.TouchSyncPathLastSync(bgCtx, sp.ID, run.FinishedAt)
	return summary, nil
}

func (e *Engine) execute(
	ctx context.Context,
	sp *store.SyncPath,
	run *store.SyncRun,
	logBuf *runLogger,
) (*SyncSummary, error) {
	summary := &SyncSummary{
		RunID:    run.ID,
		SyncPath: *sp,
	}

	settings, err := e.store.GetSettings(ctx)
	if err != nil {
		return summary, fmt.Errorf("读取系统配置失败: %w", err)
	}
	if _, err := BuildStrmURL(settings.StrmBaseURL, "probe.mkv", "probe", "1"); err != nil {
		return summary, err
	}

	client, account, err := e.accountMgr.ClientForAccount(ctx, sp.AccountID)
	if err != nil {
		return summary, err
	}

	localRoot := filepath.Clean(sp.LocalDir)
	if err := os.MkdirAll(localRoot, 0o755); err != nil {
		return summary, fmt.Errorf("创建本地 STRM 目录失败: %w", err)
	}

	// 1. 先核验同步根目录在 115 中真实存在，避免目录被删或权限异常时误删本地全部 STRM。
	rootCID := strings.TrimSpace(sp.RemoteCID)
	if rootCID == "" {
		rootCID = "0"
	}
	rootDetail, err := client.GetDetailByCID(ctx, rootCID)
	if err != nil {
		return summary, fmt.Errorf("校验 115 同步根目录 (cid=%s) 失败: %w", rootCID, err)
	}
	if !rootDetail.IsDir {
		return summary, fmt.Errorf("115 目标 (cid=%s) 不是目录", rootCID)
	}
	logBuf.Infof("已确认 115 根目录: %s (cid=%s)", rootDetail.FullPath, rootCID)

	filter := NewFilter(sp.VideoExts, sp.MinSizeMB, sp.ExcludePatterns)

	// 2. 分页递归拉取根目录下全部文件（115 cur=0 模式单页最高 1150 条，请求开销极低）。
	var candidates []v115.FileEntry
	seenFileIDs := make(map[string]struct{})
	uniqueParentIDs := make(map[string]struct{})

	offset := 0
	for {
		if err := ctx.Err(); err != nil {
			return summary, err
		}
		page, err := client.ListFiles(ctx, rootCID, false, false, offset, pageSize115)
		if err != nil {
			return summary, fmt.Errorf("分页拉取 115 文件列表失败 (offset=%d): %w", offset, err)
		}
		if len(page.Items) == 0 {
			if offset < page.TotalCount && offset > 0 {
				return summary, fmt.Errorf("115 分页列表提前返回空页 (offset=%d, count=%d)，中止清理以保护本地文件", offset, page.TotalCount)
			}
			break
		}

		for _, item := range page.Items {
			if item.IsDir || item.FileID == "" {
				continue
			}
			if _, dup := seenFileIDs[item.FileID]; dup {
				continue
			}
			seenFileIDs[item.FileID] = struct{}{}
			summary.ScannedCount++

			if !filter.IsVideoExt(item.Name) {
				continue
			}
			if filter.TooSmall(item.Size) || filter.IsExcluded(item.Name) {
				summary.SkippedCount++
				continue
			}
			if strings.TrimSpace(item.PickCode) == "" {
				summary.SkippedCount++
				continue
			}
			candidates = append(candidates, item)
			if item.ParentID != "" && item.ParentID != rootCID {
				uniqueParentIDs[item.ParentID] = struct{}{}
			}
		}

		offset += len(page.Items)
		if len(page.Items) < pageSize115 || offset >= page.TotalCount {
			break
		}
	}
	logBuf.Infof("远端文件扫描结束: 总文件=%d, 候选视频=%d, 待解析父目录=%d",
		summary.ScannedCount, len(candidates), len(uniqueParentIDs))

	// 3. 解析候选视频的父目录相对路径，并复用祖先链缓存减少请求次数。
	relDirCache := map[string][]string{
		rootCID: {},
	}
	excludedDirs := make(map[string]bool)

	resolveRelComponents := func(pid string) ([]string, bool, error) {
		if pid == "" || pid == rootCID {
			return nil, false, nil
		}
		if excl, known := excludedDirs[pid]; known && excl {
			return nil, true, nil
		}
		if comps, ok := relDirCache[pid]; ok {
			return comps, false, nil
		}

		detail, err := client.GetDetailByCID(ctx, pid)
		if err != nil {
			return nil, false, fmt.Errorf("查询父目录 (cid=%s) 路径失败: %w", pid, err)
		}

		// 在面包屑中定位 rootCID，截取其后的相对子目录组件，同时顺带缓存整条路径上的所有中间目录。
		rootIdx := -1
		if rootCID == "0" {
			rootIdx = 0
		} else {
			for idx, crumb := range detail.Breadcrumbs {
				if crumb.CID == rootCID {
					rootIdx = idx
					break
				}
			}
		}
		if rootIdx < 0 {
			// 该目录不在 rootCID 子树内，安全跳过。
			excludedDirs[pid] = true
			return nil, true, nil
		}

		var rel []string
		hitExclude := false
		for i := rootIdx + 1; i < len(detail.Breadcrumbs); i++ {
			node := detail.Breadcrumbs[i]
			if filter.IsExcluded(node.Name) {
				hitExclude = true
			}
			rel = append(rel, node.Name)
			snapshot := make([]string, len(rel))
			copy(snapshot, rel)
			if hitExclude {
				excludedDirs[node.CID] = true
			} else {
				relDirCache[node.CID] = snapshot
			}
		}
		if hitExclude {
			excludedDirs[pid] = true
			return nil, true, nil
		}
		relDirCache[pid] = rel
		return rel, false, nil
	}

	for pid := range uniqueParentIDs {
		if err := ctx.Err(); err != nil {
			return summary, err
		}
		if _, _, err := resolveRelComponents(pid); err != nil {
			return summary, err
		}
	}

	// 4. 加载历史账本，计算新增、更新与待清理文件。
	existingLedger, err := e.store.ListSyncFilesByPath(ctx, sp.ID)
	if err != nil {
		return summary, fmt.Errorf("读取本地同步账本失败: %w", err)
	}
	ledgerByFileID := make(map[string]store.SyncFile, len(existingLedger))
	for _, lf := range existingLedger {
		ledgerByFileID[lf.FileID] = lf
	}

	activeLocalPaths := make(map[string]string, len(candidates)) // normalizedLocalPath -> fileID
	activeFileIDs := make(map[string]struct{}, len(candidates))
	toUpsert := make([]store.SyncFile, 0, len(candidates))
	touchedDirs := make(map[string]struct{})

	for _, item := range candidates {
		if err := ctx.Err(); err != nil {
			return summary, err
		}
		relComps, excluded, err := resolveRelComponents(item.ParentID)
		if err != nil {
			return summary, err
		}
		if excluded {
			summary.SkippedCount++
			continue
		}

		safeDirs := make([]string, 0, len(relComps)+2)
		safeDirs = append(safeDirs, localRoot)
		for _, comp := range relComps {
			safeDirs = append(safeDirs, SanitizeComponent(comp))
		}
		targetDir := filepath.Join(safeDirs...)
		strmFileName := ReplaceExtWithStrm(item.Name)
		localStrmPath := filepath.Join(targetDir, strmFileName)
		normPathKey := normalizeLocalKey(localStrmPath)

		if ownerFID, conflict := activeLocalPaths[normPathKey]; conflict && ownerFID != item.FileID {
			logBuf.Warnf("跳过同名冲突文件: %s (file_id=%s 与 %s 指向同一 STRM)", item.Name, item.FileID, ownerFID)
			summary.SkippedCount++
			continue
		}
		activeLocalPaths[normPathKey] = item.FileID
		activeFileIDs[item.FileID] = struct{}{}

		strmContent, err := BuildStrmURL(settings.StrmBaseURL, item.Name, item.PickCode, account.UserID)
		if err != nil {
			return summary, err
		}

		prev, hadPrev := ledgerByFileID[item.FileID]
		// 如果该文件在网盘内移动或改名，先标记旧位置的 STRM 待清理。
		if hadPrev && normalizeLocalKey(prev.LocalStrmPath) != normPathKey {
			if _, usedByOther := activeLocalPaths[normalizeLocalKey(prev.LocalStrmPath)]; !usedByOther {
				if removeFileIfExists(prev.LocalStrmPath) {
					touchedDirs[filepath.Dir(prev.LocalStrmPath)] = struct{}{}
				}
			}
		}

		created, modified, err := writeStrmIfChanged(localStrmPath, strmContent)
		if err != nil {
			return summary, fmt.Errorf("写入 STRM 文件失败 (%s): %w", localStrmPath, err)
		}
		if created {
			summary.AddedCount++
		} else if modified {
			summary.UpdatedCount++
		}

		remoteRelPath := "/" + item.Name
		if len(relComps) > 0 {
			remoteRelPath = "/" + strings.Join(relComps, "/") + "/" + item.Name
		}

		toUpsert = append(toUpsert, store.SyncFile{
			SyncPathID:    sp.ID,
			AccountID:     sp.AccountID,
			FileID:        item.FileID,
			ParentID:      item.ParentID,
			PickCode:      item.PickCode,
			RemoteName:    item.Name,
			RemotePath:    remoteRelPath,
			FileSize:      item.Size,
			Sha1:          item.Sha1,
			ModifiedAt:    item.ModifiedAt,
			LocalStrmPath: localStrmPath,
			UpdatedAt:     time.Now().Unix(),
		})
	}

	// 5. 扫描完整无误后：清理远端已删除的旧账本 STRM，以及本地目录下无账本归属的孤儿 .strm。
	var obsoleteLedgerIDs []uint
	for _, lf := range existingLedger {
		if _, stillAlive := activeFileIDs[lf.FileID]; stillAlive {
			continue
		}
		obsoleteLedgerIDs = append(obsoleteLedgerIDs, lf.ID)
		if _, claimed := activeLocalPaths[normalizeLocalKey(lf.LocalStrmPath)]; !claimed {
			if removeFileIfExists(lf.LocalStrmPath) {
				summary.DeletedCount++
				touchedDirs[filepath.Dir(lf.LocalStrmPath)] = struct{}{}
			}
		}
	}

	orphanDeleted, orphanDirs := cleanOrphanLocalStrms(localRoot, activeLocalPaths, filter)
	summary.DeletedCount += orphanDeleted
	for _, d := range orphanDirs {
		touchedDirs[d] = struct{}{}
	}

	if sp.CleanEmptyDirs && len(touchedDirs) > 0 {
		pruneEmptyDirs(localRoot, touchedDirs)
	}

	// 6. 持久化最新文件账本。
	if err := e.store.UpsertSyncFiles(ctx, toUpsert); err != nil {
		return summary, fmt.Errorf("更新同步文件账本失败: %w", err)
	}
	if err := e.store.DeleteSyncFilesByIDs(ctx, obsoleteLedgerIDs); err != nil {
		return summary, fmt.Errorf("清理过期同步文件账本失败: %w", err)
	}

	return summary, nil
}

// writeStrmIfChanged 仅在目标 .strm 不存在或内容有变化时原子写入磁盘，避免无谓刷新文件 mtime。
func writeStrmIfChanged(targetPath, content string) (created bool, updated bool, err error) {
	existing, readErr := os.ReadFile(targetPath)
	if readErr == nil {
		if strings.TrimSpace(string(existing)) == content {
			return false, false, nil
		}
		updated = true
	} else if os.IsNotExist(readErr) {
		created = true
	} else {
		return false, false, readErr
	}

	dir := filepath.Dir(targetPath)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return false, false, err
	}

	tmpFile, err := os.CreateTemp(dir, ".strm-*.tmp")
	if err != nil {
		return false, false, err
	}
	tmpPath := tmpFile.Name()
	if _, err := tmpFile.WriteString(content); err != nil {
		_ = tmpFile.Close()
		_ = os.Remove(tmpPath)
		return false, false, err
	}
	if err := tmpFile.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return false, false, err
	}
	if err := os.Rename(tmpPath, targetPath); err != nil {
		_ = os.Remove(tmpPath)
		return false, false, err
	}
	return created, updated, nil
}

func removeFileIfExists(p string) bool {
	if strings.TrimSpace(p) == "" {
		return false
	}
	if err := os.Remove(p); err == nil {
		return true
	}
	return false
}

func cleanOrphanLocalStrms(localRoot string, activeLocalPaths map[string]string, filter *Filter) (int, []string) {
	deleted := 0
	var dirs []string
	_ = filepath.WalkDir(localRoot, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			if p != localRoot && filter.IsExcluded(d.Name()) {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.EqualFold(filepath.Ext(d.Name()), ".strm") {
			return nil
		}
		if filter.IsExcluded(d.Name()) {
			return nil
		}
		if _, ok := activeLocalPaths[normalizeLocalKey(p)]; !ok {
			if removeFileIfExists(p) {
				deleted++
				dirs = append(dirs, filepath.Dir(p))
			}
		}
		return nil
	})
	return deleted, dirs
}

// pruneEmptyDirs 自底向上清理本轮删除文件后留下的空子目录（保留 localRoot 自身）。
func pruneEmptyDirs(localRoot string, candidateDirs map[string]struct{}) {
	cleanRoot := normalizeLocalKey(localRoot)
	all := make(map[string]struct{})
	for dir := range candidateDirs {
		cur := filepath.Clean(dir)
		for normalizeLocalKey(cur) != cleanRoot && strings.HasPrefix(normalizeLocalKey(cur), cleanRoot) {
			all[cur] = struct{}{}
			parent := filepath.Dir(cur)
			if parent == cur {
				break
			}
			cur = parent
		}
	}

	sorted := make([]string, 0, len(all))
	for d := range all {
		sorted = append(sorted, d)
	}
	sort.Slice(sorted, func(i, j int) bool {
		return len(sorted[i]) > len(sorted[j])
	})

	for _, dir := range sorted {
		entries, err := os.ReadDir(dir)
		if err == nil && len(entries) == 0 {
			_ = os.Remove(dir)
		}
	}
}

func normalizeLocalKey(p string) string {
	return strings.ToLower(filepath.Clean(p))
}
