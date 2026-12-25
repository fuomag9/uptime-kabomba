package notification

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"time"

	"gorm.io/gorm"
)

// Dispatcher handles sending notifications
type Dispatcher struct {
	db *gorm.DB
}

// NewDispatcher creates a new notification dispatcher
func NewDispatcher(db *gorm.DB) *Dispatcher {
	return &Dispatcher{db: db}
}

// NotifyMonitorDown sends notifications when a monitor goes down
func (d *Dispatcher) NotifyMonitorDown(ctx context.Context, userID, monitorID int, monitorName, monitorURL string, ping int, message string) error {
	return d.sendMonitorNotifications(ctx, userID, monitorID, &Message{
		Title:       "Monitor is DOWN",
		Body:        message,
		MonitorName: monitorName,
		MonitorURL:  monitorURL,
		Status:      "down",
		Ping:        ping,
		Time:        time.Now().Format(time.RFC3339),
		Important:   true,
	})
}

// NotifyMonitorUp sends notifications when a monitor comes back up
func (d *Dispatcher) NotifyMonitorUp(ctx context.Context, userID, monitorID int, monitorName, monitorURL string, ping int, message string) error {
	return d.sendMonitorNotifications(ctx, userID, monitorID, &Message{
		Title:       "Monitor is UP",
		Body:        message,
		MonitorName: monitorName,
		MonitorURL:  monitorURL,
		Status:      "up",
		Ping:        ping,
		Time:        time.Now().Format(time.RFC3339),
		Important:   false,
	})
}

// sendMonitorNotifications sends notifications to all configured providers for a monitor
func (d *Dispatcher) sendMonitorNotifications(ctx context.Context, userID, monitorID int, msg *Message) error {
	// Get all notifications linked to this monitor
	notifications, err := d.getMonitorNotifications(monitorID)
	if err != nil {
		return fmt.Errorf("failed to get monitor notifications: %w", err)
	}

	// If no active notifications, check if monitor has explicit notification config
	if len(notifications) == 0 {
		configured, err := d.monitorHasExplicitNotificationConfig(monitorID)
		if err != nil {
			return fmt.Errorf("failed to check monitor notification config: %w", err)
		}

		// If monitor has never been explicitly configured, use the owning user's defaults.
		// If it has been configured but all are disabled/inactive, send no notifications.
		if !configured {
			notifications, err = d.getDefaultNotifications(userID)
			if err != nil {
				return fmt.Errorf("failed to get default notifications: %w", err)
			}
		}
	}

	// Send to all notifications concurrently
	errCh := make(chan error, len(notifications))
	for _, notif := range notifications {
		go func(n *Notification) {
			if err := d.sendNotification(ctx, n, msg); err != nil {
				log.Printf("Failed to send notification via %s (%s): %v", n.Type, n.Name, err)
				errCh <- err
			} else {
				errCh <- nil
			}
		}(notif)
	}

	// Collect results
	var errors []error
	for i := 0; i < len(notifications); i++ {
		if err := <-errCh; err != nil {
			errors = append(errors, err)
		}
	}

	if len(errors) > 0 {
		return fmt.Errorf("failed to send %d/%d notifications", len(errors), len(notifications))
	}

	return nil
}

// sendNotification sends a notification using the appropriate provider
func (d *Dispatcher) sendNotification(ctx context.Context, notif *Notification, msg *Message) error {
	if !notif.Active {
		return nil // Skip inactive notifications
	}

	provider, ok := GetProvider(notif.Type)
	if !ok {
		return fmt.Errorf("unknown notification provider: %s", notif.Type)
	}

	return provider.Send(ctx, notif, msg)
}

// monitorHasExplicitNotificationConfig checks if notifications have been explicitly configured
// Returns true if the notifications_configured field is set to true
func (d *Dispatcher) monitorHasExplicitNotificationConfig(monitorID int) (bool, error) {
	var configured bool
	err := d.db.Table("monitors").
		Select("notifications_configured").
		Where("id = ?", monitorID).
		Scan(&configured).Error
	if err != nil {
		return false, err
	}
	return configured, nil
}

// getMonitorNotifications gets all notifications linked to a monitor,
// enforcing that the notification and monitor belong to the same user.
func (d *Dispatcher) getMonitorNotifications(monitorID int) ([]*Notification, error) {
	query := `
		SELECT n.id, n.user_id, n.name, n.type, n.config, n.is_default, n.active, n.created_at, n.updated_at
		FROM notifications n
		INNER JOIN monitor_notifications mn ON n.id = mn.notification_id
		INNER JOIN monitors m ON m.id = mn.monitor_id AND m.user_id = n.user_id
		WHERE mn.monitor_id = ? AND n.active = true
	`

	// Use a temporary struct to avoid GORM's issues with map fields
	type NotificationRow struct {
		ID        int    `gorm:"column:id"`
		UserID    int    `gorm:"column:user_id"`
		Name      string `gorm:"column:name"`
		Type      string `gorm:"column:type"`
		ConfigRaw string `gorm:"column:config"`
		IsDefault bool   `gorm:"column:is_default"`
		Active    bool   `gorm:"column:active"`
		CreatedAt string `gorm:"column:created_at"`
		UpdatedAt string `gorm:"column:updated_at"`
	}

	var rows []NotificationRow
	err := d.db.Raw(query, monitorID).Scan(&rows).Error
	if err != nil {
		return nil, err
	}

	// Convert rows to Notification structs
	notifications := make([]*Notification, 0, len(rows))
	for _, row := range rows {
		notif := &Notification{
			ID:        row.ID,
			UserID:    row.UserID,
			Name:      row.Name,
			Type:      row.Type,
			ConfigRaw: row.ConfigRaw,
			IsDefault: row.IsDefault,
			Active:    row.Active,
			CreatedAt: row.CreatedAt,
			UpdatedAt: row.UpdatedAt,
		}

		// Parse config JSON
		if notif.ConfigRaw != "" {
			var config map[string]interface{}
			if err := json.Unmarshal([]byte(notif.ConfigRaw), &config); err != nil {
				log.Printf("Failed to parse notification config for %s: %v", notif.Name, err)
				continue
			}
			notif.Config = config
		}

		notifications = append(notifications, notif)
	}

	return notifications, nil
}

// getDefaultNotifications gets all default notifications for a specific user
func (d *Dispatcher) getDefaultNotifications(userID int) ([]*Notification, error) {
	query := `
		SELECT id, user_id, name, type, config, is_default, active, created_at, updated_at
		FROM notifications
		WHERE user_id = ? AND is_default = true AND active = true
	`

	// Use a temporary struct to avoid GORM's issues with map fields
	type NotificationRow struct {
		ID        int    `gorm:"column:id"`
		UserID    int    `gorm:"column:user_id"`
		Name      string `gorm:"column:name"`
		Type      string `gorm:"column:type"`
		ConfigRaw string `gorm:"column:config"`
		IsDefault bool   `gorm:"column:is_default"`
		Active    bool   `gorm:"column:active"`
		CreatedAt string `gorm:"column:created_at"`
		UpdatedAt string `gorm:"column:updated_at"`
	}

	var rows []NotificationRow
	err := d.db.Raw(query, userID).Scan(&rows).Error
	if err != nil {
		return nil, err
	}

	// Convert rows to Notification structs
	notifications := make([]*Notification, 0, len(rows))
	for _, row := range rows {
		notif := &Notification{
			ID:        row.ID,
			UserID:    row.UserID,
			Name:      row.Name,
			Type:      row.Type,
			ConfigRaw: row.ConfigRaw,
			IsDefault: row.IsDefault,
			Active:    row.Active,
			CreatedAt: row.CreatedAt,
			UpdatedAt: row.UpdatedAt,
		}

		// Parse config JSON
		if notif.ConfigRaw != "" {
			var config map[string]interface{}
			if err := json.Unmarshal([]byte(notif.ConfigRaw), &config); err != nil {
				log.Printf("Failed to parse notification config for %s: %v", notif.Name, err)
				continue
			}
			notif.Config = config
		}

		notifications = append(notifications, notif)
	}

	return notifications, nil
}

// TestNotification sends a test notification
func (d *Dispatcher) TestNotification(ctx context.Context, notif *Notification) error {
	msg := &Message{
		Title:       "Test Notification",
		Body:        "This is a test notification from Uptime Kabomba.",
		MonitorName: "Test Monitor",
		Status:      "up",
		Time:        time.Now().Format(time.RFC3339),
		Important:   false,
	}

	return d.sendNotification(ctx, notif, msg)
}
