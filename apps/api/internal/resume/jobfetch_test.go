package resume

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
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

func blockingJobFetcher(t *testing.T, entered chan<- struct{}, release <-chan struct{}, calls *atomic.Int32) *JobFetcher {
	t.Helper()
	return newTestJobFetcher(t, []string{"jobs.example"}, func(context.Context, string) ([]net.IPAddr, error) {
		return publicJobAddresses(), nil
	}, func([]net.IPAddr) http.RoundTripper {
		return jobRoundTripFunc(func(r *http.Request) (*http.Response, error) {
			calls.Add(1)
			entered <- struct{}{}
			select {
			case <-release:
				return jobResponse(http.StatusOK, "text/plain", "job", nil), nil
			case <-r.Context().Done():
				return nil, r.Context().Err()
			}
		})
	})
}

func waitForJobFetchEntry(t *testing.T, entered <-chan struct{}) {
	t.Helper()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("fetch did not reach the transport")
	}
}

func waitForJobFetch(t *testing.T, done <-chan error) {
	t.Helper()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("blocked fetch failed: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("blocked fetch did not finish")
	}
}

func TestJobFetcherPerOwnerConcurrencyCap(t *testing.T) {
	entered := make(chan struct{}, 4)
	releaseCh := make(chan struct{})
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(releaseCh) }) }
	defer release()
	var calls atomic.Int32
	fetcher := blockingJobFetcher(t, entered, releaseCh, &calls)
	const url = "https://jobs.example/posting"

	firstDone := make(chan error, 1)
	go func() {
		_, err := fetcher.FetchForOwner(context.Background(), "owner-a", url)
		firstDone <- err
	}()
	waitForJobFetchEntry(t, entered)

	if _, err := fetcher.FetchForOwner(context.Background(), "owner-a", url); !errors.Is(err, ErrJobFetchBusy) {
		t.Fatalf("second owner-a fetch error = %v, want busy", err)
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("transport calls = %d, want 1 without fetching while owner-a is busy", got)
	}

	secondDone := make(chan error, 1)
	go func() {
		_, err := fetcher.FetchForOwner(context.Background(), "owner-b", url)
		secondDone <- err
	}()
	waitForJobFetchEntry(t, entered)
	if got := calls.Load(); got != 2 {
		t.Fatalf("transport calls = %d, want owner-b fetch to proceed", got)
	}
	if _, err := fetcher.FetchForOwner(context.Background(), "owner-b", url); !errors.Is(err, ErrJobFetchBusy) {
		t.Fatalf("second owner-b fetch error = %v, want busy", err)
	}
	if got := calls.Load(); got != 2 {
		t.Fatalf("transport calls = %d, want 2 without fetching while owner-b is busy", got)
	}

	release()
	waitForJobFetch(t, firstDone)
	waitForJobFetch(t, secondDone)

	if _, err := fetcher.FetchForOwner(context.Background(), "owner-a", url); err != nil {
		t.Fatalf("owner-a fetch after completion error = %v, want slot freed", err)
	}
	if got := calls.Load(); got != 3 {
		t.Fatalf("transport calls = %d, want 3 after owner-a refetch", got)
	}
}

func TestJobFetcherGlobalConcurrencyCap(t *testing.T) {
	previous := jobFetchSemaphore
	jobFetchSemaphore = make(chan struct{}, 1)
	t.Cleanup(func() { jobFetchSemaphore = previous })

	entered := make(chan struct{}, 4)
	releaseCh := make(chan struct{})
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(releaseCh) }) }
	defer release()
	var calls atomic.Int32
	fetcher := blockingJobFetcher(t, entered, releaseCh, &calls)
	const url = "https://jobs.example/posting"

	done := make(chan error, 1)
	go func() {
		_, err := fetcher.FetchForOwner(context.Background(), "owner-a", url)
		done <- err
	}()
	waitForJobFetchEntry(t, entered)

	if _, err := fetcher.FetchForOwner(context.Background(), "owner-b", url); !errors.Is(err, ErrJobFetchBusy) {
		t.Fatalf("owner-b fetch error = %v, want busy at the global cap", err)
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("transport calls = %d, want 1 without fetching over the global cap", got)
	}

	release()
	waitForJobFetch(t, done)
}

func TestJobFetchMaxConcurrencyFromEnv(t *testing.T) {
	for _, tc := range []struct {
		name  string
		value string
		want  int
	}{
		{name: "override", value: "2", want: 2},
		{name: "capped", value: "1000000000", want: maxJobFetchConcurrency},
		{name: "empty", value: "", want: defaultJobFetchMaxConcurrency},
		{name: "not a number", value: "many", want: defaultJobFetchMaxConcurrency},
		{name: "zero", value: "0", want: defaultJobFetchMaxConcurrency},
		{name: "negative", value: "-3", want: defaultJobFetchMaxConcurrency},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("HIRELOOP_JOB_FETCH_MAX_CONCURRENCY", tc.value)
			if got := jobFetchMaxConcurrency(); got != tc.want {
				t.Fatalf("jobFetchMaxConcurrency() = %d, want %d", got, tc.want)
			}
		})
	}
}

func TestDecodeJobTextAcceptsLegacyCharsets(t *testing.T) {
	latin1 := []byte("Ing\xe9nieur")
	for _, charset := range []string{"ISO-8859-1", "windows-1252", ""} {
		got, err := decodeJobText(latin1, charset)
		if err != nil || got != "Ingénieur" {
			t.Fatalf("charset %q: %q, %v", charset, got, err)
		}
	}
	if got, err := decodeJobText([]byte("Ingénieur"), ""); err != nil || got != "Ingénieur" {
		t.Fatalf("UTF-8 text changed: %q, %v", got, err)
	}
	if _, err := decodeJobText(latin1, "no-such-charset"); !errors.Is(err, ErrJobFetchRejected) {
		t.Fatalf("unknown charset: %v", err)
	}
}
