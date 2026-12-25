package local

import (
	"errors"
	"fmt"
	"os/exec"
	"syscall"
)

// agentNice is how far what agents run steps back for the owner's programs:
// they get the processors first, and agents take what is left.
const agentNice = 10

// StartYielding starts cmd, which leads its own process group, at a lower
// priority than the owner's programs. What cmd starts inherits it.
func StartYielding(cmd *exec.Cmd) error {
	if err := cmd.Start(); err != nil {
		return err
	}
	err := syscall.Setpriority(syscall.PRIO_PGRP, cmd.Process.Pid, agentNice)
	// ESRCH is a command that already ended, and EACCES one that yields more
	// already, as this process does.
	if err == nil || errors.Is(err, syscall.ESRCH) || errors.Is(err, syscall.EACCES) {
		return nil
	}
	return errors.Join(fmt.Errorf("lower the priority of %s: %w", cmd.Path, err), syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL), cmd.Wait())
}
