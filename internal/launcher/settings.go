// Package launcher 是 QSICK 启动器的全部本机逻辑：探测环境、下载、安装、启动/停止
// QSICK、读取它的控制台输出。页面（ui/）只负责显示与交互，所有副作用都在这里。
package launcher

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
)

// Settings 是启动器记住的东西。没有它，每次打开都要重新选目录、重新选下载源。
type Settings struct {
	// InstallDir 是 QSICK 的安装目录（第一次启动时由用户选择）。
	InstallDir string `json:"install_dir"`
	// QSICKSource 是 QSICK 程序本体的下载源："github" 或 "gh-proxy"。
	QSICKSource string `json:"qsick_source"`
	// RuntimeSource 是 QQNT 客户端（headlessClient/Pipe）的下载源："gh-proxy" / "github" / "server"。
	RuntimeSource string `json:"runtime_source"`
	// UVMirror 是 uv / Python 依赖安装用的镜像："tsinghua" / "aliyun" / "ustc" / "none"。
	UVMirror string `json:"uv_mirror"`
	// Theme 是界面外观："system"（跟随系统）/ "light" / "dark"。
	Theme string `json:"theme"`
	// DownloadDir 是新下载的默认目录；空表示用系统下载文件夹。
	DownloadDir string `json:"download_dir"`
	// SkipUpdateCheck 打开后，安装向导的「更新检查」直接算跳过；主界面的手动检查仍可使用。
	SkipUpdateCheck bool `json:"skip_update_check"`
	// AutoStartQSICK 打开后，启动器就绪时自动把 QSICK 跑起来。
	AutoStartQSICK bool `json:"auto_start_qsick"`
	// StartWithWindows 打开后，把启动器写进 HKCU 的 Run 键，登录时自动启动。
	StartWithWindows bool `json:"start_with_windows"`
	// StartupMode 是 QSICK 的启动模式："normal"（常规）或 "signature"（签名）。
	// 用户还没选过时为空并省略写盘；旧配置没有这个键，启动时要提示选择。
	StartupMode string `json:"startup_mode,omitempty"`
	// startupModePresent 记录配置文件里有没有出现过 startup_mode 键。
	// 它只用于判断"要不要在启动时提示"，不参与 JSON 读写。
	startupModePresent bool
}

// 默认值：uv 镜像默认清华；QQ 客户端默认走 gh-proxy（国内直连 GitHub 经常握手就超时）。
// QSICK 本体默认 GitHub 直连，失败可切 gh-proxy。
const (
	SourceGitHub = "github"
	// gh-proxy 的三个通道分别作为独立下载源，用户直接选，不再全局设一个"通道"。
	SourceGHV4   = "gh-v4"
	SourceGHV6   = "gh-v6"
	SourceGHMain = "gh-main"
	// SourceGHProxy 是旧配置里的写法，等价于 v4（读取时归一）。
	SourceGHProxy = "gh-proxy"
	SourceServer  = "server"

	ThemeSystem = "system"
	ThemeLight  = "light"
	ThemeDark   = "dark"

	MirrorTsinghua = "tsinghua"
	MirrorAliyun   = "aliyun"
	MirrorUSTC     = "ustc"
	MirrorNone     = "none"

	ghProxyV4   = "https://v4.gh-proxy.org/"
	ghProxyV6   = "https://v6.gh-proxy.org/"
	ghProxyMain = "https://gh-proxy.org/"

	// StartupModeNormal 是原有的启动方式；StartupModeSignature 启动时向 QSICK
	// 追加 --signature，并且不依赖 QQ 客户端（headlessClient/Pipe）。
	StartupModeNormal    = "normal"
	StartupModeSignature = "signature"
)

// isProxySource 报告这个下载源是否走 gh-proxy（含旧值 gh-proxy）。
func isProxySource(source string) bool {
	switch source {
	case SourceGHV4, SourceGHV6, SourceGHMain, SourceGHProxy:
		return true
	}
	return false
}

// ghProxyPrefixForSource 返回该下载源对应的 gh-proxy 前缀。
//
// 旧配置里的 "gh-proxy" 按默认 v4 处理；未知值也回落到 v4。
func ghProxyPrefixForSource(source string) string {
	switch source {
	case SourceGHV6:
		return ghProxyV6
	case SourceGHMain:
		return ghProxyMain
	default:
		return ghProxyV4
	}
}

func defaultSettings() Settings {
	return Settings{
		QSICKSource:   SourceGitHub,
		RuntimeSource: SourceGHV4,
		UVMirror:      MirrorTsinghua,
		Theme:         ThemeSystem,
	}
}

// validStartupMode 报告 mode 是否是我们认识的启动模式。
func validStartupMode(mode string) bool {
	return mode == StartupModeNormal || mode == StartupModeSignature
}

// rawStartupModePresent 判断 JSON 对象里是否真的带了 startup_mode 键。
//
// 不能用结构体的零值判断：旧配置解出来 StartupMode 也是空，但"没有这个键"
// 和"键存在但值无效"需要区别对待。这里解码成 map 看键是否存在。
func rawStartupModePresent(data []byte) bool {
	var raw map[string]json.RawMessage
	if json.Unmarshal(data, &raw) != nil {
		return false
	}
	_, ok := raw["startup_mode"]
	return ok
}

// settingsPathHook 让测试把读写重定向到临时文件。
//
// 测试直接调 SaveSettings 会写进用户的真实配置——实测跑一次单测就把用户的
// install_dir 改成了 t.TempDir()，启动器随后显示"未安装"。所以路径要可替换。
var settingsPathHook = settingsPath

// settingsPath 是 `%AppData%\QSICK-Manager\settings.json`（其他平台用各自的应用配置目录）。
func settingsPath() (string, error) {
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "QSICK-Manager", "settings.json"), nil
}

func loadSettings() Settings {
	settings := defaultSettings()
	path, err := settingsPathHook()
	if err != nil {
		return settings
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return settings
	}
	// 记事本存 UTF-8 会带 BOM；直接 json.Unmarshal 会失败，然后悄悄回落默认值——
	// 用户只会看到"我明明填了目录，启动器却没记住"。这里先剥掉 BOM。
	data = bytes.TrimPrefix(data, []byte{0xEF, 0xBB, 0xBF})
	// 坏文件不能让启动器起不来：解析失败就用默认值，下次保存会覆盖它。
	if json.Unmarshal(data, &settings) != nil {
		return defaultSettings()
	}
	// 只记录键是否出现过；不把缺失的键默认成 "normal"。
	settings.startupModePresent = rawStartupModePresent(data)
	if !validStartupMode(settings.StartupMode) {
		settings.StartupMode = ""
	}
	if settings.QSICKSource == "" {
		settings.QSICKSource = SourceGitHub
	}
	if settings.RuntimeSource == "" {
		settings.RuntimeSource = SourceGHV4
	}
	// 旧配置写的是 gh-proxy：统一成 gh-v4，界面才不会出现两个都代表 v4 的选项。
	if settings.RuntimeSource == SourceGHProxy {
		settings.RuntimeSource = SourceGHV4
	}
	if settings.QSICKSource == SourceGHProxy {
		settings.QSICKSource = SourceGHV4
	}
	if settings.UVMirror == "" {
		settings.UVMirror = MirrorTsinghua
	}
	switch settings.Theme {
	case ThemeLight, ThemeDark, ThemeSystem:
	default:
		settings.Theme = ThemeSystem
	}
	return settings
}

func saveSettings(settings Settings) error {
	path, err := settingsPathHook()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(settings, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(data, '\n'), 0o644)
}

// StartupModeKnown 报告用户是否已经选过有效的启动模式。
func (l *Launcher) StartupModeKnown() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return validStartupMode(l.settings.StartupMode)
}

// StartupModeMissing 报告配置文件里是不是根本没有 startup_mode 键。
//
// 启动时只在"键缺失"时提示；选了之后 SaveSettings/SetStartupMode 会立刻把它
// 写进 settings.json，之后的轮询就不会再提示。
func (l *Launcher) StartupModeMissing() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return !l.settings.startupModePresent
}

// signatureMode 报告当前是否处于签名模式。
func (l *Launcher) signatureMode() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.settings.StartupMode == StartupModeSignature
}

// persistedStartupMode 重新读取磁盘上的启动模式并同步到内存。
//
// 启动与重启都以已持久化的设置为准，而不是进程启动时读到的旧值；这样用户在
// 设置里改过模式（或外部改了 settings.json）后，重启一定沿用同一个模式。
// 配置缺失/损坏时返回空字符串，表示还不知道模式。
func (l *Launcher) persistedStartupMode() string {
	persisted := loadSettings()
	l.mu.Lock()
	l.settings.StartupMode = persisted.StartupMode
	l.settings.startupModePresent = persisted.startupModePresent
	l.mu.Unlock()
	if !validStartupMode(persisted.StartupMode) {
		return ""
	}
	return persisted.StartupMode
}
