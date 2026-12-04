package resume

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"
)

type jobResolverFunc func(context.Context, string) ([]net.IPAddr, error)

func (f jobResolverFunc) LookupIPAddr(ctx context.Context, host string) ([]net.IPAddr, error) {
	return f(ctx, host)
}

type jobRoundTripFunc func(*http.Request) (*http.Response, error)

func (f jobRoundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func jobResponse(status int, contentType, body string, headers http.Header) *http.Response {
	if headers == nil {
		headers = make(http.Header)
	}
	headers.Set("Content-Type", contentType)
	return &http.Response{StatusCode: status, Header: headers, Body: io.NopCloser(strings.NewReader(body))}
}

func publicJobAddresses() []net.IPAddr { return []net.IPAddr{{IP: net.ParseIP("8.8.8.8")}} }

func newTestJobFetcher(t *testing.T, allowedHosts []string, resolver jobResolverFunc, transport jobTransportFactory) *JobFetcher {
	t.Helper()
	fetcher, err := NewJobFetcher(allowedHosts)
	if err != nil {
		t.Fatal(err)
	}
	fetcher.resolver = resolver
	fetcher.transport = transport
	return fetcher
}

func TestJobFetcherRejectsUnsafeURLsAndDNSAnswers(t *testing.T) {
	unsafeURLs := []string{
		"http://jobs.example/posting", "file:///etc/passwd", "https://user:pass@jobs.example/posting",
		"https://jobs.example/posting#fragment", "https://other.example/posting", "https://2130706433/",
		"https://0x7f.0x0.0x0.0x1/", "https://jobs.example:8443/posting",
	}
	for _, rawURL := range unsafeURLs {
		t.Run(rawURL, func(t *testing.T) {
			calls := 0
			fetcher := newTestJobFetcher(t, []string{"jobs.example"}, func(context.Context, string) ([]net.IPAddr, error) {
				return publicJobAddresses(), nil
			}, func([]net.IPAddr) http.RoundTripper {
				return jobRoundTripFunc(func(*http.Request) (*http.Response, error) {
					calls++
					return jobResponse(200, "text/plain", "job", nil), nil
				})
			})
			if _, err := fetcher.Fetch(context.Background(), rawURL); !errors.Is(err, ErrJobFetchRejected) {
				t.Fatalf("error = %v, want rejected URL", err)
			}
			if calls != 0 {
				t.Fatalf("made %d requests for rejected URL", calls)
			}
		})
	}

	for _, address := range []string{
		"127.0.0.1", "10.0.0.1", "172.16.0.1", "192.168.1.1", "169.254.169.254", "100.64.0.1",
		"0.1.2.3", "240.0.0.1", "224.0.0.1", "::1", "fc00::1", "fe80::1", "::ffff:127.0.0.1",
	} {
		t.Run("dns-"+address, func(t *testing.T) {
			calls := 0
			fetcher := newTestJobFetcher(t, []string{"jobs.example"}, func(context.Context, string) ([]net.IPAddr, error) {
				return []net.IPAddr{{IP: net.ParseIP(address)}}, nil
			}, func([]net.IPAddr) http.RoundTripper {
				return jobRoundTripFunc(func(*http.Request) (*http.Response, error) {
					calls++
					return jobResponse(200, "text/plain", "job", nil), nil
				})
			})
			if _, err := fetcher.Fetch(context.Background(), "https://jobs.example/posting"); !errors.Is(err, ErrJobFetchRejected) {
				t.Fatalf("error = %v, want private address rejected", err)
			}
			if calls != 0 {
				t.Fatalf("made %d requests to an unsafe address", calls)
			}
		})
	}
}

func TestJobFetcherRejectsMixedPublicAndPrivateDNSAnswers(t *testing.T) {
	calls := 0
	fetcher := newTestJobFetcher(t, []string{"jobs.example"}, func(context.Context, string) ([]net.IPAddr, error) {
		return []net.IPAddr{{IP: net.ParseIP("8.8.8.8")}, {IP: net.ParseIP("10.0.0.2")}}, nil
	}, func([]net.IPAddr) http.RoundTripper {
		return jobRoundTripFunc(func(*http.Request) (*http.Response, error) {
			calls++
			return jobResponse(200, "text/plain", "job", nil), nil
		})
	})
	if _, err := fetcher.Fetch(context.Background(), "https://jobs.example/posting"); !errors.Is(err, ErrJobFetchRejected) || calls != 0 {
		t.Fatalf("error=%v requests=%d, want rejection before transport", err, calls)
	}
}

func TestJobFetcherRevalidatesEveryRedirect(t *testing.T) {
	lookups := []string{}
	calls := 0
	fetcher := newTestJobFetcher(t, []string{"jobs.example", "redirect.example"}, func(_ context.Context, host string) ([]net.IPAddr, error) {
		lookups = append(lookups, host)
		if host == "jobs.example" {
			return publicJobAddresses(), nil
		}
		return []net.IPAddr{{IP: net.ParseIP("169.254.169.254")}}, nil
	}, func([]net.IPAddr) http.RoundTripper {
		return jobRoundTripFunc(func(*http.Request) (*http.Response, error) {
			calls++
			return jobResponse(http.StatusFound, "text/plain", "", http.Header{"Location": []string{"https://redirect.example/latest"}}), nil
		})
	})
	if _, err := fetcher.Fetch(context.Background(), "https://jobs.example/posting"); !errors.Is(err, ErrJobFetchRejected) {
		t.Fatalf("error = %v, want private redirect rejected", err)
	}
	if calls != 1 || strings.Join(lookups, ",") != "jobs.example,redirect.example" {
		t.Fatalf("transport calls=%d DNS lookups=%v, want each redirect revalidated", calls, lookups)
	}
}

func TestJobFetcherAllowsBoundedPublicRedirectAndExtractsHTMLWithoutCredentials(t *testing.T) {
	lookups, requests := []string{}, []string{}
	responses := []*http.Response{
		jobResponse(http.StatusFound, "text/plain", "", http.Header{"Location": []string{"https://careers.example/role"}}),
		jobResponse(http.StatusOK, "text/html; charset=utf-8", `<html><body><p>Go &amp; systems</p><script>secret token</script><style>hidden</style><noscript>fallback</noscript><p>Engineer</p></body></html>`, nil),
	}
	fetcher := newTestJobFetcher(t, []string{"jobs.example", "careers.example"}, func(_ context.Context, host string) ([]net.IPAddr, error) {
		lookups = append(lookups, host)
		return publicJobAddresses(), nil
	}, func([]net.IPAddr) http.RoundTripper {
		return jobRoundTripFunc(func(r *http.Request) (*http.Response, error) {
			requests = append(requests, r.URL.Host+" "+r.Header.Get("Authorization")+" "+r.Header.Get("Cookie"))
			response := responses[0]
			responses = responses[1:]
			return response, nil
		})
	})
	got, err := fetcher.Fetch(context.Background(), "https://jobs.example/posting")
	if err != nil {
		t.Fatal(err)
	}
	if got != "Go & systems Engineer" {
		t.Fatalf("extracted text = %q", got)
	}
	if strings.Join(lookups, ",") != "jobs.example,careers.example" || len(requests) != 2 {
		t.Fatalf("DNS lookups=%v requests=%v", lookups, requests)
	}
	for _, request := range requests {
		if strings.Contains(request, "Bearer") || strings.TrimSpace(strings.SplitN(request, " ", 2)[1]) != "" {
			t.Fatalf("forwarded credentials: %q", request)
		}
	}
}

func TestJobFetcherRejectsBadContentTypeOversizeAndSlowResponses(t *testing.T) {
	for _, tc := range []struct {
		name      string
		transport func([]net.IPAddr) http.RoundTripper
		ctx       func() (context.Context, context.CancelFunc)
	}{
		{name: "content-type", transport: func([]net.IPAddr) http.RoundTripper {
			return jobRoundTripFunc(func(*http.Request) (*http.Response, error) {
				return jobResponse(200, "application/pdf", "not text", nil), nil
			})
		}, ctx: func() (context.Context, context.CancelFunc) { return context.WithCancel(context.Background()) }},
		{name: "oversize", transport: func([]net.IPAddr) http.RoundTripper {
			return jobRoundTripFunc(func(*http.Request) (*http.Response, error) {
				return jobResponse(200, "text/plain", strings.Repeat("x", MaxJobFetchBodyBytes+1), nil), nil
			})
		}, ctx: func() (context.Context, context.CancelFunc) { return context.WithCancel(context.Background()) }},
		{name: "timeout", transport: func([]net.IPAddr) http.RoundTripper {
			return jobRoundTripFunc(func(r *http.Request) (*http.Response, error) { <-r.Context().Done(); return nil, r.Context().Err() })
		}, ctx: func() (context.Context, context.CancelFunc) {
			return context.WithTimeout(context.Background(), 20*time.Millisecond)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fetcher := newTestJobFetcher(t, []string{"jobs.example"}, func(context.Context, string) ([]net.IPAddr, error) { return publicJobAddresses(), nil }, tc.transport)
			ctx, cancel := tc.ctx()
			defer cancel()
			if _, err := fetcher.Fetch(ctx, "https://jobs.example/posting"); !errors.Is(err, ErrJobFetchRejected) {
				t.Fatalf("error = %v, want bounded fetch rejection", err)
			}
		})
	}
}

func TestNewJobFetcherIsDisabledWithoutAnAllowlist(t *testing.T) {
	fetcher, err := NewJobFetcher(nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fetcher.Fetch(context.Background(), "https://jobs.example/posting"); !errors.Is(err, ErrJobFetchDisabled) {
		t.Fatalf("error = %v, want disabled fetch", err)
	}
	if _, err := NewJobFetcher([]string{"*.example.com"}); err == nil {
		t.Fatal("accepted wildcard fetch allowlist")
	}
}
