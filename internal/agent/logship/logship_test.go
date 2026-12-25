package logship

import (
	"context"
	"io"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	agentv1 "github.com/coxess/forgecloud/internal/gen/agentv1"
)

// drain acknowledges every batch and returns "seq content" lines.
func drain(s *Shipper) (out []string) {
	for batch := s.next(); batch != nil; batch = s.next() {
		for i, line := range batch.Lines {
			out = append(out, strconv.FormatUint(batch.FirstSeq+uint64(i), 10)+" "+line.Content)
		}
		s.ack(&agentv1.LogAck{Source: &agentv1.LogAck_JobId{JobId: batch.GetJobId()}, Seq: batch.FirstSeq + uint64(len(batch.Lines)) - 1})
	}
	return out
}

func TestSplitAndScrub(t *testing.T) {
	s := New(t.TempDir(), nil)
	l := s.Job(t.Context(), "j", []string{"hunter22", "ab"})
	w := l.Writer(agentv1.LogStream_LOG_STREAM_STDOUT)
	_, _ = io.WriteString(w, "token hun")
	_, _ = io.WriteString(w, "ter22 ab\r\n\nlast hunter22\n")
	// A secret straddling the line limit.
	_, _ = io.WriteString(w, strings.Repeat("x", MaxLine-3)+"hunter22"+strings.Repeat("y", 40))
	_ = w.Close()
	got := drain(s)
	if len(got) != 5 || !slices.Equal(got[:3], []string{"1 token *** ab", "2 ", "3 last ***"}) {
		t.Fatalf("%d lines: %.80q", len(got), got)
	}
	if joined := got[3][2:] + got[4][2:]; strings.Contains(joined, "hunter") || len(got[3]) != MaxLine+2 {
		t.Error("the secret was not blanked across the cut")
	}
	l.Close()
	if s.Pending() {
		t.Error("lines are still pending")
	}
}

func TestResumeThroughSpool(t *testing.T) {
	s := New(t.TempDir(), nil)
	s.maxMemory = 200
	l := s.Job(t.Context(), "j", nil)
	for i := range 40 {
		l.System("line " + strconv.Itoa(i))
	}
	l.Close()
	s.setConnected(true)
	first := s.next() // sent, never acknowledged
	s.setConnected(false)
	s.setConnected(true)
	got := drain(s)
	if first == nil || len(got) != 40 || got[0] != "1 line 0" || got[39] != "40 line 39" {
		t.Fatal(got)
	}
	if s.Pending() || len(s.logs) != 0 {
		t.Error("the log was not released")
	}
}

func TestBackPressureAndCap(t *testing.T) {
	s := New(t.TempDir(), nil)
	s.maxMemory, s.maxSpool = 100, 300
	s.setConnected(true)
	ctx, cancel := context.WithCancel(t.Context())
	l := s.Job(ctx, "j", nil)
	written := make(chan struct{})
	go func() {
		defer close(written)
		for range 100 {
			l.System("0123456789012345678901234567890123456789")
		}
	}()
	select {
	case <-written:
		t.Fatal("writes did not wait for acknowledgements")
	case <-time.After(50 * time.Millisecond):
	}
	cancel()
	<-written
	got := drain(s)
	if len(got) == 0 || len(got) > 20 || !strings.Contains(got[len(got)-1], "truncated") {
		t.Error(len(got), got)
	}
}
