package discovery

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func TestFetchRejectsUnsafeEndpointsBeforeResolving(t *testing.T) {
	for name, edit := range map[string]func(*SourceConfig){
		"plain http":      func(c *SourceConfig) { c.Endpoint = "http://jobs.example.test/feed" },
		"private address": func(c *SourceConfig) { c.Endpoint = "https://127.0.0.1/feed"; c.AllowedHosts = []string{"127.0.0.1"} },
		"credential URL":  func(c *SourceConfig) { c.Endpoint = "https://user:pass@jobs.example.test/feed" },
		"unlisted host":   func(c *SourceConfig) { c.Endpoint = "https://elsewhere.example.test/feed" },
	} {
		t.Run(name, func(t *testing.T) {
			config := compliantSource("fixture")
			edit(&config)
			if err := validateFetchURL(config, config.Endpoint); err == nil {
				t.Fatal("unsafe endpoint passed validation")
			}
		})
	}
}

func TestSafeClientRejectsPrivateDNSAnswers(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("unexpected")) }))
	defer server.Close()
	config := compliantSource("fixture")
	config.Endpoint = "https://jobs.example.test/feed"
	client := safeHTTPClient(config, func(context.Context, string) ([]net.IP, error) { return []net.IP{net.ParseIP("127.0.0.1")}, nil })
	request, err := http.NewRequest(http.MethodGet, config.Endpoint, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.Do(request); err == nil || !strings.Contains(err.Error(), "address") {
		t.Fatalf("private DNS result error = %v", err)
	}
}

func TestSafeClientRejectsRedirectToUnlistedHost(t *testing.T) {
	config := compliantSource("fixture")
	client := safeHTTPClient(config, func(context.Context, string) ([]net.IP, error) { return []net.IP{net.ParseIP("8.8.8.8")}, nil })
	from, _ := http.NewRequest(http.MethodGet, config.Endpoint, nil)
	toURL, _ := url.Parse("https://other.example.test/next")
	to := &http.Request{URL: toURL}
	if err := client.CheckRedirect(to, []*http.Request{from}); err == nil {
		t.Fatal("redirect to an unlisted host was allowed")
	}
}
