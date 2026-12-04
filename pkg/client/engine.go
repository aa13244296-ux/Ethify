package client

import (
	"context"
	"encoding/binary"
	"fmt"
	"log"
	"math"
	"net"
	"net/netip"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/aa13244296-ux/ethify/pkg/profiles"
	"github.com/aa13244296-ux/ethify/pkg/protocol"
	"github.com/aa13244296-ux/ethify/pkg/relaytypes"
)

// TunnelState represents the operational status of the tunnel.
type TunnelState string

const (
	StateDisconnected  TunnelState = "disconnected"
	StateConnecting    TunnelState = "connecting"
	StateConnected     TunnelState = "connected"
	StateDisconnecting TunnelState = "disconnecting"
	StateError         TunnelState = "error"
)

// TunnelStats holds real-time telemetry.
type TunnelStats struct {
	State            TunnelState    `json:"state"`
	RelayAddr        string         `json:"relayAddr"`
	ClientIP         string         `json:"clientIP"`
	GatewayIP        string         `json:"gatewayIP"`
	PingMs           int64          `json:"pingMs"`
	BytesUp          uint64         `json:"bytesUp"`
	BytesDown        uint64         `json:"bytesDown"`
	UpRateBps        int64          `json:"upRateBps"`
	DownRateBps      int64          `json:"downRateBps"`
	ActiveGame       string         `json:"activeGame"`
	ActiveRegion     string         `json:"activeRegion"`
	ActiveRelayID    string         `json:"activeRelayId,omitempty"`
	ActiveRelayName  string         `json:"activeRelayName,omitempty"`
	AutoFailover     bool           `json:"autoFailover"`
	LastFailover     *FailoverEvent `json:"lastFailover,omitempty"`
	RouteCount       int            `json:"routeCount"`
	GameRunning      bool           `json:"gameRunning"`
	FECActive        bool           `json:"fecActive"`
	FECRatio         string         `json:"fecRatio"`
	PacketsRecovered uint64         `json:"packetsRecovered"`
	FECParitySent    uint64         `json:"fecParitySent"`
	FECParityRecv    uint64         `json:"fecParityRecv"`
	SmartL4Filter    bool           `json:"smartL4Filter"`
	PacketLoss       float64        `json:"packetLoss"`
	PacketLossPct    float64        `json:"packetLossPct"`
	DriverMode       string         `json:"driverMode,omitempty"`
	LastError        string         `json:"lastError,omitempty"`

	// Peer routing: opt-in /32 routes for the public IPs the detected game
	// process actually talks to, read from the OS socket tables.
	PeerRouting    bool     `json:"peerRouting"`
	PeerRouteCount int      `json:"peerRouteCount"`
	PeerRouteIPs   []string `json:"peerRoutes,omitempty"`

	// FullTunnel sends all IPv4 traffic through the relay (opt-in).
	FullTunnel bool `json:"fullTunnel"`

	MultipathActive bool     `json:"multipathActive"`
	MultipathPaths  []string `json:"multipathPaths,omitempty"`

	// Failovers counts successful relay handovers in the current session.
	Failovers int `json:"failovers"`

	// Pre-measured standby relay used for instant failover.
	StandbyRelayID   string  `json:"standbyRelayId,omitempty"`
	StandbyRelayName string  `json:"standbyRelayName,omitempty"`
	StandbyRttMs     float64 `json:"standbyRttMs,omitempty"`
	StandbyTotalMs   float64 `json:"standbyTotalMs,omitempty"`
	StandbyAgeSec    int     `json:"standbyAgeSec,omitempty"`

	// Dual-path redundancy (Redundant-lite Phase 2), opt-in. Nil when the
	// user never touched the toggle.
	DualPath *DualPathStatus `json:"dualPath,omitempty"`
}

// Engine orchestrates the client VPN tunnel and routing lifecycle.
type Engine struct {
	mu        sync.Mutex
	state     TunnelState
	clientID  uint64
	sessionID uint64
	clientIP  netip.Addr
	gatewayIP netip.Addr
	mtu       int

	relayAddr       netip.AddrPort
	relayIP         netip.Addr
	psk             []byte
	udpConn         *net.UDPConn
	wintun          *WintunAdapter
	driverMode      string
	routeManager    *RouteManager
	profileMgr      *profiles.Manager
	watcher         *ProcessWatcher
	crypto          *protocol.SessionCrypto
	failoverCtrl    *FailoverController
	activeRelayID   string
	activeRelayName string
	baselinePingMs  float64

	activeGame   string
	activeRegion string
	gameCIDRs    []string
	isGameActive bool

	cancelCtx  context.Context
	cancelFunc context.CancelFunc
	wg         sync.WaitGroup

	bytesUp             atomic.Uint64
	bytesDown           atomic.Uint64
	pingMs              atomic.Int64
	upRate              atomic.Int64
	downRate            atomic.Int64
	lastPong            atomic.Int64 // Unix nanoseconds of the last authenticated Pong
	lastErr             atomic.Pointer[string]
	autoFailoverEnabled atomic.Bool
	lastFailover        atomic.Pointer[FailoverEvent]
	failoverCount       atomic.Int64

	fecEncoder       *protocol.FECEncoder
	fecDecoder       *protocol.FECDecoder
	fecController    *protocol.AdaptiveFECController
	fecEnabled       atomic.Bool
	packetsRecovered atomic.Uint64
	lastRecoveryAt   atomic.Int64 // Unix nanoseconds of the last FEC recovery
	fecParitySent    atomic.Uint64
	fecParityRecv    atomic.Uint64
	l4FilterEnabled  atomic.Bool
	lossPctBits      atomic.Uint64

	peerRoutingEnabled atomic.Bool
	fullTunnelEnabled  atomic.Bool
	peerMu             sync.Mutex
	peerRoutes         map[string]time.Time // peer IP -> last time it was observed
	peerLoopCancel     context.CancelFunc

	standbyMu      sync.Mutex
	standby        *ProbeResult // pre-measured alternative relay
	standbyAt      time.Time    // when the standby was last measured
	standbyTriedAt time.Time    // when a standby refresh was last attempted

	// Dual-path (Redundant-lite Phase 2) state; see engine_dual.go.
	dualEnabled        atomic.Bool            // user intent
	dualActive         atomic.Bool            // standby session live
	dualReason         atomic.Pointer[string] // why it is inactive (honest)
	dualRetryAt        atomic.Int64           // unix nano of the last activation retry
	dualLastPong       atomic.Int64           // unix nano of the last standby pong
	dualMu             sync.Mutex
	groupID            [16]byte
	dualStandbyAddr    netip.AddrPort
	dualStandbyConn    *net.UDPConn
	dualStandbyCrypto  *protocol.SessionCrypto
	dualStandbySession uint64
	dualStandbyID      string
	dualStandbyName    string
	dualSender         *dualSender
	dualCancel         context.CancelFunc

	multipath *multipathState

	anchorProbeMu   sync.Mutex
	anchorProbeWait map[uint32]chan anchorProbeResult
	anchorProbeSeq  atomic.Uint32
}

// anchorProbeResult is a relay-measured anchor RTT.
type anchorProbeResult struct {
	rttMs   float64
	lossPct float64
}

// NewEngine initializes the Splixo client engine.
func NewEngine(pm *profiles.Manager) (*Engine, error) {
	clientID, err := protocol.RandomUint64()
	if err != nil {
		return nil, err
	}

	e := &Engine{
		state:           StateDisconnected,
		clientID:        clientID,
		routeManager:    NewRouteManager(),
		profileMgr:      pm,
		failoverCtrl:    NewFailoverController(DefaultFailoverConfig()),
		fecEncoder:      protocol.NewFECEncoder(protocol.DefaultFECEncoderConfig()),
		fecDecoder:      protocol.NewFECDecoder(128),
		fecController:   protocol.NewAdaptiveFECController(),
		peerRoutes:      make(map[string]time.Time),
		anchorProbeWait: make(map[uint32]chan anchorProbeResult),
		multipath:       &multipathState{},
	}
	e.autoFailoverEnabled.Store(true)
	e.fecEnabled.Store(true)
	e.l4FilterEnabled.Store(true)
	return e, nil
}

// Stats returns a snapshot of current telemetry.
func (e *Engine) Stats() TunnelStats {
	e.mu.Lock()
	defer e.mu.Unlock()

	var lastErrStr string
	if ptr := e.lastErr.Load(); ptr != nil {
		lastErrStr = *ptr
	}

	_, _, multipathActive := e.multipathSnapshot()
	fecActive := e.fecEnabled.Load() && !multipathActive
	fecRatio := "Off"
	if fecActive && e.fecEncoder != nil {
		if bs := e.fecEncoder.BlockSize(); bs > 0 {
			fecRatio = fmt.Sprintf("%d:1", bs)
		} else {
			fecRatio = "Standby"
		}
	}

	loss := math.Float64frombits(e.lossPctBits.Load())
	peerIPs := e.peerRouteIPs()
	multipathAddresses := e.multipathAddressesSnapshot()

	e.standbyMu.Lock()
	var standbyID, standbyName string
	var standbyRTT, standbyTotal float64
	standbyAge := 0
	if e.standby != nil && !e.standbyAt.IsZero() {
		standbyID = e.standby.RelayID
		standbyName = e.standby.Name
		standbyRTT = e.standby.RTTMedianMs
		standbyTotal = e.standby.TotalEstimateMs
		standbyAge = int(time.Since(e.standbyAt).Seconds())
	}
	e.standbyMu.Unlock()

	return TunnelStats{
		State:            e.state,
		RelayAddr:        e.relayAddr.String(),
		ClientIP:         e.clientIP.String(),
		GatewayIP:        e.gatewayIP.String(),
		PingMs:           e.pingMs.Load(),
		BytesUp:          e.bytesUp.Load(),
		BytesDown:        e.bytesDown.Load(),
		UpRateBps:        e.upRate.Load(),
		DownRateBps:      e.downRate.Load(),
		ActiveGame:       e.activeGame,
		ActiveRegion:     e.activeRegion,
		ActiveRelayID:    e.activeRelayID,
		ActiveRelayName:  e.activeRelayName,
		AutoFailover:     e.autoFailoverEnabled.Load(),
		LastFailover:     e.lastFailover.Load(),
		RouteCount:       e.routeManager.ActiveRouteCount(),
		GameRunning:      e.isGameActive,
		FECActive:        fecActive,
		FECRatio:         fecRatio,
		PacketsRecovered: e.packetsRecovered.Load(),
		FECParitySent:    e.fecParitySent.Load(),
		FECParityRecv:    e.fecParityRecv.Load(),
		SmartL4Filter:    e.l4FilterEnabled.Load(),
		PacketLoss:       loss,
		PacketLossPct:    loss,
		DriverMode:       e.driverMode,
		LastError:        lastErrStr,
		PeerRouting:      e.peerRoutingEnabled.Load(),
		PeerRouteCount:   len(peerIPs),
		PeerRouteIPs:     peerIPs,
		FullTunnel:       e.fullTunnelEnabled.Load(),
		MultipathActive:  multipathActive,
		MultipathPaths:   multipathAddresses,
		Failovers:        int(e.failoverCount.Load()),
		StandbyRelayID:   standbyID,
		StandbyRelayName: standbyName,
		StandbyRttMs:     standbyRTT,
		StandbyTotalMs:   standbyTotal,
		StandbyAgeSec:    standbyAge,
		DualPath:         e.dualStatusSnapshot(),
	}
}

const (
	peerRouteInterval = 5 * time.Second
	peerRouteTTL      = 3 * time.Minute
	maxPeerRoutes     = 64
)

// SetPeerRouting enables or disables /32 routing for the public peers a
// running game process is observed talking to. Disabling removes them at once.
func (e *Engine) SetPeerRouting(enabled bool) {
	e.peerRoutingEnabled.Store(enabled)
	if !enabled {
		e.stopPeerRouting()
		return
	}

	e.mu.Lock()
	connected := e.state == StateConnected
	e.mu.Unlock()
	if connected {
		e.startPeerRouting()
	}
}

// PeerRoutingEnabled reports whether observed-peer routing is on.
func (e *Engine) PeerRoutingEnabled() bool {
	return e.peerRoutingEnabled.Load()
}

// SetFullTunnel enables or disables routing all IPv4 traffic through the relay.
// While disconnected it only stores the preference; the routes are installed
// on connect, and removed immediately when switched off during a session.
func (e *Engine) SetFullTunnel(enabled bool) {
	e.fullTunnelEnabled.Store(enabled)

	e.mu.Lock()
	connected := e.state == StateConnected
	e.mu.Unlock()
	if !connected {
		return
	}
	if enabled {
		e.routeManager.InstallFullTunnel()
	} else {
		e.routeManager.RemoveFullTunnel()
	}
}

// FullTunnelEnabled reports whether full-tunnel routing is on.
func (e *Engine) FullTunnelEnabled() bool {
	return e.fullTunnelEnabled.Load()
}

// ActivePeerRoutes returns the currently routed peer IPs, sorted.
func (e *Engine) ActivePeerRoutes() []string {
	return e.peerRouteIPs()
}

func (e *Engine) peerRouteIPs() []string {
	e.peerMu.Lock()
	defer e.peerMu.Unlock()
	ips := make([]string, 0, len(e.peerRoutes))
	for ip := range e.peerRoutes {
		ips = append(ips, ip)
	}
	sort.Strings(ips)
	return ips
}

func (e *Engine) startPeerRouting() {
	if !e.peerRoutingEnabled.Load() {
		return
	}

	e.peerMu.Lock()
	if e.peerLoopCancel != nil {
		e.peerMu.Unlock()
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	e.peerLoopCancel = cancel
	e.peerMu.Unlock()

	go func() {
		ticker := time.NewTicker(peerRouteInterval)
		defer ticker.Stop()

		e.syncPeerRoutes()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				e.syncPeerRoutes()
			}
		}
	}()
}

func (e *Engine) stopPeerRouting() {
	e.peerMu.Lock()
	cancel := e.peerLoopCancel
	e.peerLoopCancel = nil
	stale := make([]string, 0, len(e.peerRoutes))
	for ip := range e.peerRoutes {
		stale = append(stale, ip)
	}
	e.peerRoutes = make(map[string]time.Time)
	e.peerMu.Unlock()

	if cancel != nil {
		cancel()
	}
	if len(stale) > 0 {
		e.routeManager.RemovePeerRoutes(stale)
	}
}

// syncPeerRoutes reads the running game process's sockets and keeps a /32
// route installed for every public peer it is talking to. Peers that have not
// been seen for peerRouteTTL are removed again.
func (e *Engine) syncPeerRoutes() {
	if !e.peerRoutingEnabled.Load() {
		return
	}

	e.mu.Lock()
	connected := e.state == StateConnected
	var pid int
	if e.watcher != nil {
		pid = e.watcher.ActivePID()
	}
	e.mu.Unlock()
	if !connected || pid <= 0 {
		return
	}

	conns, supported := scanProcessConnections(pid)
	if !supported {
		return
	}
	observed := filterPublicPeerIPs(conns)

	now := time.Now()
	var added, removed []string

	e.peerMu.Lock()
	for _, ip := range observed {
		if _, exists := e.peerRoutes[ip]; exists {
			e.peerRoutes[ip] = now
			continue
		}
		if len(e.peerRoutes) >= maxPeerRoutes {
			continue
		}
		e.peerRoutes[ip] = now
		added = append(added, ip)
	}
	for ip, lastSeen := range e.peerRoutes {
		if now.Sub(lastSeen) > peerRouteTTL {
			delete(e.peerRoutes, ip)
			removed = append(removed, ip)
		}
	}
	e.peerMu.Unlock()

	if len(added) > 0 {
		log.Printf("[Engine] Peer routing: adding %d observed peer route(s)", len(added))
		e.routeManager.AddPeerRoutes(added)
	}
	if len(removed) > 0 {
		log.Printf("[Engine] Peer routing: removing %d stale peer route(s)", len(removed))
		e.routeManager.RemovePeerRoutes(removed)
	}
}

const (
	standbyRefreshInterval = 20 * time.Second
	standbyMaxAge          = 45 * time.Second
)

// selectStandbyResult picks the best pre-measured alternative relay: reachable,
// not unstable, and not the relay currently in use.
func selectStandbyResult(results []ProbeResult, activeEndpoint string) (ProbeResult, bool) {
	for _, result := range results {
		if !result.Reachable || result.Unstable {
			continue
		}
		if strings.EqualFold(result.Endpoint, activeEndpoint) {
			continue
		}
		return result, true
	}
	return ProbeResult{}, false
}

// maybeRefreshStandby keeps one alternative relay pre-measured while connected
// so a degradation never has to wait for a sweep at the worst moment.
func (e *Engine) maybeRefreshStandby(ctx context.Context, prober *Prober, activeRelayID, activeEndpoint string) {
	if e.profileMgr == nil {
		return
	}

	e.standbyMu.Lock()
	tried := e.standbyTriedAt
	e.standbyMu.Unlock()
	if !tried.IsZero() && time.Since(tried) < standbyRefreshInterval {
		return
	}

	allRelays := e.profileMgr.Relays()
	if len(allRelays) <= 1 {
		return
	}

	candidates := make([]relaytypes.Endpoint, 0, 3)
	for _, relay := range allRelays {
		if relay.ID == activeRelayID || relay.Endpoint == activeEndpoint {
			continue
		}
		candidates = append(candidates, relay)
		if len(candidates) >= 3 {
			break
		}
	}
	if len(candidates) == 0 {
		return
	}

	e.mu.Lock()
	gameID, regionID := e.activeGame, e.activeRegion
	e.mu.Unlock()
	anchorID := anchorProbeIDForRegion(e.profileMgr, gameID, regionID)

	probeCtx, cancel := context.WithTimeout(ctx, 6*time.Second)
	results := prober.ProbeAllWithAnchor(probeCtx, candidates, 3, anchorID)
	cancel()

	best, ok := selectStandbyResult(results, activeEndpoint)
	e.standbyMu.Lock()
	e.standbyTriedAt = time.Now()
	if ok {
		bestCopy := best
		e.standby = &bestCopy
		e.standbyAt = time.Now()
	}
	e.standbyMu.Unlock()
}

// freshStandby returns the pre-measured alternative relay when it is recent.
func (e *Engine) freshStandby() (*ProbeResult, bool) {
	e.standbyMu.Lock()
	defer e.standbyMu.Unlock()
	if e.standby == nil || e.standbyAt.IsZero() || time.Since(e.standbyAt) > standbyMaxAge {
		return nil, false
	}
	copyResult := *e.standby
	return &copyResult, true
}

func (e *Engine) clearStandby() {
	e.standbyMu.Lock()
	e.standby = nil
	e.standbyAt = time.Time{}
	e.standbyMu.Unlock()
}

// deliverAnchorProbe hands a relay-measured anchor RTT to the waiting caller.
func (e *Engine) deliverAnchorProbe(seq uint32, rttUs uint32, lossPct uint8) {
	e.anchorProbeMu.Lock()
	ch := e.anchorProbeWait[seq]
	delete(e.anchorProbeWait, seq)
	e.anchorProbeMu.Unlock()

	if ch == nil {
		return
	}
	select {
	case ch <- anchorProbeResult{rttMs: float64(rttUs) / 1000.0, lossPct: float64(lossPct)}:
	default:
	}
}

// ProbeAnchorViaRelay asks the connected relay to measure its own RTT to one
// allowlisted anchor. The relay only accepts ids from
// protocol.AnchorProbeTargets, so neither side can probe arbitrary hosts.
func (e *Engine) ProbeAnchorViaRelay(ctx context.Context, anchorID byte) (float64, float64, error) {
	if _, ok := protocol.AnchorProbeTargets[anchorID]; !ok {
		return 0, 0, fmt.Errorf("unknown anchor id %d", anchorID)
	}

	e.mu.Lock()
	connected := e.state == StateConnected
	crypto := e.crypto
	conn := e.udpConn
	relay := e.relayAddr
	sessionID := e.sessionID
	e.mu.Unlock()

	if !connected || crypto == nil || conn == nil {
		return 0, 0, fmt.Errorf("tunnel is not connected")
	}

	seq := e.anchorProbeSeq.Add(1)
	ch := make(chan anchorProbeResult, 1)

	e.anchorProbeMu.Lock()
	e.anchorProbeWait[seq] = ch
	e.anchorProbeMu.Unlock()
	defer func() {
		e.anchorProbeMu.Lock()
		delete(e.anchorProbeWait, seq)
		e.anchorProbeMu.Unlock()
	}()

	buf := make([]byte, protocol.SecureHeaderLen+8+protocol.TagLen)
	packet := crypto.EncodeAnchorProbe(buf, sessionID, protocol.EncodeAnchorProbeRequest(seq, anchorID))
	if _, err := conn.WriteToUDPAddrPort(packet, relay); err != nil {
		return 0, 0, err
	}

	select {
	case <-ctx.Done():
		return 0, 0, ctx.Err()
	case result := <-ch:
		return result.rttMs, result.lossPct, nil
	}
}

// Connect initiates connection to the relay and configures adapter & routing.
func (e *Engine) Connect(relayEndpoint string, psk []byte, gameID, regionID string, forceRoutesNow bool) error {
	return e.ConnectWithNetworks(relayEndpoint, psk, gameID, regionID, forceRoutesNow, nil)
}

// ConnectWithNetworks optionally bonds the tunnel across explicitly selected
// local IPv4 adapter addresses. If bonding is requested, all paths must
// authenticate to the same multipath-capable relay and share one tunnel IP.
func (e *Engine) ConnectWithNetworks(relayEndpoint string, psk []byte, gameID, regionID string, forceRoutesNow bool, networkAddresses []string) error {
	recordErr := func(err error) error {
		if err != nil {
			errStr := err.Error()
			e.lastErr.Store(&errStr)
		}
		return err
	}

	var err error
	var selectedAddresses []netip.Addr
	var selectedInterfaceIndices []int
	if len(networkAddresses) > 0 {
		selectedAddresses, err = validateMultipathAddresses(networkAddresses)
		if err != nil {
			return recordErr(err)
		}
		available, listErr := ListDownloadNetworks()
		if listErr != nil {
			return recordErr(listErr)
		}
		availableAddresses := make(map[netip.Addr]int, len(available))
		for _, network := range available {
			address, parseErr := netip.ParseAddr(network.Address)
			if parseErr == nil {
				availableAddresses[address] = network.InterfaceIndex
			}
		}
		for _, address := range selectedAddresses {
			index, found := availableAddresses[address]
			if !found {
				return recordErr(fmt.Errorf("selected network address %s is no longer active", address))
			}
			selectedInterfaceIndices = append(selectedInterfaceIndices, index)
		}
	}

	e.mu.Lock()
	if e.state != StateDisconnected && e.state != StateError {
		e.mu.Unlock()
		return recordErr(fmt.Errorf("cannot connect in state %s", e.state))
	}
	e.state = StateConnecting
	e.mu.Unlock()

	// A game connect is only meaningful when its server region resolves to at
	// least one verified CIDR. Refuse early instead of reporting a connected
	// tunnel that would carry no game traffic.
	var cidrs []string
	if gameID != "" {
		if regionID == "" {
			e.resetState()
			return recordErr(fmt.Errorf("game %q requires a server region", gameID))
		}
		if e.profileMgr == nil {
			e.resetState()
			return recordErr(fmt.Errorf("game profiles are unavailable"))
		}
		resolved, err := e.profileMgr.GetRegionCIDRs(gameID, regionID)
		if err != nil {
			e.resetState()
			return recordErr(err)
		}
		if len(resolved) == 0 {
			e.resetState()
			return recordErr(fmt.Errorf("region %q for game %q has no verified CIDRs", regionID, gameID))
		}
		cidrs = resolved
	}

	log.Printf("[Engine] Connecting to relay %s (Game: %s, Region: %s)...", relayEndpoint, gameID, regionID)

	isLocal := strings.HasPrefix(relayEndpoint, "127.0.0.1") || strings.HasPrefix(relayEndpoint, "localhost")
	if isLocal {
		_ = EnsureLocalRelayRunning(relayEndpoint, psk)
	}

	// 1. Resolve Relay endpoint
	udpAddr, err := net.ResolveUDPAddr("udp4", relayEndpoint)
	if err != nil {
		e.resetState()
		return recordErr(fmt.Errorf("resolve relay endpoint %s: %w", relayEndpoint, err))
	}
	relayAddrPort := udpAddr.AddrPort()
	relayIP := relayAddrPort.Addr()

	// 2. Open UDP socket
	var localUDP *net.UDPAddr
	if len(selectedAddresses) > 0 {
		localUDP = &net.UDPAddr{IP: net.IP(selectedAddresses[0].AsSlice())}
	}
	conn, err := net.ListenUDP("udp4", localUDP)
	if err != nil {
		e.resetState()
		return recordErr(fmt.Errorf("create udp socket: %w", err))
	}
	if len(selectedInterfaceIndices) > 0 {
		if err := bindUDPInterface(conn, selectedInterfaceIndices[0]); err != nil {
			_ = conn.Close()
			e.resetState()
			return recordErr(fmt.Errorf("bind primary tunnel path to interface %d: %w", selectedInterfaceIndices[0], err))
		}
	}
	_ = conn.SetReadBuffer(8 * 1024 * 1024)
	_ = conn.SetWriteBuffer(8 * 1024 * 1024)
	_ = ApplySocketQoS(conn)

	// 3. Handshake
	nonce, err := protocol.RandomUint64()
	if err != nil {
		_ = conn.Close()
		e.resetState()
		return recordErr(fmt.Errorf("generate handshake nonce: %w", err))
	}
	req := protocol.HandshakeRequest{
		Nonce:     nonce,
		Timestamp: time.Now().Unix(),
		ClientID:  e.clientID,
	}
	var groupID [protocol.DualGroupIDLen]byte
	var multipathGroupHash uint32
	var reqBuf []byte
	if len(selectedAddresses) > 1 {
		groupID, err = e.ensureGroupID()
		if err != nil {
			_ = conn.Close()
			e.resetState()
			return recordErr(err)
		}
		multipathGroupHash = protocol.GroupHash(psk, groupID[:])
		if multipathGroupHash == 0 {
			_ = conn.Close()
			e.resetState()
			return recordErr(fmt.Errorf("generated an invalid multipath group; reconnect to retry"))
		}
		reqBuf = protocol.EncodeHandshakeRequestDual(psk, req, groupID)
	} else {
		reqBuf = protocol.EncodeHandshakeRequest(psk, req)
	}

	// Retry handshake up to 3 times
	var resp *protocol.HandshakeResponse
	recvBuf := make([]byte, 256)

	for attempt := 1; attempt <= 3; attempt++ {
		_, _ = conn.WriteToUDP(reqBuf, udpAddr)
		_ = conn.SetReadDeadline(time.Now().Add(1000 * time.Millisecond))

		n, _, readErr := conn.ReadFromUDP(recvBuf)
		if readErr == nil {
			var decErr error
			var supportsMultipath bool
			resp, supportsMultipath, decErr = protocol.DecodeHandshakeResponseExt(psk, recvBuf[:n], nonce)
			if decErr == nil && resp.Status == protocol.StatusOK {
				if len(selectedAddresses) > 1 && !supportsMultipath {
					if cleanupCrypto, cryptoErr := protocol.NewClientCrypto(psk, nonce, resp.SessionID, e.clientID); cryptoErr == nil {
						packet := cleanupCrypto.EncodeDisconnect(
							make([]byte, protocol.SecureHeaderLen+protocol.TagLen), resp.SessionID)
						_, _ = conn.WriteToUDP(packet, udpAddr)
					}
					_ = conn.Close()
					e.resetState()
					return recordErr(fmt.Errorf("relay %s does not support multipath bonding", relayEndpoint))
				}
				break
			}
		}
		log.Printf("[Engine] Handshake attempt %d failed, retrying...", attempt)
	}

	_ = conn.SetReadDeadline(time.Time{})

	if resp == nil || resp.Status != protocol.StatusOK {
		_ = conn.Close()
		e.resetState()
		return recordErr(fmt.Errorf("handshake failed with relay %s (host unreachable or PSK mismatch)", relayEndpoint))
	}
	if len(selectedAddresses) > 1 && !resp.ClientIP.IsValid() {
		_ = conn.Close()
		e.resetState()
		return recordErr(fmt.Errorf("relay assigned an invalid tunnel IP for multipath"))
	}

	log.Printf("[Engine] Handshake OK: session=%016x assignedIP=%s gw=%s mtu=%d",
		resp.SessionID, resp.ClientIP, resp.GatewayIP, resp.MTU)

	// Phase P0.1: Initialize ChaCha20-Poly1305 AEAD session cipher
	clientCrypto, err := protocol.NewClientCrypto(psk, nonce, resp.SessionID, e.clientID)
	if err != nil {
		_ = conn.Close()
		e.resetState()
		return recordErr(fmt.Errorf("initialize session crypto: %w", err))
	}

	var multipath *multipathState
	if len(selectedAddresses) > 1 {
		multipath = &multipathState{
			groupID:        groupID,
			groupHash:      multipathGroupHash,
			localAddresses: make([]string, 0, len(selectedAddresses)),
		}
		for _, address := range selectedAddresses {
			multipath.localAddresses = append(multipath.localAddresses, address.String())
		}
		for i, localIP := range selectedAddresses[1:] {
			interfaceIndex := selectedInterfaceIndices[i+1]
			path, pathErr := openMultipathPath(
				relayEndpoint, psk, e.clientID, resp.ClientIP, groupID, localIP, interfaceIndex)
			if pathErr != nil {
				for _, opened := range multipath.paths {
					closeMultipathPath(opened)
				}
				if clientCrypto != nil {
					packet := clientCrypto.EncodeDisconnect(
						make([]byte, protocol.SecureHeaderLen+protocol.TagLen), resp.SessionID)
					_, _ = conn.WriteToUDP(packet, udpAddr)
				}
				_ = conn.Close()
				e.resetState()
				return recordErr(pathErr)
			}
			multipath.paths = append(multipath.paths, path)
			multipath.reconnectSpecs = append(multipath.reconnectSpecs, multipathReconnectSpec{
				localAddr:      localIP,
				interfaceIndex: interfaceIndex,
				relayEndpoint:  relayEndpoint,
				psk:            append([]byte(nil), psk...),
				clientID:       e.clientID,
				expectedIP:     resp.ClientIP,
				groupID:        groupID,
			})
		}
	}

	// 4. Create Virtual TUN adapter (WinTun on Windows, utun on macOS, /dev/net/tun on Linux)
	kernelName := "WinTun NDIS"
	switch runtime.GOOS {
	case "darwin":
		kernelName = "macOS utun"
	case "linux":
		kernelName = "Linux dev/net/tun"
	}
	driverMode := fmt.Sprintf("Kernel (%s)", kernelName)
	adapter, err := OpenOrCreateWintunAdapter("Ethify", "EthifyTunnel", "")
	if err != nil {
		log.Printf("[Engine] %s kernel adapter unavailable (%v). Activating Userspace Socket QoS Mode...", kernelName, err)
		driverMode = "Userspace QoS"
		adapter = nil
	} else {
		// 5. Configure Adapter IP & MTU
		if err := e.routeManager.ConfigureAdapter(adapter.InterfaceIndex(), resp.ClientIP, 24, int(resp.MTU)); err != nil {
			log.Printf("[Engine] Warning: adapter configuration: %v", err)
		}

		// 6. Pin Relay route to prevent routing loops
		if err := e.routeManager.PinRelayRoute(relayIP); err != nil {
			if adapter != nil {
				_ = adapter.Close()
			}
			return fmt.Errorf("relay route pin failed; refusing to start with loop protection disabled: %w", err)
		}
	}

	// 7. Game CIDRs were resolved and validated before the handshake.

	var relayID, relayName string
	if e.profileMgr != nil {
		for _, r := range e.profileMgr.Relays() {
			if r.Endpoint == relayEndpoint {
				relayID = r.ID
				relayName = r.Name
				break
			}
		}
	}
	if relayName == "" {
		if isLocal {
			relayName = "Local Accelerator"
		} else {
			relayName = relayEndpoint
		}
	}

	ctx, cancel := context.WithCancel(context.Background())

	e.mu.Lock()
	if e.state != StateConnecting {
		e.mu.Unlock()
		cancel()
		if adapter != nil {
			_ = adapter.Close()
		}
		for _, path := range multipath.paths {
			closeMultipathPath(path)
		}
		disconnect := clientCrypto.EncodeDisconnect(
			make([]byte, protocol.SecureHeaderLen+protocol.TagLen), resp.SessionID)
		_, _ = conn.WriteToUDP(disconnect, net.UDPAddrFromAddrPort(relayAddrPort))
		_ = conn.Close()
		e.routeManager.RemoveAll()
		return recordErr(fmt.Errorf("connection aborted: client disconnected"))
	}
	e.state = StateConnected
	e.sessionID = resp.SessionID
	e.clientIP = resp.ClientIP
	e.gatewayIP = resp.GatewayIP
	e.mtu = int(resp.MTU)
	e.relayAddr = relayAddrPort
	e.relayIP = relayIP
	e.psk = psk
	e.udpConn = conn
	e.wintun = adapter
	e.driverMode = driverMode
	e.crypto = clientCrypto
	e.multipath.mu.Lock()
	if multipath == nil {
		e.multipath.paths = nil
		e.multipath.localAddresses = nil
		e.multipath.groupID = [protocol.DualGroupIDLen]byte{}
		e.multipath.groupHash = 0
	} else {
		e.multipath.paths = multipath.paths
		e.multipath.localAddresses = multipath.localAddresses
		e.multipath.groupID = multipath.groupID
		e.multipath.groupHash = multipath.groupHash
	}
	e.multipath.nextPath.Store(0)
	e.multipath.nextSeq.Store(0)
	e.multipath.mu.Unlock()
	e.activeGame = gameID
	e.activeRegion = regionID
	e.activeRelayID = relayID
	e.activeRelayName = relayName
	e.baselinePingMs = 0
	e.gameCIDRs = cidrs
	e.cancelCtx = ctx
	e.cancelFunc = cancel
	e.lastPong.Store(time.Now().UnixNano())
	e.lastErr.Store(nil)
	if e.fecEncoder != nil {
		e.fecEncoder.Reset()
	}
	if e.fecDecoder != nil {
		e.fecDecoder.Reset()
	}
	e.packetsRecovered.Store(0)
	e.lastRecoveryAt.Store(0)
	e.fecParitySent.Store(0)
	e.fecParityRecv.Store(0)
	e.bytesUp.Store(0)
	e.bytesDown.Store(0)
	e.upRate.Store(0)
	e.downRate.Store(0)
	e.lossPctBits.Store(0)
	e.failoverCount.Store(0)
	e.mu.Unlock()
	e.failoverCtrl.ResetHistory()

	// If manual mode, install routes right away
	if forceRoutesNow && len(cidrs) > 0 {
		e.routeManager.InstallGameRoutes(cidrs)
	}
	if e.fullTunnelEnabled.Load() {
		e.routeManager.InstallFullTunnel()
	}

	// 8. Start I/O pumps
	e.wg.Add(6)
	go e.pumpWinTunToUDP(ctx)
	go e.pumpUDPToWinTun(ctx, conn)
	for _, path := range multipath.paths {
		e.wg.Add(1)
		go e.pumpUDPToWinTun(ctx, path.conn)
	}
	go e.loopKeepalive(ctx)
	go e.loopBitrateMeter(ctx)
	go e.loopFailoverMonitor(ctx)
	go e.loopFECFlush(ctx)

	// 9. Start Process Watcher
	if gameID != "" {
		if game, ok := e.profileMgr.FindGameByID(gameID); ok && len(game.ProcessNames) > 0 {
			e.watcher = NewProcessWatcher(game.ProcessNames)
			e.watcher.OnGameStarted = func(proc string) {
				log.Printf("[Engine] Game process %q started! Activating game routes...", proc)
				e.mu.Lock()
				e.isGameActive = true
				cList := e.gameCIDRs
				e.mu.Unlock()
				e.routeManager.InstallGameRoutes(cList)
				e.startPeerRouting()
			}
			e.watcher.OnGameStopped = func(proc string) {
				log.Printf("[Engine] Game process %q exited. Removing game routes...", proc)
				e.mu.Lock()
				e.isGameActive = false
				e.mu.Unlock()
				e.routeManager.RemoveGameRoutes()
				e.stopPeerRouting()
			}
			go e.watcher.Start(ctx, 2*time.Second)
		}
	}

	log.Printf("[Engine] Tunnel active and accelerating!")

	// Dual path activates after the primary session is fully up, so the
	// toggle's honest state reflects a real standby handshake.
	if e.dualEnabled.Load() {
		go e.SetDualPath(true)
	}
	return nil
}

// Disconnect stops the tunnel and cleans up all routes.
func (e *Engine) Disconnect() error {
	e.mu.Lock()
	if e.state != StateConnected && e.state != StateConnecting && e.state != StateError {
		e.mu.Unlock()
		return nil
	}
	e.state = StateDisconnecting
	cancel := e.cancelFunc
	sessID := e.sessionID
	conn := e.udpConn
	rAddr := e.relayAddr
	adapter := e.wintun
	crypto := e.crypto
	e.mu.Unlock()

	log.Printf("[Engine] Disconnecting tunnel...")

	// Tear the dual-path standby session down with the tunnel.
	e.deactivateDual("tunnel disconnected")

	// Send authenticated Disconnect message to relay
	if conn != nil && crypto != nil {
		discBuf := make([]byte, protocol.SecureHeaderLen+protocol.TagLen)
		sealedDisc := crypto.EncodeDisconnect(discBuf, sessID)
		udpTarget := net.UDPAddrFromAddrPort(rAddr)
		_, _ = conn.WriteToUDP(sealedDisc, udpTarget)
	}
	e.closeMultipathPaths()

	if cancel != nil {
		cancel()
	}

	// Clean up routes first while interface still exists
	e.stopPeerRouting()
	e.routeManager.RemoveAll()

	if adapter != nil {
		_ = adapter.Close()
	}
	if conn != nil {
		_ = conn.Close()
	}

	e.wg.Wait()

	e.mu.Lock()
	if e.state != StateError {
		e.state = StateDisconnected
	}
	e.isGameActive = false
	e.activeGame = ""
	e.activeRegion = ""
	e.activeRelayID = ""
	e.activeRelayName = ""
	e.pingMs.Store(0)
	e.bytesUp.Store(0)
	e.bytesDown.Store(0)
	e.upRate.Store(0)
	e.downRate.Store(0)
	e.lossPctBits.Store(0)
	e.failoverCount.Store(0)
	e.mu.Unlock()

	log.Printf("[Engine] Tunnel disconnected and routes cleaned.")
	return nil
}

func (e *Engine) pumpWinTunToUDP(ctx context.Context) {
	defer e.wg.Done()
	inBuf := make([]byte, protocol.MaxPacketSize)
	outBuf := make([]byte, protocol.MaxPacketSize)
	fecOutBuf := make([]byte, protocol.MaxPacketSize)

	for {
		select {
		case <-ctx.Done():
			return
		default:
		}

		e.mu.Lock()
		wt := e.wintun
		e.mu.Unlock()
		if wt == nil {
			return
		}

		n, err := wt.ReadPacket(inBuf)
		if err != nil {
			if ctx.Err() != nil || strings.Contains(err.Error(), "closed") {
				return
			}
			time.Sleep(10 * time.Millisecond)
			continue
		}

		if n < 20 || (inBuf[0]>>4) != 4 {
			continue // Skip non-IPv4
		}

		e.mu.Lock()
		crypto := e.crypto
		sessID := e.sessionID
		conn := e.udpConn
		rAddr := e.relayAddr
		e.mu.Unlock()

		if crypto == nil || conn == nil {
			continue
		}

		isUDP := inBuf[9] == 17
		isGameTick := !e.l4FilterEnabled.Load() || isUDP

		// Dual-path framing (Redundant-lite Phase 2): when active, every
		// data frame carries the dual trailer and enters the retransmission
		// ring. bytesUp still counts only the inner game bytes.
		var pkt []byte
		if path, _, groupHash, active := e.nextMultipathPath(); active {
			sequence := e.multipath.nextSeq.Add(1)
			framed := protocol.AppendDualTrailer(inBuf[:n], sequence, groupHash)
			pkt = path.crypto.EncodeData(outBuf, path.sessionID, framed)
			conn = path.conn
			rAddr = path.relayAddr
		} else if sender := e.dualSenderSnapshot(); sender != nil && e.dualActive.Load() {
			framed, _ := sender.frame(inBuf[:n])
			pkt = crypto.EncodeData(outBuf, sessID, framed)
		} else {
			pkt = crypto.EncodeData(outBuf, sessID, inBuf[:n])
		}

		// Immediate systematic delivery (0 RTT latency overhead on game packets)
		_, err = conn.WriteToUDP(pkt, net.UDPAddrFromAddrPort(rAddr))
		if err == nil {
			e.bytesUp.Add(uint64(n))
			// Packet hedging is bounded to a short window after the last FEC
			// recovery, so a single historical loss cannot duplicate every
			// game tick for the rest of the session.
			if isGameTick && e.fecEnabled.Load() && n <= 256 && e.shouldHedge() {
				_, _ = conn.WriteToUDP(pkt, net.UDPAddrFromAddrPort(rAddr))
			}
		}

		// Systematic FEC: Feed packet and emit XOR parity frame when block boundary reached (prioritize UDP game ticks)
		if !e.isMultipathActive() && isGameTick && e.fecEnabled.Load() && e.fecEncoder != nil {
			seq := binary.BigEndian.Uint64(pkt[9:17])
			fecPayloadBytes, hasParity := e.fecEncoder.AddPacket(seq, inBuf[:n])
			if hasParity {
				fecPkt := crypto.EncodeFEC(fecOutBuf, sessID, fecPayloadBytes)
				if _, err := conn.WriteToUDP(fecPkt, net.UDPAddrFromAddrPort(rAddr)); err == nil {
					e.fecParitySent.Add(1)
				}
			}
		}
	}
}

func (e *Engine) pumpUDPToWinTun(ctx context.Context, conn *net.UDPConn) {
	defer e.wg.Done()
	inBuf := make([]byte, protocol.MaxPacketSize)
	outBuf := make([]byte, protocol.MaxPacketSize)

	for {
		select {
		case <-ctx.Done():
			return
		default:
		}

		n, remoteAddr, err := conn.ReadFromUDP(inBuf)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			// Socket closed during handover or disconnect
			return
		}

		if n < protocol.SecureHeaderLen+protocol.TagLen {
			continue
		}

		e.mu.Lock()
		activeRelay := e.relayAddr
		activeCrypto := e.crypto
		wt := e.wintun
		isPrimaryPath := conn == e.udpConn
		e.mu.Unlock()
		if path, ok := e.multipathPathForConn(conn); ok {
			activeRelay = path.relayAddr
			activeCrypto = path.crypto
			isPrimaryPath = false
		}

		// Drop packets whose source != configured relay (use Unmap() to correctly match IPv4 vs IPv4-in-IPv6)
		remoteAP := remoteAddr.AddrPort()
		if remoteAP.Addr().Unmap() != activeRelay.Addr().Unmap() || remoteAP.Port() != activeRelay.Port() || activeCrypto == nil {
			continue
		}

		mtype, payload, err := activeCrypto.OpenPacket(outBuf, inBuf[:n])
		if err != nil {
			continue // Tag mismatch or replay drop
		}
		e.recordMultipathPacket(conn)

		switch mtype {
		case protocol.TypeData:
			if len(payload) >= 20 && (payload[0]>>4) == 4 && wt != nil {
				_ = wt.WritePacket(payload)
				e.bytesDown.Add(uint64(len(payload)))
				if !e.isMultipathActive() && e.fecEnabled.Load() && e.fecDecoder != nil {
					seq := binary.BigEndian.Uint64(inBuf[9:17])
					e.fecDecoder.RecordPacket(seq, payload)
				}
			}

		case protocol.TypeFEC:
			e.fecParityRecv.Add(1)
			if e.fecEnabled.Load() && e.fecDecoder != nil {
				fecPayload, err := protocol.DecodeFECPayload(payload)
				if err == nil {
					_, recovered, ok := e.fecDecoder.ProcessParity(fecPayload)
					if ok && len(recovered) >= 20 && (recovered[0]>>4) == 4 && wt != nil {
						_ = wt.WritePacket(recovered)
						e.bytesDown.Add(uint64(len(recovered)))
						e.packetsRecovered.Add(1)
						e.lastRecoveryAt.Store(time.Now().UnixNano())
					}
				}
			}

		case protocol.TypePong:
			ts, err := protocol.DecodeControlPayload(payload)
			if err == nil && isPrimaryPath {
				rtt := time.Since(time.Unix(0, int64(ts)))
				e.pingMs.Store(rtt.Milliseconds())
				e.lastPong.Store(time.Now().UnixNano())
			}

		case protocol.TypeAnchorProbeReply:
			packed, err := protocol.DecodeControlPayload(payload)
			if err == nil {
				seq, rttUs, lossPct := protocol.DecodeAnchorProbeReply(packed)
				e.deliverAnchorProbe(seq, rttUs, lossPct)
			}

		case protocol.TypeDualAck:
			// Primary relay progress for dual-path retransmission decisions.
			if seq, err := protocol.DecodeDualAckPayload(payload); err == nil {
				e.applyDualAck(seq)
			}

		case protocol.TypeDisconnect:
			log.Printf("[Engine] Received server-initiated disconnect")
			go func() {
				if err := e.Disconnect(); err != nil {
					log.Printf("[Engine] disconnect after server request: %v", err)
				}
			}()
			return
		}
	}
}

// loopFECFlush emits parity for partially filled FEC blocks once the encoder's
// flush interval elapses. Without this, a block that never reaches its group
// size would never produce parity.
func (e *Engine) loopFECFlush(ctx context.Context) {
	defer e.wg.Done()
	ticker := time.NewTicker(5 * time.Millisecond)
	defer ticker.Stop()
	fecPktBuf := make([]byte, protocol.MaxPacketSize)

	for {
		select {
		case <-ctx.Done():
			return
		case now := <-ticker.C:
			if e.isMultipathActive() || !e.fecEnabled.Load() || e.fecEncoder == nil {
				continue
			}
			payload, ok := e.fecEncoder.CheckFlush(now)
			if !ok {
				continue
			}

			e.mu.Lock()
			crypto := e.crypto
			sessID := e.sessionID
			conn := e.udpConn
			rAddr := e.relayAddr
			e.mu.Unlock()

			if crypto == nil || conn == nil {
				continue
			}
			fecPkt := crypto.EncodeFEC(fecPktBuf, sessID, payload)
			if _, err := conn.WriteToUDP(fecPkt, net.UDPAddrFromAddrPort(rAddr)); err == nil {
				e.fecParitySent.Add(1)
			}
		}
	}
}

// shouldHedge reports whether packet duplication is currently warranted. It
// stays active only for a short window after the most recent FEC recovery.
func (e *Engine) shouldHedge() bool {
	last := e.lastRecoveryAt.Load()
	if last == 0 {
		return false
	}
	return time.Since(time.Unix(0, last)) < 2*time.Second
}

func (e *Engine) loopKeepalive(ctx context.Context) {
	defer e.wg.Done()
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	pingBuf := make([]byte, protocol.SecureHeaderLen+8+protocol.TagLen)

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			// Phase 0.4: Dead-relay detection (10s without Pong = 5 missed pongs)
			lastPongTime := time.Unix(0, e.lastPong.Load())
			if time.Since(lastPongTime) > 10*time.Second {
				log.Printf("[Engine] Dead relay detected! No pong received for %v (threshold: 10s)", time.Since(lastPongTime))
				errMsg := "relay keepalive timeout (dead relay)"
				e.lastErr.Store(&errMsg)
				e.mu.Lock()
				e.state = StateError
				e.mu.Unlock()
				go func() {
					if err := e.Disconnect(); err != nil {
						log.Printf("[Engine] disconnect after keepalive timeout: %v", err)
					}
				}()
				return
			}
			if removed := e.pruneMultipathPaths(time.Now()); len(removed) > 0 {
				errMsg := "one or more bonded adapter paths stopped responding; retaining the primary link"
				e.lastErr.Store(&errMsg)
				log.Printf("[Engine] Removed %d stale bonded adapter path(s); primary link remains active", len(removed))
			}
			e.reconcileMultipathPaths()

			e.mu.Lock()
			crypto := e.crypto
			sessID := e.sessionID
			conn := e.udpConn
			rAddr := e.relayAddr
			e.mu.Unlock()

			if crypto != nil && conn != nil {
				sealedPing := crypto.EncodePing(pingBuf, sessID, uint64(time.Now().UnixNano()))
				_, _ = conn.WriteToUDP(sealedPing, net.UDPAddrFromAddrPort(rAddr))
			}
			e.sendMultipathKeepalives()
		}
	}
}

func (e *Engine) loopBitrateMeter(ctx context.Context) {
	defer e.wg.Done()
	ticker := time.NewTicker(1 * time.Second)
	defer ticker.Stop()

	var lastUp, lastDown uint64

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			currUp := e.bytesUp.Load()
			currDown := e.bytesDown.Load()

			upDiff := int64(currUp - lastUp)
			downDiff := int64(currDown - lastDown)

			e.upRate.Store(upDiff)
			e.downRate.Store(downDiff)

			lastUp = currUp
			lastDown = currDown
		}
	}
}

func (e *Engine) loopFailoverMonitor(ctx context.Context) {
	defer e.wg.Done()
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()

	prober := NewProber()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if !e.autoFailoverEnabled.Load() {
				continue
			}

			e.mu.Lock()
			if e.state != StateConnected {
				e.mu.Unlock()
				continue
			}
			activeRelayID := e.activeRelayID
			activeEndpoint := e.relayAddr.String()
			baselinePing := e.baselinePingMs
			e.mu.Unlock()

			// Keep an alternative relay pre-measured so failover is instant.
			e.maybeRefreshStandby(ctx, prober, activeRelayID, activeEndpoint)

			// Re-attempt dual-path activation when the first try had no
			// fresh standby yet.
			e.maybeRetryDual()

			currentPing := float64(e.pingMs.Load())
			if currentPing <= 0 {
				continue
			}

			// Initialize baseline ping if unset
			if baselinePing <= 0 {
				e.mu.Lock()
				e.baselinePingMs = currentPing
				baselinePing = currentPing
				e.mu.Unlock()
			}

			// Calculate missed pongs and packet loss proxy
			lastPongTime := time.Unix(0, e.lastPong.Load())
			timeSincePong := time.Since(lastPongTime)
			missedPongs := 0
			if timeSincePong > 3*time.Second {
				missedPongs = int(timeSincePong / (2 * time.Second))
			}

			var lossRate float64
			if missedPongs > 0 {
				lossRate = float64(missedPongs) * 0.25
				if lossRate > 1.0 {
					lossRate = 1.0
				}
			}

			lossPct := lossRate * 100.0
			e.lossPctBits.Store(math.Float64bits(lossPct))

			// Adaptively adjust FEC block size based on loss telemetry
			if e.fecEnabled.Load() && e.fecController != nil && e.fecEncoder != nil {
				newBlockSize, changed := e.fecController.UpdateLoss(lossPct)
				if changed {
					e.fecEncoder.SetBlockSize(newBlockSize)
					log.Printf("[FEC] Adaptive loss controller scaled FEC block size to %d (loss: %.2f%%)", newBlockSize, lossPct)
				}
			}

			isDegraded, reason := e.failoverCtrl.IsDegraded(missedPongs, currentPing, baselinePing, lossPct)
			if !isDegraded {
				// Smoothly adapt baseline ping during healthy operation
				if missedPongs == 0 && currentPing < baselinePing*1.2 {
					e.mu.Lock()
					e.baselinePingMs = 0.9*e.baselinePingMs + 0.1*currentPing
					e.mu.Unlock()
				}
				continue
			}

			log.Printf("[Failover] Health degradation detected (%s): current=%.1fms (baseline=%.1fms), missedPongs=%d",
				reason, currentPing, baselinePing, missedPongs)

			if e.profileMgr == nil {
				continue
			}

			allRelays := e.profileMgr.Relays()
			if len(allRelays) <= 1 {
				continue
			}

			// Prefer the already pre-measured standby; only sweep when it is
			// missing or stale.
			var bestCandidate *ProbeResult
			if standby, fresh := e.freshStandby(); fresh {
				bestCandidate = standby
				log.Printf("[Failover] Using pre-measured standby relay %s (%.1fms)", standby.Name, standby.RTTMedianMs)
			} else {
				// Determine current relay's continent
				var currContinent string
				for _, r := range allRelays {
					if r.ID == activeRelayID || r.Endpoint == activeEndpoint {
						currContinent = r.Continent
						break
					}
				}

				var candidates []relaytypes.Endpoint
				// Prefer relays in same continent
				for _, r := range allRelays {
					if (r.ID != activeRelayID && r.Endpoint != activeEndpoint) && r.Continent == currContinent {
						candidates = append(candidates, r)
					}
				}
				// Fallback to all other relays if no candidates in same continent
				if len(candidates) == 0 {
					for _, r := range allRelays {
						if r.ID != activeRelayID && r.Endpoint != activeEndpoint {
							candidates = append(candidates, r)
						}
					}
				}
				if len(candidates) == 0 {
					continue
				}

				probeCtx, cancel := context.WithTimeout(ctx, 2500*time.Millisecond)
				results := prober.ProbeAll(probeCtx, candidates, 4)
				cancel()

				if len(results) == 0 || !results[0].Reachable {
					continue
				}
				bestCandidate = &results[0]
			}
			currentScore := currentPing*(1.0+2.0*lossRate) + float64(missedPongs)*50.0

			if shouldSwitch, switchReason := e.failoverCtrl.ShouldSwitch(currentScore, bestCandidate.Score, time.Now()); shouldSwitch {
				log.Printf("[Failover] Candidate %s qualifies (%s). Initiating seamless handover...",
					bestCandidate.Name, switchReason)
				if err := e.ExecuteSeamlessHandover(bestCandidate, reason); err != nil {
					log.Printf("[Failover] Seamless handover error: %v", err)
				}
			}
		}
	}
}

// ExecuteSeamlessHandover executes an in-flight, zero-loss transition to a new relay.
func (e *Engine) ExecuteSeamlessHandover(candidate *ProbeResult, reason string) error {
	e.mu.Lock()
	if e.state != StateConnected {
		e.mu.Unlock()
		return fmt.Errorf("cannot handover when not connected (state: %s)", e.state)
	}
	e.mu.Unlock()

	// Dual-path sessions are bound to the outgoing relay pair; tear the
	// standby down and let the retry logic re-activate after the switch.
	if e.dualActive.Load() {
		e.deactivateDual("primary relay handover")
	}

	e.mu.Lock()
	clientID := e.clientID
	oldConn := e.udpConn
	oldCrypto := e.crypto
	oldSessID := e.sessionID
	oldRelayAddr := e.relayAddr
	oldRelayID := e.activeRelayID
	oldRelayName := e.activeRelayName
	oldPing := float64(e.pingMs.Load())
	ctx := e.cancelCtx
	e.mu.Unlock()

	// 1. Resolve candidate endpoint
	candUDPAddr, err := net.ResolveUDPAddr("udp4", candidate.Endpoint)
	if err != nil {
		return fmt.Errorf("resolve candidate endpoint %s: %w", candidate.Endpoint, err)
	}
	candAddrPort := candUDPAddr.AddrPort()
	candIP := candAddrPort.Addr()

	// 2. Find candidate PSK
	var candPSK string
	if e.profileMgr != nil {
		for _, r := range e.profileMgr.Relays() {
			if r.Endpoint == candidate.Endpoint || r.ID == candidate.RelayID {
				candPSK = r.PSK
				break
			}
		}
	}
	pskBytes := []byte(candPSK)
	if len(pskBytes) == 0 {
		e.mu.Lock()
		pskBytes = e.psk
		e.mu.Unlock()
	}

	// 3. Open NEW UDP socket
	newConn, err := net.ListenUDP("udp4", nil)
	if err != nil {
		return fmt.Errorf("open new udp socket: %w", err)
	}
	_ = newConn.SetReadBuffer(8 * 1024 * 1024)
	_ = newConn.SetWriteBuffer(8 * 1024 * 1024)

	// 4. Handshake with candidate BEFORE touching active connection
	nonce, _ := protocol.RandomUint64()
	req := protocol.HandshakeRequest{
		Nonce:     nonce,
		Timestamp: time.Now().Unix(),
		ClientID:  clientID,
	}
	reqBuf := protocol.EncodeHandshakeRequest(pskBytes, req)

	var resp *protocol.HandshakeResponse
	recvBuf := make([]byte, 256)

	for attempt := 1; attempt <= 2; attempt++ {
		_, _ = newConn.WriteToUDP(reqBuf, candUDPAddr)
		_ = newConn.SetReadDeadline(time.Now().Add(1500 * time.Millisecond))
		n, _, readErr := newConn.ReadFromUDP(recvBuf)
		if readErr == nil {
			var decErr error
			resp, decErr = protocol.DecodeHandshakeResponse(pskBytes, recvBuf[:n], nonce)
			if decErr == nil && resp.Status == protocol.StatusOK {
				break
			}
		}
	}
	_ = newConn.SetReadDeadline(time.Time{})

	if resp == nil || resp.Status != protocol.StatusOK {
		_ = newConn.Close()
		return fmt.Errorf("handshake failed with candidate %s (%s)", candidate.Name, candidate.Endpoint)
	}

	// 5. Initialize session crypto for candidate
	newCrypto, err := protocol.NewClientCrypto(pskBytes, nonce, resp.SessionID, clientID)
	if err != nil {
		_ = newConn.Close()
		return fmt.Errorf("initialize crypto for candidate: %w", err)
	}

	// Reconfigure adapter IP if candidate assigned a different inner IP
	e.mu.Lock()
	oldClientIP := e.clientIP
	wtAdapter := e.wintun
	e.mu.Unlock()

	if wtAdapter != nil && resp.ClientIP != oldClientIP {
		if err := e.routeManager.ConfigureAdapter(wtAdapter.InterfaceIndex(), resp.ClientIP, 24, int(resp.MTU)); err != nil {
			log.Printf("[Failover] Warning: reconfigure adapter IP to %s: %v", resp.ClientIP, err)
		}
	}

	// 6. Pin candidate relay IP route via default gateway
	if err := e.routeManager.PinRelayRoute(candIP); err != nil {
		_ = newConn.Close()
		return fmt.Errorf("candidate relay route pin failed; failover aborted: %w", err)
	}

	// 7. Atomic state swap
	e.mu.Lock()
	if e.state != StateConnected {
		e.mu.Unlock()
		_ = newConn.Close()
		return fmt.Errorf("handover aborted: tunnel is no longer connected (state: %s)", e.state)
	}
	e.clientIP = resp.ClientIP
	e.gatewayIP = resp.GatewayIP
	e.udpConn = newConn
	e.crypto = newCrypto
	e.sessionID = resp.SessionID
	e.relayAddr = candAddrPort
	e.relayIP = candIP
	e.activeRelayID = candidate.RelayID
	e.activeRelayName = candidate.Name
	e.lastPong.Store(time.Now().UnixNano())
	candRTT := int64(candidate.RTTMedianMs)
	e.pingMs.Store(candRTT)
	e.baselinePingMs = float64(candRTT)
	e.mu.Unlock()

	// 8. Spawn new receiver goroutine on newConn
	e.wg.Add(1)
	go e.pumpUDPToWinTun(ctx, newConn)

	// 9. Record failover event
	event := FailoverEvent{
		Timestamp:    time.Now(),
		OldRelayID:   oldRelayID,
		OldRelayName: oldRelayName,
		NewRelayID:   candidate.RelayID,
		NewRelayName: candidate.Name,
		OldScore:     oldPing,
		NewScore:     candidate.Score,
		OldPingMs:    oldPing,
		NewPingMs:    candidate.RTTMedianMs,
		Reason:       reason,
		HandoverOk:   true,
	}
	e.failoverCtrl.RecordSwitch(event)
	e.failoverCount.Add(1)
	e.lastFailover.Store(&event)

	log.Printf("[Failover] Handover SUCCESSFUL: %s -> %s (RTT: %.1fms -> %.1fms, reason: %s)",
		oldRelayName, candidate.Name, oldPing, candidate.RTTMedianMs, reason)

	// The promoted relay is now active; the next refresh measures a new one.
	e.clearStandby()

	// 10. Gracefully notify old relay and close old connection
	go func() {
		if oldConn != nil && oldCrypto != nil {
			discBuf := make([]byte, protocol.SecureHeaderLen+protocol.TagLen)
			sealedDisc := oldCrypto.EncodeDisconnect(discBuf, oldSessID)
			_, _ = oldConn.WriteToUDP(sealedDisc, net.UDPAddrFromAddrPort(oldRelayAddr))
			time.Sleep(100 * time.Millisecond)
			_ = oldConn.Close()
		}
	}()

	return nil
}

// SetAutoFailover toggles the automatic failover controller.
func (e *Engine) SetAutoFailover(enabled bool) {
	e.autoFailoverEnabled.Store(enabled)
	log.Printf("[Engine] Auto-failover set to: %v", enabled)
}

// IsAutoFailoverEnabled reports whether auto-failover is enabled.
func (e *Engine) IsAutoFailoverEnabled() bool {
	return e.autoFailoverEnabled.Load()
}

// SetFECEnabled toggles Forward Error Correction on or off.
func (e *Engine) SetFECEnabled(enabled bool) {
	e.fecEnabled.Store(enabled)
	if e.fecController != nil {
		e.fecController.SetEnabled(enabled)
	}
	if !enabled && e.fecEncoder != nil {
		e.fecEncoder.Reset()
	}
	log.Printf("[Engine] FEC enabled set to: %v", enabled)
}

// IsFECEnabled reports whether FEC is currently enabled.
func (e *Engine) IsFECEnabled() bool {
	return e.fecEnabled.Load()
}

// FECBlockSize returns the current number of data packets per parity packet,
// or 0 when FEC is disabled or no encoder is configured.
func (e *Engine) FECBlockSize() int {
	if !e.fecEnabled.Load() || e.fecEncoder == nil {
		return 0
	}
	return e.fecEncoder.BlockSize()
}

// SetL4FilterEnabled toggles L4 smart game tick filtering on or off.
func (e *Engine) SetL4FilterEnabled(enabled bool) {
	e.l4FilterEnabled.Store(enabled)
	log.Printf("[Engine] Smart L4 Filter set to: %v", enabled)
}

// IsL4FilterEnabled reports whether L4 smart game tick filtering is currently enabled.
func (e *Engine) IsL4FilterEnabled() bool {
	return e.l4FilterEnabled.Load()
}

// FailoverHistory returns recent failover events.
func (e *Engine) FailoverHistory() []FailoverEvent {
	return e.failoverCtrl.History()
}

// FailoverController returns the underlying failover controller.
func (e *Engine) FailoverController() *FailoverController {
	return e.failoverCtrl
}

func (e *Engine) resetState() {
	e.deactivateDual("state reset")
	e.mu.Lock()
	e.state = StateDisconnected
	e.mu.Unlock()
}
