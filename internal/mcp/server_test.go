package mcp

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/fuomag9/uptime-kabomba/internal/models"
)

func newTestMCPServer() *Server {
	oauthSrv := NewOAuthServer(nil, "https://uptime.example.com", nil, nil)
	return NewServer(nil, oauthSrv, nil, nil)
}

func TestServeHTTPRejectsMissingBearerAndIgnoresCookies(t *testing.T) {
	srv := newTestMCPServer()
	req := httptest.NewRequest(http.MethodPost, "/mcp", bytes.NewBufferString(`{"jsonrpc":"2.0","id":1,"method":"ping"}`))
	req.AddCookie(&http.Cookie{Name: "access_token", Value: "some-session-jwt"})
	rec := httptest.NewRecorder()

	srv.ServeHTTP(rec, req)

	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", rec.Code)
	}
	wwwAuth := rec.Header().Get("WWW-Authenticate")
	if !strings.Contains(wwwAuth, `resource_metadata="https://uptime.example.com/.well-known/oauth-protected-resource"`) {
		t.Fatalf("missing resource_metadata in WWW-Authenticate: %q", wwwAuth)
	}
}

func TestStreamableHTTPMethodsAndLifecycle(t *testing.T) {
	srv := newTestMCPServer()
	readAuth := &AuthContext{
		User:     &models.User{ID: 1, Username: "alice", Active: true},
		ClientID: "mcp_test",
		Scopes:   map[string]bool{ScopeRead: true},
	}

	// GET -> 405 Method Not Allowed
	recGet := httptest.NewRecorder()
	srv.serveAuthorized(recGet, httptest.NewRequest(http.MethodGet, "/mcp", nil), readAuth)
	if recGet.Code != http.StatusMethodNotAllowed {
		t.Errorf("GET status = %d, want 405", recGet.Code)
	}

	// DELETE -> 204 No Content
	recDel := httptest.NewRecorder()
	srv.serveAuthorized(recDel, httptest.NewRequest(http.MethodDelete, "/mcp", nil), readAuth)
	if recDel.Code != http.StatusNoContent {
		t.Errorf("DELETE status = %d, want 204", recDel.Code)
	}

	// initialize
	initBody := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","clientInfo":{"name":"test","version":"1.0"}}}`
	recInit := httptest.NewRecorder()
	srv.serveAuthorized(recInit, httptest.NewRequest(http.MethodPost, "/mcp", bytes.NewBufferString(initBody)), readAuth)
	if recInit.Code != http.StatusOK {
		t.Fatalf("initialize status = %d, want 200", recInit.Code)
	}
	if recInit.Header().Get("MCP-Protocol-Version") != "2025-06-18" {
		t.Errorf("MCP-Protocol-Version = %q, want 2025-06-18", recInit.Header().Get("MCP-Protocol-Version"))
	}
	var initResp JSONRPCResponse
	if err := json.Unmarshal(recInit.Body.Bytes(), &initResp); err != nil {
		t.Fatalf("invalid initialize response: %v", err)
	}
	if initResp.Error != nil {
		t.Fatalf("unexpected initialize error: %+v", initResp.Error)
	}

	// notifications/initialized -> 202 Accepted
	notifBody := `{"jsonrpc":"2.0","method":"notifications/initialized"}`
	recNotif := httptest.NewRecorder()
	srv.serveAuthorized(recNotif, httptest.NewRequest(http.MethodPost, "/mcp", bytes.NewBufferString(notifBody)), readAuth)
	if recNotif.Code != http.StatusAccepted {
		t.Errorf("notification status = %d, want 202", recNotif.Code)
	}

	// ping
	pingBody := `{"jsonrpc":"2.0","id":2,"method":"ping"}`
	recPing := httptest.NewRecorder()
	srv.serveAuthorized(recPing, httptest.NewRequest(http.MethodPost, "/mcp", bytes.NewBufferString(pingBody)), readAuth)
	if recPing.Code != http.StatusOK {
		t.Fatalf("ping status = %d, want 200", recPing.Code)
	}

	// unknown method -> -32601
	unkBody := `{"jsonrpc":"2.0","id":3,"method":"does/not/exist"}`
	recUnk := httptest.NewRecorder()
	srv.serveAuthorized(recUnk, httptest.NewRequest(http.MethodPost, "/mcp", bytes.NewBufferString(unkBody)), readAuth)
	var unkResp JSONRPCResponse
	if err := json.Unmarshal(recUnk.Body.Bytes(), &unkResp); err != nil {
		t.Fatalf("invalid unknown method response: %v", err)
	}
	if unkResp.Error == nil || unkResp.Error.Code != ErrCodeMethodNotFound {
		t.Errorf("expected ErrCodeMethodNotFound, got %+v", unkResp.Error)
	}
}

func TestToolCountAndScopeEnforcement(t *testing.T) {
	srv := newTestMCPServer()
	if len(srv.tools) != 26 {
		t.Fatalf("expected 26 registered tools, got %d", len(srv.tools))
	}

	readAuth := &AuthContext{
		User:     &models.User{ID: 1, Username: "alice", Active: true},
		ClientID: "mcp_read_client",
		Scopes:   map[string]bool{ScopeRead: true},
	}
	rwAuth := &AuthContext{
		User:     &models.User{ID: 1, Username: "alice", Active: true},
		ClientID: "mcp_rw_client",
		Scopes:   map[string]bool{ScopeRead: true, ScopeWrite: true},
	}

	// tools/list for read+write returns all 26
	listBody := `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`
	recRW := httptest.NewRecorder()
	srv.serveAuthorized(recRW, httptest.NewRequest(http.MethodPost, "/mcp", bytes.NewBufferString(listBody)), rwAuth)
	var rwResp struct {
		Result struct {
			Tools []Tool `json:"tools"`
		} `json:"result"`
	}
	if err := json.Unmarshal(recRW.Body.Bytes(), &rwResp); err != nil {
		t.Fatalf("failed to decode rw tools/list: %v", err)
	}
	if len(rwResp.Result.Tools) != 26 {
		t.Fatalf("rw tools/list len = %d, want 26", len(rwResp.Result.Tools))
	}

	// tools/list for read-only returns strictly fewer tools (no write tools)
	recRO := httptest.NewRecorder()
	srv.serveAuthorized(recRO, httptest.NewRequest(http.MethodPost, "/mcp", bytes.NewBufferString(listBody)), readAuth)
	var roResp struct {
		Result struct {
			Tools []Tool `json:"tools"`
		} `json:"result"`
	}
	if err := json.Unmarshal(recRO.Body.Bytes(), &roResp); err != nil {
		t.Fatalf("failed to decode ro tools/list: %v", err)
	}
	if len(roResp.Result.Tools) != 12 {
		t.Fatalf("ro tools/list len = %d, want 12", len(roResp.Result.Tools))
	}
	for _, tool := range roResp.Result.Tools {
		if tool.Name == "create_monitor" || tool.Name == "delete_monitor" {
			t.Errorf("read-only tools/list leaked write tool %q", tool.Name)
		}
	}

	// Calling write tool with read-only token -> 403 + insufficient_scope
	callBody := `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"create_monitor","arguments":{"name":"x","type":"http","url":"https://example.com"}}}`
	recCall := httptest.NewRecorder()
	srv.serveAuthorized(recCall, httptest.NewRequest(http.MethodPost, "/mcp", bytes.NewBufferString(callBody)), readAuth)
	if recCall.Code != http.StatusForbidden {
		t.Fatalf("read-only create_monitor status = %d, want 403", recCall.Code)
	}
	wwwAuth := recCall.Header().Get("WWW-Authenticate")
	if !strings.Contains(wwwAuth, `error="insufficient_scope"`) {
		t.Errorf("expected insufficient_scope in WWW-Authenticate, got %q", wwwAuth)
	}
	if !strings.Contains(wwwAuth, `scope="mcp:read mcp:write"`) {
		t.Errorf("expected scope list in WWW-Authenticate, got %q", wwwAuth)
	}
}
