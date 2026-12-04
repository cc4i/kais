//go:build !unix

package agent

import (
	"errors"
	"os"
	"os/exec"
)

func configureStdioProcAttr(_ *exec.Cmd) {}

func signalStdioProcessGroup(pid int, _ bool) error {
	if pid <= 0 {
		return nil
	}
	proc, err := os.FindProcess(pid)
	if err != nil {
		return nil
	}
	err = proc.Kill()
	if errors.Is(err, os.ErrProcessDone) {
		return nil
	}
	return err
}

func isStdioProcessGroupAlive(_ int) bool {
	return false
}

func isStdioProcessAlive(_ int) bool {
	return false
}
