package mcp

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"gorm.io/gorm"

	"github.com/fuomag9/uptime-kabomba/internal/models"
	"github.com/fuomag9/uptime-kabomba/internal/uptime"
)

func (s *Server) handleResourcesList(w http.ResponseWriter, req *JSONRPCRequest) {
	resources := []Resource{
		{
			URI:         "uptime://monitors",
			Name:        "Monitors",
			Description: "All monitors owned by the authenticated user with their latest heartbeat.",
			MimeType:    "application/json",
		},
		{
			URI:         "uptime://uptime/summary",
			Name:        "Uptime Summary (24h)",
			Description: "24-hour uptime summary across all active monitors owned by the authenticated user.",
			MimeType:    "application/json",
		},
		{
			URI:         "uptime://status-pages",
			Name:        "Status Pages",
			Description: "All status pages owned by the authenticated user.",
			MimeType:    "application/json",
		},
		{
			URI:         "uptime://notifications",
			Name:        "Notifications",
			Description: "All notification channels owned by the authenticated user (secrets omitted).",
			MimeType:    "application/json",
		},
	}

	writeJSON(w, http.StatusOK, JSONRPCResponse{
		JSONRPC: "2.0",
		ID:      req.ID,
		Result: map[string]any{
			"resources": resources,
		},
	})
}

func (s *Server) handleResourceTemplatesList(w http.ResponseWriter, req *JSONRPCRequest) {
	templates := []ResourceTemplate{
		{
			URITemplate: "uptime://monitors/{id}",
			Name:        "Monitor Detail",
			Description: "Single monitor with latest heartbeat and 24-hour uptime statistics.",
			MimeType:    "application/json",
		},
		{
			URITemplate: "uptime://status-pages/{id}",
			Name:        "Status Page Detail",
			Description: "Single status page with linked monitors and incidents.",
			MimeType:    "application/json",
		},
	}

	writeJSON(w, http.StatusOK, JSONRPCResponse{
		JSONRPC: "2.0",
		ID:      req.ID,
		Result: map[string]any{
			"resourceTemplates": templates,
		},
	})
}

func (s *Server) handleResourcesRead(w http.ResponseWriter, req *JSONRPCRequest, authCtx *AuthContext) {
	var params ReadResourceParams
	if err := json.Unmarshal(req.Params, &params); err != nil || params.URI == "" {
		writeJSON(w, http.StatusOK, JSONRPCResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Error: &JSONRPCError{
				Code:    ErrCodeInvalidParams,
				Message: "Invalid resources/read parameters",
			},
		})
		return
	}

	payload, err := s.readResource(authCtx.User.ID, params.URI)
	if err != nil {
		writeJSON(w, http.StatusOK, JSONRPCResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Error: &JSONRPCError{
				Code:    ErrCodeInvalidParams,
				Message: err.Error(),
			},
		})
		return
	}

	b, err := json.MarshalIndent(payload, "", "  ")
	if err != nil {
		writeJSON(w, http.StatusOK, JSONRPCResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Error: &JSONRPCError{
				Code:    ErrCodeInternalError,
				Message: "Failed to serialize resource",
			},
		})
		return
	}

	writeJSON(w, http.StatusOK, JSONRPCResponse{
		JSONRPC: "2.0",
		ID:      req.ID,
		Result: ReadResourceResult{
			Contents: []ResourceContents{
				{
					URI:      params.URI,
					MimeType: "application/json",
					Text:     string(b),
				},
			},
		},
	})
}

func (s *Server) readResource(userID int, uri string) (any, error) {
	switch uri {
	case "uptime://monitors":
		return s.loadUserMonitorsWithStatus(userID)
	case "uptime://uptime/summary":
		return uptime.NewCalculator(s.db).GetUptimeForUserMonitors(userID, 24*time.Hour)
	case "uptime://status-pages":
		var pages []models.StatusPage
		if err := s.db.Where("user_id = ?", userID).Order("created_at DESC").Find(&pages).Error; err != nil {
			return nil, fmt.Errorf("failed to fetch status pages")
		}
		return pages, nil
	case "uptime://notifications":
		var notifs []models.Notification
		if err := s.db.Where("user_id = ?", userID).Order("created_at DESC").Find(&notifs).Error; err != nil {
			return nil, fmt.Errorf("failed to fetch notifications")
		}
		return notifs, nil
	}

	if idStr, ok := strings.CutPrefix(uri, "uptime://monitors/"); ok {
		id, err := strconv.Atoi(idStr)
		if err != nil || id <= 0 {
			return nil, fmt.Errorf("invalid monitor ID in URI")
		}
		var mon models.Monitor
		if err := s.db.Where("id = ? AND user_id = ?", id, userID).First(&mon).Error; err != nil {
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
		stats24h, _ := uptime.NewCalculator(s.db).Calculate24HourUptime(mon.ID)
		return map[string]any{
			"monitor":        mon,
			"last_heartbeat": lastHB,
			"uptime_24h":     stats24h,
		}, nil
	}

	if idStr, ok := strings.CutPrefix(uri, "uptime://status-pages/"); ok {
		id, err := strconv.Atoi(idStr)
		if err != nil || id <= 0 {
			return nil, fmt.Errorf("invalid status page ID in URI")
		}
		var page models.StatusPage
		if err := s.db.Where("id = ? AND user_id = ?", id, userID).First(&page).Error; err != nil {
			if err == gorm.ErrRecordNotFound {
				return nil, fmt.Errorf("status page not found")
			}
			return nil, fmt.Errorf("failed to fetch status page")
		}
		var monitors []models.Monitor
		s.db.Joins("INNER JOIN status_page_monitors spm ON monitors.id = spm.monitor_id").
			Where("spm.status_page_id = ? AND monitors.user_id = ?", page.ID, userID).
			Order("monitors.name ASC").
			Find(&monitors)
		var incidents []models.Incident
		s.db.Where("status_page_id = ?", page.ID).
			Order("pin DESC, created_at DESC").
			Find(&incidents)
		return map[string]any{
			"status_page": page,
			"monitors":    monitors,
			"incidents":   incidents,
		}, nil
	}

	return nil, fmt.Errorf("unknown resource URI: %s", uri)
}
