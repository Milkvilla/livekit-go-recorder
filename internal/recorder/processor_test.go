package recorder

import (
	"encoding/json"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/milkvilla/livekit-go-recorder/internal/notify"
)

func discardLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

// When ffmpeg/ffprobe are unavailable, one bad meeting must not be lost: the
// raw files are kept, the manifest is still written with processed:false, and
// each track is marked processed:false with its raw preserved.
func TestProcessMissingToolsResilience(t *testing.T) {
	dir := t.TempDir()
	rawName := "mgr_1837.ogg"
	rawPath := filepath.Join(dir, rawName)
	if err := os.WriteFile(rawPath, []byte("not really opus, but bytes"), 0o644); err != nil {
		t.Fatal(err)
	}

	p := NewProcessor(ProcessorConfig{
		FFmpegBin:        "definitely-not-a-real-binary-xyz",
		FFprobeBin:       "definitely-not-a-real-binary-xyz",
		MinSpeechSeconds: 0.5,
	}, notify.New("", "", discardLogger()), discardLogger())

	p.process(ProcessJob{
		MeetingID: "1837meeting",
		Room:      "room-1837meeting",
		Dir:       dir,
		StartedAt: time.Now().Add(-time.Minute),
		EndedAt:   time.Now(),
		Tracks:    []JobTrack{{Identity: "mgr_1837", RawFile: rawName, Bytes: 26}},
	})

	// Raw file must survive.
	if _, err := os.Stat(rawPath); err != nil {
		t.Fatalf("raw file was removed on failure: %v", err)
	}

	// Manifest must exist and reflect the failure.
	data, err := os.ReadFile(filepath.Join(dir, "manifest.json"))
	if err != nil {
		t.Fatalf("manifest not written: %v", err)
	}
	var m Manifest
	if err := json.Unmarshal(data, &m); err != nil {
		t.Fatalf("manifest invalid json: %v", err)
	}
	if m.Processed {
		t.Error("expected meeting processed=false when tools missing")
	}
	if len(m.Tracks) != 1 {
		t.Fatalf("expected 1 track, got %d", len(m.Tracks))
	}
	tr := m.Tracks[0]
	if tr.Processed {
		t.Error("expected track processed=false")
	}
	if tr.Raw != rawName {
		t.Errorf("expected raw kept as %q, got %q", rawName, tr.Raw)
	}
	if tr.File != rawName || tr.Bytes != 26 {
		t.Errorf("raw capture fields wrong: file=%q bytes=%d", tr.File, tr.Bytes)
	}
}

func TestParseMeanVolume(t *testing.T) {
	sample := `[Parsed_volumedetect_0 @ 0x55f] n_samples: 1440000
[Parsed_volumedetect_0 @ 0x55f] mean_volume: -21.5 dB
[Parsed_volumedetect_0 @ 0x55f] max_volume: -4.2 dB
[Parsed_volumedetect_0 @ 0x55f] histogram_0db: 12`
	got, ok := parseMeanVolume(sample)
	if !ok {
		t.Fatal("expected to parse mean_volume")
	}
	if got != -21.5 {
		t.Fatalf("mean_volume = %v, want -21.5", got)
	}
}

func TestParseMeanVolumeVariants(t *testing.T) {
	cases := []struct {
		in   string
		want float64
		ok   bool
	}{
		{"mean_volume: -30 dB", -30, true},         // integer
		{"mean_volume:-27.34dB", -27.34, true},     // no spaces
		{"mean_volume:   -0.0 dB", 0, true},        // zero
		{"max_volume: -4.2 dB", 0, false},          // wrong key
		{"nothing here", 0, false},                 // no match
		{"mean_volume: not-a-number dB", 0, false}, // unparseable
	}
	for _, c := range cases {
		got, ok := parseMeanVolume(c.in)
		if ok != c.ok {
			t.Errorf("parseMeanVolume(%q) ok=%v, want %v", c.in, ok, c.ok)
			continue
		}
		if ok && got != c.want {
			t.Errorf("parseMeanVolume(%q)=%v, want %v", c.in, got, c.want)
		}
	}
}

func TestTrimThresholdClamp(t *testing.T) {
	cases := []struct {
		mean, offset, want float64
	}{
		{-21.5, 6, -27.5}, // normal: -21.5 - 6
		{-20, 6, -26},     // normal
		{-10, 6, -25},     // -16 would exceed -25 ceiling -> clamp to -25
		{-5, 3, -25},      // -8 -> clamp to -25
		{-50, 6, -50},     // -56 below floor -> clamp to -50
		{-48, 6, -50},     // -54 -> clamp to -50
		{-30, 6, -36},     // normal, inside window
		{-19, 6, -25},     // -25 exactly at ceiling
		{-44, 6, -50},     // -50 exactly at floor
	}
	for _, c := range cases {
		got := trimThreshold(c.mean, c.offset)
		if got != c.want {
			t.Errorf("trimThreshold(%v,%v)=%v, want %v", c.mean, c.offset, got, c.want)
		}
		if got < -50 || got > -25 {
			t.Errorf("trimThreshold(%v,%v)=%v out of [-50,-25]", c.mean, c.offset, got)
		}
	}
}

func TestBuildSpanMap(t *testing.T) {
	// spans real [2.1,7.4] and [61.7,69.7]; track offset 5s.
	got := buildSpanMap([]speechInterval{{2.1, 7.4}, {61.7, 69.7}}, 5)
	if len(got) != 2 {
		t.Fatalf("want 2 spans, got %d", len(got))
	}
	if got[0].ClipStart != 0 || got[0].T != 7.1 || got[0].Dur != 5.3 {
		t.Errorf("span0 = %+v, want {0, 7.1, 5.3}", got[0])
	}
	// second clip_start = first dur = 5.3; T = 5 + 61.7 = 66.7; dur = 8.
	if got[1].ClipStart != 5.3 || got[1].T != 66.7 || got[1].Dur != 8 {
		t.Errorf("span1 = %+v, want {5.3, 66.7, 8}", got[1])
	}
}

func TestAselectExpr(t *testing.T) {
	got := aselectExpr([]speechInterval{{2.1, 7.4}, {61.7, 69.7}})
	want := "between(t,2.1,7.4)+between(t,61.7,69.7)"
	if got != want {
		t.Fatalf("aselect = %q, want %q", got, want)
	}
}

func TestFormatFloat(t *testing.T) {
	cases := map[float64]string{
		0.8:  "0.8",
		0.5:  "0.5",
		-27:  "-27",
		-36:  "-36",
		-6.5: "-6.5",
	}
	for in, want := range cases {
		if got := formatFloat(in); got != want {
			t.Errorf("formatFloat(%v)=%q, want %q", in, got, want)
		}
	}
}
