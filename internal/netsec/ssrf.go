// Package netsec centralizes SSRF (Server-Side Request Forgery) protection so
// every outbound network call the server makes on a user's behalf - HTTP/page
// change monitor checks, ping/DNS/TCP monitor checks, and notification
// provider deliveries - is validated against the same policy.
package netsec

import (
	"context"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"slices"
	"strings"
)

var (
	metadataPrefixes = mustParsePrefixes([]string{
		"169.254.169.254/32", // AWS, Azure, GCP metadata
		"169.254.170.2/32",   // AWS ECS metadata
		"fd00:ec2::254/128",  // AWS IMDSv2 IPv6
		"100.100.100.200/32", // Alibaba Cloud metadata
	})

	privateAndReservedPrefixes = mustParsePrefixes([]string{
		"10.0.0.0/8",
		"172.16.0.0/12",
		"192.168.0.0/16",
		"169.254.0.0/16",     // Link-local / AWS metadata
		"127.0.0.0/8",        // Loopback
		"0.0.0.0/8",          // "This" network (RFC 1122)
		"100.64.0.0/10",      // CGNAT (RFC 6598)
		"192.0.0.0/24",       // IETF Protocol Assignments
		"198.18.0.0/15",      // Benchmarking
		"240.0.0.0/4",        // Reserved for future use
		"255.255.255.255/32", // Broadcast
		"fc00::/7",           // Unique local address
		"fe80::/10",          // Link-local
		"::1/128",            // Loopback
		"::/128",             // Unspecified
		"64:ff9b::/96",       // NAT64 well-known prefix
		"64:ff9b:1::/48",     // NAT64 local-use prefix
		"::ffff:0:0:0/96",    // IPv4-translated addresses
		"2002::/16",          // 6to4
		"2001::/32",          // Teredo
		"100::/64",           // Discard-only
	})
)

func mustParsePrefixes(cidrs []string) []netip.Prefix {
	prefixes := make([]netip.Prefix, 0, len(cidrs))
	for _, cidr := range cidrs {
		prefixes = append(prefixes, netip.MustParsePrefix(cidr))
	}
	return prefixes
}

// SSRFProtection validates hostnames/URLs to prevent Server-Side Request
// Forgery attacks against private networks and cloud metadata endpoints.
type SSRFProtection struct {
	allowPrivateIPs        bool
	allowMetadataEndpoints bool
}

// NewSSRFProtection creates a new SSRF protection validator.
func NewSSRFProtection(allowPrivateIPs bool, allowMetadataEndpoints bool) *SSRFProtection {
	return &SSRFProtection{
		allowPrivateIPs:        allowPrivateIPs,
		allowMetadataEndpoints: allowMetadataEndpoints,
	}
}

// ValidateURL validates a URL (scheme must be http/https) against SSRF
// attacks. It resolves the hostname and rejects the URL if any resolved IP is
// disallowed. Intended for one-off validation (e.g. at monitor/notification
// create time) - it does not pin an IP, so it does not by itself protect
// against DNS-rebinding between validation and the later connection. Callers
// that make the actual outbound connection should prefer ResolveHost/
// SafeDialContext immediately before dialing.
func (s *SSRFProtection) ValidateURL(rawURL string) error {
	hostname, err := s.hostnameFromURL(rawURL)
	if err != nil {
		return err
	}
	_, err = s.ResolveHost(hostname)
	return err
}

// ValidateHost validates a bare hostname or IP literal (no URL scheme),
// resolving and checking every IP it maps to. Used by monitor types that take
// a plain host (ping, tcp, dns server) instead of a full URL.
func (s *SSRFProtection) ValidateHost(host string) error {
	_, err := s.ResolveHost(host)
	return err
}

// hostnameFromURL parses rawURL, requires an http/https scheme, and returns
// its hostname.
func (s *SSRFProtection) hostnameFromURL(rawURL string) (string, error) {
	parsedURL, err := url.Parse(rawURL)
	if err != nil {
		return "", fmt.Errorf("invalid URL format: %w", err)
	}

	if parsedURL.Scheme != "http" && parsedURL.Scheme != "https" {
		return "", fmt.Errorf("only http and https schemes are allowed")
	}

	hostname := parsedURL.Hostname()
	if hostname == "" {
		return "", fmt.Errorf("URL must have a hostname")
	}

	return hostname, nil
}

// ResolveHost resolves hostname (or parses it as an IP literal directly),
// validates every resolved/parsed IP against the SSRF policy, and returns one
// validated IP to connect to. Resolution and validation happen atomically in
// this single call so callers that dial the returned IP immediately (rather
// than letting a dialer re-resolve the hostname later) are not vulnerable to
// DNS-rebinding TOCTOU races.
func (s *SSRFProtection) ResolveHost(hostname string) (net.IP, error) {
	return s.ResolveHostContext(context.Background(), hostname, "ip")
}

// ResolveHostContext resolves hostname respecting ctx and network ("ip4",
// "ip6", "tcp4", "tcp6", "udp4", "udp6", or "ip"), validates every resolved
// IP against the SSRF policy, and returns one validated IP.
func (s *SSRFProtection) ResolveHostContext(ctx context.Context, hostname, network string) (net.IP, error) {
	if hostname == "" {
		return nil, fmt.Errorf("hostname is required")
	}

	if s.isBlockedHostname(hostname) {
		return nil, fmt.Errorf("access to this hostname is not allowed")
	}

	ipNet := mapLookupNetwork(network)

	// IP literal (including bracketed IPv6 like "[::1]") - no DNS involved.
	if ip := net.ParseIP(strings.Trim(hostname, "[]")); ip != nil {
		if ipNet == "ip4" && ip.To4() == nil {
			return nil, fmt.Errorf("IP address %s is not an IPv4 address", ip.String())
		}
		if ipNet == "ip6" && ip.To4() != nil {
			return nil, fmt.Errorf("IP address %s is not an IPv6 address", ip.String())
		}
		if err := s.validateIP(ip); err != nil {
			return nil, fmt.Errorf("IP address %s is not allowed: %w", ip.String(), err)
		}
		return ip, nil
	}

	ips, err := net.DefaultResolver.LookupIP(ctx, ipNet, hostname)
	if err != nil {
		return nil, fmt.Errorf("failed to resolve hostname: %w", err)
	}
	if len(ips) == 0 {
		return nil, fmt.Errorf("hostname does not resolve to any IP address")
	}

	// Reject the hostname outright if any resolved IP is disallowed, rather
	// than silently picking only the "safe" ones - a mixed public/private
	// answer is itself a signal something is wrong (e.g. rebinding already in
	// progress at resolution time).
	for _, ip := range ips {
		if err := s.validateIP(ip); err != nil {
			return nil, fmt.Errorf("IP address %s is not allowed: %w", ip.String(), err)
		}
	}

	return ips[0], nil
}

func mapLookupNetwork(network string) string {
	switch network {
	case "tcp4", "udp4", "ip4":
		return "ip4"
	case "tcp6", "udp6", "ip6":
		return "ip6"
	default:
		return "ip"
	}
}

// SafeDialContext returns a DialContext-compatible function that resolves,
// validates, and pins the destination IP atomically for every connection
// attempt, dialing the validated IP literal directly instead of a hostname.
// Because net/http's Transport invokes DialContext again for every redirect
// hop, using this as a client's Transport.DialContext also closes the
// SSRF-via-redirect gap: a redirect to a disallowed host is re-validated (and
// blocked) at the moment of connection, not just against the original URL.
func (s *SSRFProtection) SafeDialContext(baseDialer *net.Dialer) func(ctx context.Context, network, addr string) (net.Conn, error) {
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		host, port, err := net.SplitHostPort(addr)
		if err != nil {
			return nil, fmt.Errorf("invalid address %q: %w", addr, err)
		}

		ip, err := s.ResolveHostContext(ctx, host, network)
		if err != nil {
			return nil, err
		}

		return baseDialer.DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
	}
}

// isBlockedHostname checks if a hostname is explicitly blocked.
func (s *SSRFProtection) isBlockedHostname(hostname string) bool {
	hostname = strings.ToLower(strings.TrimSuffix(strings.Trim(hostname, "[]"), "."))

	// Block common localhost variations
	localhostVariations := []string{
		"localhost",
		"localhost.localdomain",
		"127.0.0.1",
		"::1",
		"0.0.0.0",
		"::",
	}

	if slices.Contains(localhostVariations, hostname) {
		return !s.allowPrivateIPs
	}

	// Block cloud metadata endpoints unless explicitly allowed
	if !s.allowMetadataEndpoints {
		metadataEndpoints := []string{
			"169.254.169.254", // AWS, Azure, GCP metadata
			"metadata.google.internal",
			"169.254.170.2", // AWS ECS metadata
			"fd00:ec2::254", // AWS IMDSv2 IPv6
			"100.100.100.200",
		}

		for _, blocked := range metadataEndpoints {
			if hostname == blocked || strings.HasSuffix(hostname, "."+blocked) {
				return true
			}
		}
	}

	return false
}

// validateIP checks if an IP address is allowed.
func (s *SSRFProtection) validateIP(ip net.IP) error {
	addr, ok := netip.AddrFromSlice(ip)
	if !ok {
		return fmt.Errorf("invalid IP address")
	}
	addr = addr.Unmap()

	// Always block cloud metadata endpoints when allowMetadataEndpoints is
	// false, even if allowPrivateIPs is true.
	if !s.allowMetadataEndpoints {
		for _, prefix := range metadataPrefixes {
			if prefix.Contains(addr) {
				return fmt.Errorf("access to cloud metadata endpoints is not allowed")
			}
		}
	}

	// If private IPs are allowed, skip remaining private-range checks.
	if s.allowPrivateIPs {
		return nil
	}

	// Check pre-parsed private and reserved IPv4/IPv6 ranges.
	for _, prefix := range privateAndReservedPrefixes {
		if prefix.Contains(addr) {
			return fmt.Errorf("access to private or reserved IP addresses is not allowed")
		}
	}

	if addr.IsLoopback() {
		return fmt.Errorf("access to loopback addresses is not allowed")
	}
	if addr.IsLinkLocalUnicast() || addr.IsLinkLocalMulticast() {
		return fmt.Errorf("access to link-local addresses is not allowed")
	}
	if addr.IsMulticast() {
		return fmt.Errorf("access to multicast addresses is not allowed")
	}
	if addr.IsUnspecified() {
		return fmt.Errorf("access to unspecified addresses is not allowed")
	}

	return nil
}
