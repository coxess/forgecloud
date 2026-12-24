package agenttest

import (
	"net"
	"sync"
	"testing"
	"time"
)

// Proxy is a TCP forwarder between the agent and the Control Plane that breaks
// the way networks do. It works on byte streams, so it cannot lose single
// packets or show TCP's own keepalives and retransmissions.
type Proxy struct {
	// Addr is what the agent connects to.
	Addr string

	backend  string
	listener net.Listener

	mu       sync.Mutex
	restored *sync.Cond
	cut      bool
	closed   bool
	idle     time.Duration
	links    map[*link]struct{}
	accepted int
	wg       sync.WaitGroup
}

// link is one forwarded connection.
type link struct {
	agent, server net.Conn
	lost          bool // state forgotten: nothing passes again
	last          time.Time
}

// NewProxy forwards a loopback port to backend until the test ends.
func NewProxy(t testing.TB, backend string) *Proxy {
	t.Helper()
	return NewProxyOn(t, "127.0.0.1", backend)
}

// NewProxyOn is NewProxy listening on another loopback address.
func NewProxyOn(t testing.TB, host, backend string) *Proxy {
	t.Helper()
	listener, err := net.Listen("tcp", net.JoinHostPort(host, "0"))
	if err != nil {
		t.Fatal(err)
	}
	p := &Proxy{Addr: listener.Addr().String(), backend: backend, listener: listener, links: map[*link]struct{}{}}
	p.restored = sync.NewCond(&p.mu)
	p.wg.Go(p.accept)
	t.Cleanup(p.close)
	return p
}

// Accepted is how many connections the agent has opened.
func (p *Proxy) Accepted() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.accepted
}

// Reset closes every connection with a TCP RST, as a crashing middlebox does.
func (p *Proxy) Reset() {
	p.each(func(l *link) {
		reset(l.agent)
		reset(l.server)
	})
}

// Close closes every connection normally, with a FIN in both directions.
func (p *Proxy) Close() {
	p.each(func(l *link) {
		_ = l.agent.Close()
		_ = l.server.Close()
	})
}

// HalfOpen forgets every current connection without telling either end, like a
// NAT device that lost its table. New connections work.
func (p *Proxy) HalfOpen() {
	p.each(func(l *link) { l.lost = true })
}

// Cut stops all traffic, on old and new connections, until Restore. Data in
// flight is delivered afterwards, as TCP retransmission would do.
func (p *Proxy) Cut() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.cut = true
}

// Restore ends a Cut.
func (p *Proxy) Restore() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.cut = false
	p.restored.Broadcast()
}

// IdleTimeout forgets a connection that carried nothing for d, as NAT devices
// and stateful firewalls do.
func (p *Proxy) IdleTimeout(d time.Duration) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.idle = d
}

// Forgotten is how many connections the proxy has stopped forwarding.
func (p *Proxy) Forgotten() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	n := 0
	for l := range p.links {
		if l.lost {
			n++
		}
	}
	return n
}

func (p *Proxy) each(f func(*link)) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for l := range p.links {
		f(l)
	}
}

func reset(c net.Conn) {
	if tcp, ok := c.(*net.TCPConn); ok {
		_ = tcp.SetLinger(0)
	}
	_ = c.Close()
}

func (p *Proxy) accept() {
	for {
		agent, err := p.listener.Accept()
		if err != nil {
			return
		}
		p.wg.Go(func() { p.forward(agent) })
	}
}

func (p *Proxy) forward(agent net.Conn) {
	p.mu.Lock()
	p.accepted++
	p.mu.Unlock()
	server, err := net.Dial("tcp", p.backend)
	if err != nil {
		reset(agent)
		return
	}
	l := &link{agent: agent, server: server, last: time.Now()}
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		_ = agent.Close()
		_ = server.Close()
		return
	}
	p.links[l] = struct{}{}
	p.mu.Unlock()

	p.wg.Go(func() { p.pipe(l, server, agent) })
	p.pipe(l, agent, server)
}

// pipe copies one direction. The end of one side reaches the other only while
// the connection is not forgotten.
func (p *Proxy) pipe(l *link, from, to net.Conn) {
	buf := make([]byte, 32<<10)
	for {
		n, err := from.Read(buf)
		if !p.pass(l, n > 0) {
			if err != nil {
				return
			}
			continue
		}
		if n > 0 {
			if _, werr := to.Write(buf[:n]); werr != nil {
				err = werr
			}
		}
		if err != nil {
			_ = from.Close()
			_ = to.Close()
			return
		}
	}
}

// pass waits out a cut and reports whether the link still forwards.
func (p *Proxy) pass(l *link, traffic bool) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	for p.cut && !p.closed {
		p.restored.Wait()
	}
	if p.idle > 0 && time.Since(l.last) > p.idle {
		l.lost = true
	}
	if traffic && !l.lost {
		l.last = time.Now()
	}
	return !l.lost
}

func (p *Proxy) close() {
	_ = p.listener.Close()
	p.mu.Lock()
	p.closed = true
	p.restored.Broadcast()
	for l := range p.links {
		_ = l.agent.Close()
		_ = l.server.Close()
	}
	p.mu.Unlock()
	p.wg.Wait()
}
