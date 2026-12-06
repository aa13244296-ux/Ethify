//go:build windows

package client

import (
	"errors"
	"fmt"
	"net/netip"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

const localRouterMutexName = `Global\Ethifi.LocalRouter`

var (
	initializeIPForwardEntry = windows.NewLazySystemDLL("iphlpapi.dll").NewProc("InitializeIpForwardEntry")
	createIPForwardEntry2    = windows.NewLazySystemDLL("iphlpapi.dll").NewProc("CreateIpForwardEntry2")
	deleteIPForwardEntry2    = windows.NewLazySystemDLL("iphlpapi.dll").NewProc("DeleteIpForwardEntry2")
)

func cleanupStaleLocalRouterRoutes() error {
	if err := cleanupStaleLocalRouterIPv4Routes(); err != nil {
		return err
	}
	return cleanupStaleLocalRouterIPv6Routes()
}

func CleanupStaleLocalRouterRoutes() (retErr error) {
	if !windows.GetCurrentProcessToken().IsElevated() {
		return errors.New("administrator permission is required to clean up local-router routes")
	}
	mutexName, err := syscall.UTF16PtrFromString(localRouterMutexName)
	if err != nil {
		return fmt.Errorf("create local-router instance name: %w", err)
	}
	mutex, err := windows.CreateMutex(nil, false, mutexName)
	if errors.Is(err, windows.ERROR_ALREADY_EXISTS) {
		if closeErr := windows.CloseHandle(mutex); closeErr != nil {
			return fmt.Errorf("release existing local-router mutex: %w", closeErr)
		}
		return errors.New("the local router is active; stop it before cleaning up its routes")
	}
	if err != nil {
		return fmt.Errorf("reserve local-router instance: %w", err)
	}
	defer func() {
		if closeErr := windows.CloseHandle(mutex); closeErr != nil {
			retErr = errors.Join(retErr, fmt.Errorf("release local-router mutex: %w", closeErr))
		}
	}()
	return cleanupStaleLocalRouterRoutes()
}

func cleanupStaleLocalRouterIPv4Routes() error {
	var table *windows.MibIpForwardTable2
	if err := windows.GetIpForwardTable2(windows.AF_INET, &table); err != nil {
		return fmt.Errorf("read IPv4 routes: %w", err)
	}
	if table == nil {
		return nil
	}
	defer windows.FreeMibTable(unsafe.Pointer(table))

	for _, route := range table.Rows() {
		prefix, ok := localRouterRoutePrefix(route)
		if !ok || !isLocalRouterSplitDefaultRoute(prefix) || route.Immortal != 0 {
			continue
		}
		alias, err := windowsInterfaceAlias(route.InterfaceIndex)
		if err != nil {
			return fmt.Errorf("identify interface %d for route %s: %w", route.InterfaceIndex, prefix, err)
		}
		if !shouldDeleteLocalRouterRoute(prefix, alias) {
			continue
		}
		if err := deleteIPv4Route(route); err != nil && !errors.Is(err, windows.ERROR_NOT_FOUND) {
			return fmt.Errorf("delete stale local-router route %s on interface %d: %w", prefix, route.InterfaceIndex, err)
		}
	}
	return nil
}

func cleanupStaleLocalRouterIPv6Routes() error {
	var table *windows.MibIpForwardTable2
	if err := windows.GetIpForwardTable2(windows.AF_INET6, &table); err != nil {
		return fmt.Errorf("read IPv6 routes: %w", err)
	}
	if table == nil {
		return nil
	}
	defer windows.FreeMibTable(unsafe.Pointer(table))

	for _, route := range table.Rows() {
		prefix, ok := localRouterIPv6RoutePrefix(route)
		if !ok || !isLocalRouterIPv6SplitDefaultRoute(prefix) || route.Immortal != 0 {
			continue
		}
		alias, err := windowsInterfaceAlias(route.InterfaceIndex)
		if err != nil {
			return fmt.Errorf("identify interface %d for IPv6 route %s: %w", route.InterfaceIndex, prefix, err)
		}
		if !shouldDeleteLocalRouterIPv6Route(prefix, alias) {
			continue
		}
		if err := deleteIPv6Route(route); err != nil && !errors.Is(err, windows.ERROR_NOT_FOUND) {
			return fmt.Errorf("delete stale local-router IPv6 route %s on interface %d: %w", prefix, route.InterfaceIndex, err)
		}
	}
	return nil
}

func localRouterRoutePrefix(route windows.MibIpForwardRow2) (string, bool) {
	if route.DestinationPrefix.Prefix.Family != windows.AF_INET || route.DestinationPrefix.PrefixLength > 32 {
		return "", false
	}
	address := (*windows.RawSockaddrInet4)(unsafe.Pointer(&route.DestinationPrefix.Prefix))
	prefix := netip.PrefixFrom(netip.AddrFrom4(address.Addr), int(route.DestinationPrefix.PrefixLength)).Masked()
	return prefix.String(), true
}

func localRouterIPv6RoutePrefix(route windows.MibIpForwardRow2) (string, bool) {
	if route.DestinationPrefix.Prefix.Family != windows.AF_INET6 || route.DestinationPrefix.PrefixLength > 128 {
		return "", false
	}
	address := (*windows.RawSockaddrInet6)(unsafe.Pointer(&route.DestinationPrefix.Prefix))
	prefix := netip.PrefixFrom(netip.AddrFrom16(address.Addr), int(route.DestinationPrefix.PrefixLength)).Masked()
	return prefix.String(), true
}

func installLocalIPv6DefaultRoutes(
	ifIndex uint32,
	add func(windows.MibIpForwardRow2) error,
	remove func(windows.MibIpForwardRow2) error,
) ([]windows.MibIpForwardRow2, error) {
	if ifIndex == 0 {
		return nil, errors.New("local router interface index is unavailable")
	}

	var installed []windows.MibIpForwardRow2
	for _, prefix := range localRouterIPv6DefaultPrefixes {
		route, err := newLocalRouterIPv6Route(ifIndex, prefix)
		if err != nil {
			remaining, rollbackErr := rollbackLocalIPv6Routes(installed, remove)
			return remaining, errors.Join(fmt.Errorf("prepare local IPv6 route %s: %w", prefix, err), rollbackErr)
		}
		if err := add(route); err != nil {
			remaining, rollbackErr := rollbackLocalIPv6Routes(installed, remove)
			return remaining, errors.Join(fmt.Errorf("add local IPv6 route %s: %w", prefix, err), rollbackErr)
		}
		installed = append(installed, route)
	}
	return installed, nil
}

func newLocalRouterIPv6Route(ifIndex uint32, prefix string) (windows.MibIpForwardRow2, error) {
	parsed, err := netip.ParsePrefix(prefix)
	if err != nil || !parsed.Addr().Is6() || parsed.Addr().Is4In6() {
		return windows.MibIpForwardRow2{}, fmt.Errorf("invalid IPv6 prefix %q", prefix)
	}
	if err := initializeIPForwardEntry.Find(); err != nil {
		return windows.MibIpForwardRow2{}, fmt.Errorf("load InitializeIpForwardEntry: %w", err)
	}

	var route windows.MibIpForwardRow2
	// InitializeIpForwardEntry initializes the row in place and has no status return.
	_, _, _ = initializeIPForwardEntry.Call(uintptr(unsafe.Pointer(&route)))
	route.InterfaceIndex = ifIndex
	route.DestinationPrefix = windows.IpAddressPrefix{
		Prefix:       rawSockaddrInet6(parsed.Masked().Addr()),
		PrefixLength: uint8(parsed.Bits()),
	}
	route.NextHop = rawSockaddrInet6(netip.IPv6Unspecified())
	route.Metric = 5
	route.Protocol = windows.MIB_IPPROTO_NETMGMT
	route.Origin = windows.NlroManual
	route.Immortal = 0
	return route, nil
}

func rawSockaddrInet6(address netip.Addr) windows.RawSockaddrInet {
	var raw windows.RawSockaddrInet
	sockaddr := (*windows.RawSockaddrInet6)(unsafe.Pointer(&raw))
	sockaddr.Family = windows.AF_INET6
	if address.Is6() && !address.Is4In6() {
		sockaddr.Addr = address.As16()
	}
	return raw
}

func createIPv6Route(route windows.MibIpForwardRow2) error {
	if err := createIPForwardEntry2.Find(); err != nil {
		return fmt.Errorf("load CreateIpForwardEntry2: %w", err)
	}
	result, _, _ := createIPForwardEntry2.Call(uintptr(unsafe.Pointer(&route)))
	if result != 0 {
		return syscall.Errno(result)
	}
	return nil
}

func rollbackLocalIPv6Routes(routes []windows.MibIpForwardRow2, remove func(windows.MibIpForwardRow2) error) ([]windows.MibIpForwardRow2, error) {
	var remaining []windows.MibIpForwardRow2
	var errs []error
	for i := len(routes) - 1; i >= 0; i-- {
		if err := remove(routes[i]); err != nil && !errors.Is(err, windows.ERROR_NOT_FOUND) {
			remaining = append(remaining, routes[i])
			prefix, _ := localRouterIPv6RoutePrefix(routes[i])
			errs = append(errs, fmt.Errorf("remove local IPv6 route %s: %w", prefix, err))
		}
	}
	return remaining, errors.Join(errs...)
}

func removeLocalIPv6Routes(routes []windows.MibIpForwardRow2, remove func(windows.MibIpForwardRow2) error) ([]windows.MibIpForwardRow2, error) {
	return rollbackLocalIPv6Routes(routes, remove)
}

func deleteIPv6Route(route windows.MibIpForwardRow2) error {
	return deleteIPv4Route(route)
}

func windowsInterfaceAlias(ifIndex uint32) (string, error) {
	if err := getInterfaceEntry2.Find(); err != nil {
		return "", fmt.Errorf("load GetIfEntry2: %w", err)
	}
	row := windows.MibIfRow2{InterfaceIndex: ifIndex}
	result, _, _ := getInterfaceEntry2.Call(uintptr(unsafe.Pointer(&row)))
	if result != 0 {
		return "", windows.Errno(result)
	}
	return windows.UTF16ToString(row.Alias[:]), nil
}

func deleteIPv4Route(route windows.MibIpForwardRow2) error {
	if err := deleteIPForwardEntry2.Find(); err != nil {
		return fmt.Errorf("load DeleteIpForwardEntry2: %w", err)
	}
	result, _, _ := deleteIPForwardEntry2.Call(uintptr(unsafe.Pointer(&route)))
	if result != 0 {
		return syscall.Errno(result)
	}
	return nil
}
