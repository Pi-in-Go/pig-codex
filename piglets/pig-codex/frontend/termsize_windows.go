//go:build windows

package frontend

import (
	"time"

	"golang.org/x/sys/windows"
)

func queryTerminalSize() (cols, rows int, ok bool) {
	for _, std := range []uint32{windows.STD_OUTPUT_HANDLE, windows.STD_ERROR_HANDLE, windows.STD_INPUT_HANDLE} {
		h, err := windows.GetStdHandle(std)
		if err != nil || h == 0 || h == windows.InvalidHandle {
			continue
		}
		var info windows.ConsoleScreenBufferInfo
		if err := windows.GetConsoleScreenBufferInfo(h, &info); err == nil {
			w := int(info.Window.Right - info.Window.Left + 1)
			hRows := int(info.Window.Bottom - info.Window.Top + 1)
			if w > 0 && hRows > 0 {
				return w, hRows, true
			}
		}
	}
	return 0, 0, false
}

func watchResize(stop <-chan struct{}, onResize func(cols, rows int)) {
	ticker := time.NewTicker(200 * time.Millisecond)
	defer ticker.Stop()

	lastCols, lastRows, _ := queryTerminalSize()
	for {
		select {
		case <-stop:
			return
		case <-ticker.C:
			cols, rows, ok := queryTerminalSize()
			if !ok {
				continue
			}
			if cols != lastCols || rows != lastRows {
				lastCols, lastRows = cols, rows
				onResize(cols, rows)
			}
		}
	}
}
