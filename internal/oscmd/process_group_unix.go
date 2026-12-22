//go:build darwin || linux

package oscmd

import (
	"errors"
	"os"
	"os/exec"
	"sync"
	"syscall"
	"time"
)

// isolateCommand makes the shell and its descendants one cancellable unit.
// WaitDelay alone kills only /bin/sh and can leave pipeline children running.
func isolateCommand(cmd *exec.Cmd, grace time.Duration) func() {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	var mu sync.Mutex
	var escalation *time.Timer
	finished := false
	signal := func(sig syscall.Signal) error {
		if cmd.Process == nil {
			return os.ErrProcessDone
		}
		err := syscall.Kill(-cmd.Process.Pid, sig)
		if errors.Is(err, syscall.ESRCH) {
			return os.ErrProcessDone
		}
		return err
	}
	cmd.Cancel = func() error {
		mu.Lock()
		defer mu.Unlock()
		if finished {
			return os.ErrProcessDone
		}
		if grace <= 0 {
			return signal(syscall.SIGKILL)
		}
		err := signal(syscall.SIGTERM)
		if err == nil {
			escalation = time.AfterFunc(grace, func() {
				mu.Lock()
				defer mu.Unlock()
				if !finished {
					_ = signal(syscall.SIGKILL)
				}
			})
		}
		return err
	}
	return func() {
		mu.Lock()
		defer mu.Unlock()
		finished = true
		if escalation != nil {
			escalation.Stop()
		}
		// The shell may exit before a descendant (including after SIGTERM).
		// Once the command is finished it must not leave untracked children.
		_ = signal(syscall.SIGKILL)
	}
}
