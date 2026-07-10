package recorder

import "time"

// Span is one retained speech chunk in a track's speech-only clip. ClipStart
// is its position (seconds) in the concatenated clip; T is its MEETING-relative
// real start (seconds from Manifest.StartedAt); Dur is its length.
type Span struct {
	ClipStart float64 `json:"clip_start"`
	T         float64 `json:"t"`
	Dur       float64 `json:"dur"`
}

// TrackManifest describes one recorded participant track and its ffmpeg
// derivatives on disk.
type TrackManifest struct {
	Identity string `json:"identity"`
	File     string `json:"file"`  // raw capture basename, as recorded
	Bytes    int64  `json:"bytes"` // raw capture size in bytes

	// Post-processing derivatives (populated by the ffmpeg processor).
	Clean         string  `json:"clean,omitempty"` // denoised full-length OGG basename
	Trim          string  `json:"trim,omitempty"`  // denoised speech-only OGG basename
	Raw           string  `json:"raw,omitempty"`   // raw OGG basename, only if kept
	BytesClean    int64   `json:"bytes_clean"`
	BytesTrim     int64   `json:"bytes_trim"`
	DurationClean float64 `json:"duration_clean"` // seconds
	DurationTrim  float64 `json:"duration_trim"`  // seconds
	Spoke         bool    `json:"spoke"`          // trim duration >= REC_MIN_SPEECH_SECONDS
	Processed     bool    `json:"processed"`      // ffmpeg derivatives produced successfully

	StartedAt   int64  `json:"started_at"`             // track subscribe time, epoch ms
	SpeechSpans []Span `json:"speech_spans,omitempty"` // clip-time ↔ meeting-time map
}

// Manifest is written to <output>/<meetingId>/manifest.json when a room's
// post-processing completes, and POSTed to REC_DONE_WEBHOOK_URL as the
// recording-ready signal so the downstream (Node) worker knows the files are
// ready to pull.
type Manifest struct {
	MeetingID   string          `json:"meetingId"`
	Room        string          `json:"room"`
	StartedAt   time.Time       `json:"started_at"`
	EndedAt     time.Time       `json:"ended_at"`
	ProcessedAt time.Time       `json:"processed_at"`
	Processed   bool            `json:"processed"` // true iff every track processed successfully
	Tracks      []TrackManifest `json:"tracks"`
}
