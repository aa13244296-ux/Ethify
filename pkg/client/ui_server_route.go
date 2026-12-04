package client

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"strings"
	"time"
)

type routeHop struct {
	ID       string  `json:"id"`
	Label    string  `json:"label"`
	Target   string  `json:"target,omitempty"`
	RTTMs    float64 `json:"rttMs,omitempty"`
	Samples  int     `json:"samples,omitempty"`
	Measured bool    `json:"measured"`
	Reason   string  `json:"reason,omitempty"`
	Note     string  `json:"note,omitempty"`
}

// handleRouteDetail reports only locally measurable route segments. It does
// not probe or imply a route through a remote node or game server.
func (u *UIServer) handleRouteDetail(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")

	gameID := strings.TrimSpace(r.URL.Query().Get("gameId"))
	regionID := strings.TrimSpace(r.URL.Query().Get("regionId"))
	regionName := ""
	if gameID != "" {
		if regionID == "" {
			writeJSONError(w, http.StatusBadRequest, "regionId is required when gameId is set")
			return
		}
		if u.profileMgr == nil {
			writeJSONError(w, http.StatusServiceUnavailable, "game profiles are unavailable")
			return
		}
		game, ok := u.profileMgr.FindGameByID(gameID)
		if !ok {
			writeJSONError(w, http.StatusBadRequest, "unknown gameId")
			return
		}
		for _, region := range game.Regions {
			if strings.EqualFold(region.ID, regionID) {
				regionName = region.Name
				break
			}
		}
		if regionName == "" {
			writeJSONError(w, http.StatusBadRequest, "unknown regionId for this game")
			return
		}
	}

	hops := []routeHop{{
		ID:       "pc",
		Label:    "This PC",
		Target:   "127.0.0.1",
		Measured: true,
		Note:     "traffic origin",
	}}

	gatewayHop := routeHop{ID: "gateway", Label: "Local gateway"}
	if gateway := detectDefaultGateway(); gateway != "" {
		gatewayHop.Target = gateway
		ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
		rtts, _ := probeTCPGateway(ctx, net.JoinHostPort(gateway, "80"), 2)
		cancel()
		if len(rtts) > 0 {
			gatewayHop.RTTMs = roundTo(calculateMedian(rtts), 1)
			gatewayHop.Samples = len(rtts)
			gatewayHop.Measured = true
			gatewayHop.Note = "TCP connect to port 80"
		} else {
			gatewayHop.Reason = "gateway did not answer a TCP connect on port 80"
		}
	} else {
		gatewayHop.Reason = "default gateway could not be detected"
	}
	hops = append(hops, gatewayHop, routeHop{
		ID:     "game-server",
		Label:  "Game server",
		Target: regionName,
		Reason: "this local router does not probe game servers",
	})

	_ = json.NewEncoder(w).Encode(map[string]any{
		"measuredAt": time.Now().UTC().Format(time.RFC3339),
		"gameId":     gameID,
		"regionId":   regionID,
		"regionName": regionName,
		"hops":       hops,
		"notes":      []string{"Only the local gateway is probed; remote routing and game-server latency are not measured."},
	})
}
