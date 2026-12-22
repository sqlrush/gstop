//go:build !darwin && !linux

package oscmd

import (
	"os/exec"
	"time"
)

// gstop's supported platforms are Linux and Darwin. Keep other builds using
// exec.CommandContext's standard process cancellation.
func isolateCommand(_ *exec.Cmd, _ time.Duration) func() { return func() {} }
