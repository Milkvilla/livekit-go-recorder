// Package notify delivers the finalized recording manifest to an optional
// downstream HTTP endpoint (best-effort, with a couple of retries).
package notify

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"time"
)

// Notifier POSTs a JSON payload to a configured URL. A zero URL disables it.
type Notifier struct {
	url    string
	client *http.Client
	log    *slog.Logger
}

// New builds a Notifier. If url is empty the returned Notifier is a no-op.
func New(url string, log *slog.Logger) *Notifier {
	return &Notifier{
		url:    url,
		client: &http.Client{Timeout: 10 * time.Second},
		log:    log,
	}
}

// Enabled reports whether a destination URL is configured.
func (n *Notifier) Enabled() bool { return n.url != "" }

// Post sends the payload to the configured URL, retrying a few times on
// failure. It is best-effort: errors are logged, not returned, so a slow or
// down consumer never blocks finalization for long. Runs synchronously; call
// it from a goroutine if you must not block.
func (n *Notifier) Post(ctx context.Context, payload []byte) {
	if !n.Enabled() {
		return
	}

	const attempts = 3
	backoff := 500 * time.Millisecond
	for attempt := 1; attempt <= attempts; attempt++ {
		err := n.postOnce(ctx, payload)
		if err == nil {
			n.log.Info("posted manifest to done-webhook", "url", n.url, "attempt", attempt)
			return
		}
		n.log.Warn("done-webhook post failed", "url", n.url, "attempt", attempt, "err", err)
		if attempt < attempts {
			select {
			case <-ctx.Done():
				return
			case <-time.After(backoff):
				backoff *= 2
			}
		}
	}
	n.log.Error("giving up posting manifest to done-webhook", "url", n.url)
}

func (n *Notifier) postOnce(ctx context.Context, payload []byte) error {
	reqCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, n.url, bytes.NewReader(payload))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := n.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("unexpected status %d", resp.StatusCode)
	}
	return nil
}
