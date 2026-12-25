package launcher

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"

	"github.com/egoist/mygo"
)

// Step 是环境检查流程里的一步。界面按顺序点亮这排节点。
type Step struct {
	Key    string `json:"key"`
	Label  string `json:"label"`
	State  string `json:"state"` // ok / warn / fail / pending
	Detail string `json:"detail"`
	// Fix 告诉界面这一步缺东西时该弹哪个下载源菜单（空表示无需修复）。
	Fix string `json:"fix"`
	// Soft 表示"还没结论但不该挡住进入主窗口"：更新检查正在查、查不动（离线）都属于这种。
	// 只有明确"有新版本"才会挡——那一步用户可以更新或跳过，需要一个决定。
	Soft bool `json:"soft"`
}

// Info 是界面首屏要的全部状态，一次取回，避免界面自己拼多个调用。
type Info struct {
	Version    string `json:"version"`
	InstallDir string `json:"install_dir"`
	// DownloadDir 是界面展示的“默认下载位置”（已解析成实际目录）。
	DownloadDir string `json:"download_dir"`
	QSICK       struct {
		Installed bool   `json:"installed"`
		Version   string `json:"version"`
		Exe       string `json:"exe"`
		// Mode 是 "source"（git clone + uv sync）或 "frozen"（旧发布包）。
		Mode string `json:"mode"`
		// Commit 是源码安装的短 commit（概览页展示）。
		Commit string `json:"commit"`
	} `json:"qsick"`
	Python struct {
		OK      bool   `json:"ok"`
		Version string `json:"version"`
		Path    string `json:"path"`
	} `json:"python"`
	UV struct {
		OK      bool   `json:"ok"`
		Version string `json:"version"`
		Path    string `json:"path"`
	} `json:"uv"`
	Git struct {
		OK      bool   `json:"ok"`
		Version string `json:"version"`
	} `json:"git"`
	Build struct {
		Go         string `json:"go"`
		Revision   string `json:"revision"`
		CommitTime string `json:"commit_time"`
	} `json:"build"`
	Runtime struct {
		Ready    bool   `json:"ready"`
		Version  string `json:"version"`
		Bytes    int64  `json:"bytes"`
		Files    int    `json:"files"`
		Measured bool   `json:"measured"`
		// Skipped 表示当前是签名模式，QQ 客户端检查已按用户选择跳过。
		Skipped bool `json:"skipped"`
	} `json:"runtime"`
	WebUI struct {
		URL  string `json:"url"`
		Port int    `json:"port"`
	} `json:"webui"`
	OneBot struct {
		Port int `json:"port"`
	} `json:"onebot"`
	Update struct {
		Checked   bool   `json:"checked"`
		HasUpdate bool   `json:"has_update"`
		Current   string `json:"current"`
		Latest    string `json:"latest"`
	} `json:"update"`
	// Manager 是启动器自身更新卡的状态；与 QSICK 的 Update 分开。
	Manager ManagerUpdateInfo `json:"manager"`
	// Net 是 IP 归属地、天气与网络状态（后台每 10 分钟刷新）。
	Net NetSnapshot `json:"net"`
	// System 是 Windows 版本信息。
	System SystemSnapshot `json:"system"`
	// Disk 是安装目录占用与磁盘剩余。
	Disk     DiskSnapshot `json:"disk"`
	Settings Settings     `json:"settings"`
	// StartupModeMissing 表示 settings.json 里还没有 startup_mode 键，
	// 界面需要在启动时先让用户选常规模式或签名模式。
	StartupModeMissing bool `json:"startup_mode_missing"`
}

// installDirName 是安装目录的固定名字：用户在向导里选的是它的上级目录。
const installDirName = "QSICK"

// Launcher 是绑定给页面的服务：方法名即 `Launcher.Info` 这样的调用名。
type Launcher struct {
	mu       sync.Mutex
	settings Settings
	// version 由构建时注入（`-X main.version=...` 之外，此处给默认值）。
	version  string
	progress *progressState
	proc     process
	// busy 表示有一个后台任务（下载/安装/启动）在跑，界面据此禁用按钮。
	busy bool
	// 更新检查是流程的一步：结果缓存起来，Check() 只读缓存，别每 2 秒去打一次 GitHub。
	update *updateCache
	// usage 缓存 QQ 客户端目录的体积/文件数（遍历 1 GB 不可能每次刷新都做）。
	usage usageCache
	// startedAt 记录启动器拉起的 QSICK 的启动时间（Unix 秒），给概览页算运行时长。
	startedAt int64
	// net 是后台探测的 IP 归属地 / 天气快照。
	net netState
	// sys 是系统版本快照（启动后取一次）。
	sys systemState
	// disk 缓存安装目录占用。
	disk usageCache
	// downloads 是 WebView2 下载历史（持久化到 %AppData%\QSICK-Manager\downloads.json）。
	downloads *downloadStore
	// managerHash 缓存正在运行的启动器自身 SHA-256；managerUpdate 缓存自更新检查/下载状态。
	managerHashOnce sync.Once
	managerHash     string
	managerHashErr  error
	managerUpdate   managerUpdateCache
}

// updateCache 是"更新检查"这一步的状态。
type updateCache struct {
	checking bool
	checked  bool
	skipped  bool
	info     UpdateInfo
}

// New 读设置并返回服务。
func New() *Launcher {
	launcher := &Launcher{
		settings:  loadSettings(),
		version:   "0.1.0",
		progress:  newProgressState(),
		update:    &updateCache{},
		downloads: newDownloadStore(),
	}
	// 后台取一次 IP 归属地与天气，之后每 10 分钟刷新；界面只读快照。
	launcher.StartNetProbe()
	// 系统版本也后台取（调一次 CIM 约 1 秒）。
	launcher.StartSystemProbe()
	return launcher
}

// Info 返回首屏状态。
func (l *Launcher) Info() Info {
	l.mu.Lock()
	settings := l.settings
	l.mu.Unlock()

	info := Info{Version: l.version, InstallDir: settings.InstallDir, Settings: settings}
	info.StartupModeMissing = !settings.startupModePresent
	info.DownloadDir = l.DownloadDir()
	python := cachedPython()
	info.Python.OK = python.OK
	info.Python.Version = python.Version
	ok, version := cachedUV()
	info.UV.OK, info.UV.Version = ok, version

	if qsickInstalled(settings.InstallDir) {
		info.QSICK.Installed = true
		info.QSICK.Version = qsickVersion(settings.InstallDir)
		if isSourceInstall(settings.InstallDir) {
			info.QSICK.Mode = "source"
			info.QSICK.Exe = filepath.Join(settings.InstallDir, "src", "qsick", "__main__.py")
		} else {
			info.QSICK.Mode = "frozen"
			info.QSICK.Exe = filepath.Join(settings.InstallDir, qsickExeName())
		}
	}
	info.Python.Path = python.Path
	info.UV.Path = uvPath()
	info.Git.Version, info.Git.OK = gitVersion()
	info.Build.Go, info.Build.Revision, info.Build.CommitTime = buildInfo()

	runtimeRoot := filepath.Join(settings.InstallDir, "headlessClient", "Pipe")
	info.Runtime.Ready = runtimeReady(runtimeRoot)
	info.Runtime.Version = runtimeVersion(settings.InstallDir)
	info.Runtime.Bytes, info.Runtime.Files, info.Runtime.Measured = l.runtimeUsage(runtimeRoot)
	info.Runtime.Skipped = settings.StartupMode == StartupModeSignature

	ports := readPorts(settings.InstallDir)
	info.WebUI.Port = ports.WebUIPort
	info.WebUI.URL = "http://" + ports.WebUIHost + ":" + strconv.Itoa(ports.WebUIPort) + "/"
	info.OneBot.Port = ports.OneBot

	info.QSICK.Commit = l.gitCommit(settings.InstallDir)
	info.Net = l.netSnapshot()
	info.System = l.systemSnapshot()
	info.Disk = l.diskSnapshot(settings.InstallDir)
	info.Update.Checked, info.Update.HasUpdate, info.Update.Current, info.Update.Latest = l.updateSummary()
	info.Manager = l.managerUpdateInfo()
	sanitizeInfo(&info)
	return info
}

// ChooseDir 弹系统目录选择框，选中上级目录后返回真正的安装目录（取消返回空串）。
//
// 用户选的是"放在哪"，QSICK 本体固定落在其下的 QSICK\\ 子目录里：安装目录里会有
// 源码、.venv、runtime、logs 一大堆东西，直接铺在用户选中的目录里会很难看。
func (l *Launcher) ChooseDir() (string, error) {
	paths, err := mygo.Dialog.Open(mygo.OpenDialogOptions{
		Title:     "选择放置 QSICK 的目录（其下会创建 QSICK 子目录）",
		Directory: true,
	})
	if err != nil {
		return "", err
	}
	if len(paths) == 0 {
		return "", nil
	}
	if err := l.SetDir(paths[0]); err != nil {
		return "", err
	}
	return l.InstallDir(), nil
}

// InstallDir 返回实际使用的安装目录（已在选定目录下创建好 QSICK\\）。
func (l *Launcher) InstallDir() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.settings.InstallDir
}

// resolveInstallDir 把用户选中的"上级目录"换算成真正的安装目录。
//
//   - D:\apps        → D:\apps\QSICK
//   - D:\apps\QSICK  → D:\apps\QSICK（已经是这个名字就不再套一层）
func resolveInstallDir(chosen string) string {
	cleaned := filepath.Clean(chosen)
	if strings.EqualFold(filepath.Base(cleaned), installDirName) {
		return cleaned
	}
	return filepath.Join(cleaned, installDirName)
}

// SetDir 记住安装目录：在选定目录下创建 QSICK\\ 并把它作为安装目录。
func (l *Launcher) SetDir(dir string) error {
	if dir == "" {
		return errors.New("安装目录不能为空")
	}
	target := resolveInstallDir(dir)
	if err := os.MkdirAll(target, 0o755); err != nil {
		return err
	}
	l.mu.Lock()
	l.settings.InstallDir = target
	settings := l.settings
	l.mu.Unlock()
	return saveSettings(settings)
}

// Check 顺序检查六步：uv、Python、QSICK、QQ 客户端、更新、依赖/运行文件。
//
// 顺序是有意的：uv 是 Python 解释器的管理者，先装 uv，再由 uv 安装 Python；
// 没有 uv，源码版的 Python 与依赖都准备不了；没有 QSICK，后续步骤没有检查对象。
func (l *Launcher) Check() []Step {
	l.mu.Lock()
	settings := l.settings
	l.mu.Unlock()

	steps := make([]Step, 0, 5)
	uvOK, uvVersion := cachedUV()
	if uvOK {
		steps = append(steps, Step{Key: "uv", Label: "uv", State: "ok", Detail: uvVersion})
	} else {
		steps = append(steps, Step{Key: "uv", Label: "uv", State: "fail",
			Detail: "未安装 uv（QSICK 用它管理 Python 环境）", Fix: "uv"})
	}

	python := cachedPython()
	if python.OK {
		steps = append(steps, Step{Key: "python", Label: "Python", State: "ok", Detail: python.Version})
	} else if python.Version != "" {
		steps = append(steps, Step{Key: "python", Label: "Python", State: "fail",
			Detail: python.Version + "（需要 3.12+，可由 uv 安装）", Fix: "python"})
	} else {
		steps = append(steps, Step{Key: "python", Label: "Python", State: "fail",
			Detail: "未检测到 Python 3.12+（可由 uv 安装）", Fix: "python"})
	}

	installed := qsickInstalled(settings.InstallDir)
	// 源码目录还在、但虚拟环境没建好：也算「QSICK 在」，只是依赖还没同步。
	present := installed || isQSICKSourceDir(settings.InstallDir)
	switch {
	case !present:
		steps = append(steps, Step{Key: "qsick", Label: "QSICK", State: "fail",
			Detail: "安装目录里没有可用的 QSICK", Fix: "qsick"})
	case settings.InstallDir == "":
		steps = append(steps, Step{Key: "qsick", Label: "QSICK", State: "fail",
			Detail: "还没有选择安装目录", Fix: "qsick"})
	case isSourceInstall(settings.InstallDir):
		steps = append(steps, Step{Key: "qsick", Label: "QSICK", State: "ok",
			Detail: "源码 " + qsickVersion(settings.InstallDir)})
	case isQSICKSourceDir(settings.InstallDir):
		steps = append(steps, Step{Key: "qsick", Label: "QSICK", State: "ok",
			Detail: "源码（待同步依赖）"})
	default:
		steps = append(steps, Step{Key: "qsick", Label: "QSICK", State: "ok",
			Detail: "发布包 " + qsickVersion(settings.InstallDir)})
	}

	// QQ 客户端（runtime）：整条流程的第四步。约 482 MB 的归档、解包后约 1.1 GB，
	// 是这里最慢的一步，所以放在 QSICK 装好之后、依赖检查之前，向导里单独一段进度。
	signature := settings.StartupMode == StartupModeSignature
	switch {
	case signature:
		// 签名模式不依赖 QQ 客户端：节点保留，但直接标记为已满足并说明原因，
		// 这样向导可以走完，Ready 也不会卡在 headlessClient/Pipe 上。
		steps = append(steps, Step{Key: "runtime", Label: "QQ 客户端", State: "ok",
			Detail: "签名模式已跳过（不需要 QQ 客户端）"})
	case !present:
		steps = append(steps, Step{Key: "runtime", Label: "QQ 客户端", State: "pending",
			Detail: "先装好 QSICK 再下载"})
	case runtimeReady(filepath.Join(settings.InstallDir, "headlessClient", "Pipe")):
		steps = append(steps, Step{Key: "runtime", Label: "QQ 客户端", State: "ok", Detail: "已就绪"})
	default:
		steps = append(steps, Step{Key: "runtime", Label: "QQ 客户端", State: "fail",
			Detail: "未下载（约 482 MB，解包后约 1.1 GB）", Fix: "runtime"})
	}

	// 更新检查：流程里的一步，位置固定在"依赖"之前。结果来自后台缓存，
	// Check() 不能自己发网络请求（界面每 2 秒轮询一次）。
	switch {
	case !installed:
		steps = append(steps, Step{Key: "update", Label: "更新检查", State: "pending",
			Detail: "先装好 QSICK 再检查"})
	default:
		steps = append(steps, l.updateStep())
	}

	// 依赖/运行文件：发布包自带 Python 依赖，这一项检查的是"包是否完整"；
	// 源码安装则检查 .venv 是否存在。
	if !present {
		steps = append(steps, Step{Key: "deps", Label: "依赖库", State: "pending",
			Detail: "先装好 QSICK 再检查"})
	} else if fileExists(filepath.Join(settings.InstallDir, ".venv", "pyvenv.cfg")) {
		steps = append(steps, Step{Key: "deps", Label: "依赖库", State: "ok", Detail: "uv 虚拟环境已就绪"})
	} else if fileExists(filepath.Join(settings.InstallDir, "src", "qsick", "__init__.py")) &&
		!fileExists(filepath.Join(settings.InstallDir, "pyproject.toml")) {
		// 发布包把 Python 依赖冻在 QSICK.exe 里，源码树只用来当 sys.path。
		steps = append(steps, Step{Key: "deps", Label: "依赖库", State: "ok", Detail: "发布包内置"})
	} else {
		steps = append(steps, Step{Key: "deps", Label: "依赖库", State: "warn",
			Detail: "未找到内置依赖（可能是源码安装，需要 uv sync）", Fix: "deps"})
	}
	return steps
}

// hasSourceTree 判断这是不是一份源码安装（src\qsick 与 pyproject.toml 都在）。
func hasSourceTree(dir string) bool {
	return fileExists(filepath.Join(dir, "src", "qsick", "__init__.py")) &&
		fileExists(filepath.Join(dir, "pyproject.toml"))
}

// Quit 关闭启动器。界面上的「关闭启动器」调它：webview 里的 `window.close()`
// 只关页面，不会结束应用。
func (l *Launcher) Quit() {
	// 与 mygo 的退出序列一致：Quit 关窗口并退出，而不是 os.Exit 硬切。
	go mygo.App.Quit()
}

// SaveSettings 保存界面上的下拉选择（下载源、镜像）。
func (l *Launcher) SaveSettings(settings Settings) error {
	l.mu.Lock()
	// 只接受已知取值，避免界面传进来的垃圾写进磁盘后让后续流程失灵。
	// startup_mode 由专门的选择流程/设置下拉维护：界面没带或带了非法值时，
	// 保留已经保存的模式，绝不能在这里把用户没选过的模式默认成 normal。
	if validStartupMode(settings.StartupMode) {
		settings.startupModePresent = true
	} else if validStartupMode(l.settings.StartupMode) {
		settings.StartupMode = l.settings.StartupMode
		settings.startupModePresent = true
	} else {
		settings.StartupMode = ""
		settings.startupModePresent = l.settings.startupModePresent
	}
	switch settings.UVMirror {
	case MirrorTsinghua, MirrorAliyun, MirrorUSTC, MirrorNone:
	default:
		settings.UVMirror = MirrorTsinghua
	}
	switch settings.Theme {
	case ThemeLight, ThemeDark, ThemeSystem:
	default:
		settings.Theme = ThemeSystem
	}
	// 下载源白名单：QSICK 本体只接受 github / gh-*，客户端另外接受 server。
	if !isProxySource(settings.QSICKSource) && settings.QSICKSource != SourceGitHub {
		settings.QSICKSource = SourceGitHub
	}
	if !isProxySource(settings.RuntimeSource) &&
		settings.RuntimeSource != SourceGitHub && settings.RuntimeSource != SourceServer {
		settings.RuntimeSource = SourceGHV4
	}
	// 安装目录只由 SetDir 修改，这里保持原值。
	settings.InstallDir = l.settings.InstallDir
	l.settings = settings
	l.mu.Unlock()
	return saveSettings(settings)
}

// SetStartupMode 保存用户选择的启动模式并立即落盘。
//
// 启动向导/主界面的模式提示都走这个方法：它只改模式，不会碰其它设置。
func (l *Launcher) SetStartupMode(mode string) error {
	if !validStartupMode(mode) {
		return fmt.Errorf("未知启动模式：%q", mode)
	}
	l.mu.Lock()
	l.settings.StartupMode = mode
	l.settings.startupModePresent = true
	settings := l.settings
	l.mu.Unlock()
	return saveSettings(settings)
}

// ChooseExistingQSICK 让用户直接指定一份已有的 QSICK 源码目录。
//
// 选中的目录会**原样**作为安装目录（不再套一层 QSICK\），校验只看源码树是否存在；
// 没有 .venv 时顺手启动一次 uv sync，免得用户还要自己找「依赖库」那一步。
func (l *Launcher) ChooseExistingQSICK() (string, error) {
	paths, err := mygo.Dialog.Open(mygo.OpenDialogOptions{
		Title:     "选择已有的 QSICK 源码目录",
		Directory: true,
	})
	if err != nil {
		return "", err
	}
	if len(paths) == 0 {
		return "", nil
	}
	dir := paths[0]
	if !isQSICKSourceDir(dir) {
		// 允许选中父目录、其下就是 QSICK\
		candidate := filepath.Join(dir, installDirName)
		if isQSICKSourceDir(candidate) {
			dir = candidate
		} else {
			return "", errors.New("所选目录不是 QSICK 源码目录（需要 pyproject.toml 与 src\\qsick）")
		}
	}

	l.mu.Lock()
	l.settings.InstallDir = dir
	settings := l.settings
	l.mu.Unlock()
	if err := saveSettings(settings); err != nil {
		return "", err
	}
	l.progress.logf("使用已有 QSICK 目录：%s", dir)

	if !fileExists(filepath.Join(dir, ".venv", "pyvenv.cfg")) {
		l.progress.logf("该目录还没有 .venv，开始同步依赖")
		l.SyncDeps()
	}
	return dir, nil
}
