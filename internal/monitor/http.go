package monitor

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/fuomag9/uptime-kabomba/internal/netsec"
)

const maxHTTPKeywordBodyBytes = 10 << 20 // 10 MiB

// HTTPMonitor implements HTTP/HTTPS monitoring.
// certLoader may be nil; if nil, mTLS is unavailable.
type HTTPMonitor struct {
	certLoader CertLoader
}

// NewHTTPMonitor creates an HTTPMonitor with the given CertLoader.
func NewHTTPMonitor(loader CertLoader) *HTTPMonitor {
	return &HTTPMonitor{certLoader: loader}
}

// Name returns the monitor type name
func (h *HTTPMonitor) Name() string {
	return "http"
}

// Validate validates the HTTP monitor configuration
func (h *HTTPMonitor) Validate(monitor *Monitor) error {
	if monitor.URL == "" {
		return fmt.Errorf("URL is required for HTTP monitor")
	}

	if !strings.HasPrefix(monitor.URL, "http://") && !strings.HasPrefix(monitor.URL, "https://") {
		return fmt.Errorf("URL must start with http:// or https://")
	}

	// SSRF Protection - validate URL to prevent access to private IPs and metadata endpoints
	cfg := GetConfig()
	ssrfProtection := netsec.NewSSRFProtection(cfg.AllowPrivateIPs, cfg.AllowMetadataEndpoints)
	if err := ssrfProtection.ValidateURL(monitor.URL); err != nil {
		return fmt.Errorf("URL validation failed: %w", err)
	}

	if monitor.Timeout <= 0 {
		monitor.Timeout = 30
	}

	if monitor.Interval <= 0 {
		monitor.Interval = 60
	}

	return nil
}

// Check performs the HTTP check
func (h *HTTPMonitor) Check(ctx context.Context, monitor *Monitor) (*Heartbeat, error) {
	heartbeat := &Heartbeat{
		MonitorID: monitor.ID,
		Time:      time.Now(),
		Status:    StatusDown,
	}

	// Get config values
	method := h.getConfigString(monitor, "method", "GET")
	headers := h.getConfigMap(monitor, "headers")
	body := h.getConfigString(monitor, "body", "")
	acceptedStatusCodes := h.getConfigIntSlice(monitor, "accepted_status_codes", []int{200})
	keyword := h.getConfigString(monitor, "keyword", "")
	invertKeyword := h.getConfigBool(monitor, "invert_keyword", false)
	ignoreTLS := h.getConfigBool(monitor, "ignore_tls", false)
	followRedirects := h.getConfigBool(monitor, "follow_redirects", true)
	maxRedirects := h.getConfigInt(monitor, "max_redirects", 10)
	if !followRedirects {
		maxRedirects = 0
	}

	// Load client certificate if configured
	var tlsCerts []tls.Certificate
	var rootCAs *x509.CertPool

	if monitor.Config != nil && h.certLoader != nil {
		if certIDRaw, ok := monitor.Config["certificate_id"]; ok {
			certID := 0
			switch v := certIDRaw.(type) {
			case float64:
				certID = int(v)
			case int:
				certID = v
			case string:
				if parsed, err := strconv.Atoi(strings.TrimSpace(v)); err == nil {
					certID = parsed
				}
			case json.Number:
				if parsed, err := strconv.Atoi(v.String()); err == nil {
					certID = parsed
				}
			}
			if certID > 0 {
				certRecord, err := h.certLoader.LoadCertificate(ctx, certID, monitor.UserID)
				if err != nil {
					heartbeat.Message = fmt.Sprintf("Failed to load certificate: %v", err)
					return heartbeat, nil
				}
				tlsCert, err := tls.X509KeyPair([]byte(certRecord.CertPEM), []byte(certRecord.KeyPEM))
				if err != nil {
					heartbeat.Message = fmt.Sprintf("Invalid certificate: %v", err)
					return heartbeat, nil
				}
				tlsCerts = append(tlsCerts, tlsCert)

				if certRecord.CAPEM != "" {
					pool, err := x509.SystemCertPool()
					if err != nil {
						pool = x509.NewCertPool()
					}
					if !pool.AppendCertsFromPEM([]byte(certRecord.CAPEM)) {
						heartbeat.Message = "Failed to parse CA certificate"
						return heartbeat, nil
					}
					rootCAs = pool
				}
			}
		}
	}

	// SSRF Protection - re-resolved and re-validated on every dial, including
	// ones net/http's Transport makes when following a redirect. This closes
	// two gaps a create-time-only ValidateURL call leaves open: a redirect to
	// a disallowed host (Validate() only ever saw the original URL), and a
	// DNS answer that changes between requests (rebinding). The connection is
	// made to the freshly validated IP literal; the original hostname is left
	// untouched for the Host header and TLS SNI/certificate verification.
	checkCfg := GetConfig()
	ssrfProtection := netsec.NewSSRFProtection(checkCfg.AllowPrivateIPs, checkCfg.AllowMetadataEndpoints)

	transport := &http.Transport{
		DisableKeepAlives: true,
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			host, port, err := net.SplitHostPort(addr)
			if err != nil {
				return nil, fmt.Errorf("invalid address %q: %w", addr, err)
			}

			// Determine network based on IP version preference BEFORE resolving
			// so the validated IP matches the dialed address family.
			dialNet := GetNetworkForIPVersion(network, monitor.IPVersion)
			ip, err := ssrfProtection.ResolveHostContext(ctx, host, dialNet)
			if err != nil {
				return nil, err
			}

			dialer := &net.Dialer{
				Timeout: time.Duration(monitor.Timeout) * time.Second,
			}
			return dialer.DialContext(ctx, dialNet, net.JoinHostPort(ip.String(), port))
		},
		TLSClientConfig: &tls.Config{
			InsecureSkipVerify: ignoreTLS,
			Certificates:       tlsCerts,
			RootCAs:            rootCAs,
		},
	}
	defer transport.CloseIdleConnections()

	// Create HTTP client with IP version support and redirect limit
	client := &http.Client{
		Timeout:   time.Duration(monitor.Timeout) * time.Second,
		Transport: transport,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if maxRedirects <= 0 {
				return http.ErrUseLastResponse
			}
			if len(via) >= maxRedirects {
				return fmt.Errorf("stopped after %d redirects", maxRedirects)
			}
			return nil
		},
	}

	// Create request
	var reqBody io.Reader
	if body != "" {
		reqBody = strings.NewReader(body)
	}

	req, err := http.NewRequestWithContext(ctx, method, monitor.URL, reqBody)
	if err != nil {
		heartbeat.Message = fmt.Sprintf("Failed to create request: %v", err)
		return heartbeat, nil
	}

	// Add headers
	for key, value := range headers {
		req.Header.Set(key, value)
	}

	// Perform request and measure time
	start := time.Now()
	resp, err := client.Do(req)
	ping := time.Since(start).Milliseconds()
	heartbeat.Ping = int(ping)

	if err != nil {
		heartbeat.Message = fmt.Sprintf("Request failed: %v", err)
		return heartbeat, nil
	}
	defer resp.Body.Close()

	// Check status code
	statusOK := false
	for _, code := range acceptedStatusCodes {
		if resp.StatusCode == code {
			statusOK = true
			break
		}
	}

	if !statusOK {
		heartbeat.Message = fmt.Sprintf("Unexpected status code: %d", resp.StatusCode)
		return heartbeat, nil
	}

	// Check keyword if specified (cap body read to prevent OOM DoS)
	if keyword != "" {
		bodyBytes, err := io.ReadAll(io.LimitReader(resp.Body, maxHTTPKeywordBodyBytes))
		if err != nil {
			heartbeat.Message = fmt.Sprintf("Failed to read response body: %v", err)
			return heartbeat, nil
		}

		bodyText := string(bodyBytes)
		containsKeyword := strings.Contains(bodyText, keyword)

		if invertKeyword {
			// Keyword should NOT be present
			if containsKeyword {
				heartbeat.Message = fmt.Sprintf("Keyword '%s' found (inverted check)", keyword)
				return heartbeat, nil
			}
		} else {
			// Keyword should be present
			if !containsKeyword {
				heartbeat.Message = fmt.Sprintf("Keyword '%s' not found", keyword)
				return heartbeat, nil
			}
		}
	}

	// All checks passed
	heartbeat.Status = StatusUp
	heartbeat.Message = fmt.Sprintf("HTTP %d - %dms", resp.StatusCode, ping)

	return heartbeat, nil
}

// Helper methods to get config values
func (h *HTTPMonitor) getConfigString(monitor *Monitor, key, defaultValue string) string {
	if monitor.Config == nil {
		return defaultValue
	}
	if val, ok := monitor.Config[key].(string); ok {
		return val
	}
	return defaultValue
}

func (h *HTTPMonitor) getConfigInt(monitor *Monitor, key string, defaultValue int) int {
	if monitor.Config == nil {
		return defaultValue
	}
	if val, ok := monitor.Config[key].(float64); ok {
		return int(val)
	}
	return defaultValue
}

func (h *HTTPMonitor) getConfigBool(monitor *Monitor, key string, defaultValue bool) bool {
	if monitor.Config == nil {
		return defaultValue
	}
	if val, ok := monitor.Config[key].(bool); ok {
		return val
	}
	return defaultValue
}

func (h *HTTPMonitor) getConfigMap(monitor *Monitor, key string) map[string]string {
	if monitor.Config == nil {
		return make(map[string]string)
	}
	if val, ok := monitor.Config[key].(map[string]interface{}); ok {
		result := make(map[string]string)
		for k, v := range val {
			if str, ok := v.(string); ok {
				result[k] = str
			}
		}
		return result
	}
	return make(map[string]string)
}

func (h *HTTPMonitor) getConfigIntSlice(monitor *Monitor, key string, defaultValue []int) []int {
	if monitor.Config == nil {
		return defaultValue
	}
	if val, ok := monitor.Config[key].([]interface{}); ok {
		result := make([]int, 0, len(val))
		for _, v := range val {
			if num, ok := v.(float64); ok {
				result = append(result, int(num))
			}
		}
		return result
	}
	if val, ok := monitor.Config[key].(string); ok {
		parsed := parseStatusCodeList(val)
		if len(parsed) > 0 {
			return parsed
		}
	}
	return defaultValue
}

func parseStatusCodeList(value string) []int {
	parts := strings.Split(value, ",")
	result := make([]int, 0, len(parts))
	seen := make(map[int]struct{}, 32)

	for _, part := range parts {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}

		if strings.Contains(part, "-") {
			rangeParts := strings.SplitN(part, "-", 2)
			if len(rangeParts) != 2 {
				continue
			}
			start, err1 := strconv.Atoi(strings.TrimSpace(rangeParts[0]))
			end, err2 := strconv.Atoi(strings.TrimSpace(rangeParts[1]))
			if err1 != nil || err2 != nil {
				continue
			}
			if start > end {
				start, end = end, start
			}
			if start < 100 {
				start = 100
			}
			if end > 599 {
				end = 599
			}
			for code := start; code <= end; code++ {
				if _, ok := seen[code]; ok {
					continue
				}
				seen[code] = struct{}{}
				result = append(result, code)
			}
			continue
		}

		code, err := strconv.Atoi(part)
		if err != nil || code < 100 || code > 599 {
			continue
		}
		if _, ok := seen[code]; ok {
			continue
		}
		seen[code] = struct{}{}
		result = append(result, code)
	}

	return result
}
