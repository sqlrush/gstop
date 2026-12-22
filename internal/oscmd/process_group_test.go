//go:build darwin || linux

package oscmd

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"gstop/internal/logging"
)

func TestForegroundCancellationKillsShellDescendants(t *testing.T) {
	for _, useCancel := range []bool{false, true} {
		name := "timeout"
		if useCancel {
			name = "cancel"
		}
		t.Run(name, func(t *testing.T) {
			timeout := 150 * time.Millisecond
			if useCancel {
				timeout = 30 * time.Second
			}
			runner := New(logging.New("process-group-test", ""), time.Second, timeout)
			t.Cleanup(runner.Cancel)
			command, pidFile := descendantCommand(t)
			done := make(chan bool, 1)
			go func() { _, ok := runner.Run(command, true); done <- ok }()
			pid := readChildPID(t, pidFile)
			t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGKILL) })
			if useCancel {
				runner.Cancel()
			}
			select {
			case ok := <-done:
				if ok {
					t.Fatal("canceled command succeeded")
				}
			case <-time.After(time.Second):
				t.Fatal("foreground cancellation did not return")
			}
			assertChildStopped(t, pid)
		})
	}
}

func TestBackgroundCancellationKillsShellDescendants(t *testing.T) {
	for _, useCancel := range []bool{false, true} {
		name := "timeout"
		if useCancel {
			name = "cancel"
		}
		t.Run(name, func(t *testing.T) {
			runner := New(logging.New("background-group-test", ""), time.Second)
			t.Cleanup(runner.Cancel)
			command, pidFile := descendantCommand(t)
			timeout := 150 * time.Millisecond
			if useCancel {
				timeout = 30 * time.Second
			}
			runner.RunBackground(command, timeout)
			pid := readChildPID(t, pidFile)
			t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGKILL) })
			if useCancel {
				runner.Cancel()
			}
			assertChildStopped(t, pid)
		})
	}
}

func TestBackgroundEscalatesForTERMResistantDescendants(t *testing.T) {
	runner := New(logging.New("background-escalation-test", ""), time.Second)
	t.Cleanup(runner.Cancel)
	command, pidFile := descendantCommand(t)
	runner.RunBackground("trap '' TERM; "+command, 100*time.Millisecond)
	pid := readChildPID(t, pidFile)
	t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGKILL) })
	// SIGTERM must get a grace period before the hard group kill. The shell
	// and its sleep child both inherit the ignored TERM disposition here.
	time.Sleep(200 * time.Millisecond)
	if err := syscall.Kill(pid, 0); err != nil {
		t.Fatalf("background descendant did not receive the TERM grace period: %v", err)
	}
	assertChildStoppedWithin(t, pid, 6*time.Second)
}

func descendantCommand(t *testing.T) (string, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "child.pid")
	return fmt.Sprintf("sleep 30 & child=$!; printf '%%s' \"$child\" > '%s'; wait", strings.ReplaceAll(path, "'", "'\\''")), path
}

func readChildPID(t *testing.T, path string) int {
	t.Helper()
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		if data, err := os.ReadFile(path); err == nil {
			if pid, err := strconv.Atoi(string(data)); err == nil && pid > 0 {
				return pid
			}
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("shell did not report its child PID")
	return 0
}

func assertChildStopped(t *testing.T, pid int) {
	t.Helper()
	assertChildStoppedWithin(t, pid, time.Second)
}

func assertChildStoppedWithin(t *testing.T, pid int, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if err := syscall.Kill(pid, 0); err == syscall.ESRCH {
			return
		}
		// A zombie has already stopped; Linux containers need not run a reaper.
		if out, err := exec.Command("ps", "-o", "stat=", "-p", strconv.Itoa(pid)).Output(); err != nil || strings.HasPrefix(strings.TrimSpace(string(out)), "Z") {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("shell child %d remained running after cancellation", pid)
}
