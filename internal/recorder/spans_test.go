package recorder

import "testing"

func TestParseSilenceDetect(t *testing.T) {
	sample := `[silencedetect @ 0x5] silence_start: 3.2
[silencedetect @ 0x5] silence_end: 7.5 | silence_duration: 4.3
[silencedetect @ 0x5] silence_start: 20.0
[silencedetect @ 0x5] silence_end: 25.5 | silence_duration: 5.5`
	got := parseSilenceDetect(sample)
	want := []speechInterval{{3.2, 7.5}, {20.0, 25.5}}
	if len(got) != len(want) {
		t.Fatalf("got %d silences, want %d", len(got), len(want))
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("silence[%d] = %v, want %v", i, got[i], want[i])
		}
	}
}

// A trailing silence_start with no matching silence_end (silence runs to EOF).
func TestParseSilenceDetectUnclosed(t *testing.T) {
	got := parseSilenceDetect("[silencedetect] silence_start: 40.0")
	if len(got) != 1 || got[0].start != 40.0 || got[0].end != -1 {
		t.Fatalf("unclosed silence = %v, want start 40 end -1", got)
	}
}

func TestSilenceToSpeech(t *testing.T) {
	// total 30s; silence [3.2,7.5] and [20,25.5] → speech [0,3.2],[7.5,20],[25.5,30]
	sp := silenceToSpeech([]speechInterval{{3.2, 7.5}, {20, 25.5}}, 30)
	want := []speechInterval{{0, 3.2}, {7.5, 20}, {25.5, 30}}
	if len(sp) != len(want) {
		t.Fatalf("got %d speech spans, want %d: %v", len(sp), len(want), sp)
	}
	for i := range want {
		if sp[i] != want[i] {
			t.Errorf("speech[%d] = %v, want %v", i, sp[i], want[i])
		}
	}
}

// Unclosed trailing silence (end -1) truncates speech at the silence start.
func TestSilenceToSpeechTrailing(t *testing.T) {
	sp := silenceToSpeech([]speechInterval{{25, -1}}, 30)
	want := []speechInterval{{0, 25}}
	if len(sp) != 1 || sp[0] != want[0] {
		t.Fatalf("got %v, want %v", sp, want)
	}
}

// Whole track silent (one silence spanning it) → no speech spans.
func TestSilenceToSpeechAllSilent(t *testing.T) {
	if sp := silenceToSpeech([]speechInterval{{0, 30}}, 30); len(sp) != 0 {
		t.Fatalf("expected no speech spans, got %v", sp)
	}
}
