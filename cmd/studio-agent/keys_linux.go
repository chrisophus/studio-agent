package main

import "syscall"

// guardKeys stops the commands the agent runs from reading its keys out of
// /proc/<pid>/environ or by attaching a debugger: a process that is not
// dumpable can be inspected only by root. The commands themselves are
// dumpable again once they exec.
func guardKeys() {
	_, _, _ = syscall.RawSyscall(syscall.SYS_PRCTL, syscall.PR_SET_DUMPABLE, 0, 0)
}

// dumpable reports whether the process is dumpable.
func dumpable() bool {
	r, _, _ := syscall.RawSyscall(syscall.SYS_PRCTL, syscall.PR_GET_DUMPABLE, 0, 0)
	return r == 1
}
