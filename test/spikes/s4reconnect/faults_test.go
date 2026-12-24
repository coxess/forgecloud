//go:build spike

package s4reconnect

import (
	"fmt"
	"math/rand/v2"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// limit is the pass condition of spike S-4.
const limit = 60 * time.Second

// An injection breaks something and returns the time from which the network and
// the Control Plane work again, which for most faults is the fault itself.
type injection func(*rig) time.Time

func reset(r *rig) time.Time {
	at := time.Now()
	r.proxy.Reset()
	return at
}

func cleanClose(r *rig) time.Time {
	at := time.Now()
	r.proxy.Close()
	return at
}

func mappingLost(r *rig) time.Time {
	at := time.Now()
	r.proxy.HalfOpen()
	return at
}

// blackhole drops everything in both directions, on old and new connections.
func blackhole(d time.Duration) injection {
	return func(r *rig) time.Time {
		r.proxy.Cut()
		time.Sleep(d)
		at := time.Now()
		r.proxy.Restore()
		return at
	}
}

func controlPlaneDown(d time.Duration) injection {
	return func(r *rig) time.Time { return r.restart(d) }
}

type fault struct {
	inject injection
	// survivable is set when the stream may outlive the fault.
	survivable bool
}

// result is one run. Durations count from the fault, and are zero for things
// that did not happen.
type result struct {
	age       time.Duration // of the newest heartbeat when the fault hit
	agent     time.Duration // until the agent gave up the stream
	server    time.Duration // until the gateway closed it
	offline   time.Duration // until the server was shown offline
	total     time.Duration // until heartbeats again
	after     time.Duration // the same, from the end of the fault
	dials     int
	waits     []time.Duration // backoff delays
	agentWhy  string
	serverWhy string
}

func (r *rig) measure(f fault) result {
	r.t.Helper()
	dials := r.proxy.Accepted()
	res := result{age: time.Since(r.lastBeat())}
	at := time.Now()
	restored := f.inject(r)
	var back time.Time
	r.wait(5*time.Minute, "heartbeats again", func() (ok bool) {
		back, ok = r.recovered(at, restored, !f.survivable)
		return ok
	})
	time.Sleep(200 * time.Millisecond) // for the other side to log
	res.total, res.after = back.Sub(at), back.Sub(restored)
	res.dials = r.proxy.Accepted() - dials
	if e := r.tl.since(at, "agent", "connection lost"); len(e) > 0 {
		res.agent = e[0].at.Sub(at)
	}
	for _, e := range r.tl.since(at, "agent", "connection lost", "connection failed") {
		res.waits = append(res.waits, e.retry)
		if res.agentWhy == "" {
			res.agentWhy = e.detail
		}
	}
	if e := r.tl.since(at, "server", "agent disconnected"); len(e) > 0 {
		res.server, res.serverWhy = e[0].at.Sub(at), e[0].detail
	}
	if e := r.tl.since(at, "server", "server offline"); len(e) > 0 {
		res.offline = e[0].at.Sub(at)
	}
	return res
}

var summary struct {
	sync.Mutex
	runs  map[string][]result
	lines []string // observations that are not one fault and one recovery
}

func record(name string, res result) {
	summary.Lock()
	defer summary.Unlock()
	if summary.runs == nil {
		summary.runs = map[string][]result{}
	}
	summary.runs[name] = append(summary.runs[name], res)
	fmt.Printf("RUN %q age=%s agent=%s server=%s offline=%s total=%s after=%s dials=%d waits=%v agent_why=%q server_why=%q\n",
		name, sec(res.age), sec(res.agent), sec(res.server), sec(res.offline), sec(res.total), sec(res.after),
		res.dials, res.waits, res.agentWhy, res.serverWhy)
}

func observed(line string) {
	summary.Lock()
	defer summary.Unlock()
	summary.lines = append(summary.lines, line)
	fmt.Println("OBSERVED " + line)
}

func sec(d time.Duration) string {
	if d == 0 {
		return "-"
	}
	return strconv.FormatFloat(d.Seconds(), 'f', 2, 64) + "s"
}

// spanOf is "min / median / max" of the runs where the value happened.
func spanOf(runs []result, value func(result) time.Duration) (string, time.Duration) {
	var all []time.Duration
	for _, r := range runs {
		if v := value(r); v != 0 {
			all = append(all, v)
		}
	}
	if len(all) == 0 {
		return "never", 0
	}
	slices.Sort(all)
	text := fmt.Sprintf("%s / %s / %s", sec(all[0]), sec(all[len(all)/2]), sec(all[len(all)-1]))
	if len(all) < len(runs) {
		text += fmt.Sprintf(" (%d of %d)", len(all), len(runs))
	}
	return text, all[len(all)-1]
}

func TestMain(m *testing.M) {
	code := m.Run()
	names := make([]string, 0, len(summary.runs))
	for name := range summary.runs {
		names = append(names, name)
	}
	slices.Sort(names)
	fmt.Println("\nSUMMARY (min / median / max)")
	fmt.Println("| Scenario | Runs | Agent gives up | Gateway closes stream | Shown offline | Heartbeats again, from fault | From end of fault | Within 60 s |")
	fmt.Println("|---|---|---|---|---|---|---|---|")
	for _, name := range names {
		runs := summary.runs[name]
		agent, _ := spanOf(runs, func(r result) time.Duration { return r.agent })
		server, _ := spanOf(runs, func(r result) time.Duration { return r.server })
		offline, _ := spanOf(runs, func(r result) time.Duration { return r.offline })
		total, _ := spanOf(runs, func(r result) time.Duration { return r.total })
		after, worst := spanOf(runs, func(r result) time.Duration { return r.after })
		verdict := "yes"
		if worst > limit {
			verdict = "**no**"
		}
		fmt.Printf("| %s | %d | %s | %s | %s | %s | %s | %s |\n",
			name, len(runs), agent, server, offline, total, after, verdict)
	}
	slices.Sort(summary.lines)
	fmt.Println()
	fmt.Println(strings.Join(summary.lines, "\n"))
	os.Exit(code)
}

// Faults that both ends see at once run one at a time, so that nothing disturbs
// their millisecond timings.
func TestVisibleFaults(t *testing.T) {
	for _, s := range []struct {
		name   string
		inject injection
	}{
		{"01 connection reset", reset},
		{"02 clean close", cleanClose},
		{"03 Control Plane restart, no downtime", controlPlaneDown(0)},
	} {
		for i := range 10 {
			t.Run(fmt.Sprintf("%s/%d", s.name, i), func(t *testing.T) {
				r := start(t, setup{})
				r.waitAge(rand.N(time.Second))
				record(s.name, r.measure(fault{inject: s.inject}))
			})
		}
	}
}

// repeat runs n parallel subtests.
func repeat(t *testing.T, n int, run func(t *testing.T, i int)) {
	for i := range n {
		t.Run(strconv.Itoa(i), func(t *testing.T) {
			t.Parallel()
			run(t, i)
		})
	}
}

// spread places the i-th of n faults across the 15 s heartbeat interval.
func spread(i, n int) time.Duration {
	return 500*time.Millisecond + time.Duration(i)*14*time.Second/time.Duration(max(n-1, 1))
}

// once runs a single fault against a new agent, age after a heartbeat.
func once(t *testing.T, name string, s setup, age time.Duration, f fault) {
	r := start(t, s)
	r.waitAge(age)
	record(name, r.measure(f))
}

// The proxy forgets the connection and tells neither end, like a NAT device or
// a firewall that lost its table. New connections work.
func TestMappingLost(t *testing.T) {
	t.Parallel()
	repeat(t, 8, func(t *testing.T, i int) {
		once(t, "04 NAT mapping lost", setup{}, spread(i, 8), fault{inject: mappingLost})
	})
}

func TestBlackhole(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name string
		s    setup
		d    time.Duration
		runs int
	}{
		{"05 blackhole 20 s", setup{}, 20 * time.Second, 5},
		{"06 blackhole 60 s", setup{}, time.Minute, 5},
		{"07 blackhole 180 s", setup{}, 3 * time.Minute, 5},
		{"08 blackhole 300 s", setup{}, 5 * time.Minute, 5},
		{"24 tuned: blackhole 180 s", setup{backoffMax: tuned}, 3 * time.Minute, 5},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			repeat(t, c.runs, func(t *testing.T, i int) {
				once(t, c.name, c.s, spread(i, c.runs),
					fault{inject: blackhole(c.d), survivable: c.d < 25*time.Second})
			})
		})
	}
}

func TestControlPlaneDown(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name string
		s    setup
		d    time.Duration
	}{
		{"09 Control Plane down 30 s", setup{}, 30 * time.Second},
		{"10 Control Plane down 90 s", setup{}, 90 * time.Second},
		{"11 Control Plane down 180 s", setup{}, 3 * time.Minute},
		{"23 tuned: Control Plane down 90 s", setup{backoffMax: tuned}, 90 * time.Second},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			repeat(t, 5, func(t *testing.T, i int) {
				once(t, c.name, c.s, spread(i, 5), fault{inject: controlPlaneDown(c.d)})
			})
		})
	}
}

// flapping drops the connection six times in quick succession, which raises the
// backoff to its maximum, and then loses the mapping.
func flapping(t *testing.T, name string, s setup, age time.Duration) {
	r := start(t, s)
	for range 6 {
		r.measure(fault{inject: reset})
	}
	r.waitAge(age)
	record(name, r.measure(fault{inject: mappingLost}))
}

// tuned is the maximum backoff the report proposes.
const tuned = 15 * time.Second

func TestMappingLostAfterFlapping(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name string
		s    setup
		runs int
	}{
		{"12 mapping lost after 6 quick resets", setup{}, 8},
		// The longest delays the jitter allows, to show the bound.
		{"13 the same, worst draw", setup{worstDraw: true}, 2},
		{"21 tuned: mapping lost after 6 quick resets", setup{backoffMax: tuned}, 8},
		{"22 tuned: the same, worst draw", setup{backoffMax: tuned, worstDraw: true}, 2},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			repeat(t, c.runs, func(t *testing.T, i int) {
				age := spread(i, c.runs)
				if c.s.worstDraw {
					age = spread(0, 1) // just after a heartbeat, the slowest to notice
				}
				flapping(t, c.name, c.s, age)
			})
		})
	}
}

// A NAT device forgets connections that carry nothing for idle. The stream is
// watched for window.
func TestIdleNAT(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ idle, window time.Duration }{
		{20 * time.Second, 5 * time.Minute},
		{10 * time.Second, 5 * time.Minute},
	} {
		t.Run(c.idle.String(), func(t *testing.T) {
			t.Parallel()
			repeat(t, 3, func(t *testing.T, i int) {
				r := start(t, setup{})
				r.proxy.IdleTimeout(c.idle)
				begin, dials, last := time.Now(), r.proxy.Accepted(), r.lastBeat()
				beats, gap := 0, time.Duration(0)
				for time.Since(begin) < c.window {
					if beat := r.lastBeat(); beat.After(last) {
						gap, last, beats = max(gap, beat.Sub(last)), beat, beats+1
					}
					time.Sleep(100 * time.Millisecond)
				}
				gap = max(gap, time.Since(last))
				observed(fmt.Sprintf("idle NAT %v, run %d, watched %v: %d reconnects, %d heartbeats, longest silence %s, shown offline %d times",
					c.idle, i, c.window, r.proxy.Accepted()-dials, beats, sec(gap),
					len(r.tl.since(begin, "server", "server offline"))))
			})
		})
	}
}
