//go:build !unix && !windows

package frontend

func queryTerminalSize() (cols, rows int, ok bool) {
	return 0, 0, false
}

func watchResize(stop <-chan struct{}, _ func(cols, rows int)) {
	<-stop
}
