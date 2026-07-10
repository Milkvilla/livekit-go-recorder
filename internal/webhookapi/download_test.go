package webhookapi

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/milkvilla/livekit-go-recorder/internal/config"
)

func newTestServer(t *testing.T, dir, apiKey, apiSecret string) *Server {
	t.Helper()
	return &Server{cfg: &config.Config{OutputDir: dir, APIKey: apiKey, APISecret: apiSecret}}
}

func TestServeRecordingOK(t *testing.T) {
	dir := t.TempDir()
	mdir := filepath.Join(dir, "meet1")
	if err := os.MkdirAll(mdir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(mdir, "a.trim.ogg"), []byte("OGGDATA"), 0o644); err != nil {
		t.Fatal(err)
	}
	s := newTestServer(t, dir, "key123", "secret456")
	req := httptest.NewRequest("GET", "/recordings/meet1/a.trim.ogg", nil)
	req.SetPathValue("meetingId", "meet1")
	req.SetPathValue("file", "a.trim.ogg")
	req.SetBasicAuth("key123", "secret456")
	w := httptest.NewRecorder()
	s.handleDownload(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", w.Code)
	}
	if w.Body.String() != "OGGDATA" {
		t.Fatalf("body = %q", w.Body.String())
	}
	if ct := w.Header().Get("Content-Type"); ct != "audio/ogg" {
		t.Fatalf("content-type = %q", ct)
	}
}

func TestServeRecordingUnauthorized(t *testing.T) {
	s := newTestServer(t, t.TempDir(), "key123", "secret456")
	req := httptest.NewRequest("GET", "/recordings/meet1/a.ogg", nil)
	req.SetPathValue("meetingId", "meet1")
	req.SetPathValue("file", "a.ogg")
	req.SetBasicAuth("key123", "wrongsecret")
	w := httptest.NewRecorder()
	s.handleDownload(w, req)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", w.Code)
	}
}

func TestServeRecordingTraversalRejected(t *testing.T) {
	// Valid credentials are configured and presented here so the traversal
	// checks themselves are exercised, rather than the auth-failure path
	// covered separately by TestServeRecordingDeniedWithoutCredentials.
	s := newTestServer(t, t.TempDir(), "key123", "secret456")
	for _, bad := range []struct{ m, f string }{
		{"..", "x.ogg"}, {"meet1", "../secret"}, {"meet1", "a.txt"}, {"meet1", "a/b.ogg"},
	} {
		req := httptest.NewRequest("GET", "/recordings/x/y", nil)
		req.SetPathValue("meetingId", bad.m)
		req.SetPathValue("file", bad.f)
		req.SetBasicAuth("key123", "secret456")
		w := httptest.NewRecorder()
		s.handleDownload(w, req)
		if w.Code == http.StatusOK {
			t.Errorf("expected reject for %v, got 200", bad)
		}
	}
}

func TestServeRecordingDeniedWithoutCredentials(t *testing.T) {
	// Credentials are configured, but the request sends no Authorization
	// header — must still fail closed.
	s := newTestServer(t, t.TempDir(), "key123", "secret456")
	req := httptest.NewRequest("GET", "/recordings/meet1/a.ogg", nil)
	req.SetPathValue("meetingId", "meet1")
	req.SetPathValue("file", "a.ogg")
	w := httptest.NewRecorder()
	s.handleDownload(w, req)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", w.Code)
	}

	// Unconfigured credentials must also deny, even if the caller presents
	// some basic auth — media must never be servable open.
	s2 := newTestServer(t, t.TempDir(), "", "")
	req2 := httptest.NewRequest("GET", "/recordings/meet1/a.ogg", nil)
	req2.SetPathValue("meetingId", "meet1")
	req2.SetPathValue("file", "a.ogg")
	req2.SetBasicAuth("key123", "secret456")
	w2 := httptest.NewRecorder()
	s2.handleDownload(w2, req2)
	if w2.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", w2.Code)
	}
}
