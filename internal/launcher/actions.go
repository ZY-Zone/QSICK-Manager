package launcher

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
)

// 这些方法都是"立即返回、后台干活"：下载 QQ 客户端要几分钟，不能把界面卡住。
// 界面轮询 Progress() 拿进度，按钮在 Running 时禁用。

// Ready 报告整条安装流程是否都过了。
//
// 主窗口只在向导跑完整条流程后打开；向导的「进入启动器」按钮也用这个判断。
// 缺任何一步（包括 QQ 客户端）都返回 false —— 否则用户会进到一个"启动就报错"的界面。
func (l *Launcher) Ready() bool {
	for _, step := range l.Check() {
		if step.State != "ok" {
			return false
		}
	}
	return true
}

// background 在后台跑一次任务，期间 busy 为真。
func (l *Launcher) background(step string, job func(ctx context.Context) error) {
	l.mu.Lock()
	if l.busy {
		l.mu.Unlock()
		return
	}
	l.busy = true
	l.mu.Unlock()
	l.progress.set(step, "准备中", "", 0, 0, true)

	go func() {
		defer func() {
			l.mu.Lock()
			l.busy = false
			l.mu.Unlock()
		}()
		ctx := context.Background()
		if err := job(ctx); err != nil {
			l.progress.logf("失败：%v", err)
			l.progress.setError(step, err)
			// 失败后补一条提示，界面从 error 字段读得到。
			return
		}
	}()
}

// InstallQSICK 下载并安装（或更新）QSICK。立即返回。
func (l *Launcher) InstallQSICK() string {
	l.background("qsick", func(ctx context.Context) error {
		return l.installFromSource(ctx)
	})
	return "started"
}

// FetchRuntime 拉取 QQNT 客户端。立即返回。
func (l *Launcher) FetchRuntime() string {
	if l.signatureMode() {
		l.progress.logf("签名模式不需要 QQ 客户端，已跳过下载")
		return "skipped"
	}
	l.background("runtime", func(ctx context.Context) error {
		return l.fetchRuntime(ctx)
	})
	return "started"
}

// InstallUV 装 uv。
//
// uv 是 Python 解释器的管理者，因此这里只走官方独立安装器，不能反过来先用系统
// Python 的 pip 安装 uv。GitHub 基址换成 gh-proxy，国内可用；装完不重启进程：
// uv 落在用户目录，下一次探测就能看到。
func (l *Launcher) InstallUV() string {
	l.background("uv", func(ctx context.Context) error {
		script := `irm https://astral.sh/uv/install.ps1 | iex`
		l.progress.logf("安装 uv：官方安装器（gh-proxy）")
		cmd := exec.CommandContext(ctx, "powershell", "-NoProfile", "-ExecutionPolicy", "Bypass", "-Command", script)
		cmd.Env = append(os.Environ(),
			"UV_INSTALLER_GITHUB_BASE_URL="+ghProxyPrefixForSource(SourceGHV4)+"https://github.com")
		hideWindow(cmd)
		out, err := cmd.CombinedOutput()
		if err != nil {
			return fmt.Errorf("安装 uv 失败：%v\n%s", err, out)
		}
		invalidateProbeCache()
		l.progress.finish("uv 已安装")
		return nil
	})
	return "started"
}

// pythonInstallVersion 是向导通过 uv 自动准备的 CPython 版本。
// 与本机运行版本保持一致，避免“启动器装的 Python”和“用户日常运行的 Python”分叉。
const pythonInstallVersion = "3.14.6"

// InstallPython 由 uv 下载并安装 CPython 3.14.6。
//
// 这是“uv 先装、Python 后装”的执行端：用户机器上不需要预装 Python，也不使用
// 商店别名或系统解释器。uv 装好的解释器由 uv 自己维护。
func (l *Launcher) InstallPython() string {
	l.background("python", func(ctx context.Context) error {
		uv := uvPath()
		if ok, _ := findUV(); !ok {
			return fmt.Errorf("请先安装 uv，再由 uv 安装 Python")
		}
		l.progress.logf("安装 Python：uv python install %s", pythonInstallVersion)
		cmd := exec.CommandContext(ctx, uv, "python", "install", pythonInstallVersion)
		hideWindow(cmd)
		out, err := cmd.CombinedOutput()
		if err != nil {
			return fmt.Errorf("uv 安装 Python 失败：%v\n%s", err, out)
		}
		invalidateProbeCache()
		l.progress.finish("Python " + pythonInstallVersion + " 已安装（由 uv 管理）")
		return nil
	})
	return "started"
}

// SyncDeps 用 uv 同步依赖（源码安装的主线；发布包自带依赖，不需要）。
func (l *Launcher) SyncDeps() string {
	l.background("deps", func(ctx context.Context) error {
		l.mu.Lock()
		dir := l.settings.InstallDir
		mirror := l.settings.UVMirror
		l.mu.Unlock()
		if dir == "" {
			return fmt.Errorf("还没有选择安装目录")
		}
		if err := l.syncDeps(ctx, dir, mirror); err != nil {
			return err
		}
		l.progress.finish("依赖已同步")
		return nil
	})
	return "started"
}

// Start 启动 QSICK，返回 WebUI 地址。
func (l *Launcher) Start() (string, error) {
	url, err := l.startQSICK()
	if err != nil {
		l.progress.setError("launch", err)
		return "", err
	}
	return url, nil
}

// StopOwned 停止"启动器自己拉起的" QSICK（退出启动器时调用）。
//
// 外部实例（用户自己开的、或上次残留的）不碰：那不是我们的进程树。
func (l *Launcher) StopOwned() {
	l.proc.mu.Lock()
	cmd := l.proc.cmd
	l.proc.mu.Unlock()
	if cmd == nil {
		return
	}
	l.stopOwnedFast()
}

// Stop 停止 QSICK。
func (l *Launcher) Stop() error {
	return l.stopQSICK()
}

// Restart 重启 QSICK。
func (l *Launcher) Restart() (string, error) {
	if err := l.stopQSICK(); err != nil {
		return "", err
	}
	return l.Start()
}

// RunStatus 是"QSICK 现在跑没跑、是不是我们启动的"。
type RunStatus struct {
	Running bool `json:"running"`
	// PID 是启动器拉起的那个进程（外部实例时为空）。
	PID int `json:"pid"`
	// StartedAt 是启动时间（Unix 秒），未运行时为 0。
	StartedAt int64 `json:"started_at"`
	// Ours 表示是启动器自己拉起的子进程（只有它能被"停止"）。
	Ours bool `json:"ours"`
	// External 表示端口有人应答，但不是我们启动的（用户自己开的、或残留实例）。
	External bool   `json:"external"`
	URL      string `json:"url"`
	Hint     string `json:"hint"`
}

// RunState 汇总运行状态，给界面决定按钮可用性与提示文案。
//
// 只探端口会把"别人的 QSICK 占着 5754"当成自己在跑——实测用户机器上就有个
// pythonw 占着 5754，启动器于是把"启动"按钮永久置灰。这里把两种情况分开：
// 只有本进程启动的子进程可以停止；外部实例只提示、不禁用启动（用户可能想换端口）。
func (l *Launcher) RunState() RunStatus {
	url := l.WebUIURL()
	ours := l.running()
	busy := webUIReachable(url)
	status := RunStatus{Ours: ours, External: busy && !ours, URL: url}
	if ours {
		l.proc.mu.Lock()
		if l.proc.cmd != nil && l.proc.cmd.Process != nil {
			status.PID = l.proc.cmd.Process.Pid
		}
		status.StartedAt = l.startedAt
		l.proc.mu.Unlock()
	}
	status.Running = ours || busy
	switch {
	case ours:
		status.Hint = "运行中（启动器启动）"
	case status.External:
		status.Hint = "端口 " + url + " 已有实例在运行（不是启动器启动的，无法从这里停止）"
	case busy:
		status.Hint = "运行中"
	default:
		status.Hint = "未运行"
	}
	return status
}

// Running 报告 QSICK 是否在运行（含外部实例）。
func (l *Launcher) Running() bool { return l.RunState().Running }

// OpenWebUI 返回 WebUI 地址。
//
// 界面把 WebUI 内嵌在自己的 iframe 里，不再单独开窗口；保留这个方法是为了让
// 页面（或未来的托盘菜单）拿地址时不必知道 `qsick.json` 在哪。
func (l *Launcher) OpenWebUI() string { return l.WebUIURL() }

// Progress 返回当前进度（界面轮询）。
func (l *Launcher) Progress() Progress { return l.progress.snapshot() }

// Console 返回控制台日志（最多 400 行）。
func (l *Launcher) Console() []string { return l.progress.logLines() }

// Platform 给界面判断是否 Windows（决定文案里要不要提任务管理器之类）。
func (l *Launcher) Platform() string { return runtime.GOOS }

// LogPath 返回 QSICK 的控制台日志路径，界面上可以显示"日志在哪"。
func (l *Launcher) LogPath() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.settings.InstallDir == "" {
		return ""
	}
	return filepath.Join(l.settings.InstallDir, "logs", "console.log")
}
