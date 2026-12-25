package api

import (
	"crypto/subtle"
	"fmt"
	"net/http"
	"strings"
	"time"

	"gorm.io/gorm"

	"github.com/fuomag9/uptime-kabomba/internal/config"
	"github.com/fuomag9/uptime-kabomba/internal/models"
	"github.com/fuomag9/uptime-kabomba/internal/uptime"
)

// escapePrometheusLabel escapes special characters in Prometheus label values
func escapePrometheusLabel(s string) string {
	// Replace backslashes first, then quotes and newlines/CRs
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, `"`, `\"`)
	s = strings.ReplaceAll(s, "\r", "")
	s = strings.ReplaceAll(s, "\n", `\n`)
	return s
}

// HandlePrometheusMetrics exports metrics in Prometheus format
func HandlePrometheusMetrics(db *gorm.DB, cfg *config.Config) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if subtle.ConstantTimeCompare([]byte(r.Header.Get("X-Metrics-Token")), []byte(cfg.MetricsToken)) != 1 {
			http.Error(w, "Unauthorized", http.StatusUnauthorized)
			return
		}

		// Set content type for Prometheus
		w.Header().Set("Content-Type", "text/plain; version=0.0.4")

		// Get all monitors
		var monitors []struct {
			ID     int    `gorm:"column:id"`
			Name   string `gorm:"column:name"`
			Type   string `gorm:"column:type"`
			Active bool   `gorm:"column:active"`
			UserID int    `gorm:"column:user_id"`
		}

		if err := db.Model(&models.Monitor{}).
			Select("id, name, type, active, user_id").
			Find(&monitors).Error; err != nil {
			http.Error(w, "Failed to fetch monitors", http.StatusInternalServerError)
			return
		}

		// Batch latest heartbeats and 24h uptime stats to avoid 2N+1 queries
		latestByMonitor := make(map[int]models.Heartbeat, len(monitors))
		statsByMonitor := make(map[int]*uptime.UptimeStats, len(monitors))
		if len(monitors) > 0 {
			monitorIDs := make([]int, len(monitors))
			for i, m := range monitors {
				monitorIDs[i] = m.ID
			}

			var latestRows []models.Heartbeat
			if err := db.Raw(`
				SELECT DISTINCT ON (monitor_id) monitor_id, status, ping
				FROM heartbeats
				WHERE monitor_id IN ?
				ORDER BY monitor_id, time DESC, id DESC
			`, monitorIDs).Scan(&latestRows).Error; err == nil {
				for _, hb := range latestRows {
					latestByMonitor[hb.MonitorID] = hb
				}
			}

			endTime := time.Now().UTC()
			startTime := endTime.Add(-24 * time.Hour)
			type uptimeRow struct {
				MonitorID   int `gorm:"column:monitor_id"`
				TotalChecks int `gorm:"column:total_checks"`
				UpChecks    int `gorm:"column:up_checks"`
			}
			var uRows []uptimeRow
			if err := db.Raw(`
				SELECT
					monitor_id,
					COALESCE(SUM(CASE WHEN status IN (0, 1) THEN 1 ELSE 0 END), 0) AS total_checks,
					COALESCE(SUM(CASE WHEN status = 1 THEN 1 ELSE 0 END), 0) AS up_checks
				FROM heartbeats
				WHERE monitor_id IN ? AND time >= ? AND time <= ?
				GROUP BY monitor_id
			`, monitorIDs, startTime, endTime).Scan(&uRows).Error; err == nil {
				for _, row := range uRows {
					pct := 0.0
					if row.TotalChecks > 0 {
						pct = (float64(row.UpChecks) / float64(row.TotalChecks)) * 100
					}
					statsByMonitor[row.MonitorID] = &uptime.UptimeStats{
						MonitorID:        row.MonitorID,
						UptimePercentage: pct,
						TotalChecks:      row.TotalChecks,
						UpChecks:         row.UpChecks,
					}
				}
			}
		}

		// Precompute label strings once
		labelStrings := make([]string, len(monitors))
		for i, m := range monitors {
			labelStrings[i] = fmt.Sprintf(`monitor_id="%d",monitor_name="%s",monitor_type="%s",user_id="%d"`,
				m.ID, escapePrometheusLabel(m.Name), escapePrometheusLabel(m.Type), m.UserID)
		}

		// Emit samples grouped by metric family (strict Prometheus format)
		fmt.Fprintln(w, "# HELP uptime_monitor_up Monitor status (1 = up, 0 = down)")
		fmt.Fprintln(w, "# TYPE uptime_monitor_up gauge")
		for i, m := range monitors {
			status := 0
			if hb, ok := latestByMonitor[m.ID]; ok && hb.Status == 1 {
				status = 1
			}
			fmt.Fprintf(w, "uptime_monitor_up{%s} %d\n", labelStrings[i], status)
		}

		fmt.Fprintln(w, "# HELP uptime_monitor_ping_ms Monitor response time in milliseconds")
		fmt.Fprintln(w, "# TYPE uptime_monitor_ping_ms gauge")
		for i, m := range monitors {
			ping := 0
			if hb, ok := latestByMonitor[m.ID]; ok {
				ping = hb.Ping
			}
			fmt.Fprintf(w, "uptime_monitor_ping_ms{%s} %d\n", labelStrings[i], ping)
		}

		fmt.Fprintln(w, "# HELP uptime_monitor_uptime_percentage Monitor uptime percentage (24h)")
		fmt.Fprintln(w, "# TYPE uptime_monitor_uptime_percentage gauge")
		for i, m := range monitors {
			if stats, ok := statsByMonitor[m.ID]; ok {
				fmt.Fprintf(w, "uptime_monitor_uptime_percentage{%s} %.2f\n", labelStrings[i], stats.UptimePercentage)
			}
		}

		fmt.Fprintln(w, "# HELP uptime_monitor_total_checks Total number of checks (24h)")
		fmt.Fprintln(w, "# TYPE uptime_monitor_total_checks gauge")
		for i, m := range monitors {
			if stats, ok := statsByMonitor[m.ID]; ok {
				fmt.Fprintf(w, "uptime_monitor_total_checks{%s} %d\n", labelStrings[i], stats.TotalChecks)
			}
		}

		fmt.Fprintln(w, "# HELP uptime_monitor_active Monitor active status")
		fmt.Fprintln(w, "# TYPE uptime_monitor_active gauge")
		for i, m := range monitors {
			activeValue := 0
			if m.Active {
				activeValue = 1
			}
			fmt.Fprintf(w, "uptime_monitor_active{%s} %d\n", labelStrings[i], activeValue)
		}

		// System metrics
		fmt.Fprintln(w, "# HELP uptime_system_total_monitors Total number of monitors")
		fmt.Fprintln(w, "# TYPE uptime_system_total_monitors gauge")
		fmt.Fprintf(w, "uptime_system_total_monitors %d\n", len(monitors))

		activeCount := 0
		for _, m := range monitors {
			if m.Active {
				activeCount++
			}
		}
		fmt.Fprintln(w, "# HELP uptime_system_active_monitors Number of active monitors")
		fmt.Fprintln(w, "# TYPE uptime_system_active_monitors gauge")
		fmt.Fprintf(w, "uptime_system_active_monitors %d\n", activeCount)

		// Estimated heartbeat count from pg_class avoids full table scan per scrape
		var totalHeartbeats int64
		db.Raw("SELECT GREATEST(reltuples::bigint, 0) FROM pg_class WHERE relname = 'heartbeats'").Scan(&totalHeartbeats)
		fmt.Fprintln(w, "# HELP uptime_system_total_heartbeats Estimated total heartbeats recorded")
		fmt.Fprintln(w, "# TYPE uptime_system_total_heartbeats gauge")
		fmt.Fprintf(w, "uptime_system_total_heartbeats %d\n", totalHeartbeats)

		// Database size (PostgreSQL)
		var dbSize int64
		db.Raw("SELECT pg_database_size(current_database())").Scan(&dbSize)
		fmt.Fprintln(w, "# HELP uptime_system_database_size_bytes Database size in bytes")
		fmt.Fprintln(w, "# TYPE uptime_system_database_size_bytes gauge")
		fmt.Fprintf(w, "uptime_system_database_size_bytes %d\n", dbSize)

		// Timestamp
		fmt.Fprintln(w, "# HELP uptime_system_scrape_timestamp_seconds Unix timestamp of this scrape")
		fmt.Fprintln(w, "# TYPE uptime_system_scrape_timestamp_seconds gauge")
		fmt.Fprintf(w, "uptime_system_scrape_timestamp_seconds %d\n", time.Now().Unix())
	}
}
