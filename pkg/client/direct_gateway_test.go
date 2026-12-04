package client

import (
	"context"
	"net"
	"testing"
)

func TestProbeTCPGatewayMeasuresLocalListener(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			_ = conn.Close()
		}
	}()
	t.Cleanup(func() {
		_ = listener.Close()
		<-done
	})

	rtts, err := probeTCPGateway(context.Background(), listener.Addr().String(), 2)
	if err != nil {
		t.Fatalf("probeTCPGateway returned error: %v", err)
	}
	if len(rtts) != 2 {
		t.Fatalf("got %d samples, want 2", len(rtts))
	}
	for _, rtt := range rtts {
		if rtt < 0 {
			t.Errorf("negative RTT sample: %f", rtt)
		}
	}
}

func TestProbeTCPGatewayReturnsErrorWhenCancelledBeforeProbe(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	if _, err := probeTCPGateway(ctx, "127.0.0.1:1", 1); err == nil {
		t.Fatal("cancelled gateway probe should return an error")
	}
}
