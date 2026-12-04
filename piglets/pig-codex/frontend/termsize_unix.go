//go:build unix

package frontend

import (
	"os"
	"os/signal"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

func queryTerminalSize() (cols, rows int, ok bool) {
	// Query standard POSIX fds (1=stdout, 2=stderr, 0=stdin) without touching os.Stdout/os.Stderr.
	for _, fd := range []int{1, 2, 0} {
		if ws, err := unix.IoctlGetWinsize(fd, unix.TIOCGWINSZ); err == nil && ws != nil && ws.Col > 0 && ws.Row > 0 {
			return int(ws.Col), int(ws.Row), true
		}
	}
	if tty, err := os.Open("/dev/tty"); err == nil {
		defer tty.Close()
		if ws, err := unix.IoctlGetWinsize(int(tty.Fd()), unix.TIOCGWINSZ); err == nil && ws != nil && ws.Col > 0 && ws.Row > 0 {
			return int(ws.Col), int(ws.Row), true
		}
	}
	return 0, 0, false
}

func watchResize(stop <-chan struct{}, onResize func(cols, rows int)) {
	sigCh := make(chan os.Signal, 4)
	signal.Notify(sigCh, syscall.SIGWINCH)
	defer signal.Stop(sigCh)

	ticker := time.NewTicker(200 * time.Millisecond)
	defer ticker.Stop()

	lastCols, lastRows, _ := queryTerminalSize()
	check := func() {
		cols, rows, ok := queryTerminalSize()
		if !ok {
			return
		}
		if cols != lastCols || rows != lastRows {
			lastCols, lastRows = cols, rows
			onResize(cols, rows)
		}
	}

	for {
		select {
		case <-stop:
			return
		case <-sigCh:
			check()
		case <-ticker.C:
			check()
		}
	}
}
