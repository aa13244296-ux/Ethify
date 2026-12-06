package client

import (
	"encoding/json"
	"net/http"
)

func (u *UIServer) handleTorrents(w http.ResponseWriter, r *http.Request) {
	if u.torrents == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "torrent manager is unavailable")
		return
	}
	switch r.Method {
	case http.MethodGet:
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(u.torrents.List())
	case http.MethodPost:
		r.Body = http.MaxBytesReader(w, r.Body, 64*1024)
		var request struct {
			Source           string            `json:"source"`
			InterfaceIndices []int             `json:"interfaceIndices"`
			Headers          map[string]string `json:"headers,omitempty"`
			AllowDuplicate   bool              `json:"allowDuplicate,omitempty"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid torrent request: "+err.Error())
			return
		}
		snapshot, err := u.torrents.StartWithHeadersAllowDuplicate(r.Context(), request.Source, request.InterfaceIndices, request.Headers, request.AllowDuplicate)
		if err != nil {
			if writeDuplicateTransferConflict(w, err) {
				return
			}
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(snapshot)
	default:
		http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
	}
}

func (u *UIServer) handleCancelTorrent(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
		return
	}
	if u.torrents == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "torrent manager is unavailable")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 64*1024)
	var request struct {
		ID          string `json:"id"`
		DeleteFiles bool   `json:"deleteFiles"`
	}
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid torrent cancel request: "+err.Error())
		return
	}
	if err := u.torrents.Cancel(request.ID); err != nil {
		writeJSONError(w, http.StatusConflict, err.Error())
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"success": true})
}

func (u *UIServer) handleResumeTorrent(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
		return
	}
	if u.torrents == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "torrent manager is unavailable")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 64*1024)
	var request struct {
		ID               string `json:"id"`
		InterfaceIndices []int  `json:"interfaceIndices"`
	}
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid torrent resume request: "+err.Error())
		return
	}
	snapshot, err := u.torrents.Resume(r.Context(), request.ID, request.InterfaceIndices)
	if err != nil {
		writeJSONError(w, http.StatusConflict, err.Error())
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(snapshot)
}

func (u *UIServer) handleTorrentSelection(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
		return
	}
	if u.torrents == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "torrent manager is unavailable")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 16*1024)
	var request struct {
		ID          string `json:"id"`
		Indices     []int  `json:"indices"`
		Downloading bool   `json:"downloading"`
		Sequential  bool   `json:"sequential"`
	}
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid torrent selection: "+err.Error())
		return
	}
	var err error
	if request.Sequential {
		err = u.torrents.SetSequential(request.ID, true)
	} else if len(request.Indices) > 0 {
		err = u.torrents.SetFileSelection(request.ID, request.Indices, request.Downloading)
	}
	if err != nil {
		writeJSONError(w, http.StatusConflict, err.Error())
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]bool{"success": true})
}

func (u *UIServer) handleDiscardTorrent(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
		return
	}
	if u.torrents == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "torrent manager is unavailable")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 64*1024)
	var request struct {
		ID          string `json:"id"`
		DeleteFiles bool   `json:"deleteFiles"`
	}
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid torrent discard request: "+err.Error())
		return
	}
	if err := u.torrents.Discard(request.ID, request.DeleteFiles); err != nil {
		writeJSONError(w, http.StatusConflict, err.Error())
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"success": true})
}

func (u *UIServer) handleTorrentAction(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
		return
	}
	if u.torrents == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "torrent manager is unavailable")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 64*1024)
	var request struct {
		ID          string `json:"id"`
		Action      string `json:"action"`
		Destination string `json:"destination,omitempty"`
	}
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid torrent action: "+err.Error())
		return
	}
	var result any = map[string]any{"success": true}
	var err error
	switch request.Action {
	case "open":
		err = u.torrents.Open(request.ID)
	case "open-folder":
		err = u.torrents.OpenFolder(request.ID)
	case "move":
		result, err = u.torrents.Move(request.ID, request.Destination)
	default:
		writeJSONError(w, http.StatusBadRequest, "unsupported torrent action")
		return
	}
	if err != nil {
		writeJSONError(w, http.StatusConflict, err.Error())
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(result)
}
