package monitor

import (
	"context"
	"fmt"
	"net"
	"strconv"
	"time"

	"github.com/fuomag9/uptime-kabomba/internal/netsec"
)

// TCPMonitor checks if a TCP port is open
type TCPMonitor struct{}

func init() {
	RegisterMonitorType(&TCPMonitor{})
}

func (t *TCPMonitor) Name() string {
	return "tcp"
}

func (t *TCPMonitor) Check(ctx context.Context, monitor *Monitor) (*Heartbeat, error) {
	heartbeat := &Heartbeat{
		MonitorID: monitor.ID,
		Time:      time.Now(),
	}

	// Parse host from URL
	host := monitor.URL
	if host == "" {
		heartbeat.Status = StatusDown
		heartbeat.Message = "No host specified"
		return heartbeat, nil
	}

	// Get port from config or default to 80
	port := 80
	if p, ok := monitor.Config["port"].(float64); ok {
		port = int(p)
	}

	// Determine network based on IP version preference
	network := GetNetworkForIPVersion("tcp", monitor.IPVersion)

	// Re-resolve and validate the target IP atomically at check time to
	// prevent DNS-rebinding SSRF bypasses.
	cfg := GetConfig()
	ssrfProtection := netsec.NewSSRFProtection(cfg.AllowPrivateIPs, cfg.AllowMetadataEndpoints)
	ip, err := ssrfProtection.ResolveHostContext(ctx, host, network)
	if err != nil {
		heartbeat.Status = StatusDown
		heartbeat.Message = fmt.Sprintf("Host validation failed: %v", err)
		return heartbeat, nil
	}

	// Construct address safely for both IPv4 and IPv6 literals
	address := net.JoinHostPort(ip.String(), strconv.Itoa(port))

	// Create dialer with timeout
	dialer := &net.Dialer{
		Timeout: time.Duration(monitor.Timeout) * time.Second,
	}

	// Measure connection time
	start := time.Now()
	conn, err := dialer.DialContext(ctx, network, address)
	ping := time.Since(start).Milliseconds()

	if err != nil {
		heartbeat.Status = StatusDown
		heartbeat.Ping = int(ping)
		heartbeat.Message = fmt.Sprintf("Connection failed: %v", err)
		return heartbeat, nil
	}
	defer conn.Close()

	heartbeat.Status = StatusUp
	heartbeat.Ping = int(ping)
	heartbeat.Message = fmt.Sprintf("Port %d is open - %dms", port, ping)

	return heartbeat, nil
}

func (t *TCPMonitor) Validate(monitor *Monitor) error {
	if monitor.URL == "" {
		return fmt.Errorf("host is required")
	}

	// SSRF protection - tcp accepts a bare host, not a URL, so validate it
	// with the host-only entry point rather than ValidateURL.
	cfg := GetConfig()
	ssrfProtection := netsec.NewSSRFProtection(cfg.AllowPrivateIPs, cfg.AllowMetadataEndpoints)
	if err := ssrfProtection.ValidateHost(monitor.URL); err != nil {
		return fmt.Errorf("host validation failed: %w", err)
	}

	// Validate port if provided
	if port, ok := monitor.Config["port"]; ok {
		if p, ok := port.(float64); ok {
			if p < 1 || p > 65535 {
				return fmt.Errorf("port must be between 1 and 65535")
			}
		} else {
			return fmt.Errorf("port must be a number")
		}
	}

	return nil
}
