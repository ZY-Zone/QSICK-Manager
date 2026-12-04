package launcher

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime/debug"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo"
)

// 概览页额外卡片需要的数据：构建信息、git 版本、目录占用、快捷打开。

// buildInfo 返回 Go 版本、源码 revision 与提交时间（都是编译期信息）。
//
// revision / 时间来自 Go 自动写入的 vcs.* 设置；`-buildvcs=false` 或非 git 目录构建时为空。
func buildInfo() (goVersion, revision, commitTime string) {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return "unknown", "", ""
	}
	goVersion = info.GoVersion
	for _, setting := range info.Settings {
		switch setting.Key {
		case "vcs.revision":
			revision = setting.Value
			if len(revision) > 7 {
				revision = revision[:7]
			}
		case "vcs.time":
			commitTime = setting.Value
		}
	}
	return goVersion, revision, commitTime
}

// gitVersion 返回 `git --version` 的版本号（没装 git 返回空）。
func gitVersion() (string, bool) {
	if !gitAvailable() {
		return "", false
	}
	out, err := run("git", "--version")
	if err != nil {
		return "", false
	}
	// "git version 2.47.1.windows.1" → "2.47.1.windows.1"
	fields := strings.Fields(out)
	if len(fields) >= 3 {
		return fields[2], true
	}
	return strings.TrimSpace(out), true
}

// usageCache 缓存目录占用：遍历 1 GB 的 runtime 不该每次刷新都做一遍。
type usageCache struct {
	mu      sync.Mutex
	dir     string
	at      time.Time
	bytes   int64
	files   int
	ready   bool
	running bool
}

// dirUsage 是解析符号链接前的简单遍历；出错时返回已统计到的部分。
func dirUsage(root string) (int64, int) {
	var bytes int64
	var files int
	_ = filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if entry.IsDir() {
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return nil
		}
		bytes += info.Size()
		files++
		return nil
	})
	return bytes, files
}

// runtimeUsage 返回 QQ 客户端目录的体积与文件数；第一次调用会后台统计，未完成时
// measured=false，界面显示"统计中"。
func (l *Launcher) runtimeUsage(root string) (bytes int64, files int, measured bool) {
	if root == "" || !runtimeReady(root) {
		return 0, 0, false
	}
	cache := &l.usage

	cache.mu.Lock()
	if cache.dir == root && cache.ready && time.Since(cache.at) < 30*time.Second {
		bytes, files, measured = cache.bytes, cache.files, true
		cache.mu.Unlock()
		return
	}
	if cache.dir == root && cache.ready {
		bytes, files, measured = cache.bytes, cache.files, true
	}
	start := cache.dir != root || !cache.running
	if start {
		cache.dir = root
		cache.ready = false
		cache.running = true
	}
	cache.mu.Unlock()

	if start {
		go func() {
			b, f := dirUsage(root)
			cache.mu.Lock()
			cache.bytes, cache.files, cache.at, cache.ready, cache.running = b, f, time.Now(), true, false
			cache.mu.Unlock()
		}()
	}
	return
}

// OpenInstallDir 在资源管理器里打开安装目录。
func (l *Launcher) OpenInstallDir() error {
	return mygo.Shell.OpenExternal(l.installDir())
}

// OpenLogsDir 打开安装目录下的 logs。
func (l *Launcher) OpenLogsDir() error {
	dir := l.installDir()
	if dir == "" {
		return errNoInstallDir
	}
	logs := filepath.Join(dir, "logs")
	if err := os.MkdirAll(logs, 0o755); err != nil {
		return err
	}
	return mygo.Shell.OpenExternal(logs)
}

// OpenConfig 打开 qsick.json；没有就先写一个 `{}`（QSICK 会套默认值）。
func (l *Launcher) OpenConfig() error {
	dir := l.installDir()
	if dir == "" {
		return errNoInstallDir
	}
	path := filepath.Join(dir, "qsick.json")
	if _, err := os.Stat(path); os.IsNotExist(err) {
		if err := os.WriteFile(path, []byte("{}\n"), 0o644); err != nil {
			return err
		}
	}
	return mygo.Shell.OpenExternal(path)
}

func (l *Launcher) installDir() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.settings.InstallDir
}

var errNoInstallDir = errorString("还没有选择安装目录")

// errorString 是一个最小的 error 实现，省得为一句提示引 errors。
type errorString string

func (e errorString) Error() string { return string(e) }

// explorer 只是一个占位，避免 os/exec 未使用时被误删。
var _ = exec.Command

// sanitizeInfo 把 Info 里所有可能来自子进程输出的字符串清成合法 UTF-8。
//
// python / uv / git / PowerShell 在中文 Windows 上都可能按 GBK 写管道，这些字节
// 进入 mygo 的 JSON 结果就会报 "invalid UTF-8"，界面表现为不断刷"读取状态失败"。
func sanitizeInfo(info *Info) {
	info.InstallDir = cleanUTF8(info.InstallDir)
	info.QSICK.Version = cleanUTF8(info.QSICK.Version)
	info.QSICK.Exe = cleanUTF8(info.QSICK.Exe)
	info.QSICK.Commit = cleanUTF8(info.QSICK.Commit)
	info.Python.Version = cleanUTF8(info.Python.Version)
	info.Python.Path = cleanUTF8(info.Python.Path)
	info.UV.Version = cleanUTF8(info.UV.Version)
	info.UV.Path = cleanUTF8(info.UV.Path)
	info.Git.Version = cleanUTF8(info.Git.Version)
	info.Runtime.Version = cleanUTF8(info.Runtime.Version)
	info.Build.Go = cleanUTF8(info.Build.Go)
	info.Build.Revision = cleanUTF8(info.Build.Revision)
	info.Build.CommitTime = cleanUTF8(info.Build.CommitTime)
	info.WebUI.URL = cleanUTF8(info.WebUI.URL)
	info.System.OS = cleanUTF8(info.System.OS)
	info.System.Version = cleanUTF8(info.System.Version)
	info.System.Build = cleanUTF8(info.System.Build)
	info.System.Arch = cleanUTF8(info.System.Arch)
	info.System.WebView2 = cleanUTF8(info.System.WebView2)
	info.Net.IP = cleanUTF8(info.Net.IP)
	info.Net.City = cleanUTF8(info.Net.City)
	info.Net.Region = cleanUTF8(info.Net.Region)
	info.Net.Country = cleanUTF8(info.Net.Country)
	info.Net.ISP = cleanUTF8(info.Net.ISP)
	info.Net.Timezone = cleanUTF8(info.Net.Timezone)
	info.Net.WeatherText = cleanUTF8(info.Net.WeatherText)
	info.Net.Err = cleanUTF8(info.Net.Err)
	info.Manager.CurrentSHA256 = cleanUTF8(info.Manager.CurrentSHA256)
	info.Manager.LatestSHA256 = cleanUTF8(info.Manager.LatestSHA256)
	info.Manager.Tag = cleanUTF8(info.Manager.Tag)
	info.Manager.DownloadedPath = cleanUTF8(info.Manager.DownloadedPath)
	info.Manager.Error = cleanUTF8(info.Manager.Error)
	info.Disk.Drive = cleanUTF8(info.Disk.Drive)
}
