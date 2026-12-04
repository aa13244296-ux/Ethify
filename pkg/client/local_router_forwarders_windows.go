//go:build windows

package client

import (
	"time"

	"github.com/xjasonlyu/tun2socks/v2/core/adapter"
	"gvisor.dev/gvisor/pkg/tcpip"
	"gvisor.dev/gvisor/pkg/tcpip/adapters/gonet"
	"gvisor.dev/gvisor/pkg/tcpip/header"
	"gvisor.dev/gvisor/pkg/tcpip/stack"
	"gvisor.dev/gvisor/pkg/tcpip/transport/tcp"
	"gvisor.dev/gvisor/pkg/tcpip/transport/udp"
	"gvisor.dev/gvisor/pkg/waiter"
)

const (
	localRouterTCPMaxConnAttempts = 2 << 10
	localRouterTCPKeepaliveIdle   = 60 * time.Second
	localRouterTCPKeepalivePeriod = 30 * time.Second
	localRouterTCPKeepaliveCount  = 9
)

func installLocalRouterForwarders(s *stack.Stack, handler adapter.TransportHandler) {
	tcpForwarder := tcp.NewForwarder(s, 0, localRouterTCPMaxConnAttempts, func(request *tcp.ForwarderRequest) {
		id := request.ID()
		if isIPv6Address(id.LocalAddress) {
			request.Complete(true)
			return
		}

		var queue waiter.Queue
		endpoint, err := request.CreateEndpoint(&queue)
		if err != nil {
			request.Complete(true)
			return
		}
		defer request.Complete(false)
		setLocalRouterTCPOptions(s, endpoint)

		handler.HandleTCP(&localRouterTCPConn{
			TCPConn: gonet.NewTCPConn(&queue, endpoint),
			id:      id,
		})
	})
	s.SetTransportProtocolHandler(tcp.ProtocolNumber, tcpForwarder.HandlePacket)

	udpForwarder := udp.NewForwarder(s, func(request *udp.ForwarderRequest) bool {
		id := request.ID()
		if isIPv6Address(id.LocalAddress) {
			// An unhandled UDP request lets gVisor generate ICMPv6 Port Unreachable.
			return false
		}

		var queue waiter.Queue
		endpoint, err := request.CreateEndpoint(&queue)
		if err != nil {
			return false
		}
		handler.HandleUDP(&localRouterUDPConn{
			UDPConn: gonet.NewUDPConn(&queue, endpoint),
			id:      id,
		})
		return true
	})
	s.SetTransportProtocolHandler(udp.ProtocolNumber, udpForwarder.HandlePacket)
}

func isIPv6Address(address tcpip.Address) bool {
	return len(address.AsSlice()) == 16
}

func setLocalRouterTCPOptions(s *stack.Stack, endpoint tcpip.Endpoint) {
	endpoint.SocketOptions().SetKeepAlive(true)

	idle := tcpip.KeepaliveIdleOption(localRouterTCPKeepaliveIdle)
	_ = endpoint.SetSockOpt(&idle)
	interval := tcpip.KeepaliveIntervalOption(localRouterTCPKeepalivePeriod)
	_ = endpoint.SetSockOpt(&interval)
	_ = endpoint.SetSockOptInt(tcpip.KeepaliveCountOption, localRouterTCPKeepaliveCount)

	var sendBuffer tcpip.TCPSendBufferSizeRangeOption
	if err := s.TransportProtocolOption(header.TCPProtocolNumber, &sendBuffer); err == nil {
		endpoint.SocketOptions().SetSendBufferSize(int64(sendBuffer.Default), false)
	}
	var receiveBuffer tcpip.TCPReceiveBufferSizeRangeOption
	if err := s.TransportProtocolOption(header.TCPProtocolNumber, &receiveBuffer); err == nil {
		endpoint.SocketOptions().SetReceiveBufferSize(int64(receiveBuffer.Default), false)
	}
}

type localRouterTCPConn struct {
	*gonet.TCPConn
	id stack.TransportEndpointID
}

func (conn *localRouterTCPConn) ID() stack.TransportEndpointID { return conn.id }

type localRouterUDPConn struct {
	*gonet.UDPConn
	id stack.TransportEndpointID
}

func (conn *localRouterUDPConn) ID() stack.TransportEndpointID { return conn.id }

var _ adapter.TCPConn = (*localRouterTCPConn)(nil)
var _ adapter.UDPConn = (*localRouterUDPConn)(nil)
