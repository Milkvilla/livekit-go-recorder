// Package recorder joins LiveKit rooms as hidden, subscribe-only participants
// and writes each participant's raw Opus audio to its own OGG file.
package recorder

import (
	"errors"
	"log/slog"
	"sort"
	"sync"

	"github.com/milkvilla/livekit-go-recorder/internal/config"
	"github.com/milkvilla/livekit-go-recorder/internal/notify"
)

// ErrNotRecording is returned by Stop when the room has no active recording.
var ErrNotRecording = errors.New("room is not being recorded")

// Manager owns the set of in-progress room recordings plus the single ffmpeg
// post-processing queue. All methods are safe for concurrent use.
type Manager struct {
	cfg       *config.Config
	processor *Processor
	log       *slog.Logger

	mu    sync.Mutex
	rooms map[string]*RoomRecorder
}

// NewManager constructs a Manager from config and starts the ffmpeg worker.
func NewManager(cfg *config.Config, log *slog.Logger) *Manager {
	notifier := notify.New(cfg.DoneWebhookURL, cfg.APISecret, log.With("component", "notify"))
	processor := NewProcessor(ProcessorConfig{
		FFmpegBin:        cfg.FFmpegBin,
		FFprobeBin:       cfg.FFprobeBin,
		Nice:             cfg.Nice,
		TrimOffsetDB:     cfg.TrimOffsetDB,
		TrimFallbackDB:   cfg.TrimFallbackDB,
		TrimStopDuration: cfg.TrimStopDuration,
		MinSpeechSeconds: cfg.MinSpeechSeconds,
		KeepRaw:          cfg.KeepRaw,
	}, notifier, log)
	processor.Start()

	return &Manager{
		cfg:       cfg,
		processor: processor,
		log:       log,
		rooms:     make(map[string]*RoomRecorder),
	}
}

// Start begins recording a room. It is idempotent: if the room is already
// being recorded, it is a no-op. An empty meetingID is derived from the room
// name using the configured prefixes.
func (m *Manager) Start(roomName, meetingID string) error {
	if roomName == "" {
		return errors.New("room name is required")
	}

	m.mu.Lock()
	if _, ok := m.rooms[roomName]; ok {
		m.mu.Unlock()
		m.log.Debug("recording already active", "room", roomName)
		return nil
	}
	if meetingID == "" {
		meetingID = m.cfg.MeetingIDFromRoom(roomName)
	}
	rr := newRoomRecorder(roomName, meetingID, roomOptions{
		livekitURL:   m.cfg.LivekitURL,
		apiKey:       m.cfg.APIKey,
		apiSecret:    m.cfg.APISecret,
		outputDir:    m.cfg.OutputDir,
		jitter:       m.cfg.JitterPackets,
		emptyTimeout: m.cfg.EmptyTimeout,
		onProcess:    m.processor.Enqueue,
		onFinalized:  m.remove,
	}, m.log)
	// Reserve the slot before connecting so a concurrent Start for the same
	// room short-circuits instead of opening a second connection.
	m.rooms[roomName] = rr
	m.mu.Unlock()

	if err := rr.connect(); err != nil {
		m.mu.Lock()
		// Only remove if it's still our reservation.
		if m.rooms[roomName] == rr {
			delete(m.rooms, roomName)
		}
		m.mu.Unlock()
		return err
	}

	m.log.Info("started recording", "room", roomName, "meetingId", meetingID)
	return nil
}

// Stop finalizes a room's recording. Returns ErrNotRecording if there is none.
func (m *Manager) Stop(roomName string) error {
	m.mu.Lock()
	rr := m.rooms[roomName]
	m.mu.Unlock()
	if rr == nil {
		return ErrNotRecording
	}
	rr.finalize("manual-stop") // finalize invokes onFinalized -> remove
	return nil
}

// Active returns a snapshot of all in-progress recordings, oldest first.
func (m *Manager) Active() []ActiveRoom {
	m.mu.Lock()
	recorders := make([]*RoomRecorder, 0, len(m.rooms))
	for _, rr := range m.rooms {
		recorders = append(recorders, rr)
	}
	m.mu.Unlock()

	out := make([]ActiveRoom, 0, len(recorders))
	for _, rr := range recorders {
		out = append(out, rr.snapshot())
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].Since.Before(out[j].Since)
	})
	return out
}

// Shutdown finalizes every active recording (flushing + closing all OGGs and
// enqueueing them for processing), then drains the ffmpeg queue so no meeting
// is left unprocessed. Safe to call once at process exit.
func (m *Manager) Shutdown() {
	m.mu.Lock()
	recorders := make([]*RoomRecorder, 0, len(m.rooms))
	for _, rr := range m.rooms {
		recorders = append(recorders, rr)
	}
	m.mu.Unlock()

	if len(recorders) > 0 {
		m.log.Info("shutting down; finalizing active recordings", "count", len(recorders))
		var wg sync.WaitGroup
		for _, rr := range recorders {
			wg.Add(1)
			go func(r *RoomRecorder) {
				defer wg.Done()
				r.finalize("shutdown")
			}(rr)
		}
		wg.Wait()
	}

	// All finalize calls have enqueued their jobs; drain the ffmpeg queue.
	m.log.Info("draining ffmpeg processing queue")
	m.processor.Shutdown()
}

// remove drops a finalized room from the active set.
func (m *Manager) remove(roomName string) {
	m.mu.Lock()
	delete(m.rooms, roomName)
	m.mu.Unlock()
}
