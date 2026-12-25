package mcp

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestValidateRedirectURI(t *testing.T) {
	valid := []string{
		"https://example.com/callback",
		"http://localhost:8080/callback",
		"http://127.0.0.1:4321/oauth/cb",
		"http://[::1]:3000/cb",
		"myapp://oauth/callback",
		"com.example.app:/oauth/redirect",
	}
	for _, uri := range valid {
		if err := ValidateRedirectURI(uri); err != nil {
			t.Errorf("ValidateRedirectURI(%q) unexpectedly failed: %v", uri, err)
		}
	}

	invalid := []string{
		"",
		"http://example.com/callback",
		"https://example.com/callback#frag",
		"javascript:alert(1)",
		"data:text/html,<script>alert(1)</script>",
		"file:///etc/passwd",
		"vbscript:msgbox(1)",
		"blob:https://example.com/uuid",
		"about:blank",
		"/relative/path",
		"https:///no-host",
		"https://example.com/" + strings.Repeat("a", maxRedirectURILen),
	}
	for _, uri := range invalid {
		if err := ValidateRedirectURI(uri); err == nil {
			t.Errorf("ValidateRedirectURI(%q) expected error, got nil", uri)
		}
	}
}

func TestMatchRedirectURI(t *testing.T) {
	registered := []string{
		"https://client.example/cb",
		"http://127.0.0.1:8080/oauth/callback",
		"http://localhost/callback",
	}

	cases := []struct {
		candidate string
		want      bool
	}{
		{"https://client.example/cb", true},
		{"https://client.example/other", false},
		{"http://127.0.0.1:8080/oauth/callback", true},
		{"http://127.0.0.1:54321/oauth/callback", true}, // RFC 8252 dynamic loopback port
		{"http://127.0.0.1:54321/other", false},
		{"http://127.0.0.1:54321/oauth/callback?extra=1", false},
		{"http://localhost:9999/callback", true},
		{"http://attacker.example:8080/oauth/callback", false},
	}

	for _, tc := range cases {
		if got := MatchRedirectURI(registered, tc.candidate); got != tc.want {
			t.Errorf("MatchRedirectURI(%q) = %v, want %v", tc.candidate, got, tc.want)
		}
	}
}

func TestVerifyPKCES256(t *testing.T) {
	verifier := "dBjftJeZ4CVP-mB92K27uhbUJU1p1r_wW1gFWFOEjXk"
	sum := sha256.Sum256([]byte(verifier))
	challenge := base64.RawURLEncoding.EncodeToString(sum[:])

	if !VerifyPKCES256(verifier, challenge) {
		t.Fatal("expected valid PKCE S256 verifier to pass")
	}
	if VerifyPKCES256(verifier+"x", challenge) {
		t.Fatal("expected tampered verifier to fail")
	}
	if VerifyPKCES256("short", challenge) {
		t.Fatal("expected short verifier (<43 chars) to fail")
	}
	if VerifyPKCES256(verifier, "") {
		t.Fatal("expected empty challenge to fail")
	}
}

func TestValidateResource(t *testing.T) {
	expected := "https://uptime.example.com/mcp"

	got, err := ValidateResource("", expected)
	if err != nil || got != expected {
		t.Fatalf("empty resource: got (%q, %v), want (%q, nil)", got, err, expected)
	}
	got, err = ValidateResource("https://uptime.example.com/mcp/", expected)
	if err != nil || got != expected {
		t.Fatalf("trailing slash resource: got (%q, %v), want (%q, nil)", got, err, expected)
	}
	if _, err := ValidateResource("https://evil.example.com/mcp", expected); err == nil {
		t.Fatal("expected mismatched resource to fail")
	}
}

func TestParseAndValidateScopes(t *testing.T) {
	got, err := ParseAndValidateScopes("")
	if err != nil || len(got) != 1 || got[0] != ScopeRead {
		t.Fatalf("empty scope: got (%v, %v), want ([%s], nil)", got, err, ScopeRead)
	}

	got, err = ParseAndValidateScopes("mcp:read mcp:write mcp:read")
	if err != nil || len(got) != 2 || got[0] != ScopeRead || got[1] != ScopeWrite {
		t.Fatalf("dedupe scope: got (%v, %v), want ([mcp:read mcp:write], nil)", got, err)
	}

	if _, err := ParseAndValidateScopes("mcp:read admin"); err == nil {
		t.Fatal("expected unknown scope to fail")
	}
}

func TestMetadataEndpoints(t *testing.T) {
	srv := NewOAuthServer(nil, "https://uptime.example.com/", []string{"https://uptime.example.com"}, nil)

	// RFC 9728 Protected Resource Metadata
	rec := httptest.NewRecorder()
	srv.HandleProtectedResourceMetadata(rec, httptest.NewRequest(http.MethodGet, "/.well-known/oauth-protected-resource", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("PRM status = %d, want 200", rec.Code)
	}
	var prm map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &prm); err != nil {
		t.Fatalf("invalid PRM JSON: %v", err)
	}
	if prm["resource"] != "https://uptime.example.com/mcp" {
		t.Errorf("PRM resource = %v, want https://uptime.example.com/mcp", prm["resource"])
	}

	// RFC 8414 Authorization Server Metadata
	rec2 := httptest.NewRecorder()
	srv.HandleAuthorizationServerMetadata(rec2, httptest.NewRequest(http.MethodGet, "/.well-known/oauth-authorization-server", nil))
	if rec2.Code != http.StatusOK {
		t.Fatalf("ASM status = %d, want 200", rec2.Code)
	}
	var asm map[string]any
	if err := json.Unmarshal(rec2.Body.Bytes(), &asm); err != nil {
		t.Fatalf("invalid ASM JSON: %v", err)
	}
	if asm["issuer"] != "https://uptime.example.com" {
		t.Errorf("ASM issuer = %v", asm["issuer"])
	}
	if asm["authorization_endpoint"] != "https://uptime.example.com/oauth/authorize" {
		t.Errorf("ASM authorization_endpoint = %v", asm["authorization_endpoint"])
	}
	if asm["token_endpoint"] != "https://uptime.example.com/oauth/token" {
		t.Errorf("ASM token_endpoint = %v", asm["token_endpoint"])
	}
	if asm["registration_endpoint"] != "https://uptime.example.com/oauth/register" {
		t.Errorf("ASM registration_endpoint = %v", asm["registration_endpoint"])
	}
	if asm["revocation_endpoint"] != "https://uptime.example.com/oauth/revoke" {
		t.Errorf("ASM revocation_endpoint = %v", asm["revocation_endpoint"])
	}
}

func TestHandleRegisterValidation(t *testing.T) {
	srv := NewOAuthServer(nil, "https://uptime.example.com", nil, nil)

	cases := []struct {
		name string
		body string
	}{
		{"invalid json", `{`},
		{"missing redirect_uris", `{"client_name":"test"}`},
		{"insecure http non-loopback", `{"redirect_uris":["http://evil.example/cb"]}`},
		{"javascript scheme", `{"redirect_uris":["javascript:alert(1)"]}`},
		{"unsupported auth method", `{"redirect_uris":["https://example.com/cb"],"token_endpoint_auth_method":"private_key_jwt"}`},
		{"unsupported grant type", `{"redirect_uris":["https://example.com/cb"],"grant_types":["client_credentials"]}`},
		{"unsupported response type", `{"redirect_uris":["https://example.com/cb"],"response_types":["token"]}`},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/oauth/register", bytes.NewBufferString(tc.body))
			rec := httptest.NewRecorder()
			srv.HandleRegister(rec, req)
			if rec.Code != http.StatusBadRequest {
				t.Errorf("status = %d, want 400 (body: %s)", rec.Code, rec.Body.String())
			}
		})
	}
}

func TestWWWAuthenticateHeader(t *testing.T) {
	got := WWWAuthenticateHeader("https://uptime.example.com/.well-known/oauth-protected-resource", "insufficient_scope", "need write", "mcp:read mcp:write")
	for _, want := range []string{
		"Bearer ",
		`resource_metadata="https://uptime.example.com/.well-known/oauth-protected-resource"`,
		`error="insufficient_scope"`,
		`error_description="need write"`,
		`scope="mcp:read mcp:write"`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("header %q missing %q", got, want)
		}
	}
}
