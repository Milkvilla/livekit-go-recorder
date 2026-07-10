// Package config loads and validates the recorder's runtime configuration
// from environment variables. All knobs have sane defaults except the three
// LiveKit credentials, which are required.
package config

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

// Config is the fully-resolved runtime configuration.
type Config struct {
	// LiveKit connection (required).
	LivekitURL string // e.g. wss://rtc.example.com
	APIKey     string
	APISecret  string

	// Recorder behaviour.
	OutputDir     string        // where per-meeting OGG files + manifests are written
	HTTPAddr      string        // listen address for the control/webhook HTTP server
	RoomPrefixes  []string      // room-name prefixes that auto-trigger recording
	EmptyTimeout  time.Duration // stop a room this long after the last real participant leaves
	JitterPackets int           // reorder-buffer window in packets
	AuthToken     string        // optional shared secret required on /record and /stop;
	// /recordings instead uses HTTP Basic auth against APIKey/APISecret above.
	DoneWebhookURL string // optional URL to POST the manifest to when a room finalizes

	// ffmpeg post-processing.
	FFmpegBin        string  // ffmpeg executable (default "ffmpeg")
	FFprobeBin       string  // ffprobe executable (default "ffprobe")
	Nice             int     // nice level for ffmpeg processes (default 10)
	TrimOffsetDB     float64 // dB below mean_volume for the silence gate (default 6)
	TrimFallbackDB   float64 // silence-gate threshold if volumedetect fails (default -38)
	TrimStopDuration float64 // silenceremove stop_duration seconds (default 0.8)
	MinSpeechSeconds float64 // trim duration >= this ⇒ the participant "spoke" (default 0.5)
	KeepRaw          bool    // keep the raw OGG after processing (default false)
}

// Load reads configuration from the environment, applying defaults and
// validating required fields.
func Load() (*Config, error) {
	c := &Config{
		LivekitURL:     strings.TrimSpace(os.Getenv("LIVEKIT_URL")),
		APIKey:         strings.TrimSpace(os.Getenv("LIVEKIT_API_KEY")),
		APISecret:      strings.TrimSpace(os.Getenv("LIVEKIT_API_SECRET")),
		OutputDir:      getenv("REC_OUTPUT_DIR", "/var/lib/livekit-recorder"),
		HTTPAddr:       getenv("REC_HTTP_ADDR", "127.0.0.1:5040"),
		AuthToken:      strings.TrimSpace(os.Getenv("REC_AUTH_TOKEN")),
		DoneWebhookURL: strings.TrimSpace(os.Getenv("REC_DONE_WEBHOOK_URL")),
	}

	c.RoomPrefixes = parsePrefixes(getenv("REC_ROOM_PREFIXES", "room-,adhoc-"))

	timeout, err := time.ParseDuration(getenv("REC_ROOM_EMPTY_TIMEOUT", "30s"))
	if err != nil {
		return nil, fmt.Errorf("REC_ROOM_EMPTY_TIMEOUT: %w", err)
	}
	if timeout <= 0 {
		return nil, fmt.Errorf("REC_ROOM_EMPTY_TIMEOUT must be positive, got %s", timeout)
	}
	c.EmptyTimeout = timeout

	jitter, err := strconv.Atoi(getenv("REC_JITTER_PACKETS", "50"))
	if err != nil {
		return nil, fmt.Errorf("REC_JITTER_PACKETS: %w", err)
	}
	if jitter < 1 {
		jitter = 1
	}
	c.JitterPackets = jitter

	c.FFmpegBin = getenv("FFMPEG_BIN", "ffmpeg")
	c.FFprobeBin = getenv("FFPROBE_BIN", "ffprobe")

	nice, err := strconv.Atoi(getenv("REC_NICE", "10"))
	if err != nil {
		return nil, fmt.Errorf("REC_NICE: %w", err)
	}
	c.Nice = nice

	if c.TrimOffsetDB, err = getenvFloat("REC_TRIM_OFFSET_DB", 6); err != nil {
		return nil, err
	}
	if c.TrimFallbackDB, err = getenvFloat("REC_TRIM_FALLBACK_DB", -38); err != nil {
		return nil, err
	}
	if c.TrimStopDuration, err = getenvFloat("REC_TRIM_STOP_DURATION", 0.8); err != nil {
		return nil, err
	}
	if c.MinSpeechSeconds, err = getenvFloat("REC_MIN_SPEECH_SECONDS", 0.5); err != nil {
		return nil, err
	}
	if c.KeepRaw, err = getenvBool("REC_KEEP_RAW", false); err != nil {
		return nil, err
	}

	if err := c.validate(); err != nil {
		return nil, err
	}
	return c, nil
}

func (c *Config) validate() error {
	var missing []string
	if c.LivekitURL == "" {
		missing = append(missing, "LIVEKIT_URL")
	}
	if c.APIKey == "" {
		missing = append(missing, "LIVEKIT_API_KEY")
	}
	if c.APISecret == "" {
		missing = append(missing, "LIVEKIT_API_SECRET")
	}
	if len(missing) > 0 {
		return fmt.Errorf("missing required env vars: %s", strings.Join(missing, ", "))
	}
	if len(c.RoomPrefixes) == 0 {
		return fmt.Errorf("REC_ROOM_PREFIXES resolved to no prefixes")
	}
	return nil
}

// MeetingIDFromRoom derives a meeting id from a room name by stripping the
// first matching configured prefix. If no prefix matches, the room name is
// returned unchanged so recording still works for manually-started rooms.
func (c *Config) MeetingIDFromRoom(room string) string {
	for _, p := range c.RoomPrefixes {
		if p != "" && strings.HasPrefix(room, p) {
			return strings.TrimPrefix(room, p)
		}
	}
	return room
}

// RoomMatches reports whether a room name has one of the configured prefixes.
func (c *Config) RoomMatches(room string) bool {
	for _, p := range c.RoomPrefixes {
		if p != "" && strings.HasPrefix(room, p) {
			return true
		}
	}
	return false
}

func parsePrefixes(raw string) []string {
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func getenv(key, def string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return def
}

func getenvFloat(key string, def float64) (float64, error) {
	raw := strings.TrimSpace(os.Getenv(key))
	if raw == "" {
		return def, nil
	}
	v, err := strconv.ParseFloat(raw, 64)
	if err != nil {
		return 0, fmt.Errorf("%s: %w", key, err)
	}
	return v, nil
}

func getenvBool(key string, def bool) (bool, error) {
	raw := strings.TrimSpace(os.Getenv(key))
	if raw == "" {
		return def, nil
	}
	v, err := strconv.ParseBool(raw)
	if err != nil {
		return false, fmt.Errorf("%s: %w", key, err)
	}
	return v, nil
}
