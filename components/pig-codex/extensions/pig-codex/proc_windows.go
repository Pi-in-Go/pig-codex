//go:build windows

package pigcodex

import (
	"os"
	"os/exec"
)

func configureProcGroup(cmd *exec.Cmd) {
	// Windows relies on exec.CommandContext's default process termination.
	_ = cmd
}

func killProcGroup(cmd *exec.Cmd) error {
	if cmd == nil || cmd.Process == nil {
		return nil
	}
	return cmd.Process.Kill()
}

func fileIdentity(info os.FileInfo) (uint64, uint64, bool) {
	_ = info
	return 0, 0, false
}

func processIsActive(pid int) bool {
	_ = pid
	return false
}

func flockFile(f *os.File) error {
	_ = f
	return nil
}

func funlockFile(f *os.File) error {
	_ = f
	return nil
}
