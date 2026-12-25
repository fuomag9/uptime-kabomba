package api

import (
	"encoding/json"
	"net/http"
	"strconv"
	"time"

	"github.com/go-chi/chi/v5"
	"gorm.io/gorm"

	"github.com/fuomag9/uptime-kabomba/internal/models"
	"github.com/fuomag9/uptime-kabomba/internal/uptime"
)

// HandleGetMonitorUptime returns uptime statistics for a monitor
func HandleGetMonitorUptime(db *gorm.DB) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		user := r.Context().Value(userContextKey).(*models.User)
		id, err := strconv.Atoi(chi.URLParam(r, "id"))
		if err != nil {
			http.Error(w, "Invalid monitor ID", http.StatusBadRequest)
			return
		}

		// Verify ownership
		var count int64
		if err := db.Model(&models.Monitor{}).
			Where("id = ? AND user_id = ?", id, user.ID).
			Count(&count).Error; err != nil {
			http.Error(w, "Failed to verify monitor", http.StatusInternalServerError)
			return
		}
		if count == 0 {
			http.Error(w, "Monitor not found", http.StatusNotFound)
			return
		}

		calculator := uptime.NewCalculator(db)

		// Get period from query param (default to 24h)
		period := r.URL.Query().Get("period")

		var stats *uptime.UptimeStats

		switch period {
		case "7d":
			stats, err = calculator.Calculate7DayUptime(id)
		case "30d":
			stats, err = calculator.Calculate30DayUptime(id)
		case "90d":
			stats, err = calculator.Calculate90DayUptime(id)
		default:
			stats, err = calculator.Calculate24HourUptime(id)
		}

		if err != nil {
			http.Error(w, "Failed to calculate uptime", http.StatusInternalServerError)
			return
		}

		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(stats)
	}
}

// HandleGetMonitorUptimeHistory returns daily uptime history for a monitor
func HandleGetMonitorUptimeHistory(db *gorm.DB) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		user := r.Context().Value(userContextKey).(*models.User)
		id, err := strconv.Atoi(chi.URLParam(r, "id"))
		if err != nil {
			http.Error(w, "Invalid monitor ID", http.StatusBadRequest)
			return
		}

		// Verify ownership
		var count int64
		if err := db.Model(&models.Monitor{}).
			Where("id = ? AND user_id = ?", id, user.ID).
			Count(&count).Error; err != nil {
			http.Error(w, "Failed to verify monitor", http.StatusInternalServerError)
			return
		}
		if count == 0 {
			http.Error(w, "Monitor not found", http.StatusNotFound)
			return
		}

		calculator := uptime.NewCalculator(db)

		// Get days from query param (default to 30)
		daysStr := r.URL.Query().Get("days")
		days := 30
		if daysStr != "" {
			if d, err := strconv.Atoi(daysStr); err == nil && d > 0 && d <= 365 {
				days = d
			}
		}

		history, err := calculator.GetDailyUptimeHistory(id, days)
		if err != nil {
			http.Error(w, "Failed to get uptime history", http.StatusInternalServerError)
			return
		}

		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(history)
	}
}

// HandleGetMonitorHourlyUptime returns hourly uptime for the last 24 hours
func HandleGetMonitorHourlyUptime(db *gorm.DB) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		user := r.Context().Value(userContextKey).(*models.User)
		id, err := strconv.Atoi(chi.URLParam(r, "id"))
		if err != nil {
			http.Error(w, "Invalid monitor ID", http.StatusBadRequest)
			return
		}

		// Verify ownership
		var count int64
		if err := db.Model(&models.Monitor{}).
			Where("id = ? AND user_id = ?", id, user.ID).
			Count(&count).Error; err != nil {
			http.Error(w, "Failed to verify monitor", http.StatusInternalServerError)
			return
		}
		if count == 0 {
			http.Error(w, "Monitor not found", http.StatusNotFound)
			return
		}

		calculator := uptime.NewCalculator(db)

		history, err := calculator.GetHourlyUptimeHistory(id)
		if err != nil {
			http.Error(w, "Failed to get hourly uptime", http.StatusInternalServerError)
			return
		}

		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(history)
	}
}

// HandleGetAllMonitorsUptime returns uptime for all active monitors owned by the current user
func HandleGetAllMonitorsUptime(db *gorm.DB) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		user := r.Context().Value(userContextKey).(*models.User)

		calculator := uptime.NewCalculator(db)

		// Get period from query param (default to 24h)
		period := r.URL.Query().Get("period")
		var duration time.Duration

		switch period {
		case "7d":
			duration = 7 * 24 * time.Hour
		case "30d":
			duration = 30 * 24 * time.Hour
		case "90d":
			duration = 90 * 24 * time.Hour
		default:
			duration = 24 * time.Hour
		}

		userStats, err := calculator.GetUptimeForUserMonitors(user.ID, duration)
		if err != nil {
			http.Error(w, "Failed to calculate uptime", http.StatusInternalServerError)
			return
		}

		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(userStats)
	}
}
