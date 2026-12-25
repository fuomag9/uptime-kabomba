package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/fuomag9/uptime-kabomba/internal/api"
	"github.com/fuomag9/uptime-kabomba/internal/config"
	"github.com/fuomag9/uptime-kabomba/internal/database"
	"github.com/fuomag9/uptime-kabomba/internal/jobs"
	"github.com/fuomag9/uptime-kabomba/internal/monitor"
	"github.com/fuomag9/uptime-kabomba/internal/netsec"
	"github.com/fuomag9/uptime-kabomba/internal/notification"
	"github.com/fuomag9/uptime-kabomba/internal/oauth"
	"github.com/fuomag9/uptime-kabomba/internal/websocket"
)

func runHealthcheck() int {
	port := os.Getenv("PORT")
	if port == "" {
		port = "8080"
	}
	token := os.Getenv("HEALTH_TOKEN")
	req, err := http.NewRequest("GET", fmt.Sprintf("http://127.0.0.1:%s/health", port), nil)
	if err != nil {
		return 1
	}
	req.Header.Set("X-Health-Token", token)
	client := &http.Client{Timeout: 3 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return 1
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusOK {
		return 0
	}
	return 1
}

func main() {
	healthcheck := flag.Bool("healthcheck", false, "Run container healthcheck against local server and exit")
	flag.Parse()
	if *healthcheck {
		os.Exit(runHealthcheck())
	}

	appCtx, appCancel := context.WithCancel(context.Background())
	defer appCancel()

	// Load configuration
	cfg := config.Load()

	// Initialize monitor configuration
	monitor.SetConfig(&monitor.MonitorConfig{
		AllowPrivateIPs:        cfg.AllowPrivateIPs,
		AllowMetadataEndpoints: cfg.AllowMetadataEndpoints,
	})

	// Notification providers (webhook, discord, slack, teams, gotify, ntfy,
	// smtp) send to user-supplied destinations - guard them with the same
	// SSRF policy monitors use, so a malicious webhook/server/SMTP host can't
	// reach cloud metadata endpoints or internal-only services.
	notification.SetOutboundGuard(netsec.NewSSRFProtection(cfg.AllowPrivateIPs, cfg.AllowMetadataEndpoints))

	// Initialize database
	db, err := database.Connect(cfg.Database)
	if err != nil {
		log.Fatalf("Failed to connect to database: %v", err)
	}

	// Get underlying SQL database for cleanup
	sqlDB, err := db.DB()
	if err != nil {
		log.Fatalf("Failed to get database connection: %v", err)
	}
	defer sqlDB.Close()

	// Run migrations
	if err := database.RunMigrations(cfg.Database); err != nil {
		log.Fatalf("Failed to run migrations: %v", err)
	}

	// Initialize WebSocket hub with allowed origins for security
	hub := websocket.NewHub(cfg.JWTSecret, cfg.CORSOrigins, db)
	go hub.Run()
	defer hub.Stop()

	// Initialize notification dispatcher
	dispatcher := notification.NewDispatcher(db)

	// Register HTTP monitor with mTLS cert loader
	monitor.RegisterMonitorType(monitor.NewHTTPMonitor(monitor.NewDBCertLoader(db)))

	// Register page change monitor with Chrome pool (optional)
	if cfg.ChromeEnabled {
		if monitor.Available(cfg.ChromePath) {
			chromePool, err := monitor.NewChromePool(cfg.ChromePath, cfg.ChromePoolSize)
			if err != nil {
				log.Printf("WARNING: Chrome pool initialization failed: %v", err)
				log.Println("page_change monitor type will be unavailable")
			} else {
				monitor.RegisterMonitorType(monitor.NewPageChangeMonitor(chromePool, db, cfg.ScreenshotStoragePath))
				defer chromePool.Close()
				log.Println("page_change monitor type registered successfully")
			}
		} else {
			log.Println("Chrome/Chromium not found. page_change monitor type will be unavailable")
		}
	} else {
		log.Println("Chrome is disabled. page_change monitor type will be unavailable")
	}

	// Initialize monitor executor
	executor := monitor.NewExecutor(db, hub, dispatcher)
	if err := executor.Start(); err != nil {
		log.Fatalf("Failed to start monitor executor: %v", err)
	}
	defer executor.Stop()

	// Initialize job scheduler
	scheduler := jobs.NewScheduler(db, cfg.ScreenshotStoragePath)
	scheduler.Start()
	defer scheduler.Stop()

	// Start OAuth cleanup job if OAuth is enabled
	if cfg.OAuth != nil && cfg.OAuth.Enabled {
		oauth.StartCleanupJob(appCtx, db)
	}

	// Setup API router
	router := api.NewRouter(appCtx, cfg, db, hub, executor, dispatcher)

	// Create HTTP server
	server := &http.Server{
		Addr:         fmt.Sprintf(":%d", cfg.Port),
		Handler:      router,
		ReadTimeout:  15 * time.Second,
		WriteTimeout: 15 * time.Second,
		IdleTimeout:  60 * time.Second,
	}

	// Start server in goroutine
	go func() {
		log.Printf("Server starting on port %d", cfg.Port)
		if err := server.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatalf("Server failed to start: %v", err)
		}
	}()

	// Graceful shutdown
	quit := make(chan os.Signal, 1)
	signal.Notify(quit, syscall.SIGINT, syscall.SIGTERM)
	<-quit

	log.Println("Shutting down server...")

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	if err := server.Shutdown(ctx); err != nil {
		log.Fatalf("Server forced to shutdown: %v", err)
	}

	log.Println("Server exited")
}
