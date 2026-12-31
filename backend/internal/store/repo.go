package store

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

var (
	ErrNotFound          = errors.New("记录不存在")
	ErrAccountInUse      = errors.New("该账号仍有关联的同步目录，请先删除关联目录")
	ErrTokenCASConflict  = errors.New("账号凭据已被并发更新")
	ErrDuplicateTask     = errors.New("相同的媒体提取任务已在队列中")
)

// --- 系统设置 ---

func (s *Store) GetSettings(ctx context.Context) (SystemSettings, error) {
	var cfg SystemSettings
	if err := s.db.WithContext(ctx).First(&cfg, 1).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			cfg = DefaultSystemSettings()
			return cfg, nil
		}
		return SystemSettings{}, err
	}
	cfg.Hydrate()
	return cfg, nil
}

func (s *Store) SaveSettings(ctx context.Context, cfg SystemSettings) (SystemSettings, error) {
	cfg.PrepareForSave()
	if err := s.db.WithContext(ctx).Save(&cfg).Error; err != nil {
		return SystemSettings{}, err
	}
	return cfg, nil
}

// --- 115 账号管理 ---

func (s *Store) ListAccounts(ctx context.Context) ([]Account, error) {
	var list []Account
	if err := s.db.WithContext(ctx).Order("id ASC").Find(&list).Error; err != nil {
		return nil, err
	}
	return list, nil
}

func (s *Store) GetAccount(ctx context.Context, id uint) (*Account, error) {
	var acc Account
	if err := s.db.WithContext(ctx).First(&acc, id).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	return &acc, nil
}

func (s *Store) GetAccountByUserID(ctx context.Context, userID string) (*Account, error) {
	userID = strings.TrimSpace(userID)
	if userID == "" {
		return nil, ErrNotFound
	}
	var acc Account
	if err := s.db.WithContext(ctx).Where("user_id = ?", userID).First(&acc).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	return &acc, nil
}

func (s *Store) FindAccountByPickCode(ctx context.Context, pickCode string) (*Account, error) {
	var sf SyncFile
	if err := s.db.WithContext(ctx).Where("pick_code = ?", pickCode).Order("id DESC").First(&sf).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	return s.GetAccount(ctx, sf.AccountID)
}

func (s *Store) CreateAccount(ctx context.Context, acc *Account) error {
	acc.Name = strings.TrimSpace(acc.Name)
	if acc.Status == "" {
		acc.Status = AccountStatusUnauthorized
	}
	return s.db.WithContext(ctx).Create(acc).Error
}

func (s *Store) UpdateAccountMeta(ctx context.Context, id uint, name, appID, appName string) (*Account, error) {
	updates := map[string]any{
		"name":       strings.TrimSpace(name),
		"updated_at": time.Now().Unix(),
	}
	if strings.TrimSpace(appID) != "" {
		updates["app_id"] = strings.TrimSpace(appID)
		updates["app_name"] = strings.TrimSpace(appName)
	}
	res := s.db.WithContext(ctx).Model(&Account{}).Where("id = ?", id).Updates(updates)
	if res.Error != nil {
		return nil, res.Error
	}
	if res.RowsAffected == 0 {
		return nil, ErrNotFound
	}
	return s.GetAccount(ctx, id)
}

// SaveAccountAuthorization 在扫码或手动导入验证通过后原子更新账号授权信息。
func (s *Store) SaveAccountAuthorization(
	ctx context.Context,
	id uint,
	appID, appName, userID, username, accessToken, refreshToken string,
	expiresAt int64,
) (*Account, error) {
	res := s.db.WithContext(ctx).Model(&Account{}).Where("id = ?", id).Updates(map[string]any{
		"app_id":           appID,
		"app_name":         appName,
		"user_id":          userID,
		"username":         username,
		"access_token":     accessToken,
		"refresh_token":    refreshToken,
		"token_expires_at": expiresAt,
		"status":           AccountStatusAuthorized,
		"last_error":       "",
		"updated_at":       time.Now().Unix(),
	})
	if res.Error != nil {
		return nil, res.Error
	}
	if res.RowsAffected == 0 {
		return nil, ErrNotFound
	}
	return s.GetAccount(ctx, id)
}

// UpdateTokenCAS 仅在当前数据库中的 refresh_token 仍等于 expectedRefreshToken 时写入轮换后的新凭据。
// 防止后台刷新覆盖用户刚刚重新扫码提交的新凭据。
func (s *Store) UpdateTokenCAS(
	ctx context.Context,
	id uint,
	expectedRefreshToken string,
	newAccessToken, newRefreshToken string,
	expiresAt int64,
) error {
	res := s.db.WithContext(ctx).Model(&Account{}).
		Where("id = ? AND refresh_token = ?", id, expectedRefreshToken).
		Updates(map[string]any{
			"access_token":     newAccessToken,
			"refresh_token":    newRefreshToken,
			"token_expires_at": expiresAt,
			"status":           AccountStatusAuthorized,
			"last_error":       "",
			"updated_at":       time.Now().Unix(),
		})
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return ErrTokenCASConflict
	}
	return nil
}

// MarkAccountTokenDeadCAS 仅在 refresh_token 明确永久失效且未被并发替换时将账号标记为过期。
func (s *Store) MarkAccountTokenDeadCAS(ctx context.Context, id uint, expectedRefreshToken, reason string) error {
	res := s.db.WithContext(ctx).Model(&Account{}).
		Where("id = ? AND refresh_token = ?", id, expectedRefreshToken).
		Updates(map[string]any{
			"access_token":     "",
			"refresh_token":    "",
			"token_expires_at": 0,
			"status":           AccountStatusExpired,
			"last_error":       reason,
			"updated_at":       time.Now().Unix(),
		})
	return res.Error
}

func (s *Store) RecordAccountError(ctx context.Context, id uint, reason string) error {
	return s.db.WithContext(ctx).Model(&Account{}).
		Where("id = ?", id).
		Updates(map[string]any{
			"last_error": reason,
			"updated_at": time.Now().Unix(),
		}).Error
}

func (s *Store) DeleteAccount(ctx context.Context, id uint) error {
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var pathCount int64
		if err := tx.Model(&SyncPath{}).Where("account_id = ?", id).Count(&pathCount).Error; err != nil {
			return err
		}
		if pathCount > 0 {
			return ErrAccountInUse
		}
		res := tx.Delete(&Account{}, id)
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			return ErrNotFound
		}
		return nil
	})
}

// --- 同步目录与文件账本 ---

func (s *Store) ListSyncPaths(ctx context.Context) ([]SyncPath, error) {
	var list []SyncPath
	if err := s.db.WithContext(ctx).Order("id ASC").Find(&list).Error; err != nil {
		return nil, err
	}
	for i := range list {
		list[i].Hydrate()
	}
	return list, nil
}

func (s *Store) GetSyncPath(ctx context.Context, id uint) (*SyncPath, error) {
	var item SyncPath
	if err := s.db.WithContext(ctx).First(&item, id).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	item.Hydrate()
	return &item, nil
}

func (s *Store) CreateSyncPath(ctx context.Context, item *SyncPath) error {
	item.PrepareForSave()
	return s.db.WithContext(ctx).Create(item).Error
}

func (s *Store) UpdateSyncPath(ctx context.Context, item *SyncPath) error {
	item.PrepareForSave()
	res := s.db.WithContext(ctx).Model(&SyncPath{}).Where("id = ?", item.ID).Updates(map[string]any{
		"name":              item.Name,
		"account_id":        item.AccountID,
		"remote_cid":        item.RemoteCID,
		"remote_path":       item.RemotePath,
		"local_dir":         item.LocalDir,
		"emby_library_id":   item.EmbyLibraryID,
		"emby_library_name": item.EmbyLibraryName,
		"video_exts":        item.VideoExtsJSON,
		"exclude_patterns":  item.ExcludeJSON,
		"min_size_mb":       item.MinSizeMB,
		"clean_empty_dirs":  item.CleanEmptyDirs,
		"cron_expr":         item.CronExpr,
		"cron_enabled":      item.CronEnabled,
		"updated_at":        time.Now().Unix(),
	})
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *Store) TouchSyncPathLastSync(ctx context.Context, id uint, ts int64) error {
	return s.db.WithContext(ctx).Model(&SyncPath{}).Where("id = ?", id).Update("last_sync_at", ts).Error
}

func (s *Store) DeleteSyncPath(ctx context.Context, id uint) error {
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Where("sync_path_id = ?", id).Delete(&SyncFile{}).Error; err != nil {
			return err
		}
		if err := tx.Where("sync_path_id = ?", id).Delete(&SyncRun{}).Error; err != nil {
			return err
		}
		res := tx.Delete(&SyncPath{}, id)
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			return ErrNotFound
		}
		return nil
	})
}

func (s *Store) ListSyncFilesByPath(ctx context.Context, syncPathID uint) ([]SyncFile, error) {
	var files []SyncFile
	if err := s.db.WithContext(ctx).Where("sync_path_id = ?", syncPathID).Find(&files).Error; err != nil {
		return nil, err
	}
	return files, nil
}

func (s *Store) UpsertSyncFiles(ctx context.Context, files []SyncFile) error {
	if len(files) == 0 {
		return nil
	}
	return s.db.WithContext(ctx).Clauses(clause.OnConflict{
		Columns: []clause.Column{{Name: "sync_path_id"}, {Name: "file_id"}},
		DoUpdates: clause.AssignmentColumns([]string{
			"account_id", "parent_id", "pick_code", "remote_name",
			"remote_path", "file_size", "sha1", "modified_at",
			"local_strm_path", "updated_at",
		}),
	}).CreateInBatches(&files, 200).Error
}

func (s *Store) DeleteSyncFilesByIDs(ctx context.Context, ids []uint) error {
	if len(ids) == 0 {
		return nil
	}
	return s.db.WithContext(ctx).Where("id IN ?", ids).Delete(&SyncFile{}).Error
}

// --- 同步运行记录 ---

func (s *Store) CreateSyncRun(ctx context.Context, run *SyncRun) error {
	return s.db.WithContext(ctx).Create(run).Error
}

func (s *Store) UpdateSyncRun(ctx context.Context, run *SyncRun) error {
	return s.db.WithContext(ctx).Save(run).Error
}

func (s *Store) ListSyncRuns(ctx context.Context, syncPathID uint, limit int) ([]SyncRun, error) {
	if limit <= 0 || limit > 200 {
		limit = 30
	}
	q := s.db.WithContext(ctx).Model(&SyncRun{}).
		Select("id, sync_path_id, sync_path_name, trigger, status, scanned_count, added_count, updated_count, deleted_count, skipped_count, error_message, started_at, finished_at")
	if syncPathID > 0 {
		q = q.Where("sync_path_id = ?", syncPathID)
	}
	var list []SyncRun
	if err := q.Order("id DESC").Limit(limit).Find(&list).Error; err != nil {
		return nil, err
	}
	return list, nil
}

func (s *Store) GetSyncRun(ctx context.Context, id uint) (*SyncRun, error) {
	var run SyncRun
	if err := s.db.WithContext(ctx).First(&run, id).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	return &run, nil
}

func (s *Store) ClearFinishedSyncRuns(ctx context.Context) error {
	return s.db.WithContext(ctx).Where("status <> ?", SyncStatusRunning).Delete(&SyncRun{}).Error
}

// --- Emby 媒体信息提取任务队列 ---

// EnqueueMediaTask 将缺失媒体信息的条目入队；若存在同 EmbyItemID 的 pending/running 任务则跳过。
func (s *Store) EnqueueMediaTask(ctx context.Context, itemID, itemName, itemType, libraryID, source string) (*MediaTask, bool, error) {
	itemID = strings.TrimSpace(itemID)
	if itemID == "" {
		return nil, false, fmt.Errorf("Emby 条目 ID 不能为空")
	}
	var created *MediaTask
	var added bool
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var count int64
		if err := tx.Model(&MediaTask{}).
			Where("emby_item_id = ? AND status IN ?", itemID, []string{MediaTaskPending, MediaTaskRunning}).
			Count(&count).Error; err != nil {
			return err
		}
		if count > 0 {
			return nil
		}
		task := &MediaTask{
			EmbyItemID: itemID,
			ItemName:   itemName,
			ItemType:   itemType,
			LibraryID:  libraryID,
			Source:     source,
			Status:     MediaTaskPending,
		}
		if err := tx.Create(task).Error; err != nil {
			return err
		}
		created = task
		added = true
		return nil
	})
	return created, added, err
}

// ClaimNextMediaTask 原子领取下一条待执行的媒体信息提取任务。
func (s *Store) ClaimNextMediaTask(ctx context.Context) (*MediaTask, error) {
	var claimed *MediaTask
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var task MediaTask
		if err := tx.Where("status = ?", MediaTaskPending).Order("id ASC").First(&task).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return nil
			}
			return err
		}
		now := time.Now().Unix()
		res := tx.Model(&MediaTask{}).
			Where("id = ? AND status = ?", task.ID, MediaTaskPending).
			Updates(map[string]any{
				"status":     MediaTaskRunning,
				"attempts":   task.Attempts + 1,
				"updated_at": now,
			})
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			return nil
		}
		task.Status = MediaTaskRunning
		task.Attempts++
		task.UpdatedAt = now
		claimed = &task
		return nil
	})
	return claimed, err
}

func (s *Store) CompleteMediaTask(ctx context.Context, id uint, codecInfo string) error {
	now := time.Now().Unix()
	return s.db.WithContext(ctx).Model(&MediaTask{}).Where("id = ?", id).Updates(map[string]any{
		"status":      MediaTaskCompleted,
		"codec_info":  codecInfo,
		"last_error":  "",
		"updated_at":  now,
		"finished_at": now,
	}).Error
}

func (s *Store) FailOrRetryMediaTask(ctx context.Context, id uint, attempts, maxAttempts int, reason string) error {
	now := time.Now().Unix()
	nextStatus := MediaTaskFailed
	finishedAt := now
	if attempts < maxAttempts {
		nextStatus = MediaTaskPending
		finishedAt = 0
	}
	return s.db.WithContext(ctx).Model(&MediaTask{}).Where("id = ?", id).Updates(map[string]any{
		"status":      nextStatus,
		"last_error":  reason,
		"updated_at":  now,
		"finished_at": finishedAt,
	}).Error
}

func (s *Store) ListMediaTasks(ctx context.Context, limit int) ([]MediaTask, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	var list []MediaTask
	if err := s.db.WithContext(ctx).Order("id DESC").Limit(limit).Find(&list).Error; err != nil {
		return nil, err
	}
	return list, nil
}

func (s *Store) ClearFinishedMediaTasks(ctx context.Context) error {
	return s.db.WithContext(ctx).
		Where("status IN ?", []string{MediaTaskCompleted, MediaTaskFailed}).
		Delete(&MediaTask{}).Error
}

func (s *Store) RetryFailedMediaTasks(ctx context.Context) (int64, error) {
	res := s.db.WithContext(ctx).Model(&MediaTask{}).
		Where("status = ?", MediaTaskFailed).
		Updates(map[string]any{
			"status":      MediaTaskPending,
			"attempts":    0,
			"last_error":  "",
			"finished_at": 0,
			"updated_at":  time.Now().Unix(),
		})
	return res.RowsAffected, res.Error
}

// DashboardStats 汇总首页概览统计。
type DashboardStats struct {
	AccountsCount       int64 `json:"accounts_count"`
	AuthorizedAccounts  int64 `json:"authorized_accounts"`
	SyncPathsCount      int64 `json:"sync_paths_count"`
	StrmFilesCount      int64 `json:"strm_files_count"`
	PendingMediaTasks   int64 `json:"pending_media_tasks"`
	CompletedMediaTasks int64 `json:"completed_media_tasks"`
	FailedMediaTasks    int64 `json:"failed_media_tasks"`
}

func (s *Store) GetDashboardStats(ctx context.Context) (DashboardStats, error) {
	var st DashboardStats
	if err := s.db.WithContext(ctx).Model(&Account{}).Count(&st.AccountsCount).Error; err != nil {
		return st, err
	}
	if err := s.db.WithContext(ctx).Model(&Account{}).Where("status = ?", AccountStatusAuthorized).Count(&st.AuthorizedAccounts).Error; err != nil {
		return st, err
	}
	if err := s.db.WithContext(ctx).Model(&SyncPath{}).Count(&st.SyncPathsCount).Error; err != nil {
		return st, err
	}
	if err := s.db.WithContext(ctx).Model(&SyncFile{}).Count(&st.StrmFilesCount).Error; err != nil {
		return st, err
	}
	if err := s.db.WithContext(ctx).Model(&MediaTask{}).
		Where("status IN ?", []string{MediaTaskPending, MediaTaskRunning}).
		Count(&st.PendingMediaTasks).Error; err != nil {
		return st, err
	}
	if err := s.db.WithContext(ctx).Model(&MediaTask{}).
		Where("status = ?", MediaTaskCompleted).
		Count(&st.CompletedMediaTasks).Error; err != nil {
		return st, err
	}
	if err := s.db.WithContext(ctx).Model(&MediaTask{}).
		Where("status = ?", MediaTaskFailed).
		Count(&st.FailedMediaTasks).Error; err != nil {
		return st, err
	}
	return st, nil
}
