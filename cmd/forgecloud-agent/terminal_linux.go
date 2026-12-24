package main

import (
	"context"
	"fmt"
	"os"
	"strings"
	"syscall"
	"unsafe"
)

// readHidden prompts on the terminal and reads one line without showing it.
func readHidden(ctx context.Context, tty *os.File, prompt string) (string, error) {
	fd := tty.Fd()
	old, err := termios(fd, syscall.TCGETS, nil)
	if err != nil {
		return "", fmt.Errorf("not a terminal: %w", err)
	}
	quiet := *old
	quiet.Lflag &^= syscall.ECHO | syscall.ECHONL
	quiet.Lflag |= syscall.ICANON | syscall.ISIG
	if _, err := termios(fd, syscall.TCSETS, &quiet); err != nil {
		return "", err
	}
	// Restored however this ends, or the shell would stay silent.
	defer func() {
		_, _ = termios(fd, syscall.TCSETS, old)
		fmt.Fprintln(tty)
	}()
	if _, err := fmt.Fprint(tty, prompt); err != nil {
		return "", err
	}

	type result struct {
		line string
		err  error
	}
	done := make(chan result, 1)
	// The read cannot be interrupted. After a signal the process exits.
	go func() {
		var line strings.Builder
		buf := make([]byte, 1)
		for {
			n, err := tty.Read(buf)
			if n > 0 && buf[0] == '\n' {
				done <- result{line: line.String()}
				return
			}
			line.Write(buf[:n])
			if err != nil {
				done <- result{err: err}
				return
			}
		}
	}()
	select {
	case r := <-done:
		return r.line, r.err
	case <-ctx.Done():
		return "", context.Cause(ctx)
	}
}

// termios gets (with a nil value) or sets the terminal attributes of fd.
func termios(fd uintptr, request uintptr, value *syscall.Termios) (*syscall.Termios, error) {
	if value == nil {
		value = &syscall.Termios{}
	}
	if _, _, errno := syscall.Syscall(syscall.SYS_IOCTL, fd, request, uintptr(unsafe.Pointer(value))); errno != 0 {
		return nil, errno
	}
	return value, nil
}
