package mcp

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"gorm.io/gorm"

	"github.com/fuomag9/uptime-kabomba/internal/models"
)

const (
	ScopeRead  = "mcp:read"
	ScopeWrite = "mcp:write"

	authCodeTTL     = 5 * time.Minute
	accessTokenTTL  = 1 * time.Hour
	refreshTokenTTL = 30 * 24 * time.Hour

	maxRedirectURILen   = 2048
	maxRedirectURICount = 10
	maxClientNameLen    = 128
)

var (
	SupportedScopes = []string{ScopeRead, ScopeWrite}

	customSchemeRegex = regexp.MustCompile(`^[a-z][a-z0-9+.-]*$`)
	dangerousSchemes  = map[string]bool{
		"javascript": true,
		"data":       true,
		"vbscript":   true,
		"file":       true,
		"blob":       true,
		"about":      true,
	}

	errInvalidGrant = errors.New("invalid_grant")
	errInvalidScope = errors.New("invalid_scope")
	errAccessDenied = errors.New("access_denied")
	errInvalidToken = errors.New("invalid_token")
)

// AuthContext holds the authenticated principal, OAuth client, and granted scopes for an MCP request.
type AuthContext struct {
	User     *models.User
	ClientID string
	Scopes   map[string]bool
}

// HasScope reports whether the bearer token includes the requested scope.
func (a *AuthContext) HasScope(scope string) bool {
	if a == nil {
		return false
	}
	return a.Scopes[scope]
}

// OAuthServer implements the built-in OAuth 2.1 Authorization Server for the MCP endpoint.
type OAuthServer struct {
	db             *gorm.DB
	issuer         string
	resourceURL    string
	allowedOrigins []string
	userFromCtx    func(context.Context) (*models.User, bool)
}

// NewOAuthServer constructs a new OAuthServer rooted at appURL.
func NewOAuthServer(db *gorm.DB, appURL string, allowedOrigins []string, userFromCtx func(context.Context) (*models.User, bool)) *OAuthServer {
	issuer := strings.TrimRight(strings.TrimSpace(appURL), "/")
	if issuer == "" {
		issuer = "http://localhost:3000"
	}
	normalizedOrigins := make([]string, 0, len(allowedOrigins))
	for _, o := range allowedOrigins {
		if trimmed := strings.TrimRight(strings.TrimSpace(o), "/"); trimmed != "" {
			normalizedOrigins = append(normalizedOrigins, trimmed)
		}
	}
	return &OAuthServer{
		db:             db,
		issuer:         issuer,
		resourceURL:    issuer + "/mcp",
		allowedOrigins: normalizedOrigins,
		userFromCtx:    userFromCtx,
	}
}

// Issuer returns the canonical authorization server issuer URL.
func (s *OAuthServer) Issuer() string {
	return s.issuer
}

// ResourceURL returns the canonical MCP protected resource URL.
func (s *OAuthServer) ResourceURL() string {
	return s.resourceURL
}

// ResourceMetadataURL returns the RFC 9728 protected resource metadata URL.
func (s *OAuthServer) ResourceMetadataURL() string {
	return s.issuer + "/.well-known/oauth-protected-resource"
}

// HashToken returns the lowercase hex-encoded SHA-256 hash of raw.
func HashToken(raw string) string {
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])
}

// GenerateRandomToken generates a URL-safe random token with the given prefix and entropy bytes.
func GenerateRandomToken(prefix string, numBytes int) (string, error) {
	b := make([]byte, numBytes)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("failed to generate random bytes: %w", err)
	}
	return prefix + base64.RawURLEncoding.EncodeToString(b), nil
}

func isLoopbackHost(host string) bool {
	h := strings.ToLower(host)
	return h == "localhost" || h == "127.0.0.1" || h == "::1"
}

// ValidateRedirectURI validates an OAuth 2.1 redirect URI according to RFC 8252 rules.
func ValidateRedirectURI(raw string) error {
	if raw == "" || len(raw) > maxRedirectURILen {
		return errors.New("redirect_uri must be non-empty and at most 2048 characters")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("invalid redirect_uri: %w", err)
	}
	if u.Fragment != "" {
		return errors.New("redirect_uri must not contain a fragment")
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme == "" {
		return errors.New("redirect_uri must include a scheme")
	}
	if dangerousSchemes[scheme] {
		return fmt.Errorf("redirect_uri scheme %q is not allowed", scheme)
	}
	switch scheme {
	case "https":
		if u.Hostname() == "" {
			return errors.New("https redirect_uri must include a host")
		}
		return nil
	case "http":
		if !isLoopbackHost(u.Hostname()) {
			return errors.New("http redirect_uri is only allowed for loopback hosts")
		}
		return nil
	default:
		if !customSchemeRegex.MatchString(scheme) {
			return fmt.Errorf("invalid redirect_uri scheme %q", scheme)
		}
		return nil
	}
}

// MatchRedirectURI matches candidate against registered URIs using exact match
// or RFC 8252 Section 7.3 dynamic loopback port matching.
func MatchRedirectURI(registered []string, candidate string) bool {
	for _, reg := range registered {
		if reg == candidate {
			return true
		}
	}
	candURL, err := url.Parse(candidate)
	if err != nil || strings.ToLower(candURL.Scheme) != "http" || !isLoopbackHost(candURL.Hostname()) {
		return false
	}
	for _, reg := range registered {
		regURL, err := url.Parse(reg)
		if err != nil {
			continue
		}
		if strings.ToLower(regURL.Scheme) != "http" || !isLoopbackHost(regURL.Hostname()) {
			continue
		}
		if strings.EqualFold(regURL.Hostname(), candURL.Hostname()) &&
			regURL.Path == candURL.Path &&
			regURL.RawQuery == candURL.RawQuery {
			return true
		}
	}
	return false
}

// VerifyPKCES256 verifies a PKCE S256 code_verifier against code_challenge in constant time.
func VerifyPKCES256(verifier, challenge string) bool {
	if len(verifier) < 43 || len(verifier) > 128 || challenge == "" {
		return false
	}
	sum := sha256.Sum256([]byte(verifier))
	computed := base64.RawURLEncoding.EncodeToString(sum[:])
	return subtle.ConstantTimeCompare([]byte(computed), []byte(challenge)) == 1
}

// ValidateResource validates an RFC 8707 resource indicator against the expected MCP URL.
func ValidateResource(resource, expected string) (string, error) {
	normExpected := strings.TrimRight(strings.TrimSpace(expected), "/")
	trimmed := strings.TrimSpace(resource)
	if trimmed == "" {
		return normExpected, nil
	}
	if strings.TrimRight(trimmed, "/") != normExpected {
		return "", fmt.Errorf("invalid resource indicator")
	}
	return normExpected, nil
}

// ParseAndValidateScopes parses a space-delimited scope string, defaulting empty to mcp:read.
func ParseAndValidateScopes(raw string) ([]string, error) {
	fields := strings.Fields(raw)
	if len(fields) == 0 {
		return []string{ScopeRead}, nil
	}
	seen := make(map[string]bool, len(fields))
	out := make([]string, 0, len(fields))
	for _, scope := range fields {
		if !slices.Contains(SupportedScopes, scope) {
			return nil, fmt.Errorf("unsupported scope %q", scope)
		}
		if !seen[scope] {
			seen[scope] = true
			out = append(out, scope)
		}
	}
	return out, nil
}

// WWWAuthenticateHeader builds an RFC 6750 + RFC 9728 WWW-Authenticate header value.
func WWWAuthenticateHeader(resourceMetadataURL, errCode, errDesc, scope string) string {
	parts := make([]string, 0, 4)
	if resourceMetadataURL != "" {
		parts = append(parts, fmt.Sprintf(`resource_metadata="%s"`, escapeHeaderParam(resourceMetadataURL)))
	}
	if errCode != "" {
		parts = append(parts, fmt.Sprintf(`error="%s"`, escapeHeaderParam(errCode)))
	}
	if errDesc != "" {
		parts = append(parts, fmt.Sprintf(`error_description="%s"`, escapeHeaderParam(errDesc)))
	}
	if scope != "" {
		parts = append(parts, fmt.Sprintf(`scope="%s"`, escapeHeaderParam(scope)))
	}
	if len(parts) == 0 {
		return "Bearer"
	}
	return "Bearer " + strings.Join(parts, ", ")
}

func escapeHeaderParam(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\r", " ", "\n", " ")
	return r.Replace(s)
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func writeOAuthError(w http.ResponseWriter, status int, errCode, desc string) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Pragma", "no-cache")
	writeJSON(w, status, map[string]string{
		"error":             errCode,
		"error_description": desc,
	})
}

func (s *OAuthServer) isAllowedOrigin(origin string) bool {
	if origin == "" {
		return true
	}
	norm := strings.TrimRight(strings.TrimSpace(origin), "/")
	if norm == s.issuer {
		return true
	}
	return slices.Contains(s.allowedOrigins, norm)
}

func (s *OAuthServer) loadClientRedirectURIs(client *models.MCPOAuthClient) ([]string, error) {
	var uris []string
	if err := json.Unmarshal([]byte(client.RedirectURIs), &uris); err != nil {
		return nil, err
	}
	return uris, nil
}

// revokeClientUserTokens revokes all active access and refresh tokens for (clientID, userID).
func revokeClientUserTokens(tx *gorm.DB, clientID string, userID int) {
	now := time.Now().UTC()
	tx.Model(&models.MCPOAuthAccessToken{}).
		Where("client_id = ? AND user_id = ? AND revoked_at IS NULL", clientID, userID).
		Update("revoked_at", now)
	tx.Model(&models.MCPOAuthRefreshToken{}).
		Where("client_id = ? AND user_id = ? AND revoked_at IS NULL", clientID, userID).
		Update("revoked_at", now)
}

// HandleProtectedResourceMetadata serves RFC 9728 OAuth Protected Resource Metadata.
func (s *OAuthServer) HandleProtectedResourceMetadata(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"resource":                 s.resourceURL,
		"authorization_servers":    []string{s.issuer},
		"scopes_supported":         SupportedScopes,
		"bearer_methods_supported": []string{"header"},
	})
}

// HandleAuthorizationServerMetadata serves RFC 8414 OAuth Authorization Server Metadata.
func (s *OAuthServer) HandleAuthorizationServerMetadata(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"issuer":                                s.issuer,
		"authorization_endpoint":                s.issuer + "/oauth/authorize",
		"token_endpoint":                        s.issuer + "/oauth/token",
		"registration_endpoint":                 s.issuer + "/oauth/register",
		"revocation_endpoint":                   s.issuer + "/oauth/revoke",
		"response_types_supported":              []string{"code"},
		"grant_types_supported":                 []string{"authorization_code", "refresh_token"},
		"code_challenge_methods_supported":      []string{"S256"},
		"token_endpoint_auth_methods_supported": []string{"none", "client_secret_post", "client_secret_basic"},
		"revocation_endpoint_auth_methods_supported": []string{"none", "client_secret_post", "client_secret_basic"},
		"scopes_supported":                           SupportedScopes,
	})
}

type dcrRequest struct {
	ClientName              string   `json:"client_name"`
	RedirectURIs            []string `json:"redirect_uris"`
	GrantTypes              []string `json:"grant_types"`
	ResponseTypes           []string `json:"response_types"`
	TokenEndpointAuthMethod string   `json:"token_endpoint_auth_method"`
}

// HandleRegister implements RFC 7591 Dynamic Client Registration (POST /oauth/register).
func (s *OAuthServer) HandleRegister(w http.ResponseWriter, r *http.Request) {
	var req dcrRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeOAuthError(w, http.StatusBadRequest, "invalid_client_metadata", "Invalid JSON body")
		return
	}

	if len(req.RedirectURIs) == 0 || len(req.RedirectURIs) > maxRedirectURICount {
		writeOAuthError(w, http.StatusBadRequest, "invalid_redirect_uri", "redirect_uris must contain between 1 and 10 URIs")
		return
	}
	for _, uri := range req.RedirectURIs {
		if err := ValidateRedirectURI(uri); err != nil {
			writeOAuthError(w, http.StatusBadRequest, "invalid_redirect_uri", err.Error())
			return
		}
	}

	clientName := strings.TrimSpace(req.ClientName)
	if clientName == "" {
		clientName = "MCP Client"
	}
	if len(clientName) > maxClientNameLen {
		clientName = clientName[:maxClientNameLen]
	}

	authMethod := strings.TrimSpace(req.TokenEndpointAuthMethod)
	if authMethod == "" {
		authMethod = "none"
	}
	if authMethod != "none" && authMethod != "client_secret_post" && authMethod != "client_secret_basic" {
		writeOAuthError(w, http.StatusBadRequest, "invalid_client_metadata", "Unsupported token_endpoint_auth_method")
		return
	}

	grantTypes := req.GrantTypes
	if len(grantTypes) == 0 {
		grantTypes = []string{"authorization_code", "refresh_token"}
	} else {
		for _, gt := range grantTypes {
			if gt != "authorization_code" && gt != "refresh_token" {
				writeOAuthError(w, http.StatusBadRequest, "invalid_client_metadata", fmt.Sprintf("Unsupported grant_type %q", gt))
				return
			}
		}
	}

	responseTypes := req.ResponseTypes
	if len(responseTypes) == 0 {
		responseTypes = []string{"code"}
	} else {
		for _, rt := range responseTypes {
			if rt != "code" {
				writeOAuthError(w, http.StatusBadRequest, "invalid_client_metadata", fmt.Sprintf("Unsupported response_type %q", rt))
				return
			}
		}
	}

	clientID, err := GenerateRandomToken("mcp_", 24)
	if err != nil {
		writeOAuthError(w, http.StatusInternalServerError, "server_error", "Failed to generate client credentials")
		return
	}

	var clientSecret string
	var secretHash *string
	if authMethod != "none" {
		clientSecret, err = GenerateRandomToken("mcps_", 32)
		if err != nil {
			writeOAuthError(w, http.StatusInternalServerError, "server_error", "Failed to generate client secret")
			return
		}
		h := HashToken(clientSecret)
		secretHash = &h
	}

	redirectJSON, _ := json.Marshal(req.RedirectURIs)
	grantsJSON, _ := json.Marshal(grantTypes)
	now := time.Now().UTC()

	client := models.MCPOAuthClient{
		ClientID:                clientID,
		ClientSecretHash:        secretHash,
		ClientName:              clientName,
		RedirectURIs:            string(redirectJSON),
		GrantTypes:              string(grantsJSON),
		TokenEndpointAuthMethod: authMethod,
		CreatedAt:               now,
	}

	if err := s.db.Create(&client).Error; err != nil {
		log.Printf("MCP OAuth DCR: failed to save client: %v", err)
		writeOAuthError(w, http.StatusInternalServerError, "server_error", "Failed to register client")
		return
	}

	resp := map[string]any{
		"client_id":                  client.ClientID,
		"client_id_issued_at":        now.Unix(),
		"client_name":                client.ClientName,
		"redirect_uris":              req.RedirectURIs,
		"grant_types":                grantTypes,
		"response_types":             responseTypes,
		"token_endpoint_auth_method": authMethod,
	}
	if clientSecret != "" {
		resp["client_secret"] = clientSecret
		resp["client_secret_expires_at"] = 0
	}

	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Pragma", "no-cache")
	writeJSON(w, http.StatusCreated, resp)
}

func (s *OAuthServer) validateAuthorizationParams(clientID, redirectURI, responseType, scopeRaw, resourceRaw, codeChallenge, codeChallengeMethod string) (*models.MCPOAuthClient, []string, string, error) {
	if responseType != "code" {
		return nil, nil, "", errors.New("response_type must be 'code'")
	}
	if clientID == "" {
		return nil, nil, "", errors.New("client_id is required")
	}

	var client models.MCPOAuthClient
	if err := s.db.Where("client_id = ?", clientID).First(&client).Error; err != nil {
		return nil, nil, "", errors.New("Unknown client_id")
	}

	registered, err := s.loadClientRedirectURIs(&client)
	if err != nil {
		return nil, nil, "", errors.New("Invalid client configuration")
	}
	if redirectURI == "" || !MatchRedirectURI(registered, redirectURI) {
		return nil, nil, "", errors.New("redirect_uri does not match registered client URIs")
	}

	if codeChallengeMethod != "S256" || len(codeChallenge) < 43 || len(codeChallenge) > 128 {
		return nil, nil, "", errors.New("Valid PKCE code_challenge with code_challenge_method=S256 is required")
	}

	scopes, err := ParseAndValidateScopes(scopeRaw)
	if err != nil {
		return nil, nil, "", err
	}

	resource, err := ValidateResource(resourceRaw, s.resourceURL)
	if err != nil {
		return nil, nil, "", err
	}

	return &client, scopes, resource, nil
}

// HandleAuthorizeInfo returns client and request metadata for the consent page.
// Protected by web session AuthMiddleware.
func (s *OAuthServer) HandleAuthorizeInfo(w http.ResponseWriter, r *http.Request) {
	user, ok := s.userFromCtx(r.Context())
	if !ok {
		writeOAuthError(w, http.StatusUnauthorized, "unauthorized", "Authentication required")
		return
	}

	q := r.URL.Query()
	clientID := q.Get("client_id")
	redirectURI := q.Get("redirect_uri")
	responseType := q.Get("response_type")
	scopeRaw := q.Get("scope")
	resourceRaw := q.Get("resource")
	state := q.Get("state")
	codeChallenge := q.Get("code_challenge")
	codeChallengeMethod := q.Get("code_challenge_method")

	client, scopes, resource, err := s.validateAuthorizationParams(
		clientID, redirectURI, responseType, scopeRaw, resourceRaw, codeChallenge, codeChallengeMethod,
	)
	if err != nil {
		writeOAuthError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"client_id":             client.ClientID,
		"client_name":           client.ClientName,
		"redirect_uri":          redirectURI,
		"requested_scopes":      scopes,
		"available_scopes":      SupportedScopes,
		"resource":              resource,
		"state":                 state,
		"code_challenge":        codeChallenge,
		"code_challenge_method": codeChallengeMethod,
		"user": map[string]any{
			"id":       user.ID,
			"username": user.Username,
			"email":    user.Email,
		},
	})
}

type approveRequest struct {
	Approve             bool     `json:"approve"`
	ClientID            string   `json:"client_id"`
	RedirectURI         string   `json:"redirect_uri"`
	Scopes              []string `json:"scopes"`
	Resource            string   `json:"resource"`
	State               string   `json:"state"`
	CodeChallenge       string   `json:"code_challenge"`
	CodeChallengeMethod string   `json:"code_challenge_method"`
}

// HandleApprove processes the user's consent decision and returns the OAuth redirect URL.
// Protected by web session AuthMiddleware.
func (s *OAuthServer) HandleApprove(w http.ResponseWriter, r *http.Request) {
	user, ok := s.userFromCtx(r.Context())
	if !ok {
		writeOAuthError(w, http.StatusUnauthorized, "unauthorized", "Authentication required")
		return
	}

	if ct := r.Header.Get("Content-Type"); !strings.Contains(strings.ToLower(ct), "application/json") {
		writeOAuthError(w, http.StatusUnsupportedMediaType, "invalid_request", "Content-Type must be application/json")
		return
	}
	if origin := r.Header.Get("Origin"); origin != "" && !s.isAllowedOrigin(origin) {
		writeOAuthError(w, http.StatusForbidden, "invalid_request", "Cross-origin request rejected")
		return
	}

	var req approveRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeOAuthError(w, http.StatusBadRequest, "invalid_request", "Invalid JSON body")
		return
	}

	client, _, resource, err := s.validateAuthorizationParams(
		req.ClientID, req.RedirectURI, "code", strings.Join(req.Scopes, " "), req.Resource, req.CodeChallenge, req.CodeChallengeMethod,
	)
	if err != nil {
		writeOAuthError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}

	redirectTarget, err := url.Parse(req.RedirectURI)
	if err != nil {
		writeOAuthError(w, http.StatusBadRequest, "invalid_request", "Invalid redirect_uri")
		return
	}
	params := redirectTarget.Query()

	if !req.Approve {
		params.Set("error", "access_denied")
		params.Set("error_description", "User denied authorization")
		if req.State != "" {
			params.Set("state", req.State)
		}
		redirectTarget.RawQuery = params.Encode()
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, map[string]string{
			"redirect_url": redirectTarget.String(),
		})
		return
	}

	// Ensure non-empty valid scope list; granting mcp:write always includes mcp:read.
	granted, err := ParseAndValidateScopes(strings.Join(req.Scopes, " "))
	if err != nil || len(granted) == 0 {
		writeOAuthError(w, http.StatusBadRequest, "invalid_scope", "Select at least one valid scope")
		return
	}
	if slices.Contains(granted, ScopeWrite) && !slices.Contains(granted, ScopeRead) {
		granted = append([]string{ScopeRead}, granted...)
	}

	rawCode, err := GenerateRandomToken("", 32)
	if err != nil {
		writeOAuthError(w, http.StatusInternalServerError, "server_error", "Failed to generate authorization code")
		return
	}

	now := time.Now().UTC()
	codeRecord := models.MCPOAuthCode{
		CodeHash:            HashToken(rawCode),
		ClientID:            client.ClientID,
		UserID:              user.ID,
		RedirectURI:         req.RedirectURI,
		Scopes:              strings.Join(granted, " "),
		Resource:            resource,
		CodeChallenge:       req.CodeChallenge,
		CodeChallengeMethod: "S256",
		ExpiresAt:           now.Add(authCodeTTL),
		CreatedAt:           now,
	}

	if err := s.db.Create(&codeRecord).Error; err != nil {
		log.Printf("MCP OAuth approve: failed to store auth code: %v", err)
		writeOAuthError(w, http.StatusInternalServerError, "server_error", "Failed to issue authorization code")
		return
	}

	params.Set("code", rawCode)
	if req.State != "" {
		params.Set("state", req.State)
	}
	redirectTarget.RawQuery = params.Encode()

	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Pragma", "no-cache")
	writeJSON(w, http.StatusOK, map[string]string{
		"redirect_url": redirectTarget.String(),
	})
}

func (s *OAuthServer) authenticateClient(r *http.Request, allowAnonymous bool) (*models.MCPOAuthClient, error) {
	clientID := r.FormValue("client_id")
	clientSecret := r.FormValue("client_secret")

	if basicID, basicSecret, ok := r.BasicAuth(); ok {
		if unescID, err := url.QueryUnescape(basicID); err == nil {
			basicID = unescID
		}
		if unescSecret, err := url.QueryUnescape(basicSecret); err == nil {
			basicSecret = unescSecret
		}
		clientID = basicID
		clientSecret = basicSecret
	}

	if clientID == "" {
		if allowAnonymous {
			return nil, nil
		}
		return nil, errors.New("missing client_id")
	}

	var client models.MCPOAuthClient
	if err := s.db.Where("client_id = ?", clientID).First(&client).Error; err != nil {
		return nil, errors.New("invalid client")
	}

	if client.TokenEndpointAuthMethod != "none" {
		if client.ClientSecretHash == nil || clientSecret == "" {
			return nil, errors.New("missing client_secret")
		}
		presentedHash := HashToken(clientSecret)
		if subtle.ConstantTimeCompare([]byte(presentedHash), []byte(*client.ClientSecretHash)) != 1 {
			return nil, errors.New("invalid client credentials")
		}
	}

	return &client, nil
}

// HandleToken implements the OAuth 2.1 token endpoint (POST /oauth/token).
func (s *OAuthServer) HandleToken(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Pragma", "no-cache")

	if err := r.ParseForm(); err != nil {
		writeOAuthError(w, http.StatusBadRequest, "invalid_request", "Invalid form payload")
		return
	}

	client, err := s.authenticateClient(r, false)
	if err != nil {
		writeOAuthError(w, http.StatusUnauthorized, "invalid_client", err.Error())
		return
	}

	grantType := r.FormValue("grant_type")
	switch grantType {
	case "authorization_code":
		s.handleAuthCodeGrant(w, r, client)
	case "refresh_token":
		s.handleRefreshTokenGrant(w, r, client)
	default:
		writeOAuthError(w, http.StatusBadRequest, "unsupported_grant_type", "Supported grant types are authorization_code and refresh_token")
	}
}

func (s *OAuthServer) issueTokenPair(tx *gorm.DB, clientID string, userID int, scopes, resource string) (accessToken, refreshToken string, expiresIn int, err error) {
	accessToken, err = GenerateRandomToken("mcat_", 32)
	if err != nil {
		return "", "", 0, err
	}
	refreshToken, err = GenerateRandomToken("mcrt_", 32)
	if err != nil {
		return "", "", 0, err
	}

	now := time.Now().UTC()
	at := models.MCPOAuthAccessToken{
		TokenHash: HashToken(accessToken),
		ClientID:  clientID,
		UserID:    userID,
		Scopes:    scopes,
		Resource:  resource,
		ExpiresAt: now.Add(accessTokenTTL),
		CreatedAt: now,
	}
	rt := models.MCPOAuthRefreshToken{
		TokenHash: HashToken(refreshToken),
		ClientID:  clientID,
		UserID:    userID,
		Scopes:    scopes,
		Resource:  resource,
		ExpiresAt: now.Add(refreshTokenTTL),
		CreatedAt: now,
	}
	if err := tx.Create(&at).Error; err != nil {
		return "", "", 0, err
	}
	if err := tx.Create(&rt).Error; err != nil {
		return "", "", 0, err
	}
	return accessToken, refreshToken, int(accessTokenTTL.Seconds()), nil
}

func (s *OAuthServer) handleAuthCodeGrant(w http.ResponseWriter, r *http.Request, client *models.MCPOAuthClient) {
	rawCode := r.FormValue("code")
	redirectURI := r.FormValue("redirect_uri")
	codeVerifier := r.FormValue("code_verifier")
	resourceRaw := r.FormValue("resource")

	if rawCode == "" || redirectURI == "" || codeVerifier == "" {
		writeOAuthError(w, http.StatusBadRequest, "invalid_request", "code, redirect_uri, and code_verifier are required")
		return
	}

	codeHash := HashToken(rawCode)
	var (
		accessToken  string
		refreshToken string
		expiresIn    int
		grantedScope string
	)

	err := s.db.Transaction(func(tx *gorm.DB) error {
		var code models.MCPOAuthCode
		if err := tx.Where("code_hash = ?", codeHash).First(&code).Error; err != nil {
			return errInvalidGrant
		}

		// Replay detection: reusing an already-consumed code revokes all active tokens for this client+user.
		if code.UsedAt != nil {
			revokeClientUserTokens(tx, code.ClientID, code.UserID)
			return errInvalidGrant
		}

		now := time.Now().UTC()
		if now.After(code.ExpiresAt) {
			return errInvalidGrant
		}
		if code.ClientID != client.ClientID {
			return errInvalidGrant
		}
		if code.RedirectURI != redirectURI {
			return errInvalidGrant
		}
		if resourceRaw != "" && strings.TrimRight(strings.TrimSpace(resourceRaw), "/") != code.Resource {
			return errInvalidGrant
		}
		if !VerifyPKCES256(codeVerifier, code.CodeChallenge) {
			return errInvalidGrant
		}

		var user models.User
		if err := tx.Where("id = ? AND active = ?", code.UserID, true).First(&user).Error; err != nil {
			return errInvalidGrant
		}

		// Atomically mark code used.
		res := tx.Model(&models.MCPOAuthCode{}).
			Where("id = ? AND used_at IS NULL AND expires_at > ?", code.ID, now).
			Update("used_at", now)
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected != 1 {
			revokeClientUserTokens(tx, code.ClientID, code.UserID)
			return errInvalidGrant
		}

		var issueErr error
		accessToken, refreshToken, expiresIn, issueErr = s.issueTokenPair(tx, code.ClientID, code.UserID, code.Scopes, code.Resource)
		if issueErr != nil {
			return issueErr
		}
		grantedScope = code.Scopes
		return nil
	})

	if err != nil {
		if errors.Is(err, errInvalidGrant) {
			writeOAuthError(w, http.StatusBadRequest, "invalid_grant", "Authorization code is invalid, expired, or already used")
			return
		}
		log.Printf("MCP OAuth token exchange failed: %v", err)
		writeOAuthError(w, http.StatusInternalServerError, "server_error", "Failed to issue tokens")
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"access_token":  accessToken,
		"token_type":    "Bearer",
		"expires_in":    expiresIn,
		"refresh_token": refreshToken,
		"scope":         grantedScope,
	})
}

func (s *OAuthServer) handleRefreshTokenGrant(w http.ResponseWriter, r *http.Request, client *models.MCPOAuthClient) {
	rawRefresh := r.FormValue("refresh_token")
	resourceRaw := r.FormValue("resource")
	scopeRaw := r.FormValue("scope")

	if rawRefresh == "" {
		writeOAuthError(w, http.StatusBadRequest, "invalid_request", "refresh_token is required")
		return
	}

	refreshHash := HashToken(rawRefresh)
	var (
		accessToken  string
		refreshToken string
		expiresIn    int
		grantedScope string
	)

	err := s.db.Transaction(func(tx *gorm.DB) error {
		var stored models.MCPOAuthRefreshToken
		if err := tx.Where("token_hash = ?", refreshHash).First(&stored).Error; err != nil {
			return errInvalidGrant
		}

		// Reuse detection: presenting an already-rotated refresh token revokes all tokens for this client+user.
		if stored.RevokedAt != nil {
			revokeClientUserTokens(tx, stored.ClientID, stored.UserID)
			return errInvalidGrant
		}

		now := time.Now().UTC()
		if now.After(stored.ExpiresAt) {
			return errInvalidGrant
		}
		if stored.ClientID != client.ClientID {
			return errInvalidGrant
		}
		if resourceRaw != "" && strings.TrimRight(strings.TrimSpace(resourceRaw), "/") != stored.Resource {
			return errInvalidGrant
		}

		grantedScope = stored.Scopes
		if strings.TrimSpace(scopeRaw) != "" {
			requested, err := ParseAndValidateScopes(scopeRaw)
			if err != nil {
				return errInvalidScope
			}
			allowed := strings.Fields(stored.Scopes)
			for _, sc := range requested {
				if !slices.Contains(allowed, sc) {
					return errInvalidScope
				}
			}
			grantedScope = strings.Join(requested, " ")
		}

		var user models.User
		if err := tx.Where("id = ? AND active = ?", stored.UserID, true).First(&user).Error; err != nil {
			return errInvalidGrant
		}

		// Atomically revoke presented refresh token to rotate it.
		res := tx.Model(&models.MCPOAuthRefreshToken{}).
			Where("id = ? AND revoked_at IS NULL AND expires_at > ?", stored.ID, now).
			Update("revoked_at", now)
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected != 1 {
			revokeClientUserTokens(tx, stored.ClientID, stored.UserID)
			return errInvalidGrant
		}

		var issueErr error
		accessToken, refreshToken, expiresIn, issueErr = s.issueTokenPair(tx, stored.ClientID, stored.UserID, grantedScope, stored.Resource)
		return issueErr
	})

	if err != nil {
		if errors.Is(err, errInvalidScope) {
			writeOAuthError(w, http.StatusBadRequest, "invalid_scope", "Requested scope exceeds original grant")
			return
		}
		if errors.Is(err, errInvalidGrant) {
			writeOAuthError(w, http.StatusBadRequest, "invalid_grant", "Refresh token is invalid, expired, or revoked")
			return
		}
		log.Printf("MCP OAuth refresh failed: %v", err)
		writeOAuthError(w, http.StatusInternalServerError, "server_error", "Failed to refresh tokens")
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"access_token":  accessToken,
		"token_type":    "Bearer",
		"expires_in":    expiresIn,
		"refresh_token": refreshToken,
		"scope":         grantedScope,
	})
}

// HandleRevoke implements RFC 7009 OAuth 2.0 Token Revocation (POST /oauth/revoke).
func (s *OAuthServer) HandleRevoke(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		w.WriteHeader(http.StatusOK)
		return
	}

	client, err := s.authenticateClient(r, true)
	if err != nil {
		writeOAuthError(w, http.StatusUnauthorized, "invalid_client", err.Error())
		return
	}

	token := r.FormValue("token")
	if token == "" {
		w.WriteHeader(http.StatusOK)
		return
	}

	tokenHash := HashToken(token)
	now := time.Now().UTC()

	_ = s.db.Transaction(func(tx *gorm.DB) error {
		var rt models.MCPOAuthRefreshToken
		if err := tx.Where("token_hash = ?", tokenHash).First(&rt).Error; err == nil {
			if client == nil || rt.ClientID == client.ClientID {
				revokeClientUserTokens(tx, rt.ClientID, rt.UserID)
			}
			return nil
		}

		var at models.MCPOAuthAccessToken
		if err := tx.Where("token_hash = ?", tokenHash).First(&at).Error; err == nil {
			if client == nil || at.ClientID == client.ClientID {
				tx.Model(&models.MCPOAuthAccessToken{}).
					Where("id = ? AND revoked_at IS NULL", at.ID).
					Update("revoked_at", now)
			}
		}
		return nil
	})

	w.WriteHeader(http.StatusOK)
}

// GrantSummary represents an active MCP OAuth client grant for the settings UI.
type GrantSummary struct {
	ClientID   string     `json:"client_id"`
	ClientName string     `json:"client_name"`
	Scopes     []string   `json:"scopes"`
	CreatedAt  time.Time  `json:"created_at"`
	LastUsedAt *time.Time `json:"last_used_at,omitempty"`
}

// HandleListGrants returns active MCP OAuth client grants for the authenticated user.
func (s *OAuthServer) HandleListGrants(w http.ResponseWriter, r *http.Request) {
	user, ok := s.userFromCtx(r.Context())
	if !ok {
		writeOAuthError(w, http.StatusUnauthorized, "unauthorized", "Authentication required")
		return
	}

	now := time.Now().UTC()
	var accessTokens []models.MCPOAuthAccessToken
	if err := s.db.Where("user_id = ? AND revoked_at IS NULL AND expires_at > ?", user.ID, now).
		Find(&accessTokens).Error; err != nil {
		writeOAuthError(w, http.StatusInternalServerError, "server_error", "Failed to load grants")
		return
	}

	var refreshTokens []models.MCPOAuthRefreshToken
	if err := s.db.Where("user_id = ? AND revoked_at IS NULL AND expires_at > ?", user.ID, now).
		Find(&refreshTokens).Error; err != nil {
		writeOAuthError(w, http.StatusInternalServerError, "server_error", "Failed to load grants")
		return
	}

	type agg struct {
		clientID   string
		scopes     map[string]bool
		createdAt  time.Time
		lastUsedAt *time.Time
	}
	byClient := make(map[string]*agg)
	ensure := func(clientID, scopesRaw string, createdAt time.Time, lastUsed *time.Time) {
		a, exists := byClient[clientID]
		if !exists {
			a = &agg{
				clientID:  clientID,
				scopes:    make(map[string]bool),
				createdAt: createdAt,
			}
			byClient[clientID] = a
		}
		if createdAt.Before(a.createdAt) {
			a.createdAt = createdAt
		}
		for _, sc := range strings.Fields(scopesRaw) {
			a.scopes[sc] = true
		}
		if lastUsed != nil && (a.lastUsedAt == nil || lastUsed.After(*a.lastUsedAt)) {
			t := *lastUsed
			a.lastUsedAt = &t
		}
	}

	for _, at := range accessTokens {
		ensure(at.ClientID, at.Scopes, at.CreatedAt, at.LastUsedAt)
	}
	for _, rt := range refreshTokens {
		ensure(rt.ClientID, rt.Scopes, rt.CreatedAt, nil)
	}

	if len(byClient) == 0 {
		writeJSON(w, http.StatusOK, []GrantSummary{})
		return
	}

	clientIDs := make([]string, 0, len(byClient))
	for id := range byClient {
		clientIDs = append(clientIDs, id)
	}
	var clients []models.MCPOAuthClient
	s.db.Where("client_id IN ?", clientIDs).Find(&clients)
	names := make(map[string]string, len(clients))
	for _, c := range clients {
		names[c.ClientID] = c.ClientName
	}

	grants := make([]GrantSummary, 0, len(byClient))
	for _, a := range byClient {
		scopeList := make([]string, 0, len(a.scopes))
		for _, sName := range SupportedScopes {
			if a.scopes[sName] {
				scopeList = append(scopeList, sName)
			}
		}
		name := names[a.clientID]
		if name == "" {
			name = "MCP Client"
		}
		grants = append(grants, GrantSummary{
			ClientID:   a.clientID,
			ClientName: name,
			Scopes:     scopeList,
			CreatedAt:  a.createdAt,
			LastUsedAt: a.lastUsedAt,
		})
	}

	writeJSON(w, http.StatusOK, grants)
}

// HandleRevokeGrant revokes all active MCP OAuth tokens and unused codes for (user.ID, clientId).
func (s *OAuthServer) HandleRevokeGrant(w http.ResponseWriter, r *http.Request) {
	user, ok := s.userFromCtx(r.Context())
	if !ok {
		writeOAuthError(w, http.StatusUnauthorized, "unauthorized", "Authentication required")
		return
	}

	clientID := chi.URLParam(r, "clientId")
	if clientID == "" {
		writeOAuthError(w, http.StatusBadRequest, "invalid_request", "clientId is required")
		return
	}

	err := s.db.Transaction(func(tx *gorm.DB) error {
		revokeClientUserTokens(tx, clientID, user.ID)
		now := time.Now().UTC()
		tx.Model(&models.MCPOAuthCode{}).
			Where("client_id = ? AND user_id = ? AND used_at IS NULL", clientID, user.ID).
			Update("used_at", now)
		return nil
	})
	if err != nil {
		writeOAuthError(w, http.StatusInternalServerError, "server_error", "Failed to revoke grant")
		return
	}

	w.WriteHeader(http.StatusNoContent)
}

// AuthenticateBearer validates an Authorization: Bearer token against mcp_oauth_access_tokens.
// It NEVER reads cookies or query parameters.
func (s *OAuthServer) AuthenticateBearer(r *http.Request) (*AuthContext, error) {
	authHeader := r.Header.Get("Authorization")
	if authHeader == "" {
		return nil, errInvalidToken
	}
	parts := strings.SplitN(authHeader, " ", 2)
	if len(parts) != 2 || !strings.EqualFold(parts[0], "Bearer") || strings.TrimSpace(parts[1]) == "" {
		return nil, errInvalidToken
	}
	rawToken := strings.TrimSpace(parts[1])
	tokenHash := HashToken(rawToken)

	now := time.Now().UTC()
	var token models.MCPOAuthAccessToken
	if err := s.db.Where("token_hash = ? AND revoked_at IS NULL AND expires_at > ?", tokenHash, now).
		First(&token).Error; err != nil {
		return nil, errInvalidToken
	}

	if strings.TrimRight(token.Resource, "/") != strings.TrimRight(s.resourceURL, "/") {
		return nil, errInvalidToken
	}

	var user models.User
	if err := s.db.Where("id = ? AND active = ?", token.UserID, true).First(&user).Error; err != nil {
		return nil, errInvalidToken
	}

	// Throttled last_used_at update to avoid a write on every single tool call.
	if token.LastUsedAt == nil || now.Sub(*token.LastUsedAt) > time.Minute {
		s.db.Model(&models.MCPOAuthAccessToken{}).
			Where("id = ?", token.ID).
			Update("last_used_at", now)
	}

	scopeSet := make(map[string]bool)
	for _, sc := range strings.Fields(token.Scopes) {
		scopeSet[sc] = true
	}

	return &AuthContext{
		User:     &user,
		ClientID: token.ClientID,
		Scopes:   scopeSet,
	}, nil
}
