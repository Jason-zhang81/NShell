//go:build windows && (amd64 || arm64)

package main

// setClassLongPtrName selects the 64-bit entry point.
const setClassLongPtrName = "SetClassLongPtrW"
