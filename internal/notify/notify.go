// Package notify delivers the finalized recording manifest to an optional
// downstream HTTP endpoint (best-effort, with a couple of retries).
package notify

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"time"
)

// Notifier POSTs a JSON payload to a configured URL. A zero URL disables it.
type Notifier struct {
	url    string
	secret string
	client *http.Client
	log    *slog.Logger
}

// New builds a Notifier. If url is empty the returned Notifier is a no-op.
// secret is the LiveKit API secret; the body is HMAC-SHA256-signed with it so
// the receiver verifies with the same shared credential (no separate key).
func New(url, secret string, log *slog.Logger) *Notifier {
	return &Notifier{
		url:    url,
		secret: secret,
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
	// application/webhook+json so the receiver captures the RAW body (needed for
	// a byte-exact HMAC), matching how it parses LiveKit's own webhooks.
	req.Header.Set("Content-Type", "application/webhook+json")
	// Sign the body with the shared LiveKit secret so the receiver verifies it
	// with the same credential — no separate webhook key.
	if n.secret != "" {
		mac := hmac.New(sha256.New, []byte(n.secret))
		mac.Write(payload)
		req.Header.Set("X-Recorder-Signature", hex.EncodeToString(mac.Sum(nil)))
	}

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
