//go:build windows

package client

import (
	"bytes"
	"fmt"
	"log"
	"net/netip"
	"strings"
	"sync"
)

// RouteManager retains router setup state independently of relay route helpers.
type RouteManager struct {
	mu sync.Mutex

	tunIfIndex          uint32
	installedGameCIDRs  []string
	installedPeers      []string
	fullTunnelInstalled bool
	pinnedRelayRoute    string
	pinnedPhysIndex     uint32
}

func NewRouteManager() *RouteManager {
	return &RouteManager{
		installedGameCIDRs: make([]string, 0),
	}
}

// ConfigureAdapter sets the static IPv4 address, netmask, MTU and disables DAD.
func (r *RouteManager) ConfigureAdapter(tunIfIndex uint32, innerIP netip.Addr, prefixLen, mtu int) error {
	r.mu.Lock()
	defer r.mu.Unlock()

	if !innerIP.Is4() || prefixLen < 1 || prefixLen > 32 {
		return fmt.Errorf("invalid IPv4 adapter address or prefix length")
	}
	if mtu < 576 || mtu > 65535 {
		return fmt.Errorf("invalid adapter MTU %d", mtu)
	}
	r.tunIfIndex = tunIfIndex
	mask := prefixLengthToSubnetMask(prefixLen)

	cmdAddr := fmt.Sprintf("interface ipv4 set address name=%d source=static address=%s mask=%s store=active",
		tunIfIndex, innerIP.String(), mask)
	if err := runNetsh(cmdAddr); err != nil {
		return fmt.Errorf("set adapter address: %w", err)
	}

	cmdMTU := fmt.Sprintf("interface ipv4 set subinterface interface=%d mtu=%d store=active",
		tunIfIndex, mtu)
	if err := runNetsh(cmdMTU); err != nil {
		return fmt.Errorf("set adapter MTU: %w", err)
	}
	log.Printf("[RouteManager] Adapter %d MTU clamped to %d bytes (Effective TCP MSS: %d bytes - No packet fragmentation)", tunIfIndex, mtu, mtu-40)

	cmdDAD := fmt.Sprintf("interface ipv4 set interface interface=%d dadtransmits=0 store=active",
		tunIfIndex)
	if err := runNetsh(cmdDAD); err != nil {
		return fmt.Errorf("disable duplicate address detection: %w", err)
	}

	cmdNoIPv6 := fmt.Sprintf("interface ipv6 set interface interface=%d admin=disabled store=active",
		tunIfIndex)
	if err := runNetsh(cmdNoIPv6); err != nil {
		return fmt.Errorf("disable IPv6 on tunnel adapter: %w", err)
	}

	return nil
}

func setLocalRouterIPv6Enabled(tunIfIndex uint32, enabled bool) error {
	state := "disabled"
	if enabled {
		state = "enabled"
	}
	cmd := fmt.Sprintf("interface ipv6 set interface interface=%d admin=%s store=active", tunIfIndex, state)
	if err := runNetsh(cmd); err != nil {
		return fmt.Errorf("%s IPv6 on local-router adapter: %w", state, err)
	}
	return nil
}

func runNetsh(args string) error {
	cmd := execHidden("netsh", strings.Fields(args)...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("%w: %s", err, strings.TrimSpace(stderr.String()))
	}
	return nil
}

func prefixLengthToSubnetMask(prefixLen int) string {
	mask := ^uint32(0) << (32 - prefixLen)
	return fmt.Sprintf("%d.%d.%d.%d",
		byte(mask>>24), byte(mask>>16), byte(mask>>8), byte(mask))
}
