//go:build !windows

package main

// prepareConsole is a no-op outside Windows.
func prepareConsole() {}
