package notify

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
)

func discardLogger() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

// The receiver HMAC-verifies with the shared LiveKit secret, so the recorder
// must sign the exact bytes it sends and use the raw content-type.
func TestPostSignsBodyWithSecret(t *testing.T) {
	const secret = "test-secret"
	payload := []byte(`{"event":"recording.ready","room":"room-42"}`)
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(payload)
	want := hex.EncodeToString(mac.Sum(nil))

	var gotSig, gotCT string
	var gotBody []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotSig = r.Header.Get("X-Recorder-Signature")
		gotCT = r.Header.Get("Content-Type")
		gotBody, _ = io.ReadAll(r.Body)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	New(srv.URL, secret, discardLogger()).Post(context.Background(), payload)

	if gotSig != want {
		t.Fatalf("signature: got %q want %q", gotSig, want)
	}
	if gotCT != "application/webhook+json" {
		t.Fatalf("content-type: got %q want application/webhook+json", gotCT)
	}
	if string(gotBody) != string(payload) {
		t.Fatalf("body: got %q want %q (HMAC must cover the exact bytes)", gotBody, payload)
	}
}

func TestPostNoSecretOmitsSignature(t *testing.T) {
	var hadSig bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, hadSig = r.Header["X-Recorder-Signature"]
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	New(srv.URL, "", discardLogger()).Post(context.Background(), []byte(`{}`))

	if hadSig {
		t.Fatal("expected no X-Recorder-Signature header when secret is empty")
	}
}
