package recorder

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/milkvilla/livekit-go-recorder/internal/notify"
)

// perCommandTimeout bounds any single ffmpeg/ffprobe invocation so a hung
// process can never wedge the sequential queue. Generous enough for long
// meetings (Opus (re)encode of an hour of audio is seconds, not minutes).
const perCommandTimeout = 30 * time.Minute

// jobQueueSize is the processing backlog buffer. It is deliberately large; on a
// 1 vCPU box you would need this many meetings finalizing faster than ffmpeg
// drains for it to fill, which does not happen in practice.
const jobQueueSize = 256

// ProcessorConfig holds the ffmpeg post-processing knobs.
type ProcessorConfig struct {
	FFmpegBin        string
	FFprobeBin       string
	Nice             int
	TrimOffsetDB     float64
	TrimFallbackDB   float64
	TrimStopDuration float64
	MinSpeechSeconds float64
	KeepRaw          bool
}

// ProcessJob is one meeting's worth of raw tracks to post-process.
type ProcessJob struct {
	MeetingID string
	Room      string
	Dir       string
	StartedAt time.Time
	EndedAt   time.Time
	Tracks    []JobTrack
}

// JobTrack is one raw captured track referenced by a ProcessJob.
type JobTrack struct {
	Identity  string
	RawFile   string    // basename of the raw .ogg in Dir
	Bytes     int64     // raw capture size
	StartedAt time.Time // track subscribe time (for meeting-relative span offsets)
}

// Processor runs ffmpeg post-processing for finalized meetings. Exactly one
// ffmpeg process runs at a time across the whole recorder: a single worker
// goroutine drains a jobs channel sequentially, protecting the 1 vCPU box.
type Processor struct {
	cfg      ProcessorConfig
	notifier *notify.Notifier
	log      *slog.Logger

	niceBin   string // resolved path to nice, or "" if absent
	ioniceBin string // resolved path to ionice, or "" if absent

	jobs chan ProcessJob
	wg   sync.WaitGroup

	mu     sync.Mutex
	closed bool
}

// NewProcessor builds a Processor. Call Start to launch its worker goroutine.
func NewProcessor(cfg ProcessorConfig, notifier *notify.Notifier, log *slog.Logger) *Processor {
	p := &Processor{
		cfg:      cfg,
		notifier: notifier,
		log:      log.With("component", "processor"),
		jobs:     make(chan ProcessJob, jobQueueSize),
	}
	// Resolve the CPU/IO priority wrappers once. nice is virtually always
	// present; ionice is best-effort.
	if path, err := exec.LookPath("nice"); err == nil {
		p.niceBin = path
	}
	if path, err := exec.LookPath("ionice"); err == nil {
		p.ioniceBin = path
	}
	return p
}

// Start launches the single worker goroutine.
func (p *Processor) Start() {
	p.wg.Add(1)
	go p.worker()
}

// Enqueue submits a meeting for processing without blocking the caller (the
// room-finished path must return fast). After Shutdown, the job is processed
// inline as a safety net so a late finalize is never lost.
func (p *Processor) Enqueue(job ProcessJob) {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		p.log.Warn("processor closed; processing job inline", "meetingId", job.MeetingID)
		p.process(job)
		return
	}
	// Sending under the lock is safe against Shutdown's close() (which also
	// takes the lock). The large buffer makes this effectively non-blocking.
	p.jobs <- job
	p.mu.Unlock()
	p.log.Debug("enqueued processing job", "meetingId", job.MeetingID, "tracks", len(job.Tracks))
}

// Shutdown stops accepting new jobs, then drains the queue (finishing any
// in-flight and queued ffmpeg work) before returning.
func (p *Processor) Shutdown() {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return
	}
	p.closed = true
	close(p.jobs)
	p.mu.Unlock()
	p.wg.Wait()
}

func (p *Processor) worker() {
	defer p.wg.Done()
	for job := range p.jobs {
		p.process(job)
	}
}

// process runs the full post-processing for one meeting and then writes the
// final manifest and fires the recording-ready webhook. It never panics out.
func (p *Processor) process(job ProcessJob) {
	defer func() {
		if r := recover(); r != nil {
			p.log.Error("panic in processor", "meetingId", job.MeetingID, "panic", r)
		}
	}()

	log := p.log.With("meetingId", job.MeetingID, "room", job.Room)
	start := time.Now()
	log.Info("processing meeting", "tracks", len(job.Tracks))

	toolsOK := p.toolsAvailable(log)

	tracks := make([]TrackManifest, 0, len(job.Tracks))
	allProcessed := true
	for _, jt := range job.Tracks {
		tm := TrackManifest{
			Identity: jt.Identity,
			File:     jt.RawFile,
			Bytes:    jt.Bytes,
		}
		if toolsOK {
			p.processTrack(job.Dir, &tm, jt.StartedAt, job.StartedAt, log)
		} else {
			tm.Processed = false
		}
		if !tm.Processed {
			allProcessed = false
			// Preserve the raw file for any unprocessed track.
			tm.Raw = jt.RawFile
		}
		tracks = append(tracks, tm)
	}

	m := Manifest{
		MeetingID:   job.MeetingID,
		Room:        job.Room,
		StartedAt:   job.StartedAt,
		EndedAt:     job.EndedAt,
		ProcessedAt: time.Now(),
		Processed:   allProcessed,
		Tracks:      tracks,
	}
	p.writeManifest(job.Dir, m, log)
	p.emitReady(m, log)

	log.Info("meeting processed", "processed", allProcessed, "took", time.Since(start).String())
}

// processTrack produces the clean + speech-only clip derivatives and metadata
// for one track, mutating tm in place. A failure marks the track
// processed:false and keeps its raw file; it never aborts the meeting.
// startedAt is the track's subscribe time; meetingStart is the job's overall
// StartedAt, used to compute the meeting-relative span offset.
func (p *Processor) processTrack(dir string, tm *TrackManifest, startedAt, meetingStart time.Time, log *slog.Logger) {
	tlog := log.With("identity", tm.Identity)
	tm.StartedAt = startedAt.UnixMilli()
	trackOffsetSec := startedAt.Sub(meetingStart).Seconds()
	if trackOffsetSec < 0 {
		trackOffsetSec = 0
	}

	base := strings.TrimSuffix(tm.File, ".ogg")
	rawPath := filepath.Join(dir, tm.File)
	cleanName := base + ".clean.ogg"
	trimName := base + ".trim.ogg"
	cleanPath := filepath.Join(dir, cleanName)
	trimPath := filepath.Join(dir, trimName)

	// 1. clean (denoise, full length).
	if err := p.runFFmpeg(tlog, "-i", rawPath,
		"-af", "afftdn=nf=-25",
		"-c:a", "libopus", "-b:a", "32k", cleanPath); err != nil {
		tlog.Error("clean pass failed; keeping raw", "err", err)
		tm.Processed = false
		return
	}
	tm.Clean = cleanName
	tm.BytesClean = fileSize(cleanPath)
	tm.DurationClean = p.probeDuration(tlog, cleanPath)

	// 2. detect speech spans on the clean track (silencedetect), invert silence.
	threshold := p.measureThreshold(tlog, cleanPath)
	silStderr, _ := p.runFFmpegCapture(tlog, "-i", cleanPath,
		"-af", fmt.Sprintf("silencedetect=noise=%sdB:d=%s",
			formatFloat(threshold), formatFloat(p.cfg.TrimStopDuration)),
		"-f", "null", "-")
	spans := silenceToSpeech(parseSilenceDetect(silStderr), tm.DurationClean)

	// 3. build the speech-only clip by concatenating exactly those spans.
	// clip-time ↔ real-time is exact to within one audio frame per span
	// (aselect cuts on frame boundaries); accumulated drift is sub-second
	// for typical meetings. Emit the span map (meeting-relative T).
	if len(spans) == 0 {
		tm.Spoke = false
		tm.Processed = true
		if !p.cfg.KeepRaw {
			_ = os.Remove(rawPath)
		} else {
			tm.Raw = tm.File
		}
		return
	}
	sel := aselectExpr(spans)
	if err := p.runFFmpeg(tlog, "-i", cleanPath,
		"-af", fmt.Sprintf("aselect='%s',asetpts=N/SR/TB", sel),
		"-c:a", "libopus", "-b:a", "32k", trimPath); err != nil {
		tlog.Error("speech-clip pass failed; keeping raw", "err", err)
		tm.Processed = false
		return
	}
	tm.Trim = trimName
	tm.BytesTrim = fileSize(trimPath)
	tm.DurationTrim = p.probeDuration(tlog, trimPath)
	tm.Spoke = tm.DurationTrim >= p.cfg.MinSpeechSeconds
	tm.SpeechSpans = buildSpanMap(spans, trackOffsetSec)
	tm.Processed = true

	if p.cfg.KeepRaw {
		tm.Raw = tm.File
	} else if err := os.Remove(rawPath); err != nil {
		tlog.Warn("failed to delete raw file", "err", err)
	}
}

// measureThreshold runs volumedetect on the clean file and returns the silence
// gate threshold (mean_volume - offset, clamped), falling back to the
// configured constant if measurement fails.
func (p *Processor) measureThreshold(log *slog.Logger, cleanPath string) float64 {
	stderr, err := p.runFFmpegCapture(log, "-i", cleanPath, "-af", "volumedetect", "-f", "null", "-")
	if err != nil {
		log.Warn("volumedetect failed; using fallback threshold", "err", err, "fallback", p.cfg.TrimFallbackDB)
		return p.cfg.TrimFallbackDB
	}
	mean, ok := parseMeanVolume(stderr)
	if !ok {
		log.Warn("could not parse mean_volume; using fallback threshold", "fallback", p.cfg.TrimFallbackDB)
		return p.cfg.TrimFallbackDB
	}
	return trimThreshold(mean, p.cfg.TrimOffsetDB)
}

// --- ffmpeg / ffprobe execution --------------------------------------------

func (p *Processor) toolsAvailable(log *slog.Logger) bool {
	ok := true
	if err := checkTool(p.cfg.FFmpegBin); err != nil {
		log.Error("ffmpeg unavailable; skipping post-processing", "bin", p.cfg.FFmpegBin, "err", err)
		ok = false
	}
	if err := checkTool(p.cfg.FFprobeBin); err != nil {
		log.Error("ffprobe unavailable; skipping post-processing", "bin", p.cfg.FFprobeBin, "err", err)
		ok = false
	}
	return ok
}

// runFFmpeg runs ffmpeg with -y, niced/ioniced, discarding output.
func (p *Processor) runFFmpeg(log *slog.Logger, args ...string) error {
	_, err := p.runFFmpegCapture(log, args...)
	return err
}

// runFFmpegCapture runs ffmpeg with -y, niced/ioniced, returning combined
// stderr (ffmpeg writes stats/filters there).
func (p *Processor) runFFmpegCapture(log *slog.Logger, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), perCommandTimeout)
	defer cancel()

	full := append([]string{p.cfg.FFmpegBin, "-hide_banner", "-nostdin", "-y"}, args...)
	full = p.prioritize(full)

	cmd := exec.CommandContext(ctx, full[0], full[1:]...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	log.Debug("running ffmpeg", "argv", strings.Join(full, " "))
	if err := cmd.Run(); err != nil {
		return stderr.String(), fmt.Errorf("%w: %s", err, lastLine(stderr.String()))
	}
	return stderr.String(), nil
}

// probeDuration returns the media duration in seconds, or 0 on failure.
func (p *Processor) probeDuration(log *slog.Logger, path string) float64 {
	ctx, cancel := context.WithTimeout(context.Background(), perCommandTimeout)
	defer cancel()

	cmd := exec.CommandContext(ctx, p.cfg.FFprobeBin,
		"-v", "error", "-show_entries", "format=duration",
		"-of", "default=nk=1:nw=1", path)
	out, err := cmd.Output()
	if err != nil {
		log.Warn("ffprobe duration failed", "path", filepath.Base(path), "err", err)
		return 0
	}
	d, err := strconv.ParseFloat(strings.TrimSpace(string(out)), 64)
	if err != nil {
		log.Warn("ffprobe duration parse failed", "raw", strings.TrimSpace(string(out)))
		return 0
	}
	return d
}

// prioritize prefixes a command with ionice (idle class) and nice, when
// available, so a live SFU keeps CPU/IO priority.
func (p *Processor) prioritize(argv []string) []string {
	if p.niceBin != "" {
		argv = append([]string{p.niceBin, "-n", strconv.Itoa(p.cfg.Nice)}, argv...)
	}
	if p.ioniceBin != "" {
		argv = append([]string{p.ioniceBin, "-c", "3"}, argv...)
	}
	return argv
}

// --- manifest + webhook ----------------------------------------------------

func (p *Processor) writeManifest(dir string, m Manifest, log *slog.Logger) {
	data, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		log.Error("marshal manifest", "err", err)
		return
	}
	path := filepath.Join(dir, "manifest.json")
	if err := os.WriteFile(path, data, 0o644); err != nil {
		log.Error("write manifest", "err", err, "path", path)
		return
	}
	log.Info("wrote manifest", "path", path, "tracks", len(m.Tracks))
}

// readyEvent is the recording-ready webhook body: the manifest plus an event tag.
type readyEvent struct {
	Event string `json:"event"`
	Manifest
}

func (p *Processor) emitReady(m Manifest, log *slog.Logger) {
	if p.notifier == nil || !p.notifier.Enabled() {
		return
	}
	data, err := json.Marshal(readyEvent{Event: "recording.ready", Manifest: m})
	if err != nil {
		log.Error("marshal ready event", "err", err)
		return
	}
	p.notifier.Post(context.Background(), data)
}

// --- pure helpers ----------------------------------------------------------

var meanVolumeRE = regexp.MustCompile(`mean_volume:\s*(-?\d+(?:\.\d+)?)\s*dB`)

// parseMeanVolume extracts the "mean_volume: X dB" value from ffmpeg
// volumedetect output. Returns the value and true on success.
func parseMeanVolume(s string) (float64, bool) {
	m := meanVolumeRE.FindStringSubmatch(s)
	if len(m) != 2 {
		return 0, false
	}
	v, err := strconv.ParseFloat(m[1], 64)
	if err != nil {
		return 0, false
	}
	return v, true
}

// trimThreshold computes the silence-gate threshold in dB: mean_volume minus
// the offset, clamped to the sane [-50, -25] dB window.
func trimThreshold(meanVolume, offsetDB float64) float64 {
	thr := meanVolume - offsetDB
	if thr < -50 {
		thr = -50
	}
	if thr > -25 {
		thr = -25
	}
	return thr
}

// formatFloat renders a float without a trailing ".0" clutter, e.g. 0.8 -> "0.8".
func formatFloat(f float64) string {
	return strconv.FormatFloat(f, 'f', -1, 64)
}

func fileSize(path string) int64 {
	if fi, err := os.Stat(path); err == nil {
		return fi.Size()
	}
	return 0
}

func checkTool(bin string) error {
	_, err := exec.LookPath(bin)
	return err
}

func lastLine(s string) string {
	s = strings.TrimRight(s, "\n")
	if i := strings.LastIndexByte(s, '\n'); i >= 0 {
		return s[i+1:]
	}
	return s
}

// aselectExpr builds an ffmpeg aselect expression selecting each speech span:
//
//	between(t,S1,E1)+between(t,S2,E2)+…
func aselectExpr(spans []speechInterval) string {
	parts := make([]string, len(spans))
	for i, s := range spans {
		parts[i] = fmt.Sprintf("between(t,%s,%s)", formatFloat(s.start), formatFloat(s.end))
	}
	return strings.Join(parts, "+")
}

// buildSpanMap converts speech intervals (real clean-file seconds) into the
// manifest span map: ClipStart is cumulative retained duration; T is the
// meeting-relative real start (track offset + span start).
func buildSpanMap(spans []speechInterval, trackOffsetSec float64) []Span {
	out := make([]Span, len(spans))
	clip := 0.0
	for i, s := range spans {
		dur := s.end - s.start
		out[i] = Span{ClipStart: round3(clip), T: round3(trackOffsetSec + s.start), Dur: round3(dur)}
		clip += dur
	}
	return out
}

func round3(f float64) float64 { return float64(int64(f*1000+0.5)) / 1000 }
