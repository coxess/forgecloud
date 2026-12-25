// Package logship splits, scrubs, batches and uploads deployment logs and
// runtime log tails, and resends what was not acknowledged. See
// docs/02-architecture/remote-agent.md#logs.
package logship

import (
	"bufio"
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"google.golang.org/protobuf/encoding/protodelim"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	agentv1 "github.com/coxess/forgecloud/internal/gen/agentv1"
)

// Limits of docs/02-architecture/remote-agent.md#logs.
const (
	MaxLine   = 16 << 10
	MaxBatch  = 64 << 10
	MaxMemory = 1 << 20  // unacknowledged lines of one log, held in memory
	MaxSpool  = 10 << 20 // and in its file
	interval  = 250 * time.Millisecond
	// Shorter values would blank out ordinary words.
	minSecret = 4
)

type key struct {
	id   string
	tail bool
}

// Shipper holds the logs that the Control Plane has not yet acknowledged.
type Shipper struct {
	dir    string
	logger *slog.Logger

	maxMemory, maxSpool int // tests lower these

	mu        sync.Mutex
	changed   *sync.Cond
	logs      map[key]*Log
	connected bool
	wake      chan struct{}
}

// New returns a Shipper spooling into dir, which must exist.
func New(dir string, logger *slog.Logger) *Shipper {
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	s := &Shipper{dir: dir, logger: logger, maxMemory: MaxMemory, maxSpool: MaxSpool, logs: map[key]*Log{}, wake: make(chan struct{}, 1)}
	s.changed = sync.NewCond(&s.mu)
	return s
}

// Log is the log of one job or tail. Its fields are guarded by Shipper.mu.
type Log struct {
	s       *Shipper
	key     key
	ctx     context.Context
	stop    func() bool
	secrets []string // longest first
	longest int
	phase   string

	mem       []*agentv1.LogLine
	memBytes  int
	first     uint64 // sequence number of mem[0], the first line is 1
	sent      int    // lines of mem sent on the current stream
	spool     *os.File
	spooled   int64 // bytes written to the file
	read      int64 // bytes of it loaded back into mem
	truncated bool
	closed    bool
}

// Job returns the log of a job. When ctx ends, writes stop waiting for the
// Control Plane. Secrets are blanked out of every line.
func (s *Shipper) Job(ctx context.Context, jobID string, secrets []string) *Log {
	return s.open(ctx, key{id: jobID}, secrets)
}

// Tail returns the log of a runtime log tail, which is not kept once closed.
func (s *Shipper) Tail(ctx context.Context, tailID string) *Log {
	return s.open(ctx, key{id: tailID, tail: true}, nil)
}

func (s *Shipper) open(ctx context.Context, k key, secrets []string) *Log {
	l := &Log{s: s, key: k, ctx: ctx, first: 1}
	for _, secret := range secrets {
		for part := range strings.SplitSeq(secret, "\n") {
			if part = strings.TrimSuffix(part, "\r"); len(part) >= minSecret {
				l.secrets = append(l.secrets, part)
				l.longest = max(l.longest, len(part))
			}
		}
	}
	slices.SortFunc(l.secrets, func(a, b string) int { return len(b) - len(a) })
	l.stop = context.AfterFunc(ctx, func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.changed.Broadcast()
	})
	s.mu.Lock()
	defer s.mu.Unlock()
	s.logs[k] = l
	return l
}

// Scrub blanks the secrets of this log out of text.
func (l *Log) Scrub(text string) string {
	for _, secret := range l.secrets {
		text = strings.ReplaceAll(text, secret, "***")
	}
	return text
}

// SetPhase names the phase of the lines that follow.
func (l *Log) SetPhase(phase string) {
	l.s.mu.Lock()
	defer l.s.mu.Unlock()
	l.phase = phase
}

// System adds a line of the agent's own.
func (l *Log) System(message string) {
	w := l.Writer(agentv1.LogStream_LOG_STREAM_SYSTEM)
	_, _ = io.WriteString(w, message)
	_ = w.Close()
}

// Writer splits what is written into lines of the stream. Close flushes the
// last one. A write may block while the Control Plane is slow.
func (l *Log) Writer(stream agentv1.LogStream) io.WriteCloser {
	return &writer{log: l, stream: stream}
}

type writer struct {
	log    *Log
	stream agentv1.LogStream
	mu     sync.Mutex
	buf    []byte
}

func (w *writer) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	n := len(p)
	for len(p) > 0 {
		chunk := p[:min(len(p), MaxLine)]
		end := slices.Index(chunk, '\n')
		if end >= 0 {
			w.buf = append(w.buf, chunk[:end]...)
			p = p[end+1:]
			w.flush()
			continue
		}
		w.buf = append(w.buf, chunk...)
		p = p[len(chunk):]
		// Keep enough after the cut that no secret can straddle it.
		for len(w.buf) > MaxLine+w.log.longest {
			text := w.log.Scrub(string(w.buf))
			line, rest := cut(text)
			w.log.line(w.stream, line)
			w.buf = append(w.buf[:0], rest...)
		}
	}
	return n, nil
}

// cut splits text at the line limit, between two characters.
func cut(text string) (line, rest string) {
	if len(text) <= MaxLine {
		return text, ""
	}
	at := MaxLine
	for at > MaxLine-utf8.UTFMax && !utf8.RuneStart(text[at]) {
		at--
	}
	return text[:at], text[at:]
}

func (w *writer) flush() {
	text := w.log.Scrub(strings.TrimSuffix(string(w.buf), "\r"))
	w.buf = w.buf[:0]
	for {
		line, rest := cut(text)
		w.log.line(w.stream, line)
		if rest == "" {
			return
		}
		text = rest
	}
}

// Close flushes an unterminated line.
func (w *writer) Close() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.buf) > 0 {
		w.flush()
	}
	return nil
}

// line queues one line, in memory or else in the spool file.
func (l *Log) line(stream agentv1.LogStream, content string) {
	s := l.s
	s.mu.Lock()
	defer s.mu.Unlock()
	line := &agentv1.LogLine{Stream: stream, Phase: l.phase, LoggedAt: timestamppb.Now(), Content: strings.ToValidUTF8(content, "?")}
	size := proto.Size(line)
	for {
		if l.closed {
			return
		}
		if l.spooled == 0 && l.memBytes+size <= s.maxMemory {
			l.mem, l.memBytes = append(l.mem, line), l.memBytes+size
			break
		}
		// Connected: hold the writer back until lines are acknowledged.
		if s.connected && l.ctx.Err() == nil && (l.spooled == 0 || l.spooled+int64(size) > int64(s.maxSpool)) {
			s.changed.Wait()
			continue
		}
		if l.key.tail {
			return // a tail that cannot be sent is of no use later
		}
		l.spill(line, size)
		break
	}
	s.poke()
}

func (s *Shipper) poke() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

func (l *Log) spill(line *agentv1.LogLine, size int) {
	if l.truncated {
		return
	}
	if l.spooled+int64(size) > int64(l.s.maxSpool) {
		l.truncated = true
		line = &agentv1.LogLine{Stream: agentv1.LogStream_LOG_STREAM_SYSTEM, Phase: l.phase, LoggedAt: line.LoggedAt,
			Content: "log truncated: the control plane was unreachable for too long"}
	}
	if l.spool == nil {
		f, err := os.CreateTemp(l.s.dir, "log-*")
		if err != nil {
			l.s.logger.Error("spool log", "error", err)
			return
		}
		l.spool = f
	}
	if _, err := l.spool.Seek(l.spooled, io.SeekStart); err != nil {
		l.s.logger.Error("spool log", "error", err)
		return
	}
	n, err := protodelim.MarshalTo(l.spool, line)
	if err != nil {
		l.s.logger.Error("spool log", "error", err)
		return
	}
	l.spooled += int64(n)
}

// refill loads spooled lines back as memory allows.
func (l *Log) refill() {
	if l.spooled == 0 {
		return
	}
	in := &counter{r: bufio.NewReader(io.NewSectionReader(l.spool, l.read, l.spooled-l.read))}
	// At least one line, however small the memory.
	for l.read+in.n < l.spooled && (len(l.mem) == 0 || l.memBytes < l.s.maxMemory/2) {
		line := &agentv1.LogLine{}
		if err := protodelim.UnmarshalFrom(in, line); err != nil {
			l.s.logger.Error("read log spool", "error", err)
			l.removeSpool()
			return
		}
		l.mem, l.memBytes = append(l.mem, line), l.memBytes+proto.Size(line)
	}
	if l.read += in.n; l.read >= l.spooled {
		l.removeSpool()
	}
}

type counter struct {
	r *bufio.Reader
	n int64
}

func (c *counter) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	return n, err
}

func (c *counter) ReadByte() (byte, error) {
	b, err := c.r.ReadByte()
	if err == nil {
		c.n++
	}
	return b, err
}

func (l *Log) removeSpool() {
	if l.spool != nil {
		_ = l.spool.Close()
		_ = os.Remove(l.spool.Name())
		l.spool = nil
	}
	l.spooled, l.read = 0, 0
}

// Flush waits until the Control Plane has acknowledged every line written so
// far, or ctx ends. A job's result is sent after it, so that the log is whole
// when the job is seen to be over.
func (l *Log) Flush(ctx context.Context) error {
	s := l.s
	stop := context.AfterFunc(ctx, func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.changed.Broadcast()
	})
	defer stop()
	s.mu.Lock()
	defer s.mu.Unlock()
	for len(l.mem) > 0 || l.spooled > 0 {
		if err := ctx.Err(); err != nil {
			return err
		}
		s.poke()
		s.changed.Wait()
	}
	return nil
}

// Close says that no more lines follow. A job log is kept until acknowledged.
func (l *Log) Close() {
	l.stop()
	s := l.s
	s.mu.Lock()
	defer s.mu.Unlock()
	l.closed = true
	if l.key.tail {
		l.mem, l.memBytes, l.sent = nil, 0, 0
		l.removeSpool()
	}
	l.forget()
	s.changed.Broadcast()
}

func (l *Log) forget() {
	if l.closed && len(l.mem) == 0 && l.spooled == 0 && l.s.logs[l.key] == l {
		delete(l.s.logs, l.key)
	}
}

// Pending reports whether lines are waiting for an acknowledgement.
func (s *Shipper) Pending() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, l := range s.logs {
		if len(l.mem) > 0 || l.spooled > 0 {
			return true
		}
	}
	return false
}

// next returns a batch of unsent lines, or nil.
func (s *Shipper) next() *agentv1.LogBatch {
	s.mu.Lock()
	defer s.mu.Unlock()
	for k, l := range s.logs {
		if l.sent >= len(l.mem) {
			continue
		}
		batch := &agentv1.LogBatch{FirstSeq: l.first + uint64(l.sent)}
		if k.tail {
			batch.Source = &agentv1.LogBatch_TailId{TailId: k.id}
		} else {
			batch.Source = &agentv1.LogBatch_JobId{JobId: k.id}
		}
		for size := 0; l.sent < len(l.mem); l.sent++ {
			size += proto.Size(l.mem[l.sent])
			if size > MaxBatch && len(batch.Lines) > 0 {
				break
			}
			batch.Lines = append(batch.Lines, l.mem[l.sent])
		}
		return batch
	}
	return nil
}

func (s *Shipper) ack(a *agentv1.LogAck) {
	k := key{id: a.GetJobId()}
	if t, ok := a.GetSource().(*agentv1.LogAck_TailId); ok {
		k = key{id: t.TailId, tail: true}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	l := s.logs[k]
	if l == nil || a.GetSeq() < l.first {
		return
	}
	n := int(min(a.GetSeq()-l.first+1, uint64(len(l.mem))))
	for _, line := range l.mem[:n] {
		l.memBytes -= proto.Size(line)
	}
	l.mem = slices.Delete(l.mem, 0, n)
	l.first += uint64(n)
	l.sent = max(l.sent-n, 0)
	l.refill()
	l.forget()
	s.changed.Broadcast()
	s.poke()
}

func (s *Shipper) setConnected(up bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.connected = up
	for _, l := range s.logs {
		l.sent = 0 // what was not acknowledged is sent again
	}
	s.changed.Broadcast()
}

// Run uploads until ctx ends, opening the stream again when it breaks.
func (s *Shipper) Run(ctx context.Context, client agentv1.AgentServiceClient) {
	for ctx.Err() == nil {
		if err := s.upload(ctx, client); err != nil && ctx.Err() == nil {
			s.logger.Warn("upload logs", "error", err)
		}
		select {
		case <-ctx.Done():
		case <-time.After(time.Second):
		}
	}
}

func (s *Shipper) upload(parent context.Context, client agentv1.AgentServiceClient) error {
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	stream, err := client.UploadLogs(ctx)
	if err != nil {
		return err
	}
	s.setConnected(true)
	defer s.setConnected(false)
	failed := make(chan error, 1)
	go func() {
		for {
			ack, err := stream.Recv()
			if err != nil {
				failed <- err
				return
			}
			s.ack(ack)
		}
	}()
	tick := time.NewTicker(interval)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case err := <-failed:
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		case <-tick.C:
		case <-s.wake:
			if !s.full() {
				continue // gather a batch
			}
		}
		for batch := s.next(); batch != nil; batch = s.next() {
			if err := stream.Send(batch); err != nil {
				return <-failed
			}
		}
	}
}

// full reports whether a batch worth sending at once is waiting.
func (s *Shipper) full() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, l := range s.logs {
		if l.sent < len(l.mem) && l.memBytes >= min(MaxBatch, s.maxMemory/2) {
			return true
		}
	}
	return false
}
