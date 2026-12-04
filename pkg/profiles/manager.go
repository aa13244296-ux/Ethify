package profiles

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/aa13244296-ux/ethify/pkg/relaytypes"
)

//go:embed embedded/profiles.json
var defaultProfilesJSON []byte

//go:embed embedded/relays.json
var defaultRelaysJSON []byte

// Manager manages game profiles.
type Manager struct {
	mu      sync.RWMutex
	catalog ProfileCatalog
	relays  []relaytypes.Endpoint
	path    string
}

type profileFile struct {
	ProfileCatalog
	Relays []relaytypes.Endpoint `json:"relays"`
}

// NewManager loads the profile catalog from a file or falls back to the embedded default catalog.
func NewManager(filePath string) (*Manager, error) {
	m := &Manager{
		path: filePath,
	}

	loadedFromDisk := false
	if filePath != "" {
		if data, err := os.ReadFile(filePath); err == nil {
			var file profileFile
			if err := json.Unmarshal(data, &file); err == nil {
				m.catalog = file.ProfileCatalog
				m.relays = file.Relays
				loadedFromDisk = true
			}
		}
	}

	// If not loaded from disk or empty file path, populate with embedded default catalog
	if !loadedFromDisk {
		if err := json.Unmarshal(defaultProfilesJSON, &m.catalog); err != nil {
			m.catalog = ProfileCatalog{
				SchemaVersion: 1,
				Games:         []GameDefinition{},
			}
		}
	}

	if len(m.relays) == 0 && filePath != "" {
		relaysPath := filepath.Join(filepath.Dir(filePath), "relays.json")
		if data, err := os.ReadFile(relaysPath); err == nil {
			_ = json.Unmarshal(data, &m.relays)
		}
	}
	if len(m.relays) == 0 && len(defaultRelaysJSON) > 0 {
		_ = json.Unmarshal(defaultRelaysJSON, &m.relays)
	}

	return m, nil
}

// Catalog returns a copy of the loaded catalog.
func (m *Manager) Catalog() ProfileCatalog {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.catalog
}

func (m *Manager) Relays() []relaytypes.Endpoint {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return append([]relaytypes.Endpoint(nil), m.relays...)
}

func (m *Manager) findGameByIDLocked(id string) (*GameDefinition, bool) {
	for _, g := range m.catalog.Games {
		if strings.EqualFold(g.ID, id) {
			copied := g
			return &copied, true
		}
	}
	return nil, false
}

// FindGameByID looks up a game by ID.
func (m *Manager) FindGameByID(id string) (*GameDefinition, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.findGameByIDLocked(id)
}

// FindGameByProcess matches a running executable name against registered game processes.
func (m *Manager) FindGameByProcess(procName string) (*GameDefinition, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()

	procLower := strings.ToLower(strings.TrimSpace(procName))
	for _, g := range m.catalog.Games {
		for _, p := range g.ProcessNames {
			if strings.ToLower(p) == procLower {
				copied := g
				return &copied, true
			}
		}
	}
	return nil, false
}

// GetRegionCIDRs returns verified CIDRs for a specific game and region.
func (m *Manager) GetRegionCIDRs(gameID, regionID string) ([]string, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()

	game, ok := m.findGameByIDLocked(gameID)
	if !ok {
		return nil, fmt.Errorf("game %q not found", gameID)
	}

	for _, reg := range game.Regions {
		if strings.EqualFold(reg.ID, regionID) {
			valid := make([]string, 0, len(reg.CIDRs))
			for _, cidr := range reg.CIDRs {
				if _, err := netip.ParsePrefix(cidr); err == nil {
					valid = append(valid, cidr)
				}
			}
			return valid, nil
		}
	}

	return nil, fmt.Errorf("region %q not found for game %q", regionID, gameID)
}

// AddGame adds or updates a game definition.
func (m *Manager) AddGame(game GameDefinition) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	for i, existing := range m.catalog.Games {
		if strings.EqualFold(existing.ID, game.ID) {
			m.catalog.Games[i] = game
			return m.saveLocked()
		}
	}

	m.catalog.Games = append(m.catalog.Games, game)
	return m.saveLocked()
}

func (m *Manager) AddRelay(relay relaytypes.Endpoint) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	for i, existing := range m.relays {
		if strings.EqualFold(existing.ID, relay.ID) {
			m.relays[i] = relay
			return m.saveLocked()
		}
	}
	m.relays = append(m.relays, relay)
	return m.saveLocked()
}

func (m *Manager) saveLocked() error {
	if m.path == "" {
		return nil
	}
	data, err := json.MarshalIndent(m.catalog, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(m.path, data, 0644)
}
