// Command recorder is a lightweight, audio-only LiveKit meeting recorder.
//
// It runs next to livekit-server on the media droplet, joins each meeting as a
// hidden, subscribe-only participant, and writes every participant's raw Opus
// audio to its own OGG file. Recording is driven by LiveKit webhooks, with a
// small authenticated control API for manual operation.
package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/milkvilla/livekit-go-recorder/internal/config"
	"github.com/milkvilla/livekit-go-recorder/internal/recorder"
	"github.com/milkvilla/livekit-go-recorder/internal/webhookapi"
)

func main() {
	log := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))
	slog.SetDefault(log)

	cfg, err := config.Load()
	if err != nil {
		log.Error("configuration error", "err", err)
		os.Exit(1)
	}

	if err := os.MkdirAll(cfg.OutputDir, 0o755); err != nil {
		log.Error("cannot create output dir", "dir", cfg.OutputDir, "err", err)
		os.Exit(1)
	}

	log.Info("starting livekit-recorder",
		"livekitURL", cfg.LivekitURL,
		"httpAddr", cfg.HTTPAddr,
		"outputDir", cfg.OutputDir,
		"roomPrefixes", cfg.RoomPrefixes,
		"emptyTimeout", cfg.EmptyTimeout,
		"jitterPackets", cfg.JitterPackets,
		"authRequired", cfg.AuthToken != "",
		"doneWebhook", cfg.DoneWebhookURL != "",
	)

	mgr := recorder.NewManager(cfg, log)
	srv := webhookapi.New(cfg, mgr, log)

	httpServer := &http.Server{
		Addr:              cfg.HTTPAddr,
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}

	// Run the HTTP server; a listen failure is fatal.
	serverErr := make(chan error, 1)
	go func() {
		log.Info("http server listening", "addr", cfg.HTTPAddr)
		if err := httpServer.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			serverErr <- err
		}
	}()

	// Wait for a signal or a fatal server error.
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)

	select {
	case sig := <-sigCh:
		log.Info("received signal; shutting down", "signal", sig.String())
	case err := <-serverErr:
		log.Error("http server failed", "err", err)
	}

	// Stop accepting new HTTP requests, then finalize every active recording so
	// no OGG is left half-written.
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := httpServer.Shutdown(shutdownCtx); err != nil {
		log.Warn("http shutdown error", "err", err)
	}

	mgr.Shutdown()
	log.Info("shutdown complete")
}
