package notification

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"time"
)

// OutboundGuard validates destinations before a provider is allowed to
// contact them, so a user-supplied webhook/server/SMTP destination can't be
// used to reach cloud metadata endpoints or internal-only services (SSRF).
// Satisfied by *netsec.SSRFProtection; kept as an interface here so this
// package doesn't need to import internal/monitor or internal/netsec's
// concrete type directly at every call site.
type OutboundGuard interface {
	ValidateURL(rawURL string) error
	ValidateHost(host string) error
	ResolveHostContext(ctx context.Context, hostname, network string) (net.IP, error)
	SafeDialContext(baseDialer *net.Dialer) func(ctx context.Context, network, addr string) (net.Conn, error)
}

var outboundGuard OutboundGuard

// SetOutboundGuard installs the SSRF guard used by every provider that sends
// to a user-supplied destination (webhook, discord, slack, teams, gotify,
// ntfy, smtp). Must be called once at startup before any notification is
// sent; if never called, outbound validation is skipped (fail-open avoids
// breaking existing deployments that don't wire it up, but main.go always
// wires it up in practice).
func SetOutboundGuard(g OutboundGuard) {
	outboundGuard = g
}

// validateOutboundURL rejects rawURL if it resolves to a disallowed
// destination (private/loopback/link-local IPs or cloud metadata endpoints,
// per the configured SSRF policy).
func validateOutboundURL(rawURL string) error {
	if outboundGuard == nil {
		return nil
	}
	if err := outboundGuard.ValidateURL(rawURL); err != nil {
		return fmt.Errorf("destination not allowed: %w", err)
	}
	return nil
}

// validateOutboundHost is the bare-host equivalent of validateOutboundURL,
// for providers (SMTP) that take a host:port rather than a full URL.
func validateOutboundHost(host string) error {
	if outboundGuard == nil {
		return nil
	}
	if err := outboundGuard.ValidateHost(host); err != nil {
		return fmt.Errorf("destination not allowed: %w", err)
	}
	return nil
}

// resolveOutboundHostContext resolves and validates host atomically for
// non-HTTP outbound callers (SMTP), returning the validated IP literal to dial.
func resolveOutboundHostContext(ctx context.Context, host string) (net.IP, error) {
	if outboundGuard != nil {
		ip, err := outboundGuard.ResolveHostContext(ctx, host, "tcp")
		if err != nil {
			return nil, fmt.Errorf("destination not allowed: %w", err)
		}
		return ip, nil
	}
	ips, err := net.DefaultResolver.LookupIP(ctx, "ip", host)
	if err != nil {
		return nil, err
	}
	if len(ips) == 0 {
		return nil, fmt.Errorf("hostname does not resolve to any IP address")
	}
	return ips[0], nil
}

// newSafeHTTPClient builds an *http.Client that disables keep-alives,
// caps redirects to 3 hops, and enforces SSRF validation + IP pinning on
// every connection (including redirect hops) via outboundGuard.SafeDialContext.
func newSafeHTTPClient(timeout time.Duration) *http.Client {
	baseDialer := &net.Dialer{Timeout: timeout}
	transport := &http.Transport{
		DisableKeepAlives: true,
		DialContext:       baseDialer.DialContext,
	}
	if outboundGuard != nil {
		transport.DialContext = outboundGuard.SafeDialContext(baseDialer)
	}
	return &http.Client{
		Timeout:   timeout,
		Transport: transport,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 3 {
				return fmt.Errorf("stopped after 3 redirects")
			}
			return nil
		},
	}
}
