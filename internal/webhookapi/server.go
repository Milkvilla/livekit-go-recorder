// Package webhookapi exposes the recorder's HTTP surface: the LiveKit webhook
// receiver plus a small authenticated control API and a health endpoint.
package webhookapi

import (
	"crypto/subtle"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"

	"github.com/livekit/protocol/auth"
	"github.com/livekit/protocol/livekit"
	"github.com/livekit/protocol/webhook"

	"github.com/milkvilla/livekit-go-recorder/internal/config"
	"github.com/milkvilla/livekit-go-recorder/internal/recorder"
)

// maxControlBody caps the request body size for the control endpoints.
const maxControlBody = 1 << 16 // 64 KiB

// Server wires the HTTP handlers to the recorder Manager.
type Server struct {
	cfg      *config.Config
	mgr      *recorder.Manager
	provider auth.KeyProvider
	log      *slog.Logger
}

// New builds the HTTP server handlers.
func New(cfg *config.Config, mgr *recorder.Manager, log *slog.Logger) *Server {
	return &Server{
		cfg:      cfg,
		mgr:      mgr,
		provider: auth.NewSimpleKeyProvider(cfg.APIKey, cfg.APISecret),
		log:      log.With("component", "http"),
	}
}

// Handler returns the routed HTTP handler.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /webhook", s.handleWebhook)
	mux.HandleFunc("POST /record", s.handleRecord)
	mux.HandleFunc("POST /stop", s.handleStop)
	mux.HandleFunc("GET /health", s.handleHealth)
	mux.HandleFunc("GET /recordings/{meetingId}/{file}", s.handleDownload)
	return mux
}

// handleWebhook verifies and dispatches a LiveKit webhook event.
func (s *Server) handleWebhook(w http.ResponseWriter, r *http.Request) {
	event, err := webhook.ReceiveWebhookEvent(r, s.provider)
	if err != nil {
		s.log.Warn("webhook verification failed", "err", err)
		http.Error(w, "invalid webhook", http.StatusUnauthorized)
		return
	}
	s.dispatch(event)
	w.WriteHeader(http.StatusOK)
}

func (s *Server) dispatch(event *livekit.WebhookEvent) {
	roomName := event.GetRoom().GetName()
	switch event.GetEvent() {
	case "room_started", "participant_joined":
		if roomName == "" || !s.cfg.RoomMatches(roomName) {
			return
		}
		meetingID := s.cfg.MeetingIDFromRoom(roomName)
		if err := s.mgr.Start(roomName, meetingID); err != nil {
			s.log.Error("webhook start failed", "event", event.GetEvent(), "room", roomName, "err", err)
		}
	case "room_finished":
		if roomName == "" {
			return
		}
		if err := s.mgr.Stop(roomName); err != nil && !errors.Is(err, recorder.ErrNotRecording) {
			s.log.Error("webhook stop failed", "room", roomName, "err", err)
		}
	default:
		// participant_left, track_*, egress_*, etc. are not interesting here.
	}
}

type recordRequest struct {
	Room      string `json:"room"`
	MeetingID string `json:"meetingId"`
}

// handleRecord is the manual start endpoint (ops/testing).
func (s *Server) handleRecord(w http.ResponseWriter, r *http.Request) {
	if !s.authorized(r) {
		s.writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "unauthorized"})
		return
	}
	var body recordRequest
	if err := decodeJSON(w, r, &body); err != nil {
		s.writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	if body.Room == "" {
		s.writeJSON(w, http.StatusBadRequest, map[string]any{"error": "room is required"})
		return
	}
	if err := s.mgr.Start(body.Room, body.MeetingID); err != nil {
		s.log.Error("manual start failed", "room", body.Room, "err", err)
		s.writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"status": "recording", "room": body.Room})
}

type stopRequest struct {
	Room string `json:"room"`
}

// handleStop is the manual finalize endpoint.
func (s *Server) handleStop(w http.ResponseWriter, r *http.Request) {
	if !s.authorized(r) {
		s.writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "unauthorized"})
		return
	}
	var body stopRequest
	if err := decodeJSON(w, r, &body); err != nil {
		s.writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	if body.Room == "" {
		s.writeJSON(w, http.StatusBadRequest, map[string]any{"error": "room is required"})
		return
	}
	if err := s.mgr.Stop(body.Room); err != nil {
		if errors.Is(err, recorder.ErrNotRecording) {
			s.writeJSON(w, http.StatusNotFound, map[string]any{"error": err.Error()})
			return
		}
		s.writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"status": "stopped", "room": body.Room})
}

// handleHealth reports liveness plus the active recordings. No auth.
func (s *Server) handleHealth(w http.ResponseWriter, _ *http.Request) {
	s.writeJSON(w, http.StatusOK, map[string]any{
		"status": "ok",
		"active": s.mgr.Active(),
	})
}

// authorized checks the X-Rec-Auth header against REC_AUTH_TOKEN. When no token
// is configured, the control endpoints are open (ops decision).
func (s *Server) authorized(r *http.Request) bool {
	if s.cfg.AuthToken == "" {
		return true
	}
	got := r.Header.Get("X-Rec-Auth")
	return subtle.ConstantTimeCompare([]byte(got), []byte(s.cfg.AuthToken)) == 1
}

func (s *Server) writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(body); err != nil {
		s.log.Warn("failed to encode response", "err", err)
	}
}

func decodeJSON(w http.ResponseWriter, r *http.Request, dst any) error {
	r.Body = http.MaxBytesReader(w, r.Body, maxControlBody)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return err
	}
	return nil
}
