package launcher

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// commandTimeout 是单次探测命令的上限。环境探测不该让界面卡住：拿不到就按"未安装"处理，
// 由用户决定要不要装，而不是无限等待一个挂住的子进程。
const commandTimeout = 12 * time.Second

// run 跑一条命令并返回标准输出（含标准错误，很多工具把 --version 写到 stderr）。
func run(name string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), commandTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	// 窗口程序没有控制台；不隐藏的话 Windows 会为每个子进程闪一个黑框。
	hideWindow(cmd)
	out, err := cmd.CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

// pythonVersion 是探测到的 Python。
type pythonVersion struct {
	OK      bool   `json:"ok"`
	Version string `json:"version"`
	Path    string `json:"path"`
}

// minPython 与 QSICK 的 pyproject.toml 对齐（requires-python = ">=3.12"）。
const minPythonMajor, minPythonMinor = 3, 12

var pythonRe = regexp.MustCompile(`Python\s+(\d+)\.(\d+)\.(\d+)`)

// isStoreAlias 判断一个 python.exe 是不是 Windows 的"应用商店别名"。
//
// 这类占位程序被执行时会打开 Microsoft Store，而不是运行 Python。探测环境时绝
// 不能碰它：用户看到的会是商店窗口莫名弹出（本机 `python` 就是这种）。
func isStoreAlias(path string) bool {
	return strings.Contains(strings.ToLower(filepath.Clean(path)), `\microsoft\windowsapps\`)
}

// findPython 依次尝试：uv 管理的解释器 → py -3 → python/python3（跳过商店别名）。
//
// 顺序有讲究：安装向导先装 uv，再由 uv 安装 Python，所以 uv 管理的解释器优先。
// `py` 是 Windows 官方启动器，指向真正的安装；最后才试 `python`，并且先看它是不是
// 商店别名。
func findPython() pythonVersion {
	parse := func(out string) (string, bool) {
		match := pythonRe.FindStringSubmatch(out)
		if match == nil {
			return "", false
		}
		major, _ := strconv.Atoi(match[1])
		minor, _ := strconv.Atoi(match[2])
		return match[0], major > minPythonMajor || (major == minPythonMajor && minor >= minPythonMinor)
	}

	// 1) uv 管理的解释器（不经过 PATH，也就不会触发商店别名）
	if out, err := run(uvPath(), "python", "find"); err == nil && out != "" {
		if version, err := run(out, "--version"); err == nil {
			if parsed, mature := parse(version); parsed != "" {
				return pythonVersion{OK: mature, Version: parsed, Path: out}
			}
		}
	}
	// 2) py -3
	if out, err := run("py", "-3", "--version"); err == nil {
		if version, ok := parse(out); version != "" {
			path, _ := exec.LookPath("py")
			return pythonVersion{OK: ok, Version: version, Path: path}
		}
	}
	// 3) python / python3，跳过商店别名
	for _, name := range []string{"python", "python3"} {
		path, err := exec.LookPath(name)
		if err != nil || isStoreAlias(path) {
			continue
		}
		out, err := run(name, "--version")
		if err != nil && out == "" {
			continue
		}
		if version, ok := parse(out); version != "" {
			return pythonVersion{OK: ok, Version: version, Path: path}
		}
	}
	return pythonVersion{}
}

// findUV 探测 uv。
// probeTTL 是 python/uv 探测结果的缓存时长。
//
// 向导推进到每步 0.3 秒后，页面每秒要查好几次状态；每次都去 spawn `py -3 --version`
// 和 `uv --version` 会明显吃 CPU。环境在几百毫秒内不会变，缓存 2 秒足够。
const probeTTL = 2 * time.Second

var probeCache struct {
	sync.Mutex
	at     time.Time
	python pythonVersion
	uvOK   bool
	uvVer  string
}

// cachedPython 返回缓存（过期或为空时重新探测）。
func cachedPython() pythonVersion {
	probeCache.Lock()
	defer probeCache.Unlock()
	if time.Since(probeCache.at) < probeTTL && probeCache.python.Version != "" {
		return probeCache.python
	}
	refreshProbeCacheLocked()
	return probeCache.python
}

// cachedUV 返回缓存的 uv 探测结果。
func cachedUV() (bool, string) {
	probeCache.Lock()
	defer probeCache.Unlock()
	if time.Since(probeCache.at) < probeTTL {
		return probeCache.uvOK, probeCache.uvVer
	}
	refreshProbeCacheLocked()
	return probeCache.uvOK, probeCache.uvVer
}

func refreshProbeCacheLocked() {
	probeCache.python = findPython()
	probeCache.uvOK, probeCache.uvVer = findUV()
	probeCache.at = time.Now()
}

// invalidateProbeCache 让下一次 Info/Check 立即重新探测。
//
// 安装 uv 或 Python 完成后，页面的下一次轮询必须看到新状态；2 秒缓存会把
// “刚装好”显示成“未安装”，用户会以为安装失败。
func invalidateProbeCache() {
	probeCache.Lock()
	defer probeCache.Unlock()
	probeCache.at = time.Time{}
	probeCache.python = pythonVersion{}
	probeCache.uvOK = false
	probeCache.uvVer = ""
}

// uvPath 返回 uv 的具体路径（找不到时返回 "uv"，让 exec 报出清晰错误）。
//
// 不能只靠 exec 的 PATH 解析：启动器从资源管理器双击启动时拿到的是 explorer 的环境，
// 与终端里的 PATH 不一定一致。这里再补一次 `uv python find` 那种"安装器写过盘"的路径。
func uvPath() string {
	if path, err := exec.LookPath("uv"); err == nil {
		return path
	}
	// uv 的独立安装器默认落在 %USERPROFILE%\.local\bin（Windows 上也可能在 LOCALAPPDATA）。
	if home, err := os.UserHomeDir(); err == nil {
		candidates := []string{
			filepath.Join(home, ".local", "bin", "uv.exe"),
			filepath.Join(home, ".cargo", "bin", "uv.exe"),
		}
		if local := os.Getenv("LOCALAPPDATA"); local != "" {
			candidates = append(candidates,
				filepath.Join(local, "Programs", "uv", "uv.exe"),
				filepath.Join(local, "Microsoft", "WindowsApps", "uv.exe"))
		}
		for _, candidate := range candidates {
			if fileExists(candidate) {
				return candidate
			}
		}
	}
	return "uv"
}

func findUV() (ok bool, version string) {
	out, err := run(uvPath(), "--version")
	if err != nil {
		return false, ""
	}
	return true, out
}

// qsickVersion 读发布包里的版本号。
//
// 不跑 `QSICK.exe --version`：冻结启动器把 stdout 重定向进 logs\console.log，
// 我们这边只能拿到空字符串（实测）。源码随发布包一起发，直接读 __version__ 最准。
func qsickVersion(dir string) string {
	init := filepath.Join(dir, "src", "qsick", "__init__.py")
	data, err := os.ReadFile(init)
	if err != nil {
		return ""
	}
	match := versionRe.FindSubmatch(data)
	if match == nil {
		return ""
	}
	return string(match[1])
}

// versionRe 匹配 `__version__ = "1.0"`（单双引号都收）。
var versionRe = regexp.MustCompile(`(?m)^__version__\s*=\s*["']([^"']+)["']`)

// runtimeReady 判断 `runtime\` 是否是一个可用的 QQNT 客户端。
//
// 与 `qsick.runtime_fetch.runtime_ready` 同一个判据：`wrapper.node` 在，QQ 实例才
// 能起来；只看目录存在会把一个下载到一半的目录当成可用。
// runtimeReady 判断 runtime\ 是否已是一份可用的客户端。
//
// 与 QSICK 的 runtime_fetch.app_dir/runtime_ready 保持一致：真正含 wrapper.node 的
// 是 **app 目录**，完整客户端布局下它在
// runtime\versions\<版本>\resources\app\，而不是 runtime\ 根目录。
// 早期手工平铺的布局（runtime\wrapper.node）也要认。
func runtimeReady(root string) bool {
	if root == "" {
		return false
	}
	app := runtimeAppDir(root)
	for _, name := range []string{"wrapper.node", "package.json", "major.node"} {
		if !fileExists(filepath.Join(app, name)) {
			return false
		}
	}
	return true
}

// runtimeAppDir 返回真正含 wrapper.node 的那一层目录。
func runtimeAppDir(root string) string {
	if fileExists(filepath.Join(root, "wrapper.node")) {
		return root
	}
	versions := filepath.Join(root, "versions")
	entries, err := os.ReadDir(versions)
	if err != nil {
		return root
	}
	// 多版本时取版本号最大的那个（倒序名字，和 QSICK 的排序一致）。
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() {
			names = append(names, entry.Name())
		}
	}
	sort.Sort(sort.Reverse(sort.StringSlice(names)))
	for _, name := range names {
		app := filepath.Join(versions, name, "resources", "app")
		if fileExists(filepath.Join(app, "wrapper.node")) {
			return app
		}
		// 兼容更早的 runtime\versions\<版本>\wrapper.node 布局。
		if fileExists(filepath.Join(versions, name, "wrapper.node")) {
			return filepath.Join(versions, name)
		}
	}
	return root
}

// qsickInstalled 判断安装目录里是不是一份能跑的 QSICK。
// qsickInstalled 判断安装目录里是否有一份可用的 QSICK。
//
// 现在的主线是**源码安装**（git clone + uv sync + 源码运行）：
//
//	<dir>\src\qsick\__init__.py  +  <dir>\.venv  +  <dir>\pyproject.toml
//
// 同时仍然接受旧的发布包形态（QSICK.exe + src\），这样已经装过冻结版的人不会
// 被判定成"未安装"。
func qsickInstalled(dir string) bool {
	if dir == "" {
		return false
	}
	if isSourceInstall(dir) {
		return true
	}
	if !fileExists(filepath.Join(dir, qsickExeName())) {
		return false
	}
	// 发布包把 Python 源码放在 src\ 下（launcher 用它当 sys.path），缺了它 exe 也起不来。
	return fileExists(filepath.Join(dir, "src", "qsick", "__init__.py"))
}

// isSourceInstall 判断这是不是一份源码安装（有 .git、pyproject.toml 和 .venv）。
func isSourceInstall(dir string) bool {
	return fileExists(filepath.Join(dir, "pyproject.toml")) &&
		fileExists(filepath.Join(dir, "src", "qsick", "__init__.py")) &&
		fileExists(venvPython(dir))
}

// venvPython 返回安装目录里虚拟环境的解释器路径。
func venvPython(dir string) string {
	if runtime.GOOS == "windows" {
		return filepath.Join(dir, ".venv", "Scripts", "python.exe")
	}
	return filepath.Join(dir, ".venv", "bin", "python")
}

// isQSICKSourceDir 判断目录里是不是一份 QSICK 源码（不要求 .venv 已建好）。
//
// 「选择已有 QSICK 目录」用它校验：有 pyproject.toml 与 src\qsick 就算数，
// 依赖缺失交给「依赖库」那一步 uv sync 处理。
func isQSICKSourceDir(dir string) bool {
	if dir == "" {
		return false
	}
	return fileExists(filepath.Join(dir, "pyproject.toml")) &&
		fileExists(filepath.Join(dir, "src", "qsick", "__init__.py"))
}

// gitAvailable 报告 git 是否可用（源码安装的前提）。
func gitAvailable() bool {
	_, err := exec.LookPath("git")
	return err == nil
}

func qsickExeName() string {
	if runtime.GOOS == "windows" {
		return "QSICK.exe"
	}
	return "qSICK"
}

func fileExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}

// dirSize 是目录占用（下载/安装进度里偶尔要显示"已用空间"）。
func dirSize(path string) int64 {
	var total int64
	_ = filepath.Walk(path, func(_ string, info os.FileInfo, err error) error {
		if err == nil && info != nil && !info.IsDir() {
			total += info.Size()
		}
		return nil
	})
	return total
}
