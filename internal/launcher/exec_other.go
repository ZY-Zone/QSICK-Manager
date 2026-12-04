//go:build !windows

package launcher

import "os/exec"

// hideWindow 在非 Windows 上没有对应概念。
func hideWindow(cmd *exec.Cmd) {}
