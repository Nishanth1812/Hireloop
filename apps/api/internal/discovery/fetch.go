package discovery

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

type ipLookup func(context.Context, string) ([]net.IP, error)

func Fetch(ctx context.Context, source SourceConfig) ([]byte, error) {
	if err := validateSourceConfig(source); err != nil {
		return nil, ErrSourceUnavailable
	}
	client := safeHTTPClient(source, func(ctx context.Context, host string) ([]net.IP, error) {
		return net.DefaultResolver.LookupIP(ctx, "ip", host)
	})
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, source.Endpoint, nil)
	if err != nil {
		return nil, fmt.Errorf("discovery: invalid source endpoint")
	}
	request.Header.Set("Accept", "application/json, application/rss+xml, application/atom+xml, text/xml")
	response, err := client.Do(request)
	if err != nil {
		return nil, fmt.Errorf("discovery: source fetch failed: %w", err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("discovery: source returned HTTP %d", response.StatusCode)
	}
	return readBounded(response.Body)
}

func readBounded(body io.Reader) ([]byte, error) {
	payload, err := io.ReadAll(io.LimitReader(body, MaxPayloadBytes+1))
	if err != nil {
		return nil, fmt.Errorf("discovery: read source response: %w", err)
	}
	if len(payload) > MaxPayloadBytes {
		return nil, fmt.Errorf("discovery: source response exceeds %d bytes", MaxPayloadBytes)
	}
	return payload, nil
}

func validateFetchURL(source SourceConfig, raw string) error {
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Scheme != "https" || parsed.Hostname() == "" || parsed.User != nil ||
		(parsed.Port() != "" && parsed.Port() != "443") || !allowedHost(source.AllowedHosts, parsed.Hostname()) {
		return fmt.Errorf("discovery: endpoint must use HTTPS on an exact allowlisted host")
	}
	if ip := net.ParseIP(parsed.Hostname()); ip != nil && !publicIP(ip) {
		return fmt.Errorf("discovery: endpoint resolves to a non-public address")
	}
	return nil
}

func safeHTTPClient(source SourceConfig, lookup ipLookup) *http.Client {
	allowed := make(map[string]bool, len(source.AllowedHosts))
	for _, host := range source.AllowedHosts {
		allowed[strings.ToLower(strings.TrimSuffix(host, "."))] = true
	}
	transport := &http.Transport{
		Proxy: nil,
		DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
			host, port, err := net.SplitHostPort(address)
			if err != nil || !allowed[strings.ToLower(strings.TrimSuffix(host, "."))] || port != "443" {
				return nil, fmt.Errorf("discovery: connection address is outside the source allowlist")
			}
			ips, err := lookup(ctx, host)
			if err != nil || len(ips) == 0 {
				return nil, fmt.Errorf("discovery: source host address lookup failed")
			}
			for _, ip := range ips {
				if !publicIP(ip) {
					return nil, fmt.Errorf("discovery: source host returned a non-public address")
				}
			}
			dialer := &net.Dialer{Timeout: 5 * time.Second, KeepAlive: 30 * time.Second}
			return dialer.DialContext(ctx, network, net.JoinHostPort(ips[0].String(), port))
		},
		TLSHandshakeTimeout:    5 * time.Second,
		ResponseHeaderTimeout:  5 * time.Second,
		MaxResponseHeaderBytes: 64 << 10,
	}
	return &http.Client{
		Transport: transport,
		Timeout:   10 * time.Second,
		CheckRedirect: func(request *http.Request, via []*http.Request) error {
			if len(via) >= 3 || validateFetchURL(source, request.URL.String()) != nil {
				return fmt.Errorf("discovery: redirect is outside the source allowlist")
			}
			return nil
		},
	}
}

func publicIP(ip net.IP) bool {
	if ip == nil || !ip.IsGlobalUnicast() || ip.IsPrivate() || ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsMulticast() || ip.IsUnspecified() {
		return false
	}
	var blocked = []string{
		"0.0.0.0/8", "100.64.0.0/10", "192.0.0.0/24", "192.0.2.0/24", "192.88.99.0/24",
		"198.18.0.0/15", "198.51.100.0/24", "203.0.113.0/24", "240.0.0.0/4", "2001:db8::/32",
		// IPv4-compatible and NAT64/6to4 forms can route to private IPv4 hosts.
		"::/96", "64:ff9b::/96", "64:ff9b:1::/48", "2002::/16", "100::/64", "2001::/23", "3fff::/20",
	}
	for _, block := range blocked {
		_, network, _ := net.ParseCIDR(block)
		if network.Contains(ip) {
			return false
		}
	}
	return true
}
