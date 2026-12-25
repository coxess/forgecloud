// Package logs stores deployment logs and passes lines and change notices to
// the dashboard. See docs/04-api/deployment-api.md.
package logs

import (
	"context"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
)

const (
	// MaxLine is the longest line kept, as the agent limits them.
	MaxLine = 16 << 10
	// MaxDeploymentBytes bounds the stored log of one deployment.
	MaxDeploymentBytes = 10 << 20
	// MaxPage is the most lines one request returns.
	MaxPage = 1000
)

// Line is one log line.
type Line struct {
	Seq      int64
	Stream   string // system, stdout or stderr
	Phase    string
	LoggedAt time.Time
	Content  string
}

// Store persists deployment logs.
type Store interface {
	// Append stores the lines it does not have yet, up to limit bytes per
	// deployment. Lines beyond it are dropped and the log is marked truncated.
	Append(ctx context.Context, deploymentID uuid.UUID, lines []Line, limit int64) error
	// Lines returns lines after a sequence number, in order.
	Lines(ctx context.Context, deploymentID uuid.UUID, after int64, limit int) ([]Line, error)
	Truncated(ctx context.Context, deploymentID uuid.UUID) (bool, error)
}

// Clean makes a line of an agent storable.
func Clean(l Line) Line {
	l.Content = strings.ReplaceAll(strings.ToValidUTF8(l.Content, "\uFFFD"), "\x00", "")
	if len(l.Content) > MaxLine {
		cut := MaxLine
		for !utf8.RuneStart(l.Content[cut]) {
			cut--
		}
		l.Content = l.Content[:cut]
	}
	l.Phase = strings.ReplaceAll(strings.ToValidUTF8(l.Phase, ""), "\x00", "")
	if len(l.Phase) > 32 {
		l.Phase = strings.ToValidUTF8(l.Phase[:32], "")
	}
	switch l.Stream {
	case "system", "stdout", "stderr":
	default:
		l.Stream = "system"
	}
	return l
}
