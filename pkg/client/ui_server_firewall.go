package client

import (
	"encoding/json"
	"net/http"
	"runtime"
)

func (u *UIServer) handleFirewallSetup(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
		return
	}
	if runtime.GOOS != "windows" {
		writeJSONError(w, http.StatusNotImplemented, "Windows Firewall setup is available on Windows only")
		return
	}
	status, err := RequestWindowsFirewallSetup()
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"success": true, "status": status})
}
