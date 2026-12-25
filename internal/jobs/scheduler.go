package jobs

import (
	"log"
	"os"
	"path/filepath"
	"time"

	"github.com/robfig/cron/v3"
	"gorm.io/gorm"

	"github.com/fuomag9/uptime-kabomba/internal/models"
)

// Scheduler manages background jobs
type Scheduler struct {
	cron                  *cron.Cron
	db                    *gorm.DB
	screenshotStoragePath string
}

// NewScheduler creates a new job scheduler
func NewScheduler(db *gorm.DB, screenshotStoragePath string) *Scheduler {
	return &Scheduler{
		cron:                  cron.New(),
		db:                    db,
		screenshotStoragePath: screenshotStoragePath,
	}
}

// Start starts the scheduler
func (s *Scheduler) Start() {
	// Create stats aggregator
	aggregator := NewStatsAggregator(s.db)

	// Aggregate hourly statistics every hour at minute 5
	s.cron.AddFunc("5 * * * *", func() {
		aggregator.AggregateHourly()
	})

	// Aggregate daily statistics daily at 2:00 AM
	s.cron.AddFunc("0 2 * * *", func() {
		aggregator.AggregateDaily()
	})

	// Cleanup old heartbeats daily at 3:14 AM
	s.cron.AddFunc("14 3 * * *", func() {
		log.Println("Running cleanup job...")
		s.cleanupOldHeartbeats()
	})

	// Cleanup old aggregated stats (keep 1 year)
	s.cron.AddFunc("30 3 * * *", func() {
		log.Println("Running stats cleanup job...")
		s.cleanupOldStats()
	})

	// Cleanup old page change snapshots and screenshot files daily at 3:45 AM
	s.cron.AddFunc("45 3 * * *", func() {
		log.Println("Running page change snapshot cleanup job...")
		s.cleanupOldSnapshots()
	})

	// Cleanup expired refresh/revoked-access token rows daily at 4:00 AM
	s.cron.AddFunc("0 4 * * *", func() {
		log.Println("Running auth token cleanup job...")
		s.cleanupExpiredTokens()
	})

	s.cron.Start()
	log.Println("Job scheduler started")
}

// Stop stops the scheduler and waits for in-flight jobs to finish (bounded).
func (s *Scheduler) Stop() {
	ctx := s.cron.Stop()
	select {
	case <-ctx.Done():
	case <-time.After(15 * time.Second):
		log.Println("Timed out waiting for scheduled jobs to stop")
	}
	log.Println("Job scheduler stopped")
}

// cleanupOldHeartbeats removes old heartbeat data based on user settings
func (s *Scheduler) cleanupOldHeartbeats() {
	// Get all user settings
	var settings []models.UserSettings
	s.db.Find(&settings)

	// Create a map of user ID to retention days
	userRetention := make(map[int]int)
	for _, setting := range settings {
		userRetention[setting.UserID] = setting.HeartbeatRetentionDays
	}

	// Get all users with monitors
	var users []struct {
		UserID int
	}
	s.db.Model(&models.Monitor{}).Select("DISTINCT user_id").Scan(&users)

	totalCleaned := int64(0)

	for _, user := range users {
		// Get retention days for this user (default 90 if not configured)
		retentionDays := 90
		if days, ok := userRetention[user.UserID]; ok {
			retentionDays = days
		}

		// Get monitor IDs for this user
		var monitorIDs []int
		s.db.Model(&models.Monitor{}).
			Where("user_id = ?", user.UserID).
			Pluck("id", &monitorIDs)

		if len(monitorIDs) == 0 {
			continue
		}

		// Delete old heartbeats for these monitors
		cutoff := time.Now().UTC().AddDate(0, 0, -retentionDays)
		result := s.db.Exec(`
			DELETE FROM heartbeats
			WHERE important = false
			AND monitor_id IN ?
			AND time < ?
		`, monitorIDs, cutoff)
		if result.Error != nil {
			log.Printf("Failed to cleanup heartbeats for user %d: %v", user.UserID, result.Error)
			continue
		}

		if result.RowsAffected > 0 {
			log.Printf("User %d: Cleaned up %d heartbeats (retention: %d days)", user.UserID, result.RowsAffected, retentionDays)
			totalCleaned += result.RowsAffected
		}
	}

	log.Printf("Total heartbeats cleaned up: %d", totalCleaned)
}

// cleanupOldStats removes aggregated stats based on user settings
func (s *Scheduler) cleanupOldStats() {
	// Get all user settings
	var settings []models.UserSettings
	s.db.Find(&settings)

	// Create maps for user retention settings
	userHourlyRetention := make(map[int]int)
	userDailyRetention := make(map[int]int)
	for _, setting := range settings {
		userHourlyRetention[setting.UserID] = setting.HourlyStatRetentionDays
		userDailyRetention[setting.UserID] = setting.DailyStatRetentionDays
	}

	// Get all users with monitors
	var users []struct {
		UserID int
	}
	s.db.Model(&models.Monitor{}).Select("DISTINCT user_id").Scan(&users)

	totalHourlyCleaned := int64(0)
	totalDailyCleaned := int64(0)

	for _, user := range users {
		// Get retention days for this user (defaults: 365 hourly, 730 daily)
		hourlyRetention := 365
		if days, ok := userHourlyRetention[user.UserID]; ok {
			hourlyRetention = days
		}
		dailyRetention := 730
		if days, ok := userDailyRetention[user.UserID]; ok {
			dailyRetention = days
		}

		// Get monitor IDs for this user
		var monitorIDs []int
		s.db.Model(&models.Monitor{}).
			Where("user_id = ?", user.UserID).
			Pluck("id", &monitorIDs)

		if len(monitorIDs) == 0 {
			continue
		}

		// Delete old hourly stats
		hourlyCutoff := time.Now().UTC().AddDate(0, 0, -hourlyRetention)
		result := s.db.Exec(`
			DELETE FROM stat_hourly
			WHERE monitor_id IN ?
			AND timestamp < ?
		`, monitorIDs, hourlyCutoff)
		if result.Error != nil {
			log.Printf("Failed to cleanup hourly stats for user %d: %v", user.UserID, result.Error)
		} else if result.RowsAffected > 0 {
			log.Printf("User %d: Cleaned up %d hourly stats (retention: %d days)", user.UserID, result.RowsAffected, hourlyRetention)
			totalHourlyCleaned += result.RowsAffected
		}

		// Delete old daily stats
		dailyCutoff := time.Now().UTC().AddDate(0, 0, -dailyRetention)
		result = s.db.Exec(`
			DELETE FROM stat_daily
			WHERE monitor_id IN ?
			AND timestamp < ?
		`, monitorIDs, dailyCutoff)
		if result.Error != nil {
			log.Printf("Failed to cleanup daily stats for user %d: %v", user.UserID, result.Error)
		} else if result.RowsAffected > 0 {
			log.Printf("User %d: Cleaned up %d daily stats (retention: %d days)", user.UserID, result.RowsAffected, dailyRetention)
			totalDailyCleaned += result.RowsAffected
		}
	}

	log.Printf("Total stats cleaned up: %d hourly, %d daily", totalHourlyCleaned, totalDailyCleaned)
}

// cleanupOldSnapshots removes old page change snapshots and their screenshot files.
// Keeps the latest baseline per monitor and snapshots from the last 30 days.
func (s *Scheduler) cleanupOldSnapshots() {
	const retentionDays = 30

	// Get snapshot records older than retention period that are NOT baselines
	type snapshotRecord struct {
		ID             int
		MonitorID      int
		ScreenshotPath string
		DiffPath       string
	}

	var oldSnapshots []snapshotRecord
	cutoff := time.Now().UTC().AddDate(0, 0, -retentionDays)
	err := s.db.Table("page_change_snapshots").
		Select("id, monitor_id, screenshot_path, diff_path").
		Where("is_baseline = false AND created_at < ?", cutoff).
		Scan(&oldSnapshots).Error

	if err != nil {
		log.Printf("Failed to query old snapshots: %v", err)
		return
	}

	if len(oldSnapshots) == 0 {
		return
	}

	// Delete screenshot files from disk
	filesDeleted := 0
	for _, snap := range oldSnapshots {
		if snap.ScreenshotPath != "" {
			absPath := filepath.Join(s.screenshotStoragePath, snap.ScreenshotPath)
			if err := os.Remove(absPath); err == nil {
				filesDeleted++
			}
			// Also remove accompanying HTML file
			os.Remove(absPath + ".html")
		}
		if snap.DiffPath != "" {
			absPath := filepath.Join(s.screenshotStoragePath, snap.DiffPath)
			if err := os.Remove(absPath); err == nil {
				filesDeleted++
			}
		}
	}

	// Delete records from database
	ids := make([]int, len(oldSnapshots))
	for i, snap := range oldSnapshots {
		ids[i] = snap.ID
	}

	result := s.db.Exec("DELETE FROM page_change_snapshots WHERE id IN (?)", ids)
	if result.Error != nil {
		log.Printf("Failed to delete old snapshot records: %v", result.Error)
	} else {
		log.Printf("Cleaned up %d snapshot records and %d files", result.RowsAffected, filesDeleted)
	}
}

// cleanupExpiredTokens purges refresh_tokens and revoked_access_tokens rows
// past their expiry. Both tables exist purely to enforce revocation before a
// token's natural expiry - once expired, a token would be rejected anyway
// (JWTs on their own "exp" claim, refresh tokens on their own expires_at),
// so keeping the row around any longer only wastes space.
func (s *Scheduler) cleanupExpiredTokens() {
	refreshResult := s.db.Exec("DELETE FROM refresh_tokens WHERE expires_at < NOW()")
	if refreshResult.Error != nil {
		log.Printf("Failed to cleanup expired refresh tokens: %v", refreshResult.Error)
	} else if refreshResult.RowsAffected > 0 {
		log.Printf("Cleaned up %d expired refresh tokens", refreshResult.RowsAffected)
	}

	revokedResult := s.db.Exec("DELETE FROM revoked_access_tokens WHERE expires_at < NOW()")
	if revokedResult.Error != nil {
		log.Printf("Failed to cleanup expired revoked-access-token entries: %v", revokedResult.Error)
	} else if revokedResult.RowsAffected > 0 {
		log.Printf("Cleaned up %d expired revoked-access-token entries", revokedResult.RowsAffected)
	}

	// MCP OAuth 2.1 codes, access tokens, refresh tokens, and stale unused DCR clients.
	mcpCodesResult := s.db.Exec("DELETE FROM mcp_oauth_codes WHERE expires_at < NOW()")
	if mcpCodesResult.Error != nil {
		log.Printf("Failed to cleanup expired MCP OAuth codes: %v", mcpCodesResult.Error)
	} else if mcpCodesResult.RowsAffected > 0 {
		log.Printf("Cleaned up %d expired MCP OAuth codes", mcpCodesResult.RowsAffected)
	}

	mcpAccessResult := s.db.Exec("DELETE FROM mcp_oauth_access_tokens WHERE expires_at < NOW()")
	if mcpAccessResult.Error != nil {
		log.Printf("Failed to cleanup expired MCP OAuth access tokens: %v", mcpAccessResult.Error)
	} else if mcpAccessResult.RowsAffected > 0 {
		log.Printf("Cleaned up %d expired MCP OAuth access tokens", mcpAccessResult.RowsAffected)
	}

	mcpRefreshResult := s.db.Exec("DELETE FROM mcp_oauth_refresh_tokens WHERE expires_at < NOW()")
	if mcpRefreshResult.Error != nil {
		log.Printf("Failed to cleanup expired MCP OAuth refresh tokens: %v", mcpRefreshResult.Error)
	} else if mcpRefreshResult.RowsAffected > 0 {
		log.Printf("Cleaned up %d expired MCP OAuth refresh tokens", mcpRefreshResult.RowsAffected)
	}

	staleClientsResult := s.db.Exec(`
		DELETE FROM mcp_oauth_clients c
		WHERE c.created_at < NOW() - INTERVAL '30 days'
		  AND NOT EXISTS (SELECT 1 FROM mcp_oauth_codes WHERE client_id = c.client_id)
		  AND NOT EXISTS (SELECT 1 FROM mcp_oauth_access_tokens WHERE client_id = c.client_id)
		  AND NOT EXISTS (SELECT 1 FROM mcp_oauth_refresh_tokens WHERE client_id = c.client_id)
	`)
	if staleClientsResult.Error != nil {
		log.Printf("Failed to cleanup stale MCP OAuth clients: %v", staleClientsResult.Error)
	} else if staleClientsResult.RowsAffected > 0 {
		log.Printf("Cleaned up %d stale unused MCP OAuth clients", staleClientsResult.RowsAffected)
	}
}
