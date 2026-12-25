package domains

import (
	"context"
	"net"
	"net/netip"
	"testing"
	"time"
)

func TestResolverAsksTheConfiguredServers(t *testing.T) {
	server, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	asked := make(chan struct{}, 1)
	go func() {
		if _, _, err := server.ReadFrom(make([]byte, 512)); err == nil {
			asked <- struct{}{}
		}
	}()
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	address := netip.MustParseAddrPort(server.LocalAddr().String())
	// The server never answers, so only the question matters.
	_, _ = NewResolver([]netip.AddrPort{address}).LookupNetIP(ctx, "ip", "app.example.org")
	select {
	case <-asked:
	case <-time.After(time.Second):
		t.Error("the server was not asked")
	}
}
