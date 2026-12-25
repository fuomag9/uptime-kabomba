package api

import (
	"context"
	"crypto/subtle"
	"log"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
	"github.com/go-chi/cors"
	"gorm.io/gorm"

	"github.com/fuomag9/uptime-kabomba/internal/config"
	"github.com/fuomag9/uptime-kabomba/internal/mcp"
	"github.com/fuomag9/uptime-kabomba/internal/monitor"
	"github.com/fuomag9/uptime-kabomba/internal/notification"
	"github.com/fuomag9/uptime-kabomba/internal/oauth"
	"github.com/fuomag9/uptime-kabomba/internal/websocket"
)

// NewRouter creates a new HTTP router
func NewRouter(ctx context.Context, cfg *config.Config, db *gorm.DB, hub *websocket.Hub, executor *monitor.Executor, dispatcher *notification.Dispatcher) http.Handler {
	r := chi.NewRouter()

	// Trusted reverse proxies allowed to set X-Forwarded-For (see ClientIP).
	// Deliberately NOT using chi's middleware.RealIP here: it trusts
	// X-Forwarded-For/X-Real-IP/True-Client-IP from any client unconditionally,
	// which let a caller mint a fresh rate-limit bucket per request just by
	// varying the header - defeating both the global and auth rate limiters.
	trustedProxies := ParseTrustedProxies(cfg.TrustedProxies)

	// Middleware
	r.Use(middleware.RequestID)
	r.Use(middleware.Logger)
	r.Use(middleware.Recoverer)
	r.Use(middleware.Compress(5))

	// Security headers
	r.Use(SecurityHeadersMiddleware(cfg))

	// Request body size limit (10MB)
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			r.Body = http.MaxBytesReader(w, r.Body, 10<<20) // 10MB limit
			next.ServeHTTP(w, r)
		})
	})

	// Global rate limiter - 100 requests per minute per IP
	globalLimiter := NewRateLimiter(100.0/60.0, 20)
	globalLimiter.CleanupOldLimiters(ctx)
	r.Use(RateLimitMiddleware(globalLimiter, trustedProxies))

	// Strict rate limiter for auth endpoints - 5 requests per 15 minutes, burst of 2
	authLimiter := NewRateLimiter(5.0/900.0, 2)
	authLimiter.CleanupOldLimiters(ctx)

	// Per-account login lockout, independent of the (now un-spoofable, but
	// still shared-per-proxy) IP-based limiter above.
	loginAttempts := NewLoginAttemptTracker()
	loginAttempts.Cleanup(ctx)

	// Per-user rate limiter for the notification test endpoint - separate
	// bucket/map from authLimiter so testing notifications never contends
	// with login attempts.
	notificationTestLimiter := NewRateLimiter(5.0/900.0, 2)
	notificationTestLimiter.CleanupOldLimiters(ctx)

	// Initialize OAuth client if enabled
	// Discovery is now lazy, so initialization won't fail even if OIDC provider is unreachable
	var oauthClient *oauth.Client
	if cfg.OAuth != nil && cfg.OAuth.Enabled {
		var err error
		oauthClient, err = oauth.NewClient(cfg.OAuth)
		if err != nil {
			// This should only happen if OAuth config is invalid (not provider unreachable)
			log.Printf("WARNING: Failed to initialize OAuth client: %v", err)
			log.Println("OAuth authentication will be disabled")
		} else {
			log.Println("OAuth client initialized (discovery will occur on first use)")
		}
	}

	// Initialize built-in OAuth 2.1 + MCP server if enabled
	var mcpOAuthServer *mcp.OAuthServer
	var mcpServer *mcp.Server
	if cfg.MCPEnabled {
		mcpOAuthServer = mcp.NewOAuthServer(db, cfg.AppURL, cfg.CORSOrigins, UserFromContext)
		mcpServer = mcp.NewServer(db, mcpOAuthServer, executor, dispatcher)
		log.Printf("MCP OAuth 2.1 server initialized (resource: %s)", mcpOAuthServer.ResourceURL())
	}

	// Existing application routes with strict CORS (configured origins + credentials)
	r.Group(func(r chi.Router) {
		r.Use(cors.Handler(cors.Options{
			AllowedOrigins:   cfg.CORSOrigins,
			AllowedMethods:   []string{"GET", "POST", "PUT", "DELETE", "OPTIONS"},
			AllowedHeaders:   []string{"Accept", "Authorization", "Content-Type", "X-CSRF-Token", "X-Status-Page-Password", "X-API-Key"},
			ExposedHeaders:   []string{"Link"},
			AllowCredentials: true,
			MaxAge:           300,
		}))

		// API routes
		r.Route("/api", func(r chi.Router) {
			// Auth routes with strict rate limiting
			r.With(StrictRateLimitMiddleware(authLimiter, trustedProxies)).Post("/auth/login", HandleLogin(db, cfg, loginAttempts))
			r.Post("/auth/logout", HandleLogout(db, cfg))
			r.Post("/auth/refresh", HandleRefreshToken(db, cfg))
			r.With(StrictRateLimitMiddleware(authLimiter, trustedProxies)).Post("/auth/setup", HandleSetup(db, cfg))
			r.Get("/auth/status", HandleGetSetupStatus(db))

			// Public status page endpoint (no auth required)
			r.Get("/status/{slug}", HandleGetPublicStatusPage(db))

			// Always expose OAuth config so frontend can detect disabled state without 404
			r.Get("/auth/oauth/config", HandleGetOAuthConfig(cfg))

			// OAuth routes (if enabled)
			if oauthClient != nil {
				r.Get("/auth/oauth/authorize", HandleOAuthAuthorize(db, cfg, oauthClient))
				r.Get("/auth/oauth/callback", HandleOAuthCallback(db, cfg, oauthClient))
				r.With(StrictRateLimitMiddleware(authLimiter, trustedProxies)).Post("/auth/oauth/link", HandleOAuthLinkAccount(db, cfg))
			}

			// Protected routes
			r.Group(func(r chi.Router) {
				r.Use(AuthMiddleware(cfg.JWTSecret, db))

				// User routes
				r.Get("/user/me", HandleGetCurrentUser(db))

				// Settings routes
				r.Get("/settings", HandleGetUserSettings(db))
				r.Put("/settings", HandleUpdateUserSettings(db))
				r.With(StrictRateLimitMiddleware(authLimiter, trustedProxies)).Post("/user/change-password", HandleChangePassword(db, cfg))

				// MCP OAuth 2.1 consent and grant management routes
				if mcpOAuthServer != nil {
					r.Get("/mcp/oauth/authorize-info", mcpOAuthServer.HandleAuthorizeInfo)
					r.Post("/mcp/oauth/approve", mcpOAuthServer.HandleApprove)
					r.Get("/mcp/oauth/grants", mcpOAuthServer.HandleListGrants)
					r.Delete("/mcp/oauth/grants/{clientId}", mcpOAuthServer.HandleRevokeGrant)
				}

				// Monitor routes
				r.Get("/monitors", HandleGetMonitors(db))
				r.Post("/monitors", HandleCreateMonitor(db, executor))
				r.Get("/monitors/{id}", HandleGetMonitor(db))
				r.Put("/monitors/{id}", HandleUpdateMonitor(db, executor))
				r.Delete("/monitors/{id}", HandleDeleteMonitor(db, executor))
				r.Get("/monitors/{id}/heartbeats", HandleGetHeartbeats(db))
				r.Get("/monitors/{id}/notifications", HandleGetMonitorNotifications(db))
				r.Put("/monitors/{id}/notifications", HandleUpdateMonitorNotifications(db))
				r.Get("/monitors/{id}/uptime", HandleGetMonitorUptime(db))
				r.Get("/monitors/{id}/uptime/history", HandleGetMonitorUptimeHistory(db))
				r.Get("/monitors/{id}/uptime/hourly", HandleGetMonitorHourlyUptime(db))
				r.Get("/monitors/uptime/all", HandleGetAllMonitorsUptime(db))

				// Page change snapshot routes
				r.Get("/monitors/{id}/snapshots", HandleGetSnapshots(db))
				r.Get("/monitors/{id}/snapshots/{snapshotId}/screenshot", HandleGetScreenshot(db, cfg.ScreenshotStoragePath))
				r.Get("/monitors/{id}/snapshots/{snapshotId}/diff", HandleGetScreenshotDiff(db, cfg.ScreenshotStoragePath))
				r.Get("/monitors/{id}/snapshots/{snapshotId}/baseline", HandleGetScreenshotBaseline(db, cfg.ScreenshotStoragePath))

				// Notification routes
				r.Get("/notifications", HandleGetNotificationsV2(db))
				r.Post("/notifications", HandleCreateNotification(db))
				r.Get("/notifications/providers", HandleGetAvailableProviders())
				r.Get("/notifications/{id}", HandleGetNotification(db))
				r.Put("/notifications/{id}", HandleUpdateNotification(db))
				r.Delete("/notifications/{id}", HandleDeleteNotification(db))
				r.With(UserRateLimitMiddleware(notificationTestLimiter, trustedProxies)).Post("/notifications/{id}/test", HandleTestNotification(db, dispatcher))

				// Status Page routes (management)
				r.Get("/status-pages", HandleGetStatusPages(db))
				r.Post("/status-pages", HandleCreateStatusPage(db))
				r.Get("/status-pages/{id}", HandleGetStatusPage(db))
				r.Put("/status-pages/{id}", HandleUpdateStatusPage(db))
				r.Delete("/status-pages/{id}", HandleDeleteStatusPage(db))
				r.Get("/status-pages/{id}/incidents", HandleGetIncidents(db))
				r.Post("/status-pages/{id}/incidents", HandleCreateIncident(db))
				r.Delete("/status-pages/{id}/incidents/{incidentId}", HandleDeleteIncident(db))

				// API Key routes
				r.Get("/api-keys", HandleGetAPIKeys(db))
				r.Post("/api-keys", HandleCreateAPIKey(db))
				r.Delete("/api-keys/{id}", HandleDeleteAPIKey(db))

				// Certificate routes
				r.Get("/certificates", HandleGetCertificates(db))
				r.Post("/certificates", HandleCreateCertificate(db))
				r.Get("/certificates/{id}", HandleGetCertificate(db))
				r.Put("/certificates/{id}", HandleUpdateCertificate(db))
				r.Delete("/certificates/{id}", HandleDeleteCertificate(db))
			})
		})

		// Public status page endpoint (no auth required)
		r.Get("/status/{slug}", HandleGetPublicStatusPage(db))
		r.Get("/api/status/{slug}/monitors/{id}/heartbeats", HandleGetPublicStatusPageHeartbeats(db))

		// Prometheus metrics endpoint (token required)
		r.Get("/metrics", HandlePrometheusMetrics(db, cfg))

		// Badge endpoints (no auth required)
		r.Get("/api/badge/{id}/status", HandleStatusBadge(db))
		r.Get("/api/badge/{id}/uptime", HandleUptimeBadge(db))
		r.Get("/api/badge/{id}/ping", HandlePingBadge(db))

		// WebSocket endpoint
		r.Get("/ws", hub.HandleWebSocket)

		// Health check
		r.Get("/health", func(w http.ResponseWriter, r *http.Request) {
			if subtle.ConstantTimeCompare([]byte(r.Header.Get("X-Health-Token")), []byte(cfg.HealthToken)) != 1 {
				http.Error(w, "Unauthorized", http.StatusUnauthorized)
				return
			}
			w.WriteHeader(http.StatusOK)
			w.Write([]byte("OK"))
		})
	})

	// MCP & OAuth 2.1 protocol routes (wildcard CORS without credentials)
	if mcpOAuthServer != nil && mcpServer != nil {
		mcpRegisterLimiter := NewRateLimiter(10.0/900.0, 5)
		mcpRegisterLimiter.CleanupOldLimiters(ctx)

		mcpTokenLimiter := NewRateLimiter(30.0/60.0, 10)
		mcpTokenLimiter.CleanupOldLimiters(ctx)

		r.Group(func(r chi.Router) {
			r.Use(cors.Handler(cors.Options{
				AllowedOrigins:   []string{"*"},
				AllowedMethods:   []string{"GET", "POST", "DELETE", "OPTIONS"},
				AllowedHeaders:   []string{"Accept", "Authorization", "Content-Type", "MCP-Protocol-Version", "Mcp-Session-Id"},
				ExposedHeaders:   []string{"WWW-Authenticate", "Mcp-Session-Id", "MCP-Protocol-Version"},
				AllowCredentials: false,
				MaxAge:           300,
			}))

			r.Get("/.well-known/oauth-protected-resource", mcpOAuthServer.HandleProtectedResourceMetadata)
			r.Get("/.well-known/oauth-protected-resource/mcp", mcpOAuthServer.HandleProtectedResourceMetadata)
			r.Get("/.well-known/oauth-authorization-server", mcpOAuthServer.HandleAuthorizationServerMetadata)

			r.With(StrictRateLimitMiddleware(mcpRegisterLimiter, trustedProxies)).Post("/oauth/register", mcpOAuthServer.HandleRegister)
			r.With(StrictRateLimitMiddleware(mcpTokenLimiter, trustedProxies)).Post("/oauth/token", mcpOAuthServer.HandleToken)
			r.With(StrictRateLimitMiddleware(mcpTokenLimiter, trustedProxies)).Post("/oauth/revoke", mcpOAuthServer.HandleRevoke)

			r.Handle("/mcp", mcpServer)
		})
	}

	return r
}
