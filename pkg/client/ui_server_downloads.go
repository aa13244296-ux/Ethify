package client

import (
	"encoding/json"
	"net/http"
)

func (u *UIServer) handleDownloadNetworks(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
		return
	}
	networks, err := ListDownloadNetworks()
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(networks)
}

func (u *UIServer) handleSystemTraffic(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
		return
	}
	if !systemTrafficCountersSupported {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(systemTrafficSnapshot{
			Supported:           false,
			NetworkBindingReady: false,
			Adapters:            []systemAdapterTrafficSample{},
			Processes:           []systemProcessTrafficSample{},
			ProcessTrafficNote:  "Per-app traffic details are available on Windows only.",
		})
		return
	}
	if u.systemTraffic == nil {
		u.systemTraffic = newSystemTrafficMeter()
	}
	snapshot, err := u.systemTraffic.read()
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(snapshot)
}

func (u *UIServer) handleDownloadProbe(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 64*1024)
	var request struct {
		URL              string `json:"url"`
		InterfaceIndices []int  `json:"interfaceIndices"`
	}
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid download probe: "+err.Error())
		return
	}
	probe, err := u.downloads.Probe(r.Context(), request.URL, request.InterfaceIndices)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, userFacingDownloadError(err))
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"size":          probe.size,
		"filename":      probe.filename,
		"supportsRange": probe.supportsRange,
	})
}

func (u *UIServer) handleDownloads(w http.ResponseWriter, r *http.Request) {
	if u.downloads == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "download manager is unavailable")
		return
	}
	switch r.Method {
	case http.MethodGet:
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(u.downloads.List())
	case http.MethodPost:
		r.Body = http.MaxBytesReader(w, r.Body, 64*1024)
		var request struct {
			URL              string            `json:"url"`
			InterfaceIndices []int             `json:"interfaceIndices"`
			Headers          map[string]string `json:"headers,omitempty"`
			DownloadLater    bool              `json:"downloadLater,omitempty"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid download request: "+err.Error())
			return
		}
		var snapshot DownloadSnapshot
		var err error
		if request.DownloadLater {
			snapshot, err = u.downloads.StartPaused(r.Context(), request.URL, request.InterfaceIndices, request.Headers)
		} else {
			snapshot, err = u.downloads.StartWithHeaders(r.Context(), request.URL, request.InterfaceIndices, request.Headers)
		}
		if err != nil {
			writeJSONError(w, http.StatusBadRequest, userFacingDownloadError(err))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(snapshot)
	default:
		http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
	}
}

func (u *UIServer) handleCancelDownload(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
		return
	}
	if u.downloads == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "download manager is unavailable")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 64*1024)
	var request struct {
		ID          string `json:"id"`
		DeleteFiles bool   `json:"deleteFiles"`
	}
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid cancel request: "+err.Error())
		return
	}
	if err := u.downloads.Cancel(request.ID); err != nil {
		writeJSONError(w, http.StatusConflict, err.Error())
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"success": true})
}

func (u *UIServer) handleResumeDownload(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
		return
	}
	if u.downloads == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "download manager is unavailable")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 64*1024)
	var request struct {
		ID               string `json:"id"`
		InterfaceIndices []int  `json:"interfaceIndices"`
	}
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid resume request: "+err.Error())
		return
	}
	snapshot, err := u.downloads.Resume(r.Context(), request.ID, request.InterfaceIndices)
	if err != nil {
		writeJSONError(w, http.StatusConflict, userFacingDownloadError(err))
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(snapshot)
}

func (u *UIServer) handleRefreshDownloadAddress(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
		return
	}
	if u.downloads == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "download manager is unavailable")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 64*1024)
	var request struct {
		ID               string `json:"id"`
		URL              string `json:"url"`
		InterfaceIndices []int  `json:"interfaceIndices"`
	}
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid refreshed address request: "+err.Error())
		return
	}
	snapshot, err := u.downloads.RefreshAddress(r.Context(), request.ID, request.URL, request.InterfaceIndices)
	if err != nil {
		writeJSONError(w, http.StatusConflict, userFacingDownloadError(err))
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(snapshot)
}

func (u *UIServer) handleDiscardDownload(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
		return
	}
	if u.downloads == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "download manager is unavailable")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 64*1024)
	var request struct {
		ID          string `json:"id"`
		DeleteFiles bool   `json:"deleteFiles"`
	}
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid discard request: "+err.Error())
		return
	}
	if err := u.downloads.Discard(request.ID, request.DeleteFiles); err != nil {
		writeJSONError(w, http.StatusConflict, err.Error())
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"success": true})
}

func (u *UIServer) handleDownloadAction(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
		return
	}
	if u.downloads == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "download manager is unavailable")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 64*1024)
	var request struct {
		ID          string `json:"id"`
		Action      string `json:"action"`
		Destination string `json:"destination,omitempty"`
	}
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid download action: "+err.Error())
		return
	}
	var result any = map[string]any{"success": true}
	var err error
	switch request.Action {
	case "open":
		err = u.downloads.Open(request.ID)
	case "open-folder":
		err = u.downloads.OpenFolder(request.ID)
	case "move":
		result, err = u.downloads.Move(request.ID, request.Destination)
	default:
		writeJSONError(w, http.StatusBadRequest, "unsupported download action")
		return
	}
	if err != nil {
		writeJSONError(w, http.StatusConflict, err.Error())
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(result)
}

func (u *UIServer) handleSelectTransferFolder(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
		return
	}
	path, err := selectTransferDirectory()
	if err != nil {
		writeJSONError(w, http.StatusConflict, err.Error())
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]string{"path": path})
}
