package webhookapi

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
)

// handleDownload serves a finalized recording file to the transcription worker.
// GET /recordings/{meetingId}/{file}. Auth reuses the control-endpoint token
// (X-Rec-Auth == REC_AUTH_TOKEN). Path-traversal-safe: both segments must be a
// single, clean path element and the file must be a .ogg inside the meeting dir.
func (s *Server) handleDownload(w http.ResponseWriter, r *http.Request) {
	if s.cfg.AuthToken == "" {
		// Media must never be served open. /record and /stop may run tokenless
		// (ops choice), but recording bytes require an explicit REC_AUTH_TOKEN.
		http.Error(w, "downloads require REC_AUTH_TOKEN", http.StatusForbidden)
		return
	}
	if !s.authorized(r) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	meetingID := r.PathValue("meetingId")
	file := r.PathValue("file")
	if !safeSegment(meetingID) || !safeSegment(file) || !strings.HasSuffix(file, ".ogg") {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	path := filepath.Join(s.cfg.OutputDir, meetingID, file)
	// Defence in depth: ensure the resolved path stays under OutputDir/meetingId.
	base := filepath.Join(s.cfg.OutputDir, meetingID)
	if !strings.HasPrefix(filepath.Clean(path), filepath.Clean(base)+string(os.PathSeparator)) {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	f, err := os.Open(path)
	if err != nil {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil || fi.IsDir() {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	w.Header().Set("Content-Type", "audio/ogg")
	http.ServeContent(w, r, file, fi.ModTime(), f)
}

// safeSegment rejects empty, dotted, or separator-bearing path elements.
func safeSegment(s string) bool {
	if s == "" || s == "." || s == ".." {
		return false
	}
	return !strings.ContainsAny(s, "/\\") && !strings.Contains(s, "..")
}
