//go:build !windows

package launcher

// syncRunAtLogin 在非 Windows 上是空操作。
func syncRunAtLogin(enabled bool) error { return nil }

// runAtLoginEnabled 在非 Windows 上不适用。
func runAtLoginEnabled() bool { return false }
