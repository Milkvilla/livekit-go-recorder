// Package recorder — speech-span detection helpers. silencedetect reports the
// SILENCE intervals in a track; we invert them to SPEECH intervals so the
// processor can build a speech-only clip and a clip-time ↔ real-time map.
package recorder

import (
	"regexp"
	"strconv"
)

// speechInterval is [start,end] in seconds within the source (clean) file.
// end == -1 means "runs to end of file" (an unclosed silence_start).
type speechInterval struct{ start, end float64 }

var (
	silenceStartRE = regexp.MustCompile(`silence_start:\s*(-?\d+(?:\.\d+)?)`)
	silenceEndRE   = regexp.MustCompile(`silence_end:\s*(-?\d+(?:\.\d+)?)`)
)

// parseSilenceDetect pulls the silence intervals out of ffmpeg silencedetect
// stderr. Each silence_start pairs with the next silence_end; a trailing
// silence_start with no end yields end == -1 (silence to EOF).
func parseSilenceDetect(stderr string) []speechInterval {
	var out []speechInterval
	var open *float64
	// Walk lines so start/end order is preserved.
	for _, line := range splitLines(stderr) {
		if m := silenceStartRE.FindStringSubmatch(line); m != nil {
			v, _ := strconv.ParseFloat(m[1], 64)
			vv := v
			open = &vv
			continue
		}
		if m := silenceEndRE.FindStringSubmatch(line); m != nil && open != nil {
			v, _ := strconv.ParseFloat(m[1], 64)
			out = append(out, speechInterval{*open, v})
			open = nil
		}
	}
	if open != nil {
		out = append(out, speechInterval{*open, -1})
	}
	return out
}

// silenceToSpeech inverts silence intervals into speech intervals over
// [0,total]. A silence with end == -1 truncates the final speech span.
func silenceToSpeech(silences []speechInterval, total float64) []speechInterval {
	var out []speechInterval
	cursor := 0.0
	for _, s := range silences {
		start := s.start
		if start > cursor {
			out = append(out, speechInterval{cursor, start})
		}
		if s.end < 0 {
			return out // silence to EOF — nothing after it
		}
		if s.end > cursor {
			cursor = s.end
		}
	}
	if cursor < total {
		out = append(out, speechInterval{cursor, total})
	}
	return out
}

func splitLines(s string) []string {
	var lines []string
	start := 0
	for i := 0; i < len(s); i++ {
		if s[i] == '\n' {
			lines = append(lines, s[start:i])
			start = i + 1
		}
	}
	if start < len(s) {
		lines = append(lines, s[start:])
	}
	return lines
}
