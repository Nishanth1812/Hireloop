package resume

import (
	"context"
	"errors"
	"net"
	"net/http"
	"testing"
)

// The production transport must dial only the addresses validated for the
// requested host, so DNS answers cannot change between check and connect.
func TestPinnedJobTransportDialsOnlyValidatedHost(t *testing.T) {
	transport, ok := pinnedJobTransport("jobs.example", publicJobAddresses()).(*http.Transport)
	if !ok {
		t.Fatal("pinned transport is not an *http.Transport")
	}
	if transport.Proxy != nil {
		t.Fatal("pinned transport must not use environment proxies")
	}
	if _, err := transport.DialContext(context.Background(), "tcp", "evil.example:443"); err == nil {
		t.Fatal("dialed a host other than the validated one")
	}
}

func TestJobFetcherRejectsRedirectToPlainHTTP(t *testing.T) {
	calls := 0
	fetcher := newTestJobFetcher(t, []string{"jobs.example"}, func(context.Context, string) ([]net.IPAddr, error) {
		return publicJobAddresses(), nil
	}, func([]net.IPAddr) http.RoundTripper {
		return jobRoundTripFunc(func(*http.Request) (*http.Response, error) {
			calls++
			return jobResponse(http.StatusFound, "text/plain", "", http.Header{"Location": []string{"http://jobs.example/posting"}}), nil
		})
	})
	if _, err := fetcher.Fetch(context.Background(), "https://jobs.example/posting"); !errors.Is(err, ErrJobFetchRejected) {
		t.Fatalf("error = %v, want plain HTTP redirect rejected", err)
	}
	if calls != 1 {
		t.Fatalf("made %d requests, want the plain HTTP redirect refused before a second request", calls)
	}
}
