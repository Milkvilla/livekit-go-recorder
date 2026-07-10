package recorder

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/livekit/protocol/auth"
	lksdk "github.com/livekit/server-sdk-go/v2"
	"github.com/pion/webrtc/v4"
)

// tokenTTL is how long the recorder's join token stays valid. It must comfortably
// exceed the longest expected meeting so the SDK can reconnect mid-session.
const tokenTTL = 6 * time.Hour

// roomOptions carries the per-room dependencies the manager injects.
type roomOptions struct {
	livekitURL   string
	apiKey       string
	apiSecret    string
	outputDir    string
	jitter       int
	emptyTimeout time.Duration
	onProcess    func(ProcessJob) // hand off finalized raw tracks to the ffmpeg queue
	onFinalized  func(room string)
}

// ActiveRoom is the health-endpoint view of a recording in progress.
type ActiveRoom struct {
	Room      string    `json:"room"`
	MeetingID string    `json:"meetingId"`
	Tracks    int       `json:"tracks"`
	Since     time.Time `json:"since"`
}

// RoomRecorder joins one LiveKit room as a hidden, subscribe-only participant
// and records each real participant's audio track to its own OGG file.
type RoomRecorder struct {
	roomName  string
	meetingID string
	dir       string // outputDir/meetingID
	opts      roomOptions
	log       *slog.Logger

	room *lksdk.Room

	mu         sync.Mutex
	tracks     map[string]*trackRecorder // active, keyed by track SID
	allTracks  []*trackRecorder          // every track ever opened (for the manifest)
	usedNames  map[string]bool
	emptyTimer *time.Timer

	startedAt time.Time
	endedAt   time.Time

	finalizeOnce sync.Once
}

func newRoomRecorder(roomName, meetingID string, opts roomOptions, log *slog.Logger) *RoomRecorder {
	return &RoomRecorder{
		roomName:  roomName,
		meetingID: meetingID,
		dir:       filepath.Join(opts.outputDir, meetingID),
		opts:      opts,
		log:       log.With("room", roomName, "meetingId", meetingID),
		tracks:    make(map[string]*trackRecorder),
		usedNames: make(map[string]bool),
		startedAt: time.Now(),
	}
}

// connect creates the output directory, joins the room with a hidden
// subscribe-only token, and wires up callbacks.
func (rr *RoomRecorder) connect() error {
	if err := os.MkdirAll(rr.dir, 0o755); err != nil {
		return fmt.Errorf("create output dir: %w", err)
	}

	token, err := rr.buildToken()
	if err != nil {
		return fmt.Errorf("build token: %w", err)
	}

	cb := &lksdk.RoomCallback{
		OnParticipantConnected:    rr.onParticipantConnected,
		OnParticipantDisconnected: rr.onParticipantDisconnected,
		OnDisconnected:            rr.onDisconnected,
		ParticipantCallback: lksdk.ParticipantCallback{
			OnTrackSubscribed:   rr.onTrackSubscribed,
			OnTrackUnsubscribed: rr.onTrackUnsubscribed,
			OnTrackUnpublished:  rr.onTrackUnpublished,
		},
	}

	room, err := lksdk.ConnectToRoomWithToken(rr.opts.livekitURL, token, cb, lksdk.WithAutoSubscribe(true))
	if err != nil {
		return fmt.Errorf("connect to room: %w", err)
	}
	rr.room = room
	rr.log.Info("joined room as hidden recorder")

	// If the room already has no real participants (e.g. everyone left between
	// the webhook and our join), arm the safety-net empty timer.
	rr.reconcileEmpty()
	return nil
}

// buildToken mints a JWT granting a hidden, subscribe-only recorder identity.
func (rr *RoomRecorder) buildToken() (string, error) {
	grant := &auth.VideoGrant{
		RoomJoin: true,
		Room:     rr.roomName,
		Hidden:   true, // invisible to other participants
		Recorder: true, // marks this session as a recorder
	}
	grant.SetCanSubscribe(true)
	grant.SetCanPublish(false)
	grant.SetCanPublishData(false)

	at := auth.NewAccessToken(rr.opts.apiKey, rr.opts.apiSecret)
	at.SetVideoGrant(grant).
		SetIdentity("recorder-" + randHex(8)).
		SetName("recorder").
		SetValidFor(tokenTTL)
	return at.ToJWT()
}

// --- track callbacks -------------------------------------------------------

func (rr *RoomRecorder) onTrackSubscribed(track *webrtc.TrackRemote, _ *lksdk.RemoteTrackPublication, rp *lksdk.RemoteParticipant) {
	if track.Kind() != webrtc.RTPCodecTypeAudio {
		return // audio-only recorder
	}
	if isSyntheticParticipant(rp) {
		rr.log.Debug("skipping hidden/recorder participant", "identity", rp.Identity())
		return
	}

	rr.mu.Lock()
	if _, exists := rr.tracks[track.ID()]; exists {
		rr.mu.Unlock()
		return
	}
	fileName := rr.uniqueFileNameLocked(rp.Identity())
	tr, err := newTrackRecorder(rr.dir, rp.Identity(), fileName, track, rr.opts.jitter, rr.log)
	if err != nil {
		rr.mu.Unlock()
		rr.log.Error("failed to open track file", "identity", rp.Identity(), "err", err)
		return
	}
	rr.tracks[track.ID()] = tr
	rr.allTracks = append(rr.allTracks, tr)
	rr.cancelEmptyTimerLocked() // a real participant is publishing
	rr.mu.Unlock()

	tr.start()
	rr.log.Info("recording track", "identity", rp.Identity(), "trackSID", track.ID(), "file", fileName)
}

func (rr *RoomRecorder) onTrackUnsubscribed(track *webrtc.TrackRemote, _ *lksdk.RemoteTrackPublication, _ *lksdk.RemoteParticipant) {
	rr.finalizeTrack(track.ID())
}

func (rr *RoomRecorder) onTrackUnpublished(pub *lksdk.RemoteTrackPublication, _ *lksdk.RemoteParticipant) {
	rr.finalizeTrack(pub.SID())
}

func (rr *RoomRecorder) finalizeTrack(sid string) {
	rr.mu.Lock()
	tr := rr.tracks[sid]
	delete(rr.tracks, sid)
	rr.mu.Unlock()
	if tr != nil {
		tr.finalize()
	}
}

// --- participant / room callbacks ------------------------------------------

func (rr *RoomRecorder) onParticipantConnected(rp *lksdk.RemoteParticipant) {
	if isSyntheticParticipant(rp) {
		return
	}
	rr.mu.Lock()
	rr.cancelEmptyTimerLocked()
	rr.mu.Unlock()
}

func (rr *RoomRecorder) onParticipantDisconnected(rp *lksdk.RemoteParticipant) {
	rr.mu.Lock()
	var toFinalize []*trackRecorder
	for sid, tr := range rr.tracks {
		if tr.identity == rp.Identity() {
			toFinalize = append(toFinalize, tr)
			delete(rr.tracks, sid)
		}
	}
	rr.mu.Unlock()

	for _, tr := range toFinalize {
		tr.finalize()
	}
	rr.reconcileEmpty()
}

func (rr *RoomRecorder) onDisconnected() {
	rr.log.Warn("disconnected from room; finalizing")
	rr.finalize("disconnected")
}

// --- empty-timeout ---------------------------------------------------------

// reconcileEmpty arms the empty timer when no real participants remain, and
// cancels it otherwise.
func (rr *RoomRecorder) reconcileEmpty() {
	if rr.realParticipantCount() > 0 {
		rr.mu.Lock()
		rr.cancelEmptyTimerLocked()
		rr.mu.Unlock()
		return
	}
	rr.armEmptyTimer()
}

func (rr *RoomRecorder) realParticipantCount() int {
	if rr.room == nil {
		return 0
	}
	n := 0
	for _, rp := range rr.room.GetRemoteParticipants() {
		if !isSyntheticParticipant(rp) {
			n++
		}
	}
	return n
}

func (rr *RoomRecorder) armEmptyTimer() {
	rr.mu.Lock()
	defer rr.mu.Unlock()
	if rr.emptyTimer != nil {
		return // already armed
	}
	rr.log.Info("no real participants; arming empty-timeout", "timeout", rr.opts.emptyTimeout)
	rr.emptyTimer = time.AfterFunc(rr.opts.emptyTimeout, func() {
		if rr.realParticipantCount() > 0 {
			rr.mu.Lock()
			rr.cancelEmptyTimerLocked()
			rr.mu.Unlock()
			return
		}
		rr.log.Info("empty-timeout elapsed; stopping recording")
		rr.finalize("empty-timeout")
	})
}

func (rr *RoomRecorder) cancelEmptyTimerLocked() {
	if rr.emptyTimer != nil {
		rr.emptyTimer.Stop()
		rr.emptyTimer = nil
	}
}

// --- finalize --------------------------------------------------------------

// finalize stops all track recorders, disconnects from the room, writes the
// manifest, and notifies the done-webhook. It runs at most once.
func (rr *RoomRecorder) finalize(reason string) {
	rr.finalizeOnce.Do(func() {
		rr.log.Info("finalizing room recording", "reason", reason)

		rr.mu.Lock()
		rr.cancelEmptyTimerLocked()
		all := make([]*trackRecorder, len(rr.allTracks))
		copy(all, rr.allTracks)
		rr.tracks = make(map[string]*trackRecorder)
		rr.mu.Unlock()

		for _, tr := range all {
			tr.finalize() // idempotent: flushes + closes, records bytes
		}

		if rr.room != nil {
			rr.room.Disconnect()
		}

		rr.endedAt = time.Now()

		// Hand the raw tracks off to the global ffmpeg queue. The manifest is
		// written and the recording-ready webhook fired by the processor once
		// post-processing completes — NOT here, so this path returns fast.
		if rr.opts.onProcess != nil {
			rr.opts.onProcess(rr.buildJob(all))
		}

		if rr.opts.onFinalized != nil {
			rr.opts.onFinalized(rr.roomName)
		}
		rr.log.Info("room recording finalized", "reason", reason, "tracks", len(all))
	})
}

// buildJob snapshots the finalized raw tracks into a ProcessJob for the queue.
func (rr *RoomRecorder) buildJob(all []*trackRecorder) ProcessJob {
	job := ProcessJob{
		MeetingID: rr.meetingID,
		Room:      rr.roomName,
		Dir:       rr.dir,
		StartedAt: rr.startedAt,
		EndedAt:   rr.endedAt,
		Tracks:    make([]JobTrack, 0, len(all)),
	}
	for _, tr := range all {
		job.Tracks = append(job.Tracks, JobTrack{
			Identity:  tr.identity,
			RawFile:   tr.fileName,
			Bytes:     tr.bytes,
			StartedAt: tr.startedAt,
		})
	}
	return job
}

// snapshot returns the health view of this recording.
func (rr *RoomRecorder) snapshot() ActiveRoom {
	rr.mu.Lock()
	defer rr.mu.Unlock()
	return ActiveRoom{
		Room:      rr.roomName,
		MeetingID: rr.meetingID,
		Tracks:    len(rr.tracks),
		Since:     rr.startedAt,
	}
}

// --- helpers ---------------------------------------------------------------

// uniqueFileNameLocked returns an OGG filename for a participant identity,
// disambiguating collisions so a re-published or second track never clobbers
// an already-finalized file. Caller must hold rr.mu.
func (rr *RoomRecorder) uniqueFileNameLocked(identity string) string {
	base := sanitizeIdentity(identity)
	if base == "" {
		base = "participant"
	}
	name := base + ".ogg"
	for i := 2; rr.usedNames[name]; i++ {
		name = fmt.Sprintf("%s-%d.ogg", base, i)
	}
	rr.usedNames[name] = true
	return name
}

// isSyntheticParticipant reports whether a participant is hidden, a recorder,
// or otherwise not a real meeting attendee we should record.
func isSyntheticParticipant(rp *lksdk.RemoteParticipant) bool {
	if perm := rp.Permissions(); perm != nil && (perm.GetHidden() || perm.GetRecorder()) {
		return true
	}
	return strings.HasPrefix(rp.Identity(), "recorder-")
}

func randHex(n int) string {
	b := make([]byte, (n+1)/2)
	if _, err := rand.Read(b); err != nil {
		// crypto/rand failure is effectively fatal; fall back to a timestamp.
		return fmt.Sprintf("%0*x", n, time.Now().UnixNano())[:n]
	}
	return hex.EncodeToString(b)[:n]
}
