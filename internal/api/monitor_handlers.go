package api

import (
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"strconv"
	"time"

	"github.com/go-chi/chi/v5"
	"gorm.io/gorm"

	"github.com/fuomag9/uptime-kabomba/internal/models"
	"github.com/fuomag9/uptime-kabomba/internal/monitor"
)

// minMonitorInterval is the lowest check interval (in seconds) allowed for
// most monitor types - low enough for responsive monitoring, high enough
// that a single account can't turn the executor into a tight-loop network
// scanner or DoS amplifier.
const minMonitorInterval = 10

// minPageChangeInterval is stricter: a page_change check holds a Chrome pool
// slot for the whole navigate+render+diff cycle, so a low interval starves
// the small, process-global pool for every other page_change monitor.
const minPageChangeInterval = 60

func minimumIntervalFor(monitorType string) int {
	if monitorType == "page_change" {
		return minPageChangeInterval
	}
	return minMonitorInterval
}

// MonitorExecutor interface for monitor execution
type MonitorExecutor interface {
	StartMonitor(m *monitor.Monitor)
	StopMonitor(monitorID int)
}

// MonitorWithStatus includes monitor data with its last heartbeat
type MonitorWithStatus struct {
	models.Monitor
	LastHeartbeat *models.Heartbeat `json:"last_heartbeat,omitempty"`
}

// HandleGetMonitors returns all monitors for the current user with their last heartbeat
func HandleGetMonitors(db *gorm.DB) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		user := r.Context().Value(userContextKey).(*models.User)

		var monitors []models.Monitor
		err := db.Where("user_id = ?", user.ID).
			Order("created_at DESC").
			Find(&monitors).Error

		if err != nil {
			http.Error(w, "Failed to fetch monitors", http.StatusInternalServerError)
			return
		}

		// AfterFind hook automatically unmarshals Config JSON

		monitorsWithStatus := make([]MonitorWithStatus, len(monitors))
		monitorIDs := make([]int, 0, len(monitors))
		for i, mon := range monitors {
			monitorsWithStatus[i] = MonitorWithStatus{
				Monitor: mon,
			}
			monitorIDs = append(monitorIDs, mon.ID)
		}

		if len(monitorIDs) > 0 {
			// Batched DISTINCT ON lookup hits (monitor_id, time DESC, id DESC) index once.
			var latestRows []models.Heartbeat
			if err := db.Raw(`
				SELECT DISTINCT ON (monitor_id) *
				FROM heartbeats
				WHERE monitor_id IN ?
				ORDER BY monitor_id, time DESC, id DESC
			`, monitorIDs).Scan(&latestRows).Error; err == nil {
				latestByMonitor := make(map[int]models.Heartbeat, len(latestRows))
				for _, hb := range latestRows {
					latestByMonitor[hb.MonitorID] = hb
				}
				for i, mon := range monitors {
					if hb, ok := latestByMonitor[mon.ID]; ok {
						monitorsWithStatus[i].LastHeartbeat = &hb
					}
				}
			}
		}

		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(monitorsWithStatus)
	}
}

// HandleGetMonitor returns a single monitor by ID
func HandleGetMonitor(db *gorm.DB) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		user := r.Context().Value(userContextKey).(*models.User)
		monitorID, err := strconv.Atoi(chi.URLParam(r, "id"))
		if err != nil {
			http.Error(w, "Invalid monitor ID", http.StatusBadRequest)
			return
		}

		var mon models.Monitor
		err = db.Where("id = ? AND user_id = ?", monitorID, user.ID).
			First(&mon).Error

		if err != nil {
			if err == gorm.ErrRecordNotFound {
				http.Error(w, "Monitor not found", http.StatusNotFound)
			} else {
				http.Error(w, "Failed to fetch monitor", http.StatusInternalServerError)
			}
			return
		}

		// AfterFind hook automatically unmarshals Config JSON

		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(mon)
	}
}

type monitorWriteRequest struct {
	Name           string                 `json:"name"`
	Type           string                 `json:"type"`
	URL            string                 `json:"url"`
	Interval       int                    `json:"interval"`
	Timeout        int                    `json:"timeout"`
	ResendInterval int                    `json:"resend_interval"`
	IPVersion      string                 `json:"ip_version"`
	Active         *bool                  `json:"active"`
	Config         map[string]interface{} `json:"config"`
}

// HandleCreateMonitor creates a new monitor
func HandleCreateMonitor(db *gorm.DB, executor MonitorExecutor) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		user := r.Context().Value(userContextKey).(*models.User)

		var req monitorWriteRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "Invalid request body", http.StatusBadRequest)
			return
		}

		// Explicit DTO mapping prevents mass assignment of id, user_id, or notifications_configured.
		mon := models.Monitor{
			UserID:         user.ID,
			Name:           req.Name,
			Type:           req.Type,
			URL:            req.URL,
			Interval:       req.Interval,
			Timeout:        req.Timeout,
			ResendInterval: req.ResendInterval,
			IPVersion:      req.IPVersion,
			Active:         true,
			Config:         req.Config,
			CreatedAt:      time.Now().UTC(),
			UpdatedAt:      time.Now().UTC(),
		}

		// Set defaults
		if mon.Interval == 0 {
			mon.Interval = 60
		}
		if mon.Timeout <= 0 {
			mon.Timeout = 30
		}
		if mon.IPVersion == "" {
			mon.IPVersion = "auto"
		}
		if mon.ResendInterval < 0 {
			mon.ResendInterval = 0
		}

		// Validate monitor type
		monitorType, ok := monitor.GetMonitorType(mon.Type)
		if !ok {
			http.Error(w, "Invalid monitor type", http.StatusBadRequest)
			return
		}

		if min := minimumIntervalFor(mon.Type); mon.Interval < min {
			http.Error(w, fmt.Sprintf("interval must be at least %d seconds for %s monitors", min, mon.Type), http.StatusBadRequest)
			return
		}

		// Convert to internal monitor type for validation and execution
		internalMon := &monitor.Monitor{
			Name:           mon.Name,
			Type:           mon.Type,
			URL:            mon.URL,
			Interval:       mon.Interval,
			Timeout:        mon.Timeout,
			ResendInterval: mon.ResendInterval,
			IPVersion:      mon.IPVersion,
			Config:         mon.Config,
		}

		// Validate configuration
		if err := monitorType.Validate(internalMon); err != nil {
			http.Error(w, "Validation failed: "+err.Error(), http.StatusBadRequest)
			return
		}

		// BeforeSave hook will automatically marshal Config to ConfigRaw

		// Insert into database
		err := db.Create(&mon).Error
		if err != nil {
			http.Error(w, "Failed to create monitor", http.StatusInternalServerError)
			return
		}

		// Start monitoring
		if executor != nil && mon.Active {
			internalMon.ID = mon.ID
			internalMon.UserID = mon.UserID
			internalMon.Active = mon.Active
			internalMon.CreatedAt = mon.CreatedAt
			internalMon.UpdatedAt = mon.UpdatedAt
			executor.StartMonitor(internalMon)
		}

		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		json.NewEncoder(w).Encode(mon)
	}
}

// HandleUpdateMonitor updates an existing monitor
func HandleUpdateMonitor(db *gorm.DB, executor MonitorExecutor) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		user := r.Context().Value(userContextKey).(*models.User)
		monitorID := chi.URLParam(r, "id")

		var req monitorWriteRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "Invalid request body", http.StatusBadRequest)
			return
		}

		// Parse monitor ID
		id, err := strconv.Atoi(monitorID)
		if err != nil {
			http.Error(w, "Invalid monitor ID", http.StatusBadRequest)
			return
		}

		// Load existing monitor to verify ownership and preserve omitted fields
		var existing models.Monitor
		if err := db.Where("id = ? AND user_id = ?", id, user.ID).First(&existing).Error; err != nil {
			if err == gorm.ErrRecordNotFound {
				http.Error(w, "Monitor not found", http.StatusNotFound)
			} else {
				http.Error(w, "Failed to fetch monitor", http.StatusInternalServerError)
			}
			return
		}

		active := existing.Active
		if req.Active != nil {
			active = *req.Active
		}
		timeout := req.Timeout
		if timeout <= 0 {
			timeout = existing.Timeout
			if timeout <= 0 {
				timeout = 30
			}
		}
		ipVersion := req.IPVersion
		if ipVersion == "" {
			ipVersion = existing.IPVersion
			if ipVersion == "" {
				ipVersion = "auto"
			}
		}
		resendInterval := req.ResendInterval
		if resendInterval < 0 {
			resendInterval = 0
		}
		cfg := req.Config
		if cfg == nil {
			cfg = existing.Config
		}

		mon := models.Monitor{
			ID:             id,
			UserID:         user.ID,
			Name:           req.Name,
			Type:           req.Type,
			URL:            req.URL,
			Interval:       req.Interval,
			Timeout:        timeout,
			ResendInterval: resendInterval,
			IPVersion:      ipVersion,
			Active:         active,
			Config:         cfg,
			ConfigRaw:      existing.ConfigRaw,
			CreatedAt:      existing.CreatedAt,
			UpdatedAt:      time.Now().UTC(),
		}

		// Validate monitor type
		monitorType, ok := monitor.GetMonitorType(mon.Type)
		if !ok {
			http.Error(w, "Invalid monitor type", http.StatusBadRequest)
			return
		}

		if min := minimumIntervalFor(mon.Type); mon.Interval < min {
			http.Error(w, fmt.Sprintf("interval must be at least %d seconds for %s monitors", min, mon.Type), http.StatusBadRequest)
			return
		}

		// Convert to internal monitor type for validation and execution
		internalMon := &monitor.Monitor{
			ID:             mon.ID,
			UserID:         user.ID,
			Name:           mon.Name,
			Type:           mon.Type,
			URL:            mon.URL,
			Interval:       mon.Interval,
			Timeout:        mon.Timeout,
			ResendInterval: mon.ResendInterval,
			IPVersion:      mon.IPVersion,
			Active:         mon.Active,
			Config:         mon.Config,
		}

		// Validate configuration
		if err := monitorType.Validate(internalMon); err != nil {
			http.Error(w, "Validation failed: "+err.Error(), http.StatusBadRequest)
			return
		}

		// Manually trigger BeforeSave to marshal Config to ConfigRaw
		// (Updates() with map doesn't call BeforeSave hook)
		if err := mon.BeforeSave(db); err != nil {
			http.Error(w, "Failed to marshal config: "+err.Error(), http.StatusInternalServerError)
			return
		}

		// Update database
		err = db.Model(&models.Monitor{}).
			Where("id = ? AND user_id = ?", mon.ID, user.ID).
			Updates(map[string]interface{}{
				"name":            mon.Name,
				"type":            mon.Type,
				"url":             mon.URL,
				"interval":        mon.Interval,
				"timeout":         mon.Timeout,
				"resend_interval": mon.ResendInterval,
				"ip_version":      mon.IPVersion,
				"active":          mon.Active,
				"config":          mon.ConfigRaw,
				"updated_at":      mon.UpdatedAt,
			}).Error

		if err != nil {
			http.Error(w, "Failed to update monitor", http.StatusInternalServerError)
			return
		}

		// Restart monitoring
		if executor != nil {
			executor.StopMonitor(mon.ID)
			if mon.Active {
				executor.StartMonitor(internalMon)
			}
		}

		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(mon)
	}
}

// HandleDeleteMonitor deletes a monitor
func HandleDeleteMonitor(db *gorm.DB, executor MonitorExecutor) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		user := r.Context().Value(userContextKey).(*models.User)
		monitorID := chi.URLParam(r, "id")

		// Parse monitor ID
		id, err := strconv.Atoi(monitorID)
		if err != nil {
			http.Error(w, "Invalid monitor ID", http.StatusBadRequest)
			return
		}

		// Delete with ownership check FIRST so callers cannot stop another
		// user's monitor via IDOR.
		result := db.Where("id = ? AND user_id = ?", id, user.ID).
			Delete(&models.Monitor{})

		if result.Error != nil {
			http.Error(w, "Failed to delete monitor", http.StatusInternalServerError)
			return
		}

		if result.RowsAffected == 0 {
			http.Error(w, "Monitor not found", http.StatusNotFound)
			return
		}

		// Only stop monitoring after ownership-verified deletion succeeded.
		if executor != nil {
			executor.StopMonitor(id)
		}

		w.WriteHeader(http.StatusNoContent)
	}
}

// maxHeartbeatsLimit caps how many heartbeat rows a single request can pull
// back, regardless of the requested limit/period/range.
const maxHeartbeatsLimit = 5000

// HandleGetHeartbeats returns heartbeats for a monitor with optional period filtering
func HandleGetHeartbeats(db *gorm.DB) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		user := r.Context().Value(userContextKey).(*models.User)
		monitorID, err := strconv.Atoi(chi.URLParam(r, "id"))
		if err != nil {
			http.Error(w, "Invalid monitor ID", http.StatusBadRequest)
			return
		}

		// Verify ownership before returning any heartbeat data. Return 404
		// (not 403) on both "doesn't exist" and "not yours" so this endpoint
		// can't be used to enumerate other tenants' monitor IDs.
		var owned int64
		if err := db.Model(&models.Monitor{}).
			Where("id = ? AND user_id = ?", monitorID, user.ID).
			Count(&owned).Error; err != nil {
			http.Error(w, "Failed to verify monitor", http.StatusInternalServerError)
			return
		}
		if owned == 0 {
			http.Error(w, "Monitor not found", http.StatusNotFound)
			return
		}

		// Get query params
		limitStr := r.URL.Query().Get("limit")
		period := r.URL.Query().Get("period")
		startTimeStr := r.URL.Query().Get("start_time")
		endTimeStr := r.URL.Query().Get("end_time")

		// Set default limit based on period
		limit := 100
		if limitStr != "" {
			if l, err := strconv.Atoi(limitStr); err == nil && l > 0 && l <= maxHeartbeatsLimit {
				limit = l
			} else if err == nil && l > maxHeartbeatsLimit {
				limit = maxHeartbeatsLimit
			}
		} else {
			var intervalSeconds int
			{
				var monitor models.Monitor
				if err := db.Select("interval").Where("id = ?", monitorID).First(&monitor).Error; err == nil {
					intervalSeconds = monitor.Interval
				}
			}

			// Default limits based on period or range and monitor interval
			if intervalSeconds > 0 {
				var duration time.Duration
				if period != "" {
					switch period {
					case "1h":
						duration = time.Hour
					case "3h":
						duration = 3 * time.Hour
					case "6h":
						duration = 6 * time.Hour
					case "24h":
						duration = 24 * time.Hour
					}
				} else if startTimeStr != "" && endTimeStr != "" {
					if startTime, err := time.Parse(time.RFC3339, startTimeStr); err == nil {
						if endTime, err := time.Parse(time.RFC3339, endTimeStr); err == nil && endTime.After(startTime) {
							duration = endTime.Sub(startTime)
						}
					}
				}

				if duration > 0 {
					estimated := int(math.Ceil(duration.Seconds() / float64(intervalSeconds)))
					estimated = int(float64(estimated) * 1.1) // small buffer for jitter
					estimated = min(estimated, maxHeartbeatsLimit)
					if estimated > limit {
						limit = estimated
					}
				}
			} else if period != "" {
				// Fallback limits when interval is unknown
				switch period {
				case "1h":
					limit = 100
				case "3h":
					limit = 300
				case "6h":
					limit = 600
				case "24h":
					limit = 2000
				}
			}
		}

		query := db.Where("monitor_id = ?", monitorID)

		// Apply time filtering based on period or custom range
		if period != "" {
			endTime := time.Now()
			var startTime time.Time

			switch period {
			case "1h":
				startTime = endTime.Add(-1 * time.Hour)
			case "3h":
				startTime = endTime.Add(-3 * time.Hour)
			case "6h":
				startTime = endTime.Add(-6 * time.Hour)
			case "24h":
				startTime = endTime.Add(-24 * time.Hour)
			default:
				startTime = endTime.Add(-24 * time.Hour) // Default to 24h
			}

			query = query.Where("time >= ? AND time <= ?", startTime, endTime)
		} else if startTimeStr != "" && endTimeStr != "" {
			// Custom date range
			startTime, err := time.Parse(time.RFC3339, startTimeStr)
			if err != nil {
				http.Error(w, "Invalid start_time format (use RFC3339)", http.StatusBadRequest)
				return
			}
			endTime, err := time.Parse(time.RFC3339, endTimeStr)
			if err != nil {
				http.Error(w, "Invalid end_time format (use RFC3339)", http.StatusBadRequest)
				return
			}
			query = query.Where("time >= ? AND time <= ?", startTime, endTime)
		}

		var heartbeats []monitor.Heartbeat
		err = query.Order("time DESC").
			Limit(limit).
			Find(&heartbeats).Error

		if err != nil {
			http.Error(w, "Failed to fetch heartbeats", http.StatusInternalServerError)
			return
		}

		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(heartbeats)
	}
}

// HandleGetMonitorNotifications returns all notifications linked to a specific monitor
func HandleGetMonitorNotifications(db *gorm.DB) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		user := r.Context().Value(userContextKey).(*models.User)
		monitorIDStr := chi.URLParam(r, "id")

		// Parse monitor ID
		monitorID, err := strconv.Atoi(monitorIDStr)
		if err != nil {
			http.Error(w, "Invalid monitor ID", http.StatusBadRequest)
			return
		}

		// Verify user owns monitor
		var mon models.Monitor
		err = db.Where("id = ? AND user_id = ?", monitorID, user.ID).First(&mon).Error
		if err != nil {
			if err == gorm.ErrRecordNotFound {
				http.Error(w, "Monitor not found", http.StatusNotFound)
			} else {
				http.Error(w, "Failed to fetch monitor", http.StatusInternalServerError)
			}
			return
		}

		// Get notifications linked to this monitor
		var notifications []models.Notification
		err = db.Table("notifications").
			Joins("INNER JOIN monitor_notifications ON monitor_notifications.notification_id = notifications.id").
			Where("monitor_notifications.monitor_id = ? AND notifications.user_id = ?", monitorID, user.ID).
			Find(&notifications).Error

		if err != nil {
			http.Error(w, "Failed to fetch notifications", http.StatusInternalServerError)
			return
		}

		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(notifications)
	}
}

// UpdateMonitorNotificationsRequest represents the request body for updating monitor notifications
type UpdateMonitorNotificationsRequest struct {
	NotificationIDs []int `json:"notification_ids"`
	UseDefaults     *bool `json:"use_defaults,omitempty"` // If true, use default notifications (notifications_configured = false)
}

// HandleUpdateMonitorNotifications replaces all notification associations for a monitor
func HandleUpdateMonitorNotifications(db *gorm.DB) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		user := r.Context().Value(userContextKey).(*models.User)
		monitorIDStr := chi.URLParam(r, "id")

		// Parse monitor ID
		monitorID, err := strconv.Atoi(monitorIDStr)
		if err != nil {
			http.Error(w, "Invalid monitor ID", http.StatusBadRequest)
			return
		}

		// Parse request body
		var req UpdateMonitorNotificationsRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "Invalid request body", http.StatusBadRequest)
			return
		}

		// Verify user owns monitor
		var mon models.Monitor
		err = db.Where("id = ? AND user_id = ?", monitorID, user.ID).First(&mon).Error
		if err != nil {
			if err == gorm.ErrRecordNotFound {
				http.Error(w, "Monitor not found", http.StatusNotFound)
			} else {
				http.Error(w, "Failed to fetch monitor", http.StatusInternalServerError)
			}
			return
		}

		// Deduplicate notification IDs before validation and insertion
		uniqueNotificationIDs := make([]int, 0, len(req.NotificationIDs))
		seenNotifs := make(map[int]struct{}, len(req.NotificationIDs))
		for _, nid := range req.NotificationIDs {
			if _, ok := seenNotifs[nid]; !ok {
				seenNotifs[nid] = struct{}{}
				uniqueNotificationIDs = append(uniqueNotificationIDs, nid)
			}
		}

		// Verify all notification IDs belong to user
		if len(uniqueNotificationIDs) > 0 {
			var count int64
			err = db.Model(&models.Notification{}).
				Where("id IN ? AND user_id = ?", uniqueNotificationIDs, user.ID).
				Count(&count).Error

			if err != nil {
				http.Error(w, "Failed to verify notifications", http.StatusInternalServerError)
				return
			}

			if int(count) != len(uniqueNotificationIDs) {
				http.Error(w, "One or more notification IDs are invalid", http.StatusBadRequest)
				return
			}
		}

		// Use transaction to replace associations
		err = db.Transaction(func(tx *gorm.DB) error {
			// Delete existing associations
			if err := tx.Exec("DELETE FROM monitor_notifications WHERE monitor_id = ?", monitorID).Error; err != nil {
				return err
			}

			// Check if we should use default notifications
			if req.UseDefaults != nil && *req.UseDefaults {
				// Use default notifications - set notifications_configured = false
				// This means the dispatcher will use all notifications marked as is_default
				if err := tx.Exec("UPDATE monitors SET notifications_configured = false WHERE id = ?", monitorID).Error; err != nil {
					return err
				}
			} else {
				// Insert new associations
				for _, notificationID := range uniqueNotificationIDs {
					if err := tx.Exec("INSERT INTO monitor_notifications (monitor_id, notification_id) VALUES (?, ?)", monitorID, notificationID).Error; err != nil {
						return err
					}
				}

				// Mark monitor as having explicit notification configuration
				if err := tx.Exec("UPDATE monitors SET notifications_configured = true WHERE id = ?", monitorID).Error; err != nil {
					return err
				}
			}

			return nil
		})

		if err != nil {
			http.Error(w, "Failed to update monitor notifications", http.StatusInternalServerError)
			return
		}

		// Return updated list of notifications
		var notifications []models.Notification
		if req.UseDefaults != nil && *req.UseDefaults {
			// Return default notifications when using defaults mode
			err = db.Where("user_id = ? AND is_default = ?", user.ID, true).Find(&notifications).Error
		} else {
			// Return explicitly linked notifications
			err = db.Table("notifications").
				Joins("INNER JOIN monitor_notifications ON monitor_notifications.notification_id = notifications.id").
				Where("monitor_notifications.monitor_id = ? AND notifications.user_id = ?", monitorID, user.ID).
				Find(&notifications).Error
		}

		if err != nil {
			http.Error(w, "Failed to fetch updated notifications", http.StatusInternalServerError)
			return
		}

		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(notifications)
	}
}
