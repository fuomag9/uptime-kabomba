package monitor

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/docker/docker/client"

	"github.com/fuomag9/uptime-kabomba/internal/netsec"
)

func validateDockerHost(dockerHost string) error {
	if dockerHost == "" {
		return nil
	}

	u, err := url.Parse(dockerHost)
	if err != nil {
		return fmt.Errorf("invalid docker_host URL: %w", err)
	}

	scheme := strings.ToLower(u.Scheme)
	if scheme != "tcp" && scheme != "http" && scheme != "https" {
		return fmt.Errorf("docker_host scheme %q is not allowed (only tcp, http, https)", u.Scheme)
	}

	hostname := u.Hostname()
	if hostname == "" {
		return fmt.Errorf("docker_host must include a hostname")
	}

	cfg := GetConfig()
	ssrfProtection := netsec.NewSSRFProtection(cfg.AllowPrivateIPs, cfg.AllowMetadataEndpoints)
	if err := ssrfProtection.ValidateHost(hostname); err != nil {
		return fmt.Errorf("docker_host validation failed: %w", err)
	}

	return nil
}

// DockerMonitor checks if a Docker container is running
type DockerMonitor struct{}

func init() {
	RegisterMonitorType(&DockerMonitor{})
}

func (d *DockerMonitor) Name() string {
	return "docker"
}

func (d *DockerMonitor) Check(ctx context.Context, monitor *Monitor) (*Heartbeat, error) {
	heartbeat := &Heartbeat{
		MonitorID: monitor.ID,
		Time:      time.Now(),
	}

	containerName := monitor.URL
	if containerName == "" {
		heartbeat.Status = StatusDown
		heartbeat.Message = "No container name specified"
		return heartbeat, nil
	}

	// Get Docker host from config (default to local socket)
	dockerHost := ""
	if host, ok := monitor.Config["docker_host"].(string); ok {
		dockerHost = host
	}

	// Validate user-supplied docker_host against allowed schemes and SSRF policy
	if dockerHost != "" {
		if err := validateDockerHost(dockerHost); err != nil {
			heartbeat.Status = StatusDown
			heartbeat.Message = err.Error()
			return heartbeat, nil
		}
	}

	// Create custom HTTP client with IP version support and SSRF protection
	cfg := GetConfig()
	ssrfProtection := netsec.NewSSRFProtection(cfg.AllowPrivateIPs, cfg.AllowMetadataEndpoints)
	baseDialer := &net.Dialer{
		Timeout: time.Duration(monitor.Timeout) * time.Second,
	}
	transport := &http.Transport{
		DisableKeepAlives: true,
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			dialNet := GetNetworkForIPVersion(network, monitor.IPVersion)
			if dockerHost != "" && dialNet != "unix" {
				return ssrfProtection.SafeDialContext(baseDialer)(ctx, dialNet, addr)
			}
			return baseDialer.DialContext(ctx, dialNet, addr)
		},
	}
	defer transport.CloseIdleConnections()

	httpClient := &http.Client{
		Timeout:   time.Duration(monitor.Timeout) * time.Second,
		Transport: transport,
	}

	// Create Docker client with custom HTTP client
	var cli *client.Client
	var err error

	if dockerHost != "" {
		cli, err = client.NewClientWithOpts(
			client.WithHost(dockerHost),
			client.WithHTTPClient(httpClient),
			client.WithAPIVersionNegotiation(),
		)
	} else {
		cli, err = client.NewClientWithOpts(
			client.FromEnv,
			client.WithHTTPClient(httpClient),
			client.WithAPIVersionNegotiation(),
		)
	}

	if err != nil {
		heartbeat.Status = StatusDown
		heartbeat.Message = fmt.Sprintf("Failed to create Docker client: %v", err)
		return heartbeat, nil
	}
	defer cli.Close()

	// Create context with timeout
	checkCtx, cancel := context.WithTimeout(ctx, time.Duration(monitor.Timeout)*time.Second)
	defer cancel()

	// Measure response time
	start := time.Now()

	// Inspect container
	containerJSON, err := cli.ContainerInspect(checkCtx, containerName)
	ping := time.Since(start).Milliseconds()

	if err != nil {
		heartbeat.Status = StatusDown
		heartbeat.Ping = int(ping)
		heartbeat.Message = fmt.Sprintf("Container not found: %v", err)
		return heartbeat, nil
	}

	// Check if container is running
	if !containerJSON.State.Running {
		heartbeat.Status = StatusDown
		heartbeat.Ping = int(ping)
		heartbeat.Message = fmt.Sprintf("Container is %s", containerJSON.State.Status)
		return heartbeat, nil
	}

	// Check if container is healthy (if health check is configured)
	if containerJSON.State.Health != nil {
		health := containerJSON.State.Health.Status
		if health != "healthy" && health != "" {
			// If health check exists but is not healthy
			if health == "starting" {
				// Container is starting, consider it pending
				heartbeat.Status = StatusPending
				heartbeat.Ping = int(ping)
				heartbeat.Message = fmt.Sprintf("Container is starting (health: %s)", health)
				return heartbeat, nil
			}
			heartbeat.Status = StatusDown
			heartbeat.Ping = int(ping)
			heartbeat.Message = fmt.Sprintf("Container is unhealthy (health: %s)", health)
			return heartbeat, nil
		}
		heartbeat.Message = fmt.Sprintf("Container is running and healthy - %dms", ping)
	} else {
		heartbeat.Message = fmt.Sprintf("Container is running - %dms", ping)
	}

	heartbeat.Status = StatusUp
	heartbeat.Ping = int(ping)

	return heartbeat, nil
}

func (d *DockerMonitor) Validate(monitor *Monitor) error {
	if monitor.URL == "" {
		return fmt.Errorf("container name or ID is required")
	}

	// Validate Docker host format, scheme, and SSRF policy if provided
	if host, ok := monitor.Config["docker_host"]; ok {
		hostStr, ok := host.(string)
		if !ok {
			return fmt.Errorf("docker_host must be a string")
		}
		if err := validateDockerHost(hostStr); err != nil {
			return err
		}
	}

	return nil
}
