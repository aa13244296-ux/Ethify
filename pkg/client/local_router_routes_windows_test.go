//go:build windows

package client

import (
	"errors"
	"testing"
	"unsafe"

	"golang.org/x/sys/windows"
)

func TestLocalRouterIPv6RouteRows(t *testing.T) {
	for _, routePrefix := range localRouterIPv6DefaultPrefixes {
		route, err := newLocalRouterIPv6Route(12, routePrefix)
		if err != nil {
			t.Fatal(err)
		}
		prefix, ok := localRouterIPv6RoutePrefix(route)
		if !ok || prefix != routePrefix {
			t.Fatalf("route prefix = %q, valid = %t; want %q", prefix, ok, routePrefix)
		}
		if route.InterfaceIndex != 12 || route.Metric != 5 || route.Protocol != windows.MIB_IPPROTO_NETMGMT {
			t.Fatalf("route fields = %+v, want interface 12, metric 5, and NETMGMT protocol", route)
		}
		if route.DestinationPrefix.Prefix.Family != windows.AF_INET6 || route.NextHop.Family != windows.AF_INET6 {
			t.Fatalf("route address families = %d/%d, want AF_INET6", route.DestinationPrefix.Prefix.Family, route.NextHop.Family)
		}
		nextHop := (*windows.RawSockaddrInet6)(unsafe.Pointer(&route.NextHop))
		if nextHop.Addr != [16]byte{} {
			t.Fatalf("next hop = %v, want the on-link unspecified IPv6 address", nextHop.Addr)
		}
	}

	if _, err := newLocalRouterIPv6Route(0, "::/1"); err != nil {
		t.Fatalf("route row creation should not require a live interface or elevation: %v", err)
	}
	if _, err := newLocalRouterIPv6Route(12, "0.0.0.0/1"); err == nil {
		t.Fatal("expected an IPv4 prefix to be rejected")
	}
	if _, err := newLocalRouterIPv6Route(12, "8000::/1"); err != nil {
		t.Fatalf("valid IPv6 route row: %v", err)
	}
}

func TestInstallLocalIPv6DefaultRoutesRollsBackOnFailure(t *testing.T) {
	var added, removed []string
	wantErr := errors.New("route add failed")
	routes, err := installLocalIPv6DefaultRoutes(12, func(route windows.MibIpForwardRow2) error {
		prefix, _ := localRouterIPv6RoutePrefix(route)
		added = append(added, prefix)
		if len(added) == 2 {
			return wantErr
		}
		return nil
	}, func(route windows.MibIpForwardRow2) error {
		prefix, _ := localRouterIPv6RoutePrefix(route)
		removed = append(removed, prefix)
		return nil
	})
	if !errors.Is(err, wantErr) {
		t.Fatalf("install error = %v, want %v", err, wantErr)
	}
	if len(routes) != 0 || len(added) != 2 || len(removed) != 1 || removed[0] != localRouterIPv6DefaultPrefixes[0] {
		t.Fatalf("unexpected IPv6 route transaction: routes=%v added=%v removed=%v", routes, added, removed)
	}
}

func TestInstallLocalIPv6DefaultRoutesRetainsFailedRollback(t *testing.T) {
	addErr := errors.New("route add failed")
	removeErr := errors.New("route delete failed")
	routes, err := installLocalIPv6DefaultRoutes(12, func(route windows.MibIpForwardRow2) error {
		prefix, _ := localRouterIPv6RoutePrefix(route)
		if prefix == localRouterIPv6DefaultPrefixes[1] {
			return addErr
		}
		return nil
	}, func(windows.MibIpForwardRow2) error {
		return removeErr
	})
	if !errors.Is(err, addErr) || !errors.Is(err, removeErr) {
		t.Fatalf("install/rollback error = %v, want both errors", err)
	}
	if len(routes) != 1 {
		t.Fatalf("remaining routes = %d, want the first route retained for cleanup", len(routes))
	}
	prefix, _ := localRouterIPv6RoutePrefix(routes[0])
	if prefix != localRouterIPv6DefaultPrefixes[0] {
		t.Fatalf("remaining route = %q, want %q", prefix, localRouterIPv6DefaultPrefixes[0])
	}
}
