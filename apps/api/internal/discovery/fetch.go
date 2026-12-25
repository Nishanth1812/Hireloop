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

	"hireloop/api/internal/netguard"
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
	if ip := net.ParseIP(parsed.Hostname()); ip != nil && !netguard.PublicIP(ip) {
		return fmt.Errorf("discovery: endpoint resolves to a non-public address")
	}
	return nil
}

// dialAny tries each already validated address until one connects.
func dialAny(ctx context.Context, dial func(context.Context, string, string) (net.Conn, error), network, port string, ips []net.IP) (net.Conn, error) {
	var failure error
	for _, ip := range ips {
		conn, err := dial(ctx, network, net.JoinHostPort(ip.String(), port))
		if err == nil {
			return conn, nil
		}
		failure = err
	}
	return nil, failure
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
				if !netguard.PublicIP(ip) {
					return nil, fmt.Errorf("discovery: source host returned a non-public address")
				}
			}
			dialer := &net.Dialer{Timeout: 5 * time.Second, KeepAlive: 30 * time.Second}
			return dialAny(ctx, dialer.DialContext, network, port, ips)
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
