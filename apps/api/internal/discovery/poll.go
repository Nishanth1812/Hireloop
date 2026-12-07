package discovery

import (
	"context"
	"log"
	"strings"
	"time"

	"hireloop/api/internal/monitoring"
)

const (
	// DefaultPollInterval is the discovery poll period when
	// HIRELOOP_DISCOVERY_POLL_INTERVAL is unset or invalid.
	DefaultPollInterval = time.Hour
	// MinPollInterval bounds how often compliant sources are fetched, so a
	// misconfigured interval cannot turn the poller into a request flood.
	MinPollInterval = 5 * time.Minute
)

// ParsePollInterval converts the HIRELOOP_DISCOVERY_POLL_INTERVAL setting
// into a poll period: empty or invalid values fall back to the default, and
// positive values below the minimum are clamped up to it.
func ParsePollInterval(raw string) time.Duration {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return DefaultPollInterval
	}
	interval, err := time.ParseDuration(raw)
	if err != nil || interval <= 0 {
		return DefaultPollInterval
	}
	if interval < MinPollInterval {
		return MinPollInterval
	}
	return interval
}

// Poller periodically refreshes every registered, compliant source through
// the registry (which fetches via the SSRF-safe transport and parses through
// the source adapter) and publishes through the store. It never applies a
// listing to a user tracker: saving stays an explicit API action. With an
// empty registry it does nothing at all.
type Poller struct {
	Registry  *Registry
	Publisher Publisher
	Interval  time.Duration
	// Now supplies the poll timestamp; nil means time.Now.
	Now func() time.Time
	// Logf receives redacted poll events; nil means log.Printf. Endpoints
	// and underlying fetch errors are never logged.
	Logf func(format string, args ...any)
}

func (p *Poller) interval() time.Duration {
	if p == nil || p.Interval <= 0 {
		return DefaultPollInterval
	}
	if p.Interval < MinPollInterval {
		return MinPollInterval
	}
	return p.Interval
}

func (p *Poller) now() time.Time {
	if p != nil && p.Now != nil {
		return p.Now()
	}
	return time.Now()
}

func (p *Poller) logf(format string, args ...any) {
	if p != nil && p.Logf != nil {
		p.Logf(format, args...)
		return
	}
	log.Printf(format, args...)
}

// PollOnce refreshes each registered source once, in registry (sorted ID)
// order, and reports how many succeeded and failed. A failed source is left
// degraded by Refresh; this poller only counts and logs a redacted event.
// It is a no-op when the registry or publisher is missing, when the context
// is already cancelled, or when no source is registered.
func (p *Poller) PollOnce(ctx context.Context) (succeeded, failed int) {
	if p == nil || p.Registry == nil || p.Publisher == nil || ctx.Err() != nil {
		return 0, 0
	}
	sources := p.Registry.Sources()
	if len(sources) == 0 {
		return 0, 0
	}
	now := p.now()
	for _, source := range sources {
		if ctx.Err() != nil {
			break
		}
		if err := p.Registry.Refresh(ctx, p.Publisher, source.ID, now); err != nil {
			failed++
			monitoring.Count("discovery_poll_failed")
			// The source ID is a compiled-in configuration identifier;
			// endpoints and fetch errors stay out of the log.
			p.logf("event=discovery_poll_failed source=%s", source.ID)
			continue
		}
		succeeded++
		monitoring.Count("discovery_poll_succeeded")
	}
	monitoring.Heartbeat("discovery", now)
	return succeeded, failed
}

// Run polls immediately, then on every interval, until the context is
// cancelled. Cancellation is a clean stop (nil error): an in-flight fetch
// observes the cancelled context through the registry's request context.
func (p *Poller) Run(ctx context.Context) error {
	ticker := time.NewTicker(p.interval())
	defer ticker.Stop()
	for {
		p.PollOnce(ctx)
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
	}
}
