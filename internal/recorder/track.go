package recorder

import (
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/pion/webrtc/v4"
	"github.com/pion/webrtc/v4/pkg/media/oggwriter"
)

// opusSampleRate is the fixed clock rate for WebRTC Opus.
const opusSampleRate = 48000

// trackRecorder writes one remote audio track to its own OGG file. Incoming
// RTP is passed through a bounded reorder buffer before being handed to the
// oggwriter, so packets are written in sequence order even when they arrive
// jittered or out of order.
type trackRecorder struct {
	identity string // participant identity (the manager id set by the app)
	trackSID string
	fileName string // basename, for the manifest
	filePath string // absolute path on disk

	track     *webrtc.TrackRemote
	ogg       *oggwriter.OggWriter
	reorder   *Reorderer
	log       *slog.Logger
	startedAt time.Time

	stopOnce sync.Once
	finished chan struct{} // closed by run() once the file is flushed and closed

	bytes int64 // final OGG file size, set during finalize
}

// newTrackRecorder opens the OGG file for a track. It does not start reading;
// call start() for that.
func newTrackRecorder(dir, identity, fileName string, track *webrtc.TrackRemote, jitter int, log *slog.Logger) (*trackRecorder, error) {
	filePath := filepath.Join(dir, fileName)

	channels := track.Codec().Channels
	if channels == 0 {
		// WebRTC Opus negotiates two channels even for mono capture; default
		// to stereo when the SDP did not carry a channel count.
		channels = 2
	}

	ogg, err := oggwriter.New(filePath, opusSampleRate, channels)
	if err != nil {
		return nil, err
	}

	return &trackRecorder{
		identity:  identity,
		trackSID:  track.ID(),
		fileName:  fileName,
		filePath:  filePath,
		track:     track,
		ogg:       ogg,
		reorder:   NewReorderer(jitter),
		log:       log.With("identity", identity, "file", fileName),
		startedAt: time.Now(),
		finished:  make(chan struct{}),
	}, nil
}

// start launches the read/write goroutine.
func (t *trackRecorder) start() {
	go t.run()
}

func (t *trackRecorder) run() {
	defer close(t.finished)
	defer func() {
		if r := recover(); r != nil {
			t.log.Error("panic in track recorder", "panic", r)
		}
		// Flush and close on the same goroutine that did the writing, so the
		// OGG is always valid — even on a crash or an abrupt meeting end.
		for _, p := range t.reorder.Flush() {
			if err := t.ogg.WriteRTP(p); err != nil {
				t.log.Warn("ogg write failed during flush", "err", err)
			}
		}
		if err := t.ogg.Close(); err != nil {
			t.log.Warn("ogg close failed", "err", err)
		}
		if fi, err := os.Stat(t.filePath); err == nil {
			t.bytes = fi.Size()
		}
		t.log.Info("track finalized", "bytes", t.bytes)
	}()

	for {
		pkt, _, err := t.track.ReadRTP()
		if err != nil {
			// Any error ends the loop: either the track/connection closed, or
			// finalize() forced a past read deadline to interrupt us. Both mean
			// "stop recording this track".
			return
		}
		for _, p := range t.reorder.Push(pkt) {
			if werr := t.ogg.WriteRTP(p); werr != nil {
				t.log.Warn("ogg write failed", "err", werr)
			}
		}
	}
}

// finalize interrupts the read loop (if still running) and blocks until the
// file is fully flushed and closed. Safe to call multiple times and from
// multiple goroutines.
func (t *trackRecorder) finalize() {
	t.stopOnce.Do(func() {
		// A read deadline in the past forces the blocked ReadRTP to return an
		// error immediately, unblocking run().
		_ = t.track.SetReadDeadline(time.Now())
	})
	<-t.finished
}

// sanitizeIdentity turns a participant identity into a filesystem-safe base
// name. Empty or all-stripped identities fall back to a caller-supplied
// default via the returned emptiness.
func sanitizeIdentity(id string) string {
	var b strings.Builder
	for _, r := range id {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
			b.WriteRune(r)
		case r == '-' || r == '_' || r == '.':
			b.WriteRune(r)
		default:
			b.WriteRune('_')
		}
	}
	out := strings.Trim(b.String(), ".")
	return out
}
