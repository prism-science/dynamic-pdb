//go:build unix

package mmtbx

import (
	"errors"
	"os/exec"
	"syscall"
)

// stopWholeProcessGroup starts the command in a process group of its own and makes cancelling it
// (a timeout) kill that whole group. A script's children (Reduce and Probe under MolProbity) then
// stop with it instead of running on, unbounded, while the job scores the next model.
func stopWholeProcessGroup(command *exec.Cmd) {
	command.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	command.Cancel = func() error {
		// The group's id is the script's pid (Setpgid); a negative pid signals the whole group.
		err := syscall.Kill(-command.Process.Pid, syscall.SIGKILL)
		if errors.Is(err, syscall.ESRCH) {
			return nil
		}
		return err
	}
}
