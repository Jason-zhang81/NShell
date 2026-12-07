//go:build windows && 386

package main

// setClassLongPtrName selects the 32-bit entry point.
const setClassLongPtrName = "SetClassLongW"
