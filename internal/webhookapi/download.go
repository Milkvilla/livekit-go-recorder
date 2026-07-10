package webhookapi

import (
	"crypto/subtle"
	"net/http"
	"os"
	"path/filepath"
	"strings"
)

// handleDownload serves a finalized recording file to the transcription worker.
// GET /recordings/{meetingId}/{file}. Auth is HTTP Basic against the LiveKit
// API key + secret — the same credentials the recorder already uses for the
// SFU, so downloads are never open. Path-traversal-safe: both segments must be
// a single, clean path element and the file must be a .ogg inside the meeting
// dir.
func (s *Server) handleDownload(w http.ResponseWriter, r *http.Request) {
	if !s.authorizedDownload(r) {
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

// authorizedDownload verifies HTTP Basic auth against the LiveKit API key
// (username) + secret (password) — the same credentials the recorder already
// uses for the SFU. Both are always configured, so downloads are never open.
func (s *Server) authorizedDownload(r *http.Request) bool {
	if s.cfg.APIKey == "" || s.cfg.APISecret == "" {
		return false // never serve media without configured credentials
	}
	user, pass, ok := r.BasicAuth()
	if !ok {
		return false
	}
	keyOK := subtle.ConstantTimeCompare([]byte(user), []byte(s.cfg.APIKey)) == 1
	secretOK := subtle.ConstantTimeCompare([]byte(pass), []byte(s.cfg.APISecret)) == 1
	return keyOK && secretOK
}
