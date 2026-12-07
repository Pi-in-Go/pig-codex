//go:build !darwin && !linux

package pigcodex

import (
	"errors"
	"os"
	"os/exec"
)

func openExecPTY() (*os.File, *os.File, error) {
	return nil, nil, errors.New("PTY allocation unsupported on this platform")
}

func configurePTYCmd(_ *exec.Cmd, _ *os.File) {}
