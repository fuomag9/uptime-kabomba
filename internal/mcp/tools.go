package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"strings"
	"time"

	"golang.org/x/crypto/bcrypt"
	"gorm.io/gorm"

	"github.com/fuomag9/uptime-kabomba/internal/cssutil"
	"github.com/fuomag9/uptime-kabomba/internal/models"
	"github.com/fuomag9/uptime-kabomba/internal/monitor"
	"github.com/fuomag9/uptime-kabomba/internal/notification"
	"github.com/fuomag9/uptime-kabomba/internal/uptime"
)

func readOnlyAnnotations(title string) *ToolAnnotations {
	return &ToolAnnotations{
		Title:           title,
		ReadOnlyHint:    boolPtr(true),
		DestructiveHint: boolPtr(false),
		IdempotentHint:  boolPtr(true),
		OpenWorldHint:   boolPtr(false),
	}
}

func writeAnnotations(title string, destructive, idempotent bool) *ToolAnnotations {
	return &ToolAnnotations{
		Title:           title,
		ReadOnlyHint:    boolPtr(false),
		DestructiveHint: boolPtr(destructive),
		IdempotentHint:  boolPtr(idempotent),
		OpenWorldHint:   boolPtr(false),
	}
}

func decodeArgs(raw json.RawMessage, dst any) error {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	return json.Unmarshal(raw, dst)
}

func objSchema(props map[string]any, required ...string) map[string]any {
	s := map[string]any{
		"type":       "object",
		"properties": props,
	}
	if len(required) > 0 {
		s["required"] = required
	}
	return s
}

func statusLabel(status int) string {
	switch status {
	case monitor.StatusDown:
		return "down"
	case monitor.StatusUp:
		return "up"
	case monitor.StatusPending:
		return "pending"
	case monitor.StatusMaintenance:
		return "maintenance"
	default:
		return "unknown"
	}
}

func (s *Server) registerTools() {
	// Monitors
	s.registerMonitorTools()
	// Heartbeats & Uptime
	s.registerTelemetryTools()
	// Notifications
	s.registerNotificationTools()
	// Status Pages & Incidents
	s.registerStatusPageTools()
}

type monitorWithStatus struct {
	models.Monitor
	LastHeartbeat *models.Heartbeat `json:"last_heartbeat,omitempty"`
}

func (s *Server) loadUserMonitorsWithStatus(userID int) ([]monitorWithStatus, error) {
	var monitors []models.Monitor
	if err := s.db.Where("user_id = ?", userID).Order("created_at DESC").Find(&monitors).Error; err != nil {
		return nil, err
	}
	out := make([]monitorWithStatus, len(monitors))
	ids := make([]int, len(monitors))
	for i, m := range monitors {
		out[i] = monitorWithStatus{Monitor: m}
		ids[i] = m.ID
	}
	if len(ids) > 0 {
		var latestRows []models.Heartbeat
		if err := s.db.Raw(`
			SELECT DISTINCT ON (monitor_id) *
			FROM heartbeats
			WHERE monitor_id IN ?
			ORDER BY monitor_id, time DESC, id DESC
		`, ids).Scan(&latestRows).Error; err == nil {
			byMon := make(map[int]models.Heartbeat, len(latestRows))
			for _, hb := range latestRows {
				byMon[hb.MonitorID] = hb
			}
			for i, m := range monitors {
				if hb, ok := byMon[m.ID]; ok {
					hbCopy := hb
					out[i].LastHeartbeat = &hbCopy
				}
			}
		}
	}
	return out, nil
}

func (s *Server) registerMonitorTools() {
	s.addTool(Tool{
		Name:        "list_monitors",
		Description: "List monitors belonging to the authenticated user with their latest heartbeat, optionally filtered by active state, monitor type, or current status.",
		InputSchema: objSchema(map[string]any{
			"active": map[string]any{"type": "boolean", "description": "Filter by active/paused state"},
			"type":   map[string]any{"type": "string", "description": "Filter by monitor type (e.g. http, tcp, ping, dns, docker, page_change)"},
			"status": map[string]any{"type": "string", "enum": []string{"up", "down", "pending", "maintenance"}, "description": "Filter by latest heartbeat status"},
		}),
		Annotations: readOnlyAnnotations("List Monitors"),
	}, ScopeRead, func(ctx context.Context, auth *AuthContext, raw json.RawMessage) (*CallToolResult, error) {
		var args struct {
			Active *bool  `json:"active"`
			Type   string `json:"type"`
			Status string `json:"status"`
		}
		if err := decodeArgs(raw, &args); err != nil {
			return nil, fmt.Errorf("invalid arguments: %w", err)
		}
		all, err := s.loadUserMonitorsWithStatus(auth.User.ID)
		if err != nil {
			return nil, fmt.Errorf("failed to fetch monitors")
		}
		filtered := make([]monitorWithStatus, 0, len(all))
		for _, item := range all {
			if args.Active != nil && item.Active != *args.Active {
				continue
			}
			if args.Type != "" && !strings.EqualFold(item.Type, args.Type) {
				continue
			}
			if args.Status != "" {
				if item.LastHeartbeat == nil || !strings.EqualFold(statusLabel(item.LastHeartbeat.Status), args.Status) {
					continue
				}
			}
			filtered = append(filtered, item)
		}
		return jsonResult(filtered)
	})

	s.addTool(Tool{
		Name:        "get_monitor",
		Description: "Get a single monitor by ID, including its latest heartbeat and 24-hour uptime statistics.",
		InputSchema: objSchema(map[string]any{
			"id": map[string]any{"type": "integer", "description": "Monitor ID"},
		}, "id"),
		Annotations: readOnlyAnnotations("Get Monitor"),
	}, ScopeRead, func(ctx context.Context, auth *AuthContext, raw json.RawMessage) (*CallToolResult, error) {
		var args struct {
			ID int `json:"id"`
		}
		if err := decodeArgs(raw, &args); err != nil || args.ID <= 0 {
			return nil, fmt.Errorf("valid monitor id is required")
		}
		var mon models.Monitor
		if err := s.db.Where("id = ? AND user_id = ?", args.ID, auth.User.ID).First(&mon).Error; err != nil {
			if err == gorm.ErrRecordNotFound {
				return nil, fmt.Errorf("monitor not found")
			}
			return nil, fmt.Errorf("failed to fetch monitor")
		}
		var lastHB *models.Heartbeat
		var hb models.Heartbeat
		if err := s.db.Where("monitor_id = ?", mon.ID).Order("time DESC, id DESC").First(&hb).Error; err == nil {
			lastHB = &hb
		}
		calc := uptime.NewCalculator(s.db)
		stats24h, _ := calc.Calculate24HourUptime(mon.ID)
		return jsonResult(map[string]any{
			"monitor":        mon,
			"last_heartbeat": lastHB,
			"uptime_24h":     stats24h,
		})
	})

	s.addTool(Tool{
		Name:        "create_monitor",
		Description: "Create a new monitor and start executing checks immediately if active.",
		InputSchema: objSchema(map[string]any{
			"name":            map[string]any{"type": "string", "description": "Display name for the monitor"},
			"type":            map[string]any{"type": "string", "description": "Monitor type: http, tcp, ping, dns, docker, page_change"},
			"url":             map[string]any{"type": "string", "description": "Target URL or host"},
			"interval":        map[string]any{"type": "integer", "description": "Check interval in seconds (default 60, min 10 or 60 for page_change)"},
			"timeout":         map[string]any{"type": "integer", "description": "Check timeout in seconds (default 30)"},
			"resend_interval": map[string]any{"type": "integer", "description": "0=once per outage, N=resend every N failures"},
			"ip_version":      map[string]any{"type": "string", "enum": []string{"auto", "ipv4", "ipv6"}, "description": "IP version preference"},
			"active":          map[string]any{"type": "boolean", "description": "Whether checks start immediately (default true)"},
			"config":          map[string]any{"type": "object", "description": "Monitor-type-specific configuration"},
		}, "name", "type", "url"),
		Annotations: writeAnnotations("Create Monitor", false, false),
	}, ScopeWrite, func(ctx context.Context, auth *AuthContext, raw json.RawMessage) (*CallToolResult, error) {
		var args struct {
			Name           string         `json:"name"`
			Type           string         `json:"type"`
			URL            string         `json:"url"`
			Interval       int            `json:"interval"`
			Timeout        int            `json:"timeout"`
			ResendInterval int            `json:"resend_interval"`
			IPVersion      string         `json:"ip_version"`
			Active         *bool          `json:"active"`
			Config         map[string]any `json:"config"`
		}
		if err := decodeArgs(raw, &args); err != nil {
			return nil, fmt.Errorf("invalid arguments: %w", err)
		}
		active := true
		if args.Active != nil {
			active = *args.Active
		}
		now := time.Now().UTC()
		mon := models.Monitor{
			UserID:         auth.User.ID,
			Name:           args.Name,
			Type:           args.Type,
			URL:            args.URL,
			Interval:       args.Interval,
			Timeout:        args.Timeout,
			ResendInterval: args.ResendInterval,
			IPVersion:      args.IPVersion,
			Active:         active,
			Config:         args.Config,
			CreatedAt:      now,
			UpdatedAt:      now,
		}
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
		mt, ok := monitor.GetMonitorType(mon.Type)
		if !ok {
			return nil, fmt.Errorf("invalid monitor type: %s", mon.Type)
		}
		if minInterval := monitor.MinIntervalFor(mon.Type); mon.Interval < minInterval {
			return nil, fmt.Errorf("interval must be at least %d seconds for %s monitors", minInterval, mon.Type)
		}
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
		if err := mt.Validate(internalMon); err != nil {
			return nil, fmt.Errorf("validation failed: %w", err)
		}
		if err := s.db.Create(&mon).Error; err != nil {
			return nil, fmt.Errorf("failed to create monitor")
		}
		if s.executor != nil && mon.Active {
			internalMon.ID = mon.ID
			internalMon.UserID = mon.UserID
			internalMon.Active = mon.Active
			internalMon.CreatedAt = mon.CreatedAt
			internalMon.UpdatedAt = mon.UpdatedAt
			s.executor.StartMonitor(internalMon)
		}
		return jsonResult(mon)
	})

	s.addTool(Tool{
		Name:        "update_monitor",
		Description: "Update an existing monitor. Omitted fields preserve their current values.",
		InputSchema: objSchema(map[string]any{
			"id":              map[string]any{"type": "integer", "description": "Monitor ID"},
			"name":            map[string]any{"type": "string"},
			"type":            map[string]any{"type": "string"},
			"url":             map[string]any{"type": "string"},
			"interval":        map[string]any{"type": "integer"},
			"timeout":         map[string]any{"type": "integer"},
			"resend_interval": map[string]any{"type": "integer"},
			"ip_version":      map[string]any{"type": "string", "enum": []string{"auto", "ipv4", "ipv6"}},
			"active":          map[string]any{"type": "boolean"},
			"config":          map[string]any{"type": "object"},
		}, "id"),
		Annotations: writeAnnotations("Update Monitor", false, true),
	}, ScopeWrite, func(ctx context.Context, auth *AuthContext, raw json.RawMessage) (*CallToolResult, error) {
		var args struct {
			ID             int            `json:"id"`
			Name           *string        `json:"name"`
			Type           *string        `json:"type"`
			URL            *string        `json:"url"`
			Interval       *int           `json:"interval"`
			Timeout        *int           `json:"timeout"`
			ResendInterval *int           `json:"resend_interval"`
			IPVersion      *string        `json:"ip_version"`
			Active         *bool          `json:"active"`
			Config         map[string]any `json:"config"`
		}
		if err := decodeArgs(raw, &args); err != nil || args.ID <= 0 {
			return nil, fmt.Errorf("valid monitor id is required")
		}
		var existing models.Monitor
		if err := s.db.Where("id = ? AND user_id = ?", args.ID, auth.User.ID).First(&existing).Error; err != nil {
			if err == gorm.ErrRecordNotFound {
				return nil, fmt.Errorf("monitor not found")
			}
			return nil, fmt.Errorf("failed to fetch monitor")
		}
		mon := existing
		if args.Name != nil {
			mon.Name = *args.Name
		}
		if args.Type != nil {
			mon.Type = *args.Type
		}
		if args.URL != nil {
			mon.URL = *args.URL
		}
		if args.Interval != nil {
			mon.Interval = *args.Interval
		}
		if args.Timeout != nil && *args.Timeout > 0 {
			mon.Timeout = *args.Timeout
		}
		if args.ResendInterval != nil {
			if *args.ResendInterval < 0 {
				mon.ResendInterval = 0
			} else {
				mon.ResendInterval = *args.ResendInterval
			}
		}
		if args.IPVersion != nil && *args.IPVersion != "" {
			mon.IPVersion = *args.IPVersion
		}
		if args.Active != nil {
			mon.Active = *args.Active
		}
		if args.Config != nil {
			mon.Config = args.Config
		}
		mon.UpdatedAt = time.Now().UTC()

		mt, ok := monitor.GetMonitorType(mon.Type)
		if !ok {
			return nil, fmt.Errorf("invalid monitor type: %s", mon.Type)
		}
		if minInterval := monitor.MinIntervalFor(mon.Type); mon.Interval < minInterval {
			return nil, fmt.Errorf("interval must be at least %d seconds for %s monitors", minInterval, mon.Type)
		}
		internalMon := &monitor.Monitor{
			ID:             mon.ID,
			UserID:         mon.UserID,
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
		if err := mt.Validate(internalMon); err != nil {
			return nil, fmt.Errorf("validation failed: %w", err)
		}
		if err := mon.BeforeSave(s.db); err != nil {
			return nil, fmt.Errorf("failed to serialize monitor config")
		}
		err := s.db.Model(&models.Monitor{}).
			Where("id = ? AND user_id = ?", mon.ID, auth.User.ID).
			Updates(map[string]any{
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
			return nil, fmt.Errorf("failed to update monitor")
		}
		if s.executor != nil {
			s.executor.StopMonitor(mon.ID)
			if mon.Active {
				s.executor.StartMonitor(internalMon)
			}
		}
		return jsonResult(mon)
	})

	s.addTool(Tool{
		Name:        "delete_monitor",
		Description: "Permanently delete a monitor and stop its checks.",
		InputSchema: objSchema(map[string]any{
			"id": map[string]any{"type": "integer", "description": "Monitor ID"},
		}, "id"),
		Annotations: writeAnnotations("Delete Monitor", true, false),
	}, ScopeWrite, func(ctx context.Context, auth *AuthContext, raw json.RawMessage) (*CallToolResult, error) {
		var args struct {
			ID int `json:"id"`
		}
		if err := decodeArgs(raw, &args); err != nil || args.ID <= 0 {
			return nil, fmt.Errorf("valid monitor id is required")
		}
		res := s.db.Where("id = ? AND user_id = ?", args.ID, auth.User.ID).Delete(&models.Monitor{})
		if res.Error != nil {
			return nil, fmt.Errorf("failed to delete monitor")
		}
		if res.RowsAffected == 0 {
			return nil, fmt.Errorf("monitor not found")
		}
		if s.executor != nil {
			s.executor.StopMonitor(args.ID)
		}
		return jsonResult(map[string]any{"deleted": true, "id": args.ID})
	})

	s.addTool(Tool{
		Name:        "pause_resume_monitor",
		Description: "Pause (active=false) or resume (active=true) a monitor.",
		InputSchema: objSchema(map[string]any{
			"id":     map[string]any{"type": "integer", "description": "Monitor ID"},
			"active": map[string]any{"type": "boolean", "description": "true to resume, false to pause"},
		}, "id", "active"),
		Annotations: writeAnnotations("Pause or Resume Monitor", false, true),
	}, ScopeWrite, func(ctx context.Context, auth *AuthContext, raw json.RawMessage) (*CallToolResult, error) {
		var args struct {
			ID     int   `json:"id"`
			Active *bool `json:"active"`
		}
		if err := decodeArgs(raw, &args); err != nil || args.ID <= 0 || args.Active == nil {
			return nil, fmt.Errorf("id and active are required")
		}
		var mon models.Monitor
		if err := s.db.Where("id = ? AND user_id = ?", args.ID, auth.User.ID).First(&mon).Error; err != nil {
			if err == gorm.ErrRecordNotFound {
				return nil, fmt.Errorf("monitor not found")
			}
			return nil, fmt.Errorf("failed to fetch monitor")
		}
		now := time.Now().UTC()
		if err := s.db.Model(&models.Monitor{}).
			Where("id = ? AND user_id = ?", mon.ID, auth.User.ID).
			Updates(map[string]any{"active": *args.Active, "updated_at": now}).Error; err != nil {
			return nil, fmt.Errorf("failed to update monitor")
		}
		mon.Active = *args.Active
		mon.UpdatedAt = now
		if s.executor != nil {
			s.executor.StopMonitor(mon.ID)
			if mon.Active {
				s.executor.StartMonitor(&monitor.Monitor{
					ID:             mon.ID,
					UserID:         mon.UserID,
					Name:           mon.Name,
					Type:           mon.Type,
					URL:            mon.URL,
					Interval:       mon.Interval,
					Timeout:        mon.Timeout,
					ResendInterval: mon.ResendInterval,
					IPVersion:      mon.IPVersion,
					Active:         mon.Active,
					Config:         mon.Config,
				})
			}
		}
		return jsonResult(mon)
	})
}

func (s *Server) ensureMonitorOwned(userID, monitorID int) error {
	var count int64
	if err := s.db.Model(&models.Monitor{}).Where("id = ? AND user_id = ?", monitorID, userID).Count(&count).Error; err != nil {
		return fmt.Errorf("failed to verify monitor")
	}
	if count == 0 {
		return fmt.Errorf("monitor not found")
	}
	return nil
}

func (s *Server) registerTelemetryTools() {
	s.addTool(Tool{
		Name:        "get_heartbeats",
		Description: "Fetch recent heartbeat check results for a monitor.",
		InputSchema: objSchema(map[string]any{
			"monitor_id": map[string]any{"type": "integer", "description": "Monitor ID"},
			"period":     map[string]any{"type": "string", "enum": []string{"1h", "3h", "6h", "24h"}, "description": "Relative time window"},
			"start_time": map[string]any{"type": "string", "description": "Custom start time (RFC3339)"},
			"end_time":   map[string]any{"type": "string", "description": "Custom end time (RFC3339)"},
			"limit":      map[string]any{"type": "integer", "description": "Max rows to return (default 50, max 500)"},
		}, "monitor_id"),
		Annotations: readOnlyAnnotations("Get Heartbeats"),
	}, ScopeRead, func(ctx context.Context, auth *AuthContext, raw json.RawMessage) (*CallToolResult, error) {
		var args struct {
			MonitorID int    `json:"monitor_id"`
			Period    string `json:"period"`
			StartTime string `json:"start_time"`
			EndTime   string `json:"end_time"`
			Limit     int    `json:"limit"`
		}
		if err := decodeArgs(raw, &args); err != nil || args.MonitorID <= 0 {
			return nil, fmt.Errorf("valid monitor_id is required")
		}
		if err := s.ensureMonitorOwned(auth.User.ID, args.MonitorID); err != nil {
			return nil, err
		}
		limit := args.Limit
		if limit <= 0 {
			limit = 50
		}
		if limit > 500 {
			limit = 500
		}
		q := s.db.Where("monitor_id = ?", args.MonitorID)
		if args.Period != "" {
			end := time.Now().UTC()
			var start time.Time
			switch args.Period {
			case "1h":
				start = end.Add(-1 * time.Hour)
			case "3h":
				start = end.Add(-3 * time.Hour)
			case "6h":
				start = end.Add(-6 * time.Hour)
			case "24h":
				start = end.Add(-24 * time.Hour)
			default:
				return nil, fmt.Errorf("invalid period: use 1h, 3h, 6h, or 24h")
			}
			q = q.Where("time >= ? AND time <= ?", start, end)
		} else if args.StartTime != "" && args.EndTime != "" {
			start, err := time.Parse(time.RFC3339, args.StartTime)
			if err != nil {
				return nil, fmt.Errorf("invalid start_time (use RFC3339)")
			}
			end, err := time.Parse(time.RFC3339, args.EndTime)
			if err != nil {
				return nil, fmt.Errorf("invalid end_time (use RFC3339)")
			}
			q = q.Where("time >= ? AND time <= ?", start, end)
		}
		var heartbeats []models.Heartbeat
		if err := q.Order("time DESC, id DESC").Limit(limit).Find(&heartbeats).Error; err != nil {
			return nil, fmt.Errorf("failed to fetch heartbeats")
		}
		return jsonResult(heartbeats)
	})

	s.addTool(Tool{
		Name:        "get_monitor_uptime",
		Description: "Get uptime percentage, check counts, and average ping for a single monitor.",
		InputSchema: objSchema(map[string]any{
			"monitor_id": map[string]any{"type": "integer", "description": "Monitor ID"},
			"period":     map[string]any{"type": "string", "enum": []string{"24h", "7d", "30d", "90d", "all"}, "description": "Time window (default 24h)"},
		}, "monitor_id"),
		Annotations: readOnlyAnnotations("Get Monitor Uptime"),
	}, ScopeRead, func(ctx context.Context, auth *AuthContext, raw json.RawMessage) (*CallToolResult, error) {
		var args struct {
			MonitorID int    `json:"monitor_id"`
			Period    string `json:"period"`
		}
		if err := decodeArgs(raw, &args); err != nil || args.MonitorID <= 0 {
			return nil, fmt.Errorf("valid monitor_id is required")
		}
		if err := s.ensureMonitorOwned(auth.User.ID, args.MonitorID); err != nil {
			return nil, err
		}
		calc := uptime.NewCalculator(s.db)
		var (
			stats *uptime.UptimeStats
			err   error
		)
		switch args.Period {
		case "7d":
			stats, err = calc.Calculate7DayUptime(args.MonitorID)
		case "30d":
			stats, err = calc.Calculate30DayUptime(args.MonitorID)
		case "90d":
			stats, err = calc.Calculate90DayUptime(args.MonitorID)
		case "all":
			stats, err = calc.CalculateUptimeForTimeRange(args.MonitorID, time.Unix(0, 0).UTC(), time.Now().UTC())
		case "", "24h":
			stats, err = calc.Calculate24HourUptime(args.MonitorID)
		default:
			return nil, fmt.Errorf("invalid period: use 24h, 7d, 30d, 90d, or all")
		}
		if err != nil {
			return nil, fmt.Errorf("failed to calculate uptime")
		}
		return jsonResult(stats)
	})

	s.addTool(Tool{
		Name:        "get_all_monitors_uptime",
		Description: "Get uptime statistics across all active monitors owned by the authenticated user.",
		InputSchema: objSchema(map[string]any{
			"period": map[string]any{"type": "string", "enum": []string{"24h", "7d", "30d", "90d"}, "description": "Time window (default 24h)"},
		}),
		Annotations: readOnlyAnnotations("Get All Monitors Uptime"),
	}, ScopeRead, func(ctx context.Context, auth *AuthContext, raw json.RawMessage) (*CallToolResult, error) {
		var args struct {
			Period string `json:"period"`
		}
		if err := decodeArgs(raw, &args); err != nil {
			return nil, fmt.Errorf("invalid arguments: %w", err)
		}
		var d time.Duration
		switch args.Period {
		case "7d":
			d = 7 * 24 * time.Hour
		case "30d":
			d = 30 * 24 * time.Hour
		case "90d":
			d = 90 * 24 * time.Hour
		case "", "24h":
			d = 24 * time.Hour
		default:
			return nil, fmt.Errorf("invalid period: use 24h, 7d, 30d, or 90d")
		}
		stats, err := uptime.NewCalculator(s.db).GetUptimeForUserMonitors(auth.User.ID, d)
		if err != nil {
			return nil, fmt.Errorf("failed to calculate uptime")
		}
		return jsonResult(stats)
	})

	s.addTool(Tool{
		Name:        "get_monitor_uptime_history",
		Description: "Get daily or hourly uptime history series for a monitor.",
		InputSchema: objSchema(map[string]any{
			"monitor_id":  map[string]any{"type": "integer", "description": "Monitor ID"},
			"granularity": map[string]any{"type": "string", "enum": []string{"daily", "hourly"}, "description": "Series granularity (default daily)"},
			"days":        map[string]any{"type": "integer", "description": "Number of days for daily granularity (1-365, default 30)"},
		}, "monitor_id"),
		Annotations: readOnlyAnnotations("Get Monitor Uptime History"),
	}, ScopeRead, func(ctx context.Context, auth *AuthContext, raw json.RawMessage) (*CallToolResult, error) {
		var args struct {
			MonitorID   int    `json:"monitor_id"`
			Granularity string `json:"granularity"`
			Days        int    `json:"days"`
		}
		if err := decodeArgs(raw, &args); err != nil || args.MonitorID <= 0 {
			return nil, fmt.Errorf("valid monitor_id is required")
		}
		if err := s.ensureMonitorOwned(auth.User.ID, args.MonitorID); err != nil {
			return nil, err
		}
		calc := uptime.NewCalculator(s.db)
		if args.Granularity == "hourly" {
			history, err := calc.GetHourlyUptimeHistory(args.MonitorID)
			if err != nil {
				return nil, fmt.Errorf("failed to get hourly uptime history")
			}
			return jsonResult(history)
		}
		days := args.Days
		if days <= 0 {
			days = 30
		}
		if days > 365 {
			days = 365
		}
		history, err := calc.GetDailyUptimeHistory(args.MonitorID, days)
		if err != nil {
			return nil, fmt.Errorf("failed to get daily uptime history")
		}
		return jsonResult(history)
	})
}

func providerLabel(name string) string {
	labels := map[string]string{
		"smtp":      "Email (SMTP)",
		"webhook":   "Webhook",
		"discord":   "Discord",
		"slack":     "Slack",
		"telegram":  "Telegram",
		"teams":     "Microsoft Teams",
		"pagerduty": "PagerDuty",
		"pushover":  "Pushover",
		"gotify":    "Gotify",
		"ntfy":      "Ntfy",
	}
	if label, ok := labels[name]; ok {
		return label
	}
	return name
}

func (s *Server) registerNotificationTools() {
	s.addTool(Tool{
		Name:        "list_notifications",
		Description: "List all notification channels for the authenticated user (secret configs are omitted).",
		InputSchema: objSchema(map[string]any{}),
		Annotations: readOnlyAnnotations("List Notifications"),
	}, ScopeRead, func(ctx context.Context, auth *AuthContext, raw json.RawMessage) (*CallToolResult, error) {
		var notifs []models.Notification
		if err := s.db.Where("user_id = ?", auth.User.ID).Order("created_at DESC").Find(&notifs).Error; err != nil {
			return nil, fmt.Errorf("failed to fetch notifications")
		}
		return jsonResult(notifs)
	})

	s.addTool(Tool{
		Name:        "list_notification_providers",
		Description: "List supported notification provider types and labels.",
		InputSchema: objSchema(map[string]any{}),
		Annotations: readOnlyAnnotations("List Notification Providers"),
	}, ScopeRead, func(ctx context.Context, auth *AuthContext, raw json.RawMessage) (*CallToolResult, error) {
		providers := notification.GetAllProviders()
		result := make([]map[string]string, 0, len(providers))
		for name := range providers {
			result = append(result, map[string]string{
				"name":  name,
				"label": providerLabel(name),
			})
		}
		return jsonResult(result)
	})

	s.addTool(Tool{
		Name:        "create_notification",
		Description: "Create a new notification channel.",
		InputSchema: objSchema(map[string]any{
			"name":       map[string]any{"type": "string"},
			"type":       map[string]any{"type": "string", "description": "Provider type (e.g. webhook, discord, slack, telegram, smtp, teams, pagerduty, pushover, gotify, ntfy)"},
			"config":     map[string]any{"type": "object", "description": "Provider-specific configuration"},
			"is_default": map[string]any{"type": "boolean"},
			"active":     map[string]any{"type": "boolean"},
		}, "name", "type", "config"),
		Annotations: writeAnnotations("Create Notification", false, false),
	}, ScopeWrite, func(ctx context.Context, auth *AuthContext, raw json.RawMessage) (*CallToolResult, error) {
		var args struct {
			Name      string         `json:"name"`
			Type      string         `json:"type"`
			Config    map[string]any `json:"config"`
			IsDefault bool           `json:"is_default"`
			Active    *bool          `json:"active"`
		}
		if err := decodeArgs(raw, &args); err != nil {
			return nil, fmt.Errorf("invalid arguments: %w", err)
		}
		provider, ok := notification.GetProvider(args.Type)
		if !ok {
			return nil, fmt.Errorf("invalid notification type: %s", args.Type)
		}
		if err := provider.Validate(args.Config); err != nil {
			return nil, fmt.Errorf("validation failed: %w", err)
		}
		cfgBytes, err := json.Marshal(args.Config)
		if err != nil {
			return nil, fmt.Errorf("failed to marshal config")
		}
		active := true
		if args.Active != nil {
			active = *args.Active
		}
		now := time.Now().UTC()
		notif := models.Notification{
			UserID:    auth.User.ID,
			Name:      args.Name,
			Type:      args.Type,
			Config:    string(cfgBytes),
			IsDefault: args.IsDefault,
			Active:    active,
			CreatedAt: now,
			UpdatedAt: now,
		}
		if err := s.db.Create(&notif).Error; err != nil {
			return nil, fmt.Errorf("failed to create notification")
		}
		return jsonResult(notif)
	})

	s.addTool(Tool{
		Name:        "update_notification",
		Description: "Update an existing notification channel.",
		InputSchema: objSchema(map[string]any{
			"id":         map[string]any{"type": "integer"},
			"name":       map[string]any{"type": "string"},
			"type":       map[string]any{"type": "string"},
			"config":     map[string]any{"type": "object"},
			"is_default": map[string]any{"type": "boolean"},
			"active":     map[string]any{"type": "boolean"},
		}, "id", "name", "type", "config"),
		Annotations: writeAnnotations("Update Notification", false, true),
	}, ScopeWrite, func(ctx context.Context, auth *AuthContext, raw json.RawMessage) (*CallToolResult, error) {
		var args struct {
			ID        int            `json:"id"`
			Name      string         `json:"name"`
			Type      string         `json:"type"`
			Config    map[string]any `json:"config"`
			IsDefault *bool          `json:"is_default"`
			Active    *bool          `json:"active"`
		}
		if err := decodeArgs(raw, &args); err != nil || args.ID <= 0 {
			return nil, fmt.Errorf("valid notification id is required")
		}
		var existing models.Notification
		if err := s.db.Where("id = ? AND user_id = ?", args.ID, auth.User.ID).First(&existing).Error; err != nil {
			if err == gorm.ErrRecordNotFound {
				return nil, fmt.Errorf("notification not found")
			}
			return nil, fmt.Errorf("failed to fetch notification")
		}
		provider, ok := notification.GetProvider(args.Type)
		if !ok {
			return nil, fmt.Errorf("invalid notification type: %s", args.Type)
		}
		if err := provider.Validate(args.Config); err != nil {
			return nil, fmt.Errorf("validation failed: %w", err)
		}
		cfgBytes, err := json.Marshal(args.Config)
		if err != nil {
			return nil, fmt.Errorf("failed to marshal config")
		}
		isDefault := existing.IsDefault
		if args.IsDefault != nil {
			isDefault = *args.IsDefault
		}
		active := existing.Active
		if args.Active != nil {
			active = *args.Active
		}
		now := time.Now().UTC()
		if err := s.db.Model(&models.Notification{}).
			Where("id = ? AND user_id = ?", args.ID, auth.User.ID).
			Updates(map[string]any{
				"name":       args.Name,
				"type":       args.Type,
				"config":     string(cfgBytes),
				"is_default": isDefault,
				"active":     active,
				"updated_at": now,
			}).Error; err != nil {
			return nil, fmt.Errorf("failed to update notification")
		}
		var updated models.Notification
		s.db.Where("id = ? AND user_id = ?", args.ID, auth.User.ID).First(&updated)
		return jsonResult(updated)
	})

	s.addTool(Tool{
		Name:        "delete_notification",
		Description: "Delete a notification channel.",
		InputSchema: objSchema(map[string]any{
			"id": map[string]any{"type": "integer"},
		}, "id"),
		Annotations: writeAnnotations("Delete Notification", true, false),
	}, ScopeWrite, func(ctx context.Context, auth *AuthContext, raw json.RawMessage) (*CallToolResult, error) {
		var args struct {
			ID int `json:"id"`
		}
		if err := decodeArgs(raw, &args); err != nil || args.ID <= 0 {
			return nil, fmt.Errorf("valid notification id is required")
		}
		res := s.db.Where("id = ? AND user_id = ?", args.ID, auth.User.ID).Delete(&models.Notification{})
		if res.Error != nil {
			return nil, fmt.Errorf("failed to delete notification")
		}
		if res.RowsAffected == 0 {
			return nil, fmt.Errorf("notification not found")
		}
		return jsonResult(map[string]any{"deleted": true, "id": args.ID})
	})

	s.addTool(Tool{
		Name:        "test_notification",
		Description: "Send a test message through a notification channel (rate-limited).",
		InputSchema: objSchema(map[string]any{
			"id": map[string]any{"type": "integer"},
		}, "id"),
		Annotations: writeAnnotations("Test Notification", false, false),
	}, ScopeWrite, func(ctx context.Context, auth *AuthContext, raw json.RawMessage) (*CallToolResult, error) {
		if !s.testNotifLimiter.Allow(auth.User.ID) {
			return nil, fmt.Errorf("too many test notification attempts; please try again later")
		}
		var args struct {
			ID int `json:"id"`
		}
		if err := decodeArgs(raw, &args); err != nil || args.ID <= 0 {
			return nil, fmt.Errorf("valid notification id is required")
		}
		var modelNotif models.Notification
		if err := s.db.Where("id = ? AND user_id = ?", args.ID, auth.User.ID).First(&modelNotif).Error; err != nil {
			if err == gorm.ErrRecordNotFound {
				return nil, fmt.Errorf("notification not found")
			}
			return nil, fmt.Errorf("failed to fetch notification")
		}
		if s.dispatcher == nil {
			return nil, fmt.Errorf("notification dispatcher unavailable")
		}
		var cfg map[string]any
		if modelNotif.Config != "" {
			if err := json.Unmarshal([]byte(modelNotif.Config), &cfg); err != nil {
				return nil, fmt.Errorf("invalid notification configuration")
			}
		}
		notif := &notification.Notification{
			ID:        modelNotif.ID,
			UserID:    modelNotif.UserID,
			Name:      modelNotif.Name,
			Type:      modelNotif.Type,
			Config:    cfg,
			IsDefault: modelNotif.IsDefault,
			Active:    modelNotif.Active,
		}
		if err := s.dispatcher.TestNotification(ctx, notif); err != nil {
			// Log real provider error server-side; return generic message to avoid connectivity/SSRF oracle.
			log.Printf("MCP test_notification failed for notification %d (%s): %v", modelNotif.ID, modelNotif.Type, err)
			return nil, fmt.Errorf("failed to send test notification")
		}
		return jsonResult(map[string]string{"message": "Test notification sent successfully"})
	})

	s.addTool(Tool{
		Name:        "get_monitor_notifications",
		Description: "List notifications linked to a specific monitor.",
		InputSchema: objSchema(map[string]any{
			"monitor_id": map[string]any{"type": "integer"},
		}, "monitor_id"),
		Annotations: readOnlyAnnotations("Get Monitor Notifications"),
	}, ScopeRead, func(ctx context.Context, auth *AuthContext, raw json.RawMessage) (*CallToolResult, error) {
		var args struct {
			MonitorID int `json:"monitor_id"`
		}
		if err := decodeArgs(raw, &args); err != nil || args.MonitorID <= 0 {
			return nil, fmt.Errorf("valid monitor_id is required")
		}
		if err := s.ensureMonitorOwned(auth.User.ID, args.MonitorID); err != nil {
			return nil, err
		}
		var notifications []models.Notification
		if err := s.db.Table("notifications").
			Joins("INNER JOIN monitor_notifications ON monitor_notifications.notification_id = notifications.id").
			Where("monitor_notifications.monitor_id = ? AND notifications.user_id = ?", args.MonitorID, auth.User.ID).
			Find(&notifications).Error; err != nil {
			return nil, fmt.Errorf("failed to fetch notifications")
		}
		return jsonResult(notifications)
	})

	s.addTool(Tool{
		Name:        "set_monitor_notifications",
		Description: "Replace notification associations for a monitor or switch it back to default notifications.",
		InputSchema: objSchema(map[string]any{
			"monitor_id":       map[string]any{"type": "integer"},
			"notification_ids": map[string]any{"type": "array", "items": map[string]any{"type": "integer"}},
			"use_defaults":     map[string]any{"type": "boolean"},
		}, "monitor_id"),
		Annotations: writeAnnotations("Set Monitor Notifications", false, true),
	}, ScopeWrite, func(ctx context.Context, auth *AuthContext, raw json.RawMessage) (*CallToolResult, error) {
		var args struct {
			MonitorID       int   `json:"monitor_id"`
			NotificationIDs []int `json:"notification_ids"`
			UseDefaults     *bool `json:"use_defaults"`
		}
		if err := decodeArgs(raw, &args); err != nil || args.MonitorID <= 0 {
			return nil, fmt.Errorf("valid monitor_id is required")
		}
		if err := s.ensureMonitorOwned(auth.User.ID, args.MonitorID); err != nil {
			return nil, err
		}
		uniqueIDs := dedupeInts(args.NotificationIDs)
		useDefaults := args.UseDefaults != nil && *args.UseDefaults
		if !useDefaults && len(uniqueIDs) > 0 {
			var count int64
			if err := s.db.Model(&models.Notification{}).
				Where("id IN ? AND user_id = ?", uniqueIDs, auth.User.ID).
				Count(&count).Error; err != nil {
				return nil, fmt.Errorf("failed to verify notifications")
			}
			if int(count) != len(uniqueIDs) {
				return nil, fmt.Errorf("one or more notification IDs are invalid")
			}
		}
		err := s.db.Transaction(func(tx *gorm.DB) error {
			if err := tx.Exec("DELETE FROM monitor_notifications WHERE monitor_id = ?", args.MonitorID).Error; err != nil {
				return err
			}
			if useDefaults {
				return tx.Exec("UPDATE monitors SET notifications_configured = false WHERE id = ?", args.MonitorID).Error
			}
			for _, nid := range uniqueIDs {
				if err := tx.Exec("INSERT INTO monitor_notifications (monitor_id, notification_id) VALUES (?, ?)", args.MonitorID, nid).Error; err != nil {
					return err
				}
			}
			return tx.Exec("UPDATE monitors SET notifications_configured = true WHERE id = ?", args.MonitorID).Error
		})
		if err != nil {
			return nil, fmt.Errorf("failed to update monitor notifications")
		}
		var notifications []models.Notification
		if useDefaults {
			s.db.Where("user_id = ? AND is_default = ?", auth.User.ID, true).Find(&notifications)
		} else {
			s.db.Table("notifications").
				Joins("INNER JOIN monitor_notifications ON monitor_notifications.notification_id = notifications.id").
				Where("monitor_notifications.monitor_id = ? AND notifications.user_id = ?", args.MonitorID, auth.User.ID).
				Find(&notifications)
		}
		return jsonResult(notifications)
	})
}

func dedupeInts(ids []int) []int {
	if len(ids) == 0 {
		return nil
	}
	seen := make(map[int]struct{}, len(ids))
	out := make([]int, 0, len(ids))
	for _, id := range ids {
		if _, ok := seen[id]; !ok {
			seen[id] = struct{}{}
			out = append(out, id)
		}
	}
	return out
}

func (s *Server) verifyMonitorsOwned(userID int, monitorIDs []int) error {
	if len(monitorIDs) == 0 {
		return nil
	}
	var ownedCount int64
	if err := s.db.Model(&models.Monitor{}).
		Where("id IN ? AND user_id = ?", monitorIDs, userID).
		Count(&ownedCount).Error; err != nil {
		return fmt.Errorf("failed to verify monitor ownership")
	}
	if int(ownedCount) != len(monitorIDs) {
		return fmt.Errorf("one or more monitors not found")
	}
	return nil
}

func (s *Server) ensureStatusPageOwned(userID, pageID int) error {
	var count int64
	if err := s.db.Model(&models.StatusPage{}).Where("id = ? AND user_id = ?", pageID, userID).Count(&count).Error; err != nil {
		return fmt.Errorf("failed to verify status page")
	}
	if count == 0 {
		return fmt.Errorf("status page not found")
	}
	return nil
}

func (s *Server) registerStatusPageTools() {
	s.addTool(Tool{
		Name:        "list_status_pages",
		Description: "List all status pages owned by the authenticated user.",
		InputSchema: objSchema(map[string]any{}),
		Annotations: readOnlyAnnotations("List Status Pages"),
	}, ScopeRead, func(ctx context.Context, auth *AuthContext, raw json.RawMessage) (*CallToolResult, error) {
		var pages []models.StatusPage
		if err := s.db.Where("user_id = ?", auth.User.ID).Order("created_at DESC").Find(&pages).Error; err != nil {
			return nil, fmt.Errorf("failed to fetch status pages")
		}
		return jsonResult(pages)
	})

	s.addTool(Tool{
		Name:        "get_status_page",
		Description: "Get a status page with its linked monitors and incidents.",
		InputSchema: objSchema(map[string]any{
			"id": map[string]any{"type": "integer", "description": "Status page ID"},
		}, "id"),
		Annotations: readOnlyAnnotations("Get Status Page"),
	}, ScopeRead, func(ctx context.Context, auth *AuthContext, raw json.RawMessage) (*CallToolResult, error) {
		var args struct {
			ID int `json:"id"`
		}
		if err := decodeArgs(raw, &args); err != nil || args.ID <= 0 {
			return nil, fmt.Errorf("valid status page id is required")
		}
		var page models.StatusPage
		if err := s.db.Where("id = ? AND user_id = ?", args.ID, auth.User.ID).First(&page).Error; err != nil {
			if err == gorm.ErrRecordNotFound {
				return nil, fmt.Errorf("status page not found")
			}
			return nil, fmt.Errorf("failed to fetch status page")
		}
		var monitors []models.Monitor
		s.db.Joins("INNER JOIN status_page_monitors spm ON monitors.id = spm.monitor_id").
			Where("spm.status_page_id = ? AND monitors.user_id = ?", page.ID, auth.User.ID).
			Order("monitors.name ASC").
			Find(&monitors)
		var incidents []models.Incident
		s.db.Where("status_page_id = ?", page.ID).
			Order("pin DESC, created_at DESC").
			Find(&incidents)
		return jsonResult(map[string]any{
			"status_page": page,
			"monitors":    monitors,
			"incidents":   incidents,
		})
	})

	s.addTool(Tool{
		Name:        "create_status_page",
		Description: "Create a new status page with optional monitor associations and password protection.",
		InputSchema: objSchema(map[string]any{
			"slug":            map[string]any{"type": "string"},
			"title":           map[string]any{"type": "string"},
			"description":     map[string]any{"type": "string"},
			"published":       map[string]any{"type": "boolean"},
			"show_powered_by": map[string]any{"type": "boolean"},
			"theme":           map[string]any{"type": "string", "enum": []string{"light", "dark"}},
			"custom_css":      map[string]any{"type": "string"},
			"password":        map[string]any{"type": "string"},
			"monitor_ids":     map[string]any{"type": "array", "items": map[string]any{"type": "integer"}},
		}, "slug", "title"),
		Annotations: writeAnnotations("Create Status Page", false, false),
	}, ScopeWrite, func(ctx context.Context, auth *AuthContext, raw json.RawMessage) (*CallToolResult, error) {
		var args struct {
			Slug          string `json:"slug"`
			Title         string `json:"title"`
			Description   string `json:"description"`
			Published     bool   `json:"published"`
			ShowPoweredBy *bool  `json:"show_powered_by"`
			Theme         string `json:"theme"`
			CustomCSS     string `json:"custom_css"`
			Password      string `json:"password"`
			MonitorIDs    []int  `json:"monitor_ids"`
		}
		if err := decodeArgs(raw, &args); err != nil {
			return nil, fmt.Errorf("invalid arguments: %w", err)
		}
		args.Slug = strings.TrimSpace(args.Slug)
		args.Title = strings.TrimSpace(args.Title)
		if args.Slug == "" || args.Title == "" {
			return nil, fmt.Errorf("slug and title are required")
		}
		var count int64
		if err := s.db.Model(&models.StatusPage{}).Where("slug = ?", args.Slug).Count(&count).Error; err != nil {
			return nil, fmt.Errorf("failed to validate slug")
		}
		if count > 0 {
			return nil, fmt.Errorf("slug already exists")
		}
		monitorIDs := dedupeInts(args.MonitorIDs)
		if err := s.verifyMonitorsOwned(auth.User.ID, monitorIDs); err != nil {
			return nil, err
		}
		showPoweredBy := true
		if args.ShowPoweredBy != nil {
			showPoweredBy = *args.ShowPoweredBy
		}
		theme := args.Theme
		if theme == "" {
			theme = "light"
		}
		now := time.Now().UTC()
		page := models.StatusPage{
			UserID:        auth.User.ID,
			Slug:          args.Slug,
			Title:         args.Title,
			Description:   args.Description,
			Published:     args.Published,
			ShowPoweredBy: showPoweredBy,
			Theme:         theme,
			CustomCSS:     cssutil.SanitizeCustomCSS(args.CustomCSS),
			CreatedAt:     now,
			UpdatedAt:     now,
		}
		if args.Password != "" {
			hashed, err := bcrypt.GenerateFromPassword([]byte(args.Password), bcrypt.DefaultCost)
			if err != nil {
				return nil, fmt.Errorf("failed to hash password")
			}
			page.Password = string(hashed)
		}
		err := s.db.Transaction(func(tx *gorm.DB) error {
			if err := tx.Create(&page).Error; err != nil {
				return err
			}
			for _, mid := range monitorIDs {
				if err := tx.Create(&models.StatusPageMonitor{StatusPageID: page.ID, MonitorID: mid}).Error; err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			return nil, fmt.Errorf("failed to create status page")
		}
		return jsonResult(page)
	})

	s.addTool(Tool{
		Name:        "update_status_page",
		Description: "Update an existing status page and replace its monitor associations.",
		InputSchema: objSchema(map[string]any{
			"id":              map[string]any{"type": "integer"},
			"slug":            map[string]any{"type": "string"},
			"title":           map[string]any{"type": "string"},
			"description":     map[string]any{"type": "string"},
			"published":       map[string]any{"type": "boolean"},
			"show_powered_by": map[string]any{"type": "boolean"},
			"theme":           map[string]any{"type": "string", "enum": []string{"light", "dark"}},
			"custom_css":      map[string]any{"type": "string"},
			"password":        map[string]any{"type": "string"},
			"monitor_ids":     map[string]any{"type": "array", "items": map[string]any{"type": "integer"}},
		}, "id", "slug", "title"),
		Annotations: writeAnnotations("Update Status Page", false, true),
	}, ScopeWrite, func(ctx context.Context, auth *AuthContext, raw json.RawMessage) (*CallToolResult, error) {
		var args struct {
			ID            int     `json:"id"`
			Slug          string  `json:"slug"`
			Title         string  `json:"title"`
			Description   *string `json:"description"`
			Published     *bool   `json:"published"`
			ShowPoweredBy *bool   `json:"show_powered_by"`
			Theme         *string `json:"theme"`
			CustomCSS     *string `json:"custom_css"`
			Password      string  `json:"password"`
			MonitorIDs    []int   `json:"monitor_ids"`
		}
		if err := decodeArgs(raw, &args); err != nil || args.ID <= 0 {
			return nil, fmt.Errorf("valid status page id is required")
		}
		args.Slug = strings.TrimSpace(args.Slug)
		args.Title = strings.TrimSpace(args.Title)
		if args.Slug == "" || args.Title == "" {
			return nil, fmt.Errorf("slug and title are required")
		}
		var existing models.StatusPage
		if err := s.db.Where("id = ? AND user_id = ?", args.ID, auth.User.ID).First(&existing).Error; err != nil {
			if err == gorm.ErrRecordNotFound {
				return nil, fmt.Errorf("status page not found")
			}
			return nil, fmt.Errorf("failed to verify status page")
		}
		var count int64
		if err := s.db.Model(&models.StatusPage{}).Where("slug = ? AND id != ?", args.Slug, args.ID).Count(&count).Error; err != nil {
			return nil, fmt.Errorf("failed to validate slug")
		}
		if count > 0 {
			return nil, fmt.Errorf("slug already exists")
		}
		monitorIDs := dedupeInts(args.MonitorIDs)
		if args.MonitorIDs != nil {
			if err := s.verifyMonitorsOwned(auth.User.ID, monitorIDs); err != nil {
				return nil, err
			}
		}
		updates := map[string]any{
			"slug":       args.Slug,
			"title":      args.Title,
			"updated_at": time.Now().UTC(),
		}
		if args.Description != nil {
			updates["description"] = *args.Description
		}
		if args.Published != nil {
			updates["published"] = *args.Published
		}
		if args.ShowPoweredBy != nil {
			updates["show_powered_by"] = *args.ShowPoweredBy
		}
		if args.Theme != nil {
			updates["theme"] = *args.Theme
		}
		if args.CustomCSS != nil {
			updates["custom_css"] = cssutil.SanitizeCustomCSS(*args.CustomCSS)
		}
		if args.Password != "" {
			hashed, err := bcrypt.GenerateFromPassword([]byte(args.Password), bcrypt.DefaultCost)
			if err != nil {
				return nil, fmt.Errorf("failed to hash password")
			}
			updates["password"] = string(hashed)
		}
		err := s.db.Transaction(func(tx *gorm.DB) error {
			if err := tx.Model(&models.StatusPage{}).Where("id = ? AND user_id = ?", args.ID, auth.User.ID).Updates(updates).Error; err != nil {
				return err
			}
			if args.MonitorIDs != nil {
				if err := tx.Where("status_page_id = ?", args.ID).Delete(&models.StatusPageMonitor{}).Error; err != nil {
					return err
				}
				for _, mid := range monitorIDs {
					if err := tx.Create(&models.StatusPageMonitor{StatusPageID: args.ID, MonitorID: mid}).Error; err != nil {
						return err
					}
				}
			}
			return nil
		})
		if err != nil {
			return nil, fmt.Errorf("failed to update status page")
		}
		var page models.StatusPage
		s.db.Where("id = ? AND user_id = ?", args.ID, auth.User.ID).First(&page)
		return jsonResult(page)
	})

	s.addTool(Tool{
		Name:        "delete_status_page",
		Description: "Delete a status page.",
		InputSchema: objSchema(map[string]any{
			"id": map[string]any{"type": "integer"},
		}, "id"),
		Annotations: writeAnnotations("Delete Status Page", true, false),
	}, ScopeWrite, func(ctx context.Context, auth *AuthContext, raw json.RawMessage) (*CallToolResult, error) {
		var args struct {
			ID int `json:"id"`
		}
		if err := decodeArgs(raw, &args); err != nil || args.ID <= 0 {
			return nil, fmt.Errorf("valid status page id is required")
		}
		res := s.db.Where("id = ? AND user_id = ?", args.ID, auth.User.ID).Delete(&models.StatusPage{})
		if res.Error != nil {
			return nil, fmt.Errorf("failed to delete status page")
		}
		if res.RowsAffected == 0 {
			return nil, fmt.Errorf("status page not found")
		}
		return jsonResult(map[string]any{"deleted": true, "id": args.ID})
	})

	s.addTool(Tool{
		Name:        "list_incidents",
		Description: "List incidents posted on a status page.",
		InputSchema: objSchema(map[string]any{
			"status_page_id": map[string]any{"type": "integer"},
		}, "status_page_id"),
		Annotations: readOnlyAnnotations("List Incidents"),
	}, ScopeRead, func(ctx context.Context, auth *AuthContext, raw json.RawMessage) (*CallToolResult, error) {
		var args struct {
			StatusPageID int `json:"status_page_id"`
		}
		if err := decodeArgs(raw, &args); err != nil || args.StatusPageID <= 0 {
			return nil, fmt.Errorf("valid status_page_id is required")
		}
		if err := s.ensureStatusPageOwned(auth.User.ID, args.StatusPageID); err != nil {
			return nil, err
		}
		var incidents []models.Incident
		if err := s.db.Where("status_page_id = ?", args.StatusPageID).Order("pin DESC, created_at DESC").Find(&incidents).Error; err != nil {
			return nil, fmt.Errorf("failed to fetch incidents")
		}
		return jsonResult(incidents)
	})

	s.addTool(Tool{
		Name:        "create_incident",
		Description: "Create an incident announcement on a status page.",
		InputSchema: objSchema(map[string]any{
			"status_page_id": map[string]any{"type": "integer"},
			"title":          map[string]any{"type": "string"},
			"content":        map[string]any{"type": "string"},
			"style":          map[string]any{"type": "string", "enum": []string{"info", "warning", "danger", "success"}, "description": "Severity style (default info)"},
			"pin":            map[string]any{"type": "boolean"},
		}, "status_page_id", "title"),
		Annotations: writeAnnotations("Create Incident", false, false),
	}, ScopeWrite, func(ctx context.Context, auth *AuthContext, raw json.RawMessage) (*CallToolResult, error) {
		var args struct {
			StatusPageID int    `json:"status_page_id"`
			Title        string `json:"title"`
			Content      string `json:"content"`
			Style        string `json:"style"`
			Pin          bool   `json:"pin"`
		}
		if err := decodeArgs(raw, &args); err != nil || args.StatusPageID <= 0 {
			return nil, fmt.Errorf("valid status_page_id is required")
		}
		if strings.TrimSpace(args.Title) == "" {
			return nil, fmt.Errorf("title is required")
		}
		if err := s.ensureStatusPageOwned(auth.User.ID, args.StatusPageID); err != nil {
			return nil, err
		}
		style := args.Style
		if style == "" {
			style = "info"
		}
		switch style {
		case "info", "warning", "danger", "success":
		default:
			return nil, fmt.Errorf("invalid style: use info, warning, danger, or success")
		}
		now := time.Now().UTC()
		inc := models.Incident{
			StatusPageID: args.StatusPageID,
			Title:        args.Title,
			Content:      args.Content,
			Style:        style,
			Pin:          args.Pin,
			CreatedAt:    now,
			UpdatedAt:    now,
		}
		if err := s.db.Create(&inc).Error; err != nil {
			return nil, fmt.Errorf("failed to create incident")
		}
		return jsonResult(inc)
	})

	s.addTool(Tool{
		Name:        "delete_incident",
		Description: "Delete an incident from a status page.",
		InputSchema: objSchema(map[string]any{
			"status_page_id": map[string]any{"type": "integer"},
			"incident_id":    map[string]any{"type": "integer"},
		}, "status_page_id", "incident_id"),
		Annotations: writeAnnotations("Delete Incident", true, false),
	}, ScopeWrite, func(ctx context.Context, auth *AuthContext, raw json.RawMessage) (*CallToolResult, error) {
		var args struct {
			StatusPageID int `json:"status_page_id"`
			IncidentID   int `json:"incident_id"`
		}
		if err := decodeArgs(raw, &args); err != nil || args.StatusPageID <= 0 || args.IncidentID <= 0 {
			return nil, fmt.Errorf("valid status_page_id and incident_id are required")
		}
		if err := s.ensureStatusPageOwned(auth.User.ID, args.StatusPageID); err != nil {
			return nil, err
		}
		res := s.db.Where("id = ? AND status_page_id = ?", args.IncidentID, args.StatusPageID).Delete(&models.Incident{})
		if res.Error != nil {
			return nil, fmt.Errorf("failed to delete incident")
		}
		if res.RowsAffected == 0 {
			return nil, fmt.Errorf("incident not found")
		}
		return jsonResult(map[string]any{"deleted": true, "status_page_id": args.StatusPageID, "incident_id": args.IncidentID})
	})
}
