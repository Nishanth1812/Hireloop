package discovery

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
)

type pollPublisher struct {
	mu           sync.Mutex
	published    []Listing
	health       map[string]string
	publishCalls int
	healthCalls  int
}

func (p *pollPublisher) Publish(_ context.Context, _ SourceConfig, items []Listing) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.publishCalls++
	p.published = append(p.published, items...)
	return nil
}

func (p *pollPublisher) SetHealth(_ context.Context, sourceID, health string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.healthCalls++
	if p.health == nil {
		p.health = map[string]string{}
	}
	p.health[sourceID] = health
	return nil
}

func (p *pollPublisher) snapshot() (published int, health map[string]string, publishCalls, healthCalls int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	health = map[string]string{}
	for id, state := range p.health {
		health[id] = state
	}
	return len(p.published), health, p.publishCalls, p.healthCalls
}

type logCapture struct {
	mu    sync.Mutex
	lines []string
}

func (c *logCapture) logf(format string, args ...any) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.lines = append(c.lines, fmt.Sprintf(format, args...))
}

func (c *logCapture) text() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return strings.Join(c.lines, "\n")
}

func TestParsePollIntervalDefaultsAndClamps(t *testing.T) {
	cases := map[string]time.Duration{
		"":        DefaultPollInterval,
		"  ":      DefaultPollInterval,
		"bogus":   DefaultPollInterval,
		"0":       DefaultPollInterval,
		"-1h":     DefaultPollInterval,
		"1m":      MinPollInterval,
		"4m59s":   MinPollInterval,
		"5m":      5 * time.Minute,
		"1h":      time.Hour,
		" 2h30m ": 150 * time.Minute,
	}
	for raw, want := range cases {
		if got := ParsePollInterval(raw); got != want {
			t.Errorf("ParsePollInterval(%q) = %v, want %v", raw, got, want)
		}
	}
	if DefaultPollInterval != time.Hour || MinPollInterval != 5*time.Minute {
		t.Fatalf("defaults changed: default=%v min=%v", DefaultPollInterval, MinPollInterval)
	}
}

func fakePoller(t *testing.T, publisher Publisher, logs *logCapture) *Poller {
	t.Helper()
	registry := NewRegistry([]SourceConfig{compliantSource("fixture")}, []SourceAdapter{fixtureAdapter{id: "fixture"}})
	registry.fetchPayload = func(context.Context, SourceConfig) ([]byte, error) {
		return []byte(`[{"title":"Engineer","company":"Acme","location":"Remote","listing_url":"https://jobs.example.test/1"}]`), nil
	}
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	poller := &Poller{Registry: registry, Publisher: publisher, Interval: time.Hour, Now: func() time.Time { return now }}
	if logs != nil {
		poller.Logf = logs.logf
	}
	return poller
}

func TestPollOncePublishesFakeSource(t *testing.T) {
	publisher := &pollPublisher{}
	poller := fakePoller(t, publisher, nil)
	succeeded, failed := poller.PollOnce(context.Background())
	if succeeded != 1 || failed != 0 {
		t.Fatalf("poll once = %d succeeded, %d failed; want 1/0", succeeded, failed)
	}
	published, health, publishCalls, healthCalls := publisher.snapshot()
	if published != 1 || publishCalls != 1 || healthCalls != 0 || len(health) != 0 {
		t.Fatalf("publisher = %d listings, %d publish calls, %d health calls, health=%v", published, publishCalls, healthCalls, health)
	}
}

func TestPollOnceFailureDegradesAndLogsRedactedEvent(t *testing.T) {
	publisher := &pollPublisher{}
	logs := &logCapture{}
	poller := fakePoller(t, publisher, logs)
	poller.Registry.fetchPayload = func(context.Context, SourceConfig) ([]byte, error) {
		return nil, errors.New("boom fetching https://jobs.example.test/feed with secret detail")
	}
	succeeded, failed := poller.PollOnce(context.Background())
	if succeeded != 0 || failed != 1 {
		t.Fatalf("poll once = %d succeeded, %d failed; want 0/1", succeeded, failed)
	}
	_, health, _, _ := publisher.snapshot()
	if health["fixture"] != "degraded" {
		t.Fatalf("health after failed poll = %v, want fixture degraded", health)
	}
	text := logs.text()
	if !strings.Contains(text, "event=discovery_poll_failed source=fixture") {
		t.Fatalf("redacted failure event missing from logs: %q", text)
	}
	for _, leaked := range []string{"jobs.example.test/feed", "boom", "secret"} {
		if strings.Contains(text, leaked) {
			t.Fatalf("poll log leaked %q: %q", leaked, text)
		}
	}
}

func TestPollWithEmptyRegistryDoesNothing(t *testing.T) {
	publisher := &pollPublisher{}
	poller := &Poller{Registry: NewRegistry(nil, nil), Publisher: publisher, Interval: time.Hour}
	if succeeded, failed := poller.PollOnce(context.Background()); succeeded != 0 || failed != 0 {
		t.Fatalf("empty registry poll = %d/%d, want 0/0", succeeded, failed)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := poller.Run(ctx); err != nil {
		t.Fatalf("empty registry run = %v, want nil on cancel", err)
	}
	_, _, publishCalls, healthCalls := publisher.snapshot()
	if publishCalls != 0 || healthCalls != 0 {
		t.Fatalf("empty registry contacted the store: publish=%d health=%d", publishCalls, healthCalls)
	}
}

func TestPollRunStopsOnContextCancel(t *testing.T) {
	publisher := &pollPublisher{}
	poller := fakePoller(t, publisher, nil)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- poller.Run(ctx) }()

	deadline := time.Now().Add(5 * time.Second)
	for {
		published, _, _, _ := publisher.snapshot()
		if published == 1 {
			break
		}
		if time.Now().After(deadline) {
			cancel()
			t.Fatalf("fake source was not polled before deadline (done=%v)", <-done)
		}
		time.Sleep(time.Millisecond)
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("poll run = %v, want nil on cancel", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("poll run did not stop after context cancel")
	}
}
