//go:build windows

package launcher

import (
	"fmt"
	"os"
	"os/exec"
)

// 开机自启用「计划任务」而不是 HKCU\...\Run：
//
// exe 的清单要求管理员权限，Run 键在登录时会触发 UAC 弹窗；计划任务用
// /RL HIGHEST 注册后由任务计划程序直接以最高权限启动，登录时静默、无 UAC。
const (
	runKey       = `HKCU\Software\Microsoft\Windows\CurrentVersion\Run`
	runValueName = "QSICK-Manager"
	taskName     = "QSICK-Manager"
)

// syncRunAtLogin 按开关注册/删除登录计划任务，并顺手清掉旧版本写过的 Run 键。
func syncRunAtLogin(enabled bool) error {
	// 旧版本把自启写在 Run 键里：无论开关状态都清掉，避免两份自启。
	removeRunValue()
	if !enabled {
		return deleteTask()
	}
	return createTask()
}

// createTask 用 schtasks 注册登录任务（最高权限、静默）。
func createTask() error {
	exe, err := os.Executable()
	if err != nil {
		return fmt.Errorf("拿不到启动器路径：%w", err)
	}
	command := `"` + exe + `" --autostart`
	cmd := exec.Command("schtasks", "/Create", "/F",
		"/SC", "ONLOGON",
		"/TN", taskName,
		"/TR", command,
		"/RL", "HIGHEST",
	)
	hideWindow(cmd)
	if output, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("创建开机自启任务失败：%v（%s）", err, string(output))
	}
	return nil
}

// deleteTask 删除登录任务；任务不存在时不算错误。
func deleteTask() error {
	cmd := exec.Command("schtasks", "/Delete", "/F", "/TN", taskName)
	hideWindow(cmd)
	_ = cmd.Run()
	return nil
}

// removeRunValue 清掉旧版本写在 HKCU Run 里的自启项。
func removeRunValue() {
	cmd := exec.Command("reg", "delete", runKey, "/v", runValueName, "/f")
	hideWindow(cmd)
	_ = cmd.Run()
}

// runAtLoginEnabled 判断登录任务是否存在。
func runAtLoginEnabled() bool {
	cmd := exec.Command("schtasks", "/Query", "/TN", taskName)
	hideWindow(cmd)
	return cmd.Run() == nil
}
