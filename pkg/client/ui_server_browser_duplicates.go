package client

import (
	"encoding/json"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
)

type browserDuplicateHandoff struct {
	Kind            string             `json:"kind,omitempty"`
	URL             string             `json:"url"`
	Filename        string             `json:"filename"`
	Size            int64              `json:"size"`
	Headers         map[string]string  `json:"headers,omitempty"`
	OutputDirectory string             `json:"outputDirectory"`
	Matches         []DownloadSnapshot `json:"matches"`
}

func (u *UIServer) handleBrowserDuplicateHandoff(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		u.browserDuplicateMu.Lock()
		var next *browserDuplicateHandoff
		if len(u.browserDuplicateHandoffs) > 0 {
			handoff := u.browserDuplicateHandoffs[0]
			next = &handoff
			u.browserDuplicateHandoffs = u.browserDuplicateHandoffs[1:]
		}
		u.browserDuplicateMu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(next)
	case http.MethodPost:
		if u.downloads == nil {
			writeJSONError(w, http.StatusServiceUnavailable, "download manager is unavailable")
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 64*1024)
		var handoff browserDuplicateHandoff
		if err := json.NewDecoder(r.Body).Decode(&handoff); err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid browser duplicate request: "+err.Error())
			return
		}
		target, err := url.ParseRequestURI(strings.TrimSpace(handoff.URL))
		if err != nil {
			writeJSONError(w, http.StatusBadRequest, "browser duplicate URL is invalid")
			return
		}
		target.Scheme = strings.ToLower(target.Scheme)
		if handoff.Kind == "" {
			if target.Scheme == "magnet" ||
				strings.HasSuffix(strings.ToLower(target.Path), ".torrent") ||
				strings.HasSuffix(strings.ToLower(handoff.Filename), ".torrent") {
				handoff.Kind = "torrent"
			} else {
				handoff.Kind = "download"
			}
		}
		validHTTP := (target.Scheme == "http" || target.Scheme == "https") && target.Host != "" && target.User == nil
		validMagnet := target.Scheme == "magnet" && target.Host == "" && target.RawQuery != "" && target.User == nil
		if (handoff.Kind == "download" && !validHTTP) ||
			(handoff.Kind == "torrent" && !validHTTP && !validMagnet) ||
			(handoff.Kind != "download" && handoff.Kind != "torrent") {
			writeJSONError(w, http.StatusBadRequest, "browser duplicate must be a valid HTTP(S) download or torrent source")
			return
		}
		if handoff.Size < 0 {
			writeJSONError(w, http.StatusBadRequest, "browser duplicate size cannot be negative")
			return
		}
		handoff.URL = target.String()
		handoff.Filename = sanitizeDownloadFilename(handoff.Filename)
		if handoff.Filename == "" {
			handoff.Filename = sanitizeDownloadFilename(filepath.Base(target.Path))
		}
		if handoff.Filename == "" {
			handoff.Filename = "download"
		}
		handoff.OutputDirectory = u.downloadLocation()
		handoff.Matches = u.downloads.FindDuplicates(handoff.URL, handoff.Filename, "")
		if len(handoff.Matches) == 0 {
			writeJSONError(w, http.StatusConflict, "the matching transfer is no longer available")
			return
		}

		u.browserDuplicateMu.Lock()
		if len(u.browserDuplicateHandoffs) >= 32 {
			u.browserDuplicateMu.Unlock()
			writeJSONError(w, http.StatusTooManyRequests, "too many browser duplicate prompts are waiting")
			return
		}
		u.browserDuplicateHandoffs = append(u.browserDuplicateHandoffs, handoff)
		u.browserDuplicateMu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusAccepted)
		_ = json.NewEncoder(w).Encode(map[string]bool{"pending": true})
	default:
		http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
	}
}
