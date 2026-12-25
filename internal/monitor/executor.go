package monitor

import (
	"context"
	"log"
	"sync"
	"time"

	"gorm.io/gorm"
	"github.com/fuomag9/uptime-kabomba/internal/websocket"
	"github.com/fuomag9/uptime-kabomba/internal/notification"
)

// Executor manages monitor execution
type Executor struct {
	db         *gorm.DB
	hub        *websocket.Hub
	dispatcher *notification.Dispatcher
	monitors   map[int]*monitorJob
	mu         sync.RWMutex
}

// monitorJob represents a running monitor job
type monitorJob struct {
	monitor             *Monitor
	ticker              *time.Ticker
	ctx                 context.Context
	cancel              context.CancelFunc
	executor            *Executor
	lastStatus          int  // Track last status for change detection
	consecutiveFailures int  // Track consecutive down statuses
	notifiedDown        bool // Track whether a DOWN notification was actually sent
}

// NewExecutor creates a new monitor executor
func NewExecutor(db *gorm.DB, hub *websocket.Hub, dispatcher *notification.Dispatcher) *Executor {
	return &Executor{
		db:         db,
		hub:        hub,
		dispatcher: dispatcher,
		monitors:   make(map[int]*monitorJob),
	}
}

// Start loads all active monitors and starts monitoring
func (e *Executor) Start() error {
	// Load all active monitors
	var monitors []*Monitor
	err := e.db.Where("active = ?", true).Find(&monitors).Error
	if err != nil {
		return err
	}

	log.Printf("Starting %d active monitors", len(monitors))

	for _, monitor := range monitors {
		// Config is already parsed by AfterFind hook
		e.StartMonitor(monitor)
	}

	return nil
}

// StartMonitor starts monitoring for a specific monitor
func (e *Executor) StartMonitor(monitor *Monitor) {
	e.mu.Lock()
	defer e.mu.Unlock()

	// Stop existing job if running
	if job, exists := e.monitors[monitor.ID]; exists {
		job.cancel()
		delete(e.monitors, monitor.ID)
	}

	// Guard against non-positive interval (time.NewTicker panics on <= 0)
	interval := monitor.Interval
	if interval <= 0 {
		interval = 60
	}

	// Get last heartbeat status from database
	lastStatus := StatusPending
	var lastHeartbeat struct {
		Status int `gorm:"column:status"`
	}
	query := `SELECT status FROM heartbeats WHERE monitor_id = ? ORDER BY time DESC LIMIT 1`
	if res := e.db.Raw(query, monitor.ID).Scan(&lastHeartbeat); res.Error == nil && res.RowsAffected > 0 {
		lastStatus = lastHeartbeat.Status
	}

	ctx, cancel := context.WithCancel(context.Background())

	// Create new job
	job := &monitorJob{
		monitor:      monitor,
		ticker:       time.NewTicker(time.Duration(interval) * time.Second),
		ctx:          ctx,
		cancel:       cancel,
		executor:     e,
		lastStatus:   lastStatus,
		notifiedDown: lastStatus == StatusDown,
	}

	e.monitors[monitor.ID] = job

	// Run checks sequentially inside a single goroutine per monitor to prevent
	// overlapping checks and data races on consecutiveFailures/lastStatus.
	go func() {
		defer job.ticker.Stop()
		job.runCheck(job.ctx)
		for {
			select {
			case <-job.ticker.C:
				job.runCheck(job.ctx)
			case <-job.ctx.Done():
				return
			}
		}
	}()

	log.Printf("Started monitor: %s (ID: %d, Interval: %ds)", monitor.Name, monitor.ID, interval)
}

// StopMonitor stops monitoring for a specific monitor
func (e *Executor) StopMonitor(monitorID int) {
	e.mu.Lock()
	defer e.mu.Unlock()

	if job, exists := e.monitors[monitorID]; exists {
		job.cancel()
		delete(e.monitors, monitorID)
		log.Printf("Stopped monitor ID: %d", monitorID)
	}
}

// Stop stops all monitors
func (e *Executor) Stop() {
	e.mu.Lock()
	defer e.mu.Unlock()

	for id, job := range e.monitors {
		job.cancel()
		delete(e.monitors, id)
	}

	log.Println("All monitors stopped")
}

// runCheck performs a single monitor check
func (job *monitorJob) runCheck(jobCtx context.Context) {
	if jobCtx.Err() != nil {
		return
	}

	monitor := job.monitor

	// Get monitor type
	monitorType, ok := GetMonitorType(monitor.Type)
	if !ok {
		log.Printf("Unknown monitor type: %s for monitor ID %d", monitor.Type, monitor.ID)
		return
	}

	// Create context with timeout derived from jobCtx so stopping/deleting
	// a monitor cancels in-flight checks immediately.
	checkTimeout := monitor.Timeout + 5
	if checkTimeout <= 5 {
		checkTimeout = 35
	}
	ctx, cancel := context.WithTimeout(jobCtx, time.Duration(checkTimeout)*time.Second)
	defer cancel()

	// Perform check
	heartbeat, err := monitorType.Check(ctx, monitor)
	if err != nil {
		log.Printf("Monitor check failed for %s (ID: %d): %v", monitor.Name, monitor.ID, err)
		return
	}
	if heartbeat == nil {
		// The check was intentionally skipped this cycle (e.g. page_change
		// finding the Chrome pool saturated) - nothing to save, broadcast,
		// or notify about; try again next tick.
		return
	}

	// Do not record heartbeats or send notifications if stopped during check.
	if jobCtx.Err() != nil {
		return
	}

	// Mark status transitions as important so cleanup jobs preserve history.
	if job.lastStatus != StatusPending && heartbeat.Status != job.lastStatus {
		heartbeat.Important = true
	}

	// Save heartbeat to database
	if err := job.saveHeartbeat(heartbeat); err != nil {
		log.Printf("Failed to save heartbeat for monitor %d: %v", monitor.ID, err)
		return
	}

	// Broadcast heartbeat via WebSocket, scoped to the monitor's owner only.
	if job.executor.hub != nil {
		job.executor.hub.BroadcastToUser(monitor.UserID, "heartbeat", heartbeat)
	}

	// Detect status changes and send notifications
	if job.executor.dispatcher != nil {
		monitorURL := "" // TODO: Generate monitor URL when status pages are implemented

		// Track consecutive failures for resend logic
		if heartbeat.Status == StatusDown {
			job.consecutiveFailures++

			// Determine if we should send notification based on resend_interval
			resendInterval := monitor.ResendInterval

			shouldNotify := false
			if resendInterval == 0 {
				// resend_interval=0 means notify only once per downtime period (never resend)
				if job.consecutiveFailures == 1 && !job.notifiedDown {
					shouldNotify = true
				}
			} else {
				// Ensure minimum of 1 for non-zero values
				if resendInterval < 1 {
					resendInterval = 1
				}

				if job.consecutiveFailures == resendInterval {
					// First notification after reaching threshold
					shouldNotify = true
				} else if job.consecutiveFailures > resendInterval {
					// Resend notification: check if it's time to resend
					// After threshold is reached, resend every resend_interval failures
					if (job.consecutiveFailures-resendInterval)%resendInterval == 0 {
						shouldNotify = true
					}
				}
			}

			if shouldNotify {
				notifCtx, notifCancel := context.WithTimeout(jobCtx, 30*time.Second)
				err := job.executor.dispatcher.NotifyMonitorDown(notifCtx, monitor.UserID, monitor.ID, monitor.Name, monitorURL, heartbeat.Ping, heartbeat.Message)
				notifCancel()
				job.notifiedDown = true
				if err != nil {
					log.Printf("Failed to send down notification for monitor %d: %v", monitor.ID, err)
				} else {
					log.Printf("Sent DOWN notification for monitor %s (ID: %d) after %d consecutive failures",
						monitor.Name, monitor.ID, job.consecutiveFailures)
				}
			} else {
				log.Printf("Monitor %s (ID: %d) is down (%d consecutive failures), waiting for threshold %d",
					monitor.Name, monitor.ID, job.consecutiveFailures, resendInterval)
			}
		} else if heartbeat.Status == StatusUp {
			// Monitor came back up - only notify UP if a DOWN notification was sent
			if job.notifiedDown {
				notifCtx, notifCancel := context.WithTimeout(jobCtx, 30*time.Second)
				err := job.executor.dispatcher.NotifyMonitorUp(notifCtx, monitor.UserID, monitor.ID, monitor.Name, monitorURL, heartbeat.Ping, heartbeat.Message)
				notifCancel()
				if err != nil {
					log.Printf("Failed to send up notification for monitor %d: %v", monitor.ID, err)
				} else {
					log.Printf("Sent UP notification for monitor %s (ID: %d) after %d failures",
						monitor.Name, monitor.ID, job.consecutiveFailures)
				}
				job.notifiedDown = false
			}
			job.consecutiveFailures = 0 // Reset counter
		}
	}

	// Update last status
	job.lastStatus = heartbeat.Status

	// Log status
	statusText := "DOWN"
	if heartbeat.Status == StatusUp {
		statusText = "UP"
	}
	log.Printf("Monitor %s (ID: %d): %s - %dms - %s",
		monitor.Name, monitor.ID, statusText, heartbeat.Ping, heartbeat.Message)
}

// saveHeartbeat saves a heartbeat to the database
func (job *monitorJob) saveHeartbeat(heartbeat *Heartbeat) error {
	query := `
		INSERT INTO heartbeats (monitor_id, status, ping, important, message, time)
		VALUES (?, ?, ?, ?, ?, ?)
	`

	err := job.executor.db.Exec(query,
		heartbeat.MonitorID,
		heartbeat.Status,
		heartbeat.Ping,
		heartbeat.Important,
		heartbeat.Message,
		heartbeat.Time,
	).Error

	return err
}
