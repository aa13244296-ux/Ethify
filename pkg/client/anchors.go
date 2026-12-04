package client

import (
	"strings"

	"github.com/aa13244296-ux/ethify/pkg/profiles"
)

type telemetryAnchor struct {
	id      string
	label   string
	probeID byte
	keys    []string
}

var telemetryAnchors = []telemetryAnchor{
	{"sg", "Singapore", 1, []string{"singapore", "asia-sg", "sg-"}},
	{"jp", "Tokyo", 2, []string{"tokyo", "japan", "asia-jp"}},
	{"kr", "Seoul", 3, []string{"seoul", "korea", "asia-kr"}},
	{"hk", "Hong Kong", 4, []string{"hong kong", "hongkong", "asia-hk"}},
	{"in", "Mumbai", 5, []string{"mumbai", "india", "asia-mumbai"}},
	{"au", "Sydney", 6, []string{"sydney", "oceania", "oc-"}},
	{"us-east", "US East", 7, []string{"us-east", "virginia", "chicago", "na-us-east", "na-chicago"}},
	{"us-west", "US West", 8, []string{"us-west", "california", "na-us-west"}},
	{"eu", "Frankfurt", 9, []string{"frankfurt", "stockholm", "europe", "eu-"}},
	{"sa", "Sao Paulo", 10, []string{"sao paulo", "são paulo", "brazil", "south america", "sa-"}},
	{"af", "Johannesburg", 11, []string{"johannesburg", "africa", "af-"}},
	{"eu-west", "Paris", 12, []string{"paris", "france", "eu-west"}},
	{"uk", "London", 13, []string{"london", "england", "united kingdom"}},
	{"me", "Middle East", 14, []string{"bahrain", "middle east", "dubai", "uae", "me-"}},
	{"jp-west", "Osaka", 15, []string{"osaka", "japan-west", "kansai"}},
}

func matchTelemetryAnchor(regionID, regionName string) (telemetryAnchor, bool) {
	haystack := strings.ToLower(regionID + " " + regionName)
	for _, anchor := range telemetryAnchors {
		for _, key := range anchor.keys {
			if strings.Contains(haystack, key) {
				return anchor, true
			}
		}
	}
	return telemetryAnchor{}, false
}

// anchorProbeIDForRegion maps a game/region selection to the shared anchor
// allowlist id (protocol.AnchorProbeTargets), or 0 when the region has no
// anchor. It is used by both the dashboard handlers and the engine's standby
// pre-measurement.
func anchorProbeIDForRegion(pm *profiles.Manager, gameID, regionID string) byte {
	if pm == nil || gameID == "" || regionID == "" {
		return 0
	}
	game, ok := pm.FindGameByID(gameID)
	if !ok {
		return 0
	}
	regionName := ""
	for _, region := range game.Regions {
		if strings.EqualFold(region.ID, regionID) {
			regionName = region.Name
			break
		}
	}
	if regionName == "" {
		return 0
	}
	if anchor, ok := matchTelemetryAnchor(regionID, regionName); ok {
		return anchor.probeID
	}
	return 0
}
