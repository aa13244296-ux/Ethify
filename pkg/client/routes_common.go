package client

// fullTunnelPrefixes are the two half-default routes used by the local router
// without deleting the real default route. When removed, the original default
// route takes over again immediately.
var fullTunnelPrefixes = []string{"0.0.0.0/1", "128.0.0.0/1"}
