//go:build !windows

package main

import "errors"

// runWindow is unavailable outside Windows; the caller falls back to a browser.
func runWindow(string, string) error {
	return errors.New("内嵌窗口仅在 Windows 上可用")
}
