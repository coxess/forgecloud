package domains

import (
	"context"
	"net"
	"net/netip"
	"strings"
	"sync/atomic"
)

type resolver struct{ dns *net.Resolver }

// NewResolver asks the given DNS servers in turn, or the system resolver if
// there are none. Names are looked up as fully qualified, so that no search
// domain of the host is appended.
func NewResolver(servers []netip.AddrPort) Resolver {
	if len(servers) == 0 {
		return resolver{net.DefaultResolver}
	}
	var next atomic.Uint32
	var dialer net.Dialer
	return resolver{&net.Resolver{
		PreferGo: true,
		// A retry dials again and so reaches the next server.
		Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
			server := servers[int(next.Add(1)-1)%len(servers)]
			return dialer.DialContext(ctx, network, server.String())
		},
	}}
}

// LookupNetIP implements Resolver.
func (r resolver) LookupNetIP(ctx context.Context, network, host string) ([]netip.Addr, error) {
	return r.dns.LookupNetIP(ctx, network, strings.TrimSuffix(host, ".")+".")
}
