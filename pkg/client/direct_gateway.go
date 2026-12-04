package client

import (
	"context"
	"errors"
	"net"
	"time"
)

// probeTCPGateway measures TCP connect latency to a local network gateway.
func probeTCPGateway(ctx context.Context, hostPort string, samples int) ([]float64, error) {
	if samples <= 0 {
		samples = 3
	}
	var rtts []float64
probeLoop:
	for i := 0; i < samples; i++ {
		select {
		case <-ctx.Done():
			break probeLoop
		default:
		}
		t0 := time.Now()
		d := net.Dialer{Timeout: 1200 * time.Millisecond}
		conn, err := d.DialContext(ctx, "tcp", hostPort)
		if err != nil {
			continue
		}
		dur := float64(time.Since(t0).Microseconds()) / 1000.0
		_ = conn.Close()
		rtts = append(rtts, dur)
		time.Sleep(20 * time.Millisecond)
	}
	if len(rtts) == 0 {
		return nil, errors.New("fallback gateway probe timed out")
	}
	return rtts, nil
}
