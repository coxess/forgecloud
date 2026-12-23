// Package logging builds the process logger.
package logging

import (
	"io"
	"log/slog"
)

// New returns a JSON logger. Unknown levels fall back to info.
func New(w io.Writer, level string) *slog.Logger {
	var lv slog.Level
	if err := lv.UnmarshalText([]byte(level)); err != nil {
		lv = slog.LevelInfo
	}
	return slog.New(slog.NewJSONHandler(w, &slog.HandlerOptions{Level: lv}))
}
