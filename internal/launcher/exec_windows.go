//go:build windows

package launcher

import (
	"os/exec"
	"syscall"
)

// createNoWindow 是 CreateProcess 的 CREATE_NO_WINDOW。
//
// 启动器是 GUI 子系统程序，自己**没有**控制台；这时再拉起一个控制台程序
// （git / uv / python），Windows 会为它新建一个控制台窗口——HideWindow 只把窗口藏起来，
// 窗口本身还是会被创建、偶尔闪一下。加上 CREATE_NO_WINDOW 才是根本不建。
const createNoWindow = 0x08000000

// hideWindow 让子进程既不建控制台窗口、也不显示窗口。
func hideWindow(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{
		HideWindow:    true,
		CreationFlags: createNoWindow,
	}
}
