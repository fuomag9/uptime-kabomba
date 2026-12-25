package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"golang.org/x/time/rate"
	"gorm.io/gorm"

	"github.com/fuomag9/uptime-kabomba/internal/monitor"
	"github.com/fuomag9/uptime-kabomba/internal/notification"
)

// MonitorExecutor abstracts starting and stopping monitor goroutines.
type MonitorExecutor interface {
	StartMonitor(m *monitor.Monitor)
	StopMonitor(monitorID int)
}

// NotificationTester abstracts sending test notifications.
type NotificationTester interface {
	TestNotification(ctx context.Context, notif *notification.Notification) error
}

type toolHandler func(ctx context.Context, auth *AuthContext, args json.RawMessage) (*CallToolResult, error)

type registeredTool struct {
	def     Tool
	scope   string
	handler toolHandler
}

type userRateEntry struct {
	limiter  *rate.Limiter
	lastSeen time.Time
}

type perUserLimiter struct {
	mu      sync.Mutex
	entries map[int]*userRateEntry
	rate    rate.Limit
	burst   int
}

func newPerUserLimiter(r rate.Limit, burst int) *perUserLimiter {
	return &perUserLimiter{
		entries: make(map[int]*userRateEntry),
		rate:    r,
		burst:   burst,
	}
}

func (l *perUserLimiter) Allow(userID int) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now()
	if len(l.entries) > 256 {
		cutoff := now.Add(-30 * time.Minute)
		for k, e := range l.entries {
			if e.lastSeen.Before(cutoff) {
				delete(l.entries, k)
			}
		}
	}
	entry, ok := l.entries[userID]
	if !ok {
		entry = &userRateEntry{
			limiter:  rate.NewLimiter(l.rate, l.burst),
			lastSeen: now,
		}
		l.entries[userID] = entry
	} else {
		entry.lastSeen = now
	}
	return entry.limiter.Allow()
}

// Server implements the MCP Streamable HTTP transport with OAuth 2.1 bearer auth.
type Server struct {
	db               *gorm.DB
	oauth            *OAuthServer
	executor         MonitorExecutor
	dispatcher       NotificationTester
	tools            []registeredTool
	toolMap          map[string]registeredTool
	testNotifLimiter *perUserLimiter
}

// NewServer creates an MCP Server and registers all tools.
func NewServer(db *gorm.DB, oauth *OAuthServer, executor MonitorExecutor, dispatcher NotificationTester) *Server {
	s := &Server{
		db:               db,
		oauth:            oauth,
		executor:         executor,
		dispatcher:       dispatcher,
		toolMap:          make(map[string]registeredTool),
		testNotifLimiter: newPerUserLimiter(5.0/900.0, 2),
	}
	s.registerTools()
	return s
}

func (s *Server) addTool(def Tool, scope string, handler toolHandler) {
	rt := registeredTool{def: def, scope: scope, handler: handler}
	s.tools = append(s.tools, rt)
	s.toolMap[def.Name] = rt
}

// ServeHTTP handles MCP Streamable HTTP requests on /mcp.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	authCtx, err := s.oauth.AuthenticateBearer(r)
	if err != nil {
		w.Header().Set("WWW-Authenticate", WWWAuthenticateHeader(
			s.oauth.ResourceMetadataURL(),
			"",
			"",
			strings.Join(SupportedScopes, " "),
		))
		writeJSON(w, http.StatusUnauthorized, map[string]string{
			"error":             "invalid_token",
			"error_description": "A valid OAuth 2.1 Bearer token is required",
		})
		return
	}

	s.serveAuthorized(w, r, authCtx)
}

func (s *Server) serveAuthorized(w http.ResponseWriter, r *http.Request, authCtx *AuthContext) {
	switch r.Method {
	case http.MethodDelete:
		w.WriteHeader(http.StatusNoContent)
		return
	case http.MethodGet:
		w.Header().Set("Allow", "POST, DELETE")
		http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
		return
	case http.MethodPost:
		// handled below
	default:
		w.Header().Set("Allow", "POST, DELETE")
		http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
		return
	}

	if reqVer := strings.TrimSpace(r.Header.Get("MCP-Protocol-Version")); reqVer != "" {
		if slices.Contains(SupportedProtocolVersions, reqVer) {
			w.Header().Set("MCP-Protocol-Version", reqVer)
		}
	}

	var req JSONRPCRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, JSONRPCResponse{
			JSONRPC: "2.0",
			ID:      json.RawMessage("null"),
			Error: &JSONRPCError{
				Code:    ErrCodeParseError,
				Message: "Invalid JSON-RPC payload",
			},
		})
		return
	}

	if req.JSONRPC != "2.0" || req.Method == "" {
		writeJSON(w, http.StatusBadRequest, JSONRPCResponse{
			JSONRPC: "2.0",
			ID:      orNullID(req.ID),
			Error: &JSONRPCError{
				Code:    ErrCodeInvalidRequest,
				Message: "Invalid JSON-RPC 2.0 request",
			},
		})
		return
	}

	// JSON-RPC notifications receive 202 Accepted with no body.
	if req.IsNotification() {
		w.WriteHeader(http.StatusAccepted)
		return
	}

	switch req.Method {
	case "initialize":
		s.handleInitialize(w, &req)
	case "ping":
		writeJSON(w, http.StatusOK, JSONRPCResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result:  map[string]any{},
		})
	case "tools/list":
		s.handleToolsList(w, &req, authCtx)
	case "tools/call":
		s.handleToolsCall(w, r.Context(), &req, authCtx)
	case "resources/list":
		if !s.requireReadScope(w, &req, authCtx) {
			return
		}
		s.handleResourcesList(w, &req)
	case "resources/templates/list":
		if !s.requireReadScope(w, &req, authCtx) {
			return
		}
		s.handleResourceTemplatesList(w, &req)
	case "resources/read":
		if !s.requireReadScope(w, &req, authCtx) {
			return
		}
		s.handleResourcesRead(w, &req, authCtx)
	default:
		writeJSON(w, http.StatusOK, JSONRPCResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Error: &JSONRPCError{
				Code:    ErrCodeMethodNotFound,
				Message: fmt.Sprintf("Method not found: %s", req.Method),
			},
		})
	}
}

func orNullID(id json.RawMessage) json.RawMessage {
	if len(id) == 0 {
		return json.RawMessage("null")
	}
	return id
}

func (s *Server) writeInsufficientScope(w http.ResponseWriter, req *JSONRPCRequest, requiredScope string) {
	w.Header().Set("WWW-Authenticate", WWWAuthenticateHeader(
		s.oauth.ResourceMetadataURL(),
		"insufficient_scope",
		fmt.Sprintf("This operation requires the %s scope", requiredScope),
		strings.Join(SupportedScopes, " "),
	))
	writeJSON(w, http.StatusForbidden, JSONRPCResponse{
		JSONRPC: "2.0",
		ID:      req.ID,
		Error: &JSONRPCError{
			Code:    ErrCodeForbidden,
			Message: fmt.Sprintf("Insufficient scope: %s is required", requiredScope),
		},
	})
}

func (s *Server) requireReadScope(w http.ResponseWriter, req *JSONRPCRequest, authCtx *AuthContext) bool {
	if !authCtx.HasScope(ScopeRead) {
		s.writeInsufficientScope(w, req, ScopeRead)
		return false
	}
	return true
}

func (s *Server) handleInitialize(w http.ResponseWriter, req *JSONRPCRequest) {
	var params InitializeParams
	if len(req.Params) > 0 {
		_ = json.Unmarshal(req.Params, &params)
	}
	version := DefaultProtocolVersion
	if slices.Contains(SupportedProtocolVersions, params.ProtocolVersion) {
		version = params.ProtocolVersion
	}
	w.Header().Set("MCP-Protocol-Version", version)

	writeJSON(w, http.StatusOK, JSONRPCResponse{
		JSONRPC: "2.0",
		ID:      req.ID,
		Result: InitializeResult{
			ProtocolVersion: version,
			Capabilities: ServerCapabilities{
				Tools:     &ToolsCapability{},
				Resources: &ResourcesCapability{},
			},
			ServerInfo: ServerInfo{
				Name:    "uptime-kabomba-mcp",
				Version: "1.0.0",
			},
			Instructions: "Uptime Kabomba MCP Server. Manage monitors, heartbeats, uptime statistics, notifications, status pages, and incidents for the authenticated user.",
		},
	})
}

func (s *Server) handleToolsList(w http.ResponseWriter, req *JSONRPCRequest, authCtx *AuthContext) {
	visible := make([]Tool, 0, len(s.tools))
	for _, rt := range s.tools {
		if authCtx.HasScope(rt.scope) {
			visible = append(visible, rt.def)
		}
	}
	writeJSON(w, http.StatusOK, JSONRPCResponse{
		JSONRPC: "2.0",
		ID:      req.ID,
		Result: map[string]any{
			"tools": visible,
		},
	})
}

func (s *Server) handleToolsCall(w http.ResponseWriter, ctx context.Context, req *JSONRPCRequest, authCtx *AuthContext) {
	var params CallToolParams
	if err := json.Unmarshal(req.Params, &params); err != nil || params.Name == "" {
		writeJSON(w, http.StatusOK, JSONRPCResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Error: &JSONRPCError{
				Code:    ErrCodeInvalidParams,
				Message: "Invalid tools/call parameters",
			},
		})
		return
	}

	rt, ok := s.toolMap[params.Name]
	if !ok {
		writeJSON(w, http.StatusOK, JSONRPCResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Error: &JSONRPCError{
				Code:    ErrCodeInvalidParams,
				Message: fmt.Sprintf("Unknown tool: %s", params.Name),
			},
		})
		return
	}

	if !authCtx.HasScope(rt.scope) {
		s.writeInsufficientScope(w, req, rt.scope)
		return
	}

	res, err := rt.handler(ctx, authCtx, params.Arguments)
	if err != nil {
		writeJSON(w, http.StatusOK, JSONRPCResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result:  errorResult(err.Error()),
		})
		return
	}

	writeJSON(w, http.StatusOK, JSONRPCResponse{
		JSONRPC: "2.0",
		ID:      req.ID,
		Result:  res,
	})
}

func jsonResult(v any) (*CallToolResult, error) {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return nil, err
	}
	return &CallToolResult{
		Content: []ContentItem{
			{Type: "text", Text: string(b)},
		},
	}, nil
}

func errorResult(msg string) *CallToolResult {
	return &CallToolResult{
		Content: []ContentItem{
			{Type: "text", Text: msg},
		},
		IsError: true,
	}
}
