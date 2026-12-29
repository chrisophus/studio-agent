//go:build !linux

package boxmount

import "os/exec"

// Attach does nothing: the sandbox works on Linux only.
func Attach(*exec.Cmd) {}
