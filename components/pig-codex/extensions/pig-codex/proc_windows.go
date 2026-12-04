//go:build windows

package pigcodex

import "os/exec"

func configureProcGroup(cmd *exec.Cmd) {
	// Windows relies on exec.CommandContext's default process termination.
	_ = cmd
}
