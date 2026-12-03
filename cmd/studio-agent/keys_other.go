//go:build !linux

package main

// guardKeys does nothing here: the sandboxes the agent runs in are Linux.
func guardKeys() {}
