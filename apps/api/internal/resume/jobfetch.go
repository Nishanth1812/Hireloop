package resume

import (
	"context"
	"errors"
	"html"
	"io"
	"mime"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

const MaxJobFetchBodyBytes = 256 << 10

const (
	jobFetchTimeout      = 10 * time.Second
	jobFetchDialTimeout  = 3 * time.Second
	jobFetchTLSHandshake = 5 * time.Second
	jobFetchMaxRedirects = 2
)

var (
	ErrJobFetchDisabled = errors.New("job URL fetch is disabled")
	ErrJobFetchRejected = errors.New("job URL fetch was rejected")
	ErrJobFetchBusy     = errors.New("job URL fetch is busy")
)

const defaultJobFetchMaxConcurrency = 4

// HIRELOOP_JOB_FETCH_MAX_CONCURRENCY overrides the global in-process job-fetch limit (default 4).
func jobFetchMaxConcurrency() int {
	raw := strings.TrimSpace(os.Getenv("HIRELOOP_JOB_FETCH_MAX_CONCURRENCY"))
	if raw == "" {
		return defaultJobFetchMaxConcurrency
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < 1 {
		return defaultJobFetchMaxConcurrency
	}
	return n
}

var jobFetchSemaphore = make(chan struct{}, jobFetchMaxConcurrency())

var (
	jobFetchOwnersMu sync.Mutex
	jobFetchOwners   = map[string]struct{}{}
)

// acquireJobFetch takes the per-owner slot (cap 1; an empty owner has none)
// and a global slot without blocking. Failing either returns ErrJobFetchBusy
// and takes neither slot.
func acquireJobFetch(owner string) (func(), error) {
	if owner != "" {
		jobFetchOwnersMu.Lock()
		if _, busy := jobFetchOwners[owner]; busy {
			jobFetchOwnersMu.Unlock()
			return nil, ErrJobFetchBusy
		}
		jobFetchOwners[owner] = struct{}{}
		jobFetchOwnersMu.Unlock()
	}
	select {
	case jobFetchSemaphore <- struct{}{}:
	default:
		if owner != "" {
			jobFetchOwnersMu.Lock()
			delete(jobFetchOwners, owner)
			jobFetchOwnersMu.Unlock()
		}
		return nil, ErrJobFetchBusy
	}
	var once sync.Once
	return func() {
		once.Do(func() {
			<-jobFetchSemaphore
			if owner != "" {
				jobFetchOwnersMu.Lock()
				delete(jobFetchOwners, owner)
				jobFetchOwnersMu.Unlock()
			}
		})
	}, nil
}

type jobIPResolver interface {
	LookupIPAddr(context.Context, string) ([]net.IPAddr, error)
}

type jobTransportFactory func([]net.IPAddr) http.RoundTripper

// JobFetcher only fetches HTTPS URLs on explicitly configured hosts.
// Resolver and transport are injectable inside this package for adversarial tests.
type JobFetcher struct {
	allowedHosts map[string]struct{}
	resolver     jobIPResolver
	transport    jobTransportFactory
	timeout      time.Duration
}

type jobFetchError struct{ reason string }

func (e jobFetchError) Error() string { return "job fetch rejected: " + e.reason }
func (e jobFetchError) Unwrap() error { return ErrJobFetchRejected }

func JobFetchFailureReason(err error) string {
	var fetchErr jobFetchError
	if errors.As(err, &fetchErr) {
		return fetchErr.reason
	}
	return "request rejected"
}

func NewJobFetcher(allowedHosts []string) (*JobFetcher, error) {
	fetcher := &JobFetcher{allowedHosts: make(map[string]struct{}), resolver: net.DefaultResolver, timeout: jobFetchTimeout}
	for _, rawHost := range allowedHosts {
		host := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(rawHost), "."))
		if host == "" {
			continue
		}
		if !validJobHost(host) {
			return nil, errors.New("invalid job fetch allowlist")
		}
		fetcher.allowedHosts[host] = struct{}{}
	}
	return fetcher, nil
}

func (f *JobFetcher) Enabled() bool { return f != nil && len(f.allowedHosts) != 0 }

func (f *JobFetcher) Fetch(ctx context.Context, rawURL string) (string, error) {
	return f.FetchForOwner(ctx, "", rawURL)
}

// FetchForOwner fetches under the global in-process cap and a per-owner cap
// of one fetch in flight. When either cap is full it returns ErrJobFetchBusy
// without fetching.
func (f *JobFetcher) FetchForOwner(ctx context.Context, owner, rawURL string) (string, error) {
	if !f.Enabled() {
		return "", ErrJobFetchDisabled
	}
	release, err := acquireJobFetch(owner)
	if err != nil {
		return "", err
	}
	defer release()
	return f.fetch(ctx, rawURL)
}

func (f *JobFetcher) fetch(ctx context.Context, rawURL string) (string, error) {
	if !f.Enabled() {
		return "", ErrJobFetchDisabled
	}
	if f.resolver == nil {
		return "", jobFetchError{reason: "DNS resolver unavailable"}
	}
	timeout := f.timeout
	if timeout <= 0 {
		timeout = jobFetchTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	current, err := parseJobFetchURL(rawURL)
	if err != nil {
		return "", err
	}
	for redirects := 0; ; redirects++ {
		host := strings.ToLower(strings.TrimSuffix(current.Hostname(), "."))
		if _, ok := f.allowedHosts[host]; !ok {
			return "", jobFetchError{reason: "host is not allowlisted"}
		}
		ips, err := f.resolver.LookupIPAddr(ctx, host)
		if err != nil || len(ips) == 0 {
			return "", jobFetchError{reason: "host did not resolve"}
		}
		for _, address := range ips {
			if !publicJobIP(address.IP) {
				return "", jobFetchError{reason: "host resolved to a non-public address"}
			}
		}
		transport := f.transport
		var roundTripper http.RoundTripper
		if transport != nil {
			roundTripper = transport(append([]net.IPAddr(nil), ips...))
		} else {
			roundTripper = pinnedJobTransport(host, ips)
		}
		if roundTripper == nil {
			return "", jobFetchError{reason: "HTTP transport unavailable"}
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, current.String(), nil)
		if err != nil {
			return "", jobFetchError{reason: "invalid request URL"}
		}
		req.Header.Set("Accept", "text/plain, text/html")
		req.Header.Set("User-Agent", "JobDescriptionFetcher/1.0")
		response, err := roundTripper.RoundTrip(req)
		if err != nil {
			return "", jobFetchError{reason: "request failed"}
		}
		if response == nil || response.Body == nil {
			return "", jobFetchError{reason: "empty response"}
		}
		if isJobRedirect(response.StatusCode) {
			location := response.Header.Get("Location")
			_ = response.Body.Close()
			if location == "" || redirects >= jobFetchMaxRedirects {
				return "", jobFetchError{reason: "redirect limit exceeded"}
			}
			next, err := current.Parse(location)
			if err != nil {
				return "", jobFetchError{reason: "invalid redirect URL"}
			}
			current, err = parseJobFetchURL(next.String())
			if err != nil {
				return "", err
			}
			continue
		}
		defer response.Body.Close()
		if response.StatusCode != http.StatusOK {
			return "", jobFetchError{reason: "unexpected response status"}
		}
		mediaType, _, err := mime.ParseMediaType(response.Header.Get("Content-Type"))
		if err != nil || (mediaType != "text/plain" && mediaType != "text/html") {
			return "", jobFetchError{reason: "unsupported content type"}
		}
		body, err := io.ReadAll(io.LimitReader(response.Body, MaxJobFetchBodyBytes+1))
		if err != nil || len(body) > MaxJobFetchBodyBytes {
			return "", jobFetchError{reason: "response body exceeded limits"}
		}
		text := string(body)
		if mediaType == "text/html" {
			text = extractJobHTML(text)
		}
		if strings.TrimSpace(text) == "" {
			return "", jobFetchError{reason: "response contained no text"}
		}
		return text, nil
	}
}

func parseJobFetchURL(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil || u == nil || !u.IsAbs() || !strings.EqualFold(u.Scheme, "https") || u.Opaque != "" || u.Host == "" || u.User != nil || u.Fragment != "" || strings.Contains(raw, "#") {
		return nil, jobFetchError{reason: "only credential-free HTTPS URLs are allowed"}
	}
	port := u.Port()
	if port != "" && port != "443" {
		return nil, jobFetchError{reason: "only the HTTPS service port is allowed"}
	}
	host := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
	if !validJobHost(host) {
		return nil, jobFetchError{reason: "invalid hostname"}
	}
	u.Scheme = "https"
	u.Host = host
	return u, nil
}

func validJobHost(host string) bool {
	if host == "" || len(host) > 253 || net.ParseIP(host) != nil || strings.Contains(host, "..") {
		return false
	}
	if strings.Trim(host, "0123456789.") == "" || strings.HasPrefix(host, "0x") {
		return false
	}
	for _, label := range strings.Split(host, ".") {
		if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		if strings.HasPrefix(label, "0x") && len(label) > 2 && strings.Trim(label[2:], "0123456789abcdef") == "" {
			return false
		}
		for _, r := range label {
			if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-') {
				return false
			}
		}
	}
	return true
}

func isJobRedirect(status int) bool {
	switch status {
	case http.StatusMovedPermanently, http.StatusFound, http.StatusSeeOther, http.StatusTemporaryRedirect, http.StatusPermanentRedirect:
		return true
	default:
		return false
	}
}

var unsafeJobPrefixes = func() []*net.IPNet {
	const cidrs = "0.0.0.0/8 10.0.0.0/8 100.64.0.0/10 127.0.0.0/8 169.254.0.0/16 172.16.0.0/12 192.0.0.0/24 192.0.2.0/24 192.88.99.0/24 192.168.0.0/16 198.18.0.0/15 198.51.100.0/24 203.0.113.0/24 224.0.0.0/4 240.0.0.0/4 ::/96 ::ffff:0:0/96 64:ff9b::/96 64:ff9b:1::/48 100::/64 2001::/23 2001:db8::/32 2002::/16 3fff::/20 fc00::/7 fe80::/10 ff00::/8"
	var result []*net.IPNet
	for _, cidr := range strings.Fields(cidrs) {
		_, prefix, _ := net.ParseCIDR(cidr)
		result = append(result, prefix)
	}
	return result
}()

func publicJobIP(ip net.IP) bool {
	if ip == nil {
		return false
	}
	if ipv4 := ip.To4(); ipv4 != nil {
		if !ipv4.IsGlobalUnicast() || ipv4.IsPrivate() || ipv4.IsLoopback() || ipv4.IsLinkLocalUnicast() || ipv4.IsMulticast() || ipv4.IsUnspecified() {
			return false
		}
		for _, prefix := range unsafeJobPrefixes {
			if ones, bits := prefix.Mask.Size(); bits == 32 && ones >= 0 && prefix.Contains(ipv4) {
				return false
			}
		}
		return true
	}
	if !ip.IsGlobalUnicast() || ip.IsPrivate() || ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsMulticast() || ip.IsUnspecified() {
		return false
	}
	for _, prefix := range unsafeJobPrefixes {
		if ones, bits := prefix.Mask.Size(); bits == 128 && ones >= 0 && prefix.Contains(ip) {
			return false
		}
	}
	return true
}

func pinnedJobTransport(host string, ips []net.IPAddr) http.RoundTripper {
	return &http.Transport{
		Proxy:                 nil,
		DisableKeepAlives:     true,
		TLSHandshakeTimeout:   jobFetchTLSHandshake,
		ResponseHeaderTimeout: 5 * time.Second,
		DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
			requestedHost, port, err := net.SplitHostPort(address)
			if err != nil || !strings.EqualFold(strings.TrimSuffix(requestedHost, "."), host) {
				return nil, errors.New("unexpected job fetch dial target")
			}
			dialer := net.Dialer{Timeout: jobFetchDialTimeout}
			for _, ip := range ips {
				conn, err := dialer.DialContext(ctx, "tcp", net.JoinHostPort(ip.IP.String(), port))
				if err == nil {
					return conn, nil
				}
			}
			return nil, errors.New("validated job fetch address unavailable")
		},
	}
}

func extractJobHTML(input string) string {
	lower := asciiLower(input)
	var text strings.Builder
	for i := 0; i < len(input); {
		if strings.HasPrefix(input[i:], "<!--") {
			if end := strings.Index(input[i+4:], "-->"); end >= 0 {
				i += 4 + end + 3
				text.WriteByte(' ')
				continue
			}
			i = len(input)
			continue
		}
		if input[i] == '<' {
			if end, tag, closing, ok := parseJobHTMLTag(input, i); ok {
				text.WriteByte(' ')
				if !closing && (tag == "script" || tag == "style" || tag == "noscript") {
					closeStart := strings.Index(lower[end:], "</"+tag)
					if closeStart < 0 {
						break
					}
					closeAt := end + closeStart
					closeEnd, _, _, ok := parseJobHTMLTag(input, closeAt)
					if !ok {
						i = closeAt + 2 + len(tag)
					} else {
						i = closeEnd
					}
					text.WriteByte(' ')
					continue
				}
				i = end
				continue
			}
		}
		text.WriteByte(input[i])
		i++
	}
	return strings.Join(strings.Fields(html.UnescapeString(text.String())), " ")
}

func parseJobHTMLTag(input string, start int) (int, string, bool, bool) {
	if start >= len(input) || input[start] != '<' || start+1 >= len(input) {
		return 0, "", false, false
	}
	i := start + 1
	closing := false
	if input[i] == '/' {
		closing = true
		i++
	}
	if i >= len(input) || !(input[i] == '!' || input[i] == '?' || input[i] >= 'A' && input[i] <= 'Z' || input[i] >= 'a' && input[i] <= 'z') {
		return 0, "", false, false
	}
	nameStart := i
	for i < len(input) && (input[i] >= 'A' && input[i] <= 'Z' || input[i] >= 'a' && input[i] <= 'z' || input[i] >= '0' && input[i] <= '9' || input[i] == '-') {
		i++
	}
	tag := strings.ToLower(input[nameStart:i])
	quote := byte(0)
	for ; i < len(input); i++ {
		if quote != 0 {
			if input[i] == quote {
				quote = 0
			}
			continue
		}
		if input[i] == '\'' || input[i] == '"' {
			quote = input[i]
			continue
		}
		if input[i] == '>' {
			return i + 1, tag, closing, true
		}
	}
	return 0, "", false, false
}

// asciiLower keeps byte offsets aligned with input; strings.ToLower can change length.
func asciiLower(input string) string {
	b := []byte(input)
	for i, c := range b {
		if 'A' <= c && c <= 'Z' {
			b[i] = c + 'a' - 'A'
		}
	}
	return string(b)
}
