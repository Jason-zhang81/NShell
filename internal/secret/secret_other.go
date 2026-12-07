//go:build !windows

package secret

// Seal is unavailable on non-Windows platforms.
func Seal(string) (string, error) { return "", ErrUnavailable }

// Open is unavailable on non-Windows platforms.
func Open(string) (string, error) { return "", ErrUnavailable }
