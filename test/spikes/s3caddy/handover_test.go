//go:build spike

package s3caddy

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/netip"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/net/dns/dnsmessage"
)

const (
	sharedName = "fc-up-app.test"
	sharedPort = 18090
)

// fakeDNS answers for one name with every address the test lists, in rotating
// order, as Docker's embedded DNS does for a network alias that several
// containers hold.
type fakeDNS struct {
	conn *net.UDPConn

	mu      sync.Mutex
	ips     []netip.Addr
	queries int
}

func startDNS(t *testing.T) *fakeDNS {
	t.Helper()
	conn, err := net.ListenUDP("udp", net.UDPAddrFromAddrPort(netip.MustParseAddrPort("127.0.0.1:0")))
	if err != nil {
		t.Fatal(err)
	}
	d := &fakeDNS{conn: conn}
	done := make(chan struct{})
	t.Cleanup(func() { _ = conn.Close(); <-done })
	go func() {
		defer close(done)
		buf := make([]byte, 1500)
		for {
			n, from, err := conn.ReadFromUDPAddrPort(buf)
			if err != nil {
				return
			}
			var msg dnsmessage.Message
			if msg.Unpack(buf[:n]) != nil || len(msg.Questions) != 1 {
				continue
			}
			reply, err := d.reply(msg).Pack()
			if err != nil {
				continue
			}
			_, _ = conn.WriteToUDPAddrPort(reply, from)
		}
	}()
	return d
}

func (d *fakeDNS) reply(query dnsmessage.Message) *dnsmessage.Message {
	question := query.Questions[0]
	reply := &dnsmessage.Message{
		Header:    dnsmessage.Header{ID: query.ID, Response: true, Authoritative: true, RecursionAvailable: true},
		Questions: query.Questions,
	}
	if !strings.EqualFold(question.Name.String(), sharedName+".") {
		reply.RCode = dnsmessage.RCodeNameError
		return reply
	}
	if question.Type != dnsmessage.TypeA {
		return reply
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	d.queries++
	for i := range d.ips {
		ip := d.ips[(d.queries+i)%len(d.ips)]
		reply.Answers = append(reply.Answers, dnsmessage.Resource{
			Header: dnsmessage.ResourceHeader{Name: question.Name, Class: dnsmessage.ClassINET, TTL: 600},
			Body:   &dnsmessage.AResource{A: ip.As4()},
		})
	}
	return reply
}

func (d *fakeDNS) set(ips ...netip.Addr) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.ips = slices.Clone(ips)
}

// sharedNameConfig routes to the shared name, resolved by the fake DNS, with
// upstream keep-alive off.
func sharedNameConfig(t *testing.T, dir, resolver string) []byte {
	t.Helper()
	var doc map[string]any
	if err := json.Unmarshal(config(t, dir, fmt.Sprintf("%s:%d", sharedName, sharedPort), true), &doc); err != nil {
		t.Fatal(err)
	}
	server := doc["apps"].(map[string]any)["http"].(map[string]any)["servers"].(map[string]any)["apps"].(map[string]any)
	proxy := server["routes"].([]any)[0].(map[string]any)["handle"].([]any)[0].(map[string]any)
	proxy["transport"] = map[string]any{
		"protocol":   "http",
		"keep_alive": map[string]any{"enabled": false},
		"resolver":   map[string]any{"addresses": []string{resolver}},
	}
	out, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// The handover of ADR-011: the new container joins the name, the old one gets
// SIGTERM and stops listening while its address is still listed, then it leaves
// the name. Caddy is never reloaded.
func TestHandoverBehindSharedName(t *testing.T) {
	addr := func(i int) netip.AddrPort {
		return netip.AddrPortFrom(netip.AddrFrom4([4]byte{127, 0, 0, byte(2 + i%2)}), sharedPort)
	}
	dns := startDNS(t)
	current := startBackendOn(t, "v0", addr(0).String())
	dns.set(addr(0).Addr())
	dir, _ := serve(t, func(dir string) []byte { return sharedNameConfig(t, dir, dns.conn.LocalAddr().String()) })

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	result := &tally{ok: map[string]int{}, staleConns: map[string]bool{}, badConns: map[string]bool{}}
	wg := runLoad(ctx, result)
	time.Sleep(3 * time.Second)

	const handovers = 8
	for i := 1; i <= handovers; i++ {
		next := startBackendOn(t, fmt.Sprintf("v%d", i), addr(i).String())
		dns.set(addr(i-1).Addr(), addr(i).Addr())
		time.Sleep(2 * time.Second)
		stopCtx, stop := context.WithTimeout(context.Background(), 30*time.Second)
		err := current.srv.Shutdown(stopCtx) // returns once requests in progress end
		stop()
		if err != nil {
			t.Fatalf("stop %s: %v", current.version, err)
		}
		dns.set(addr(i).Addr())
		current = next
		time.Sleep(time.Second)
	}
	cancel()
	wg.Wait()

	served, total := map[string]int{}, 0
	for k, n := range result.ok {
		served[k[strings.LastIndexByte(k, ' ')+1:]] += n
		total += n
	}
	dns.mu.Lock()
	queries := dns.queries
	dns.mu.Unlock()
	t.Logf("handovers=%d ok=%d failed=%d dns_queries=%d served=%v", handovers, total, len(result.failures), queries, served)
	for i, failure := range result.failures {
		if i == 10 {
			break
		}
		t.Logf("failure: %s", failure)
	}
	if len(served) != handovers+1 {
		t.Errorf("only %d of %d backends served requests", len(served), handovers+1)
	}
	if len(result.failures) > 0 {
		logCaddyErrors(t, filepath.Join(dir, "caddy.log"))
		t.Errorf("%d requests failed", len(result.failures))
	}
}
