package main

import (
	"syscall"
)

// prepareConsole switches the attached console to UTF-8 so Chinese log output
// is readable when stdout is redirected or captured by another tool.
func prepareConsole() {
	const cpUTF8 = 65001
	kernel32 := syscall.NewLazyDLL("kernel32.dll")
	setConsoleOutputCP := kernel32.NewProc("SetConsoleOutputCP")
	setConsoleOutputCP.Call(cpUTF8)
}
