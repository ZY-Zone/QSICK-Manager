package launcher

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/egoist/mygo"
	"golang.org/x/text/encoding/simplifiedchinese"
)

// ErrStartupModeRequired 表示用户还没选择启动模式，启动器不会在这个时候拉起 QSICK。
var ErrStartupModeRequired = errors.New("请先选择启动模式（常规模式或签名模式）")

// sourceLaunchArgs 返回源码安装启动 QSICK 时传给 uv 的参数。
//
// 常规模式与原命令完全一致（run --no-sync python -m qsick），不追加任何参数；
// 只有签名模式才追加 --signature。
func sourceLaunchArgs(mode string) []string {
	args := []string{"run", "--no-sync", "python", "-m", "qsick"}
	if mode == StartupModeSignature {
		args = append(args, "--signature")
	}
	return args
}

// frozenLaunchArgs 返回旧发布包（QSICK.exe）的启动参数。
//
// 常规模式保持原样：只按二进制能力决定是否带 --no-browser；签名模式再追加
// --signature。
func frozenLaunchArgs(mode string, noBrowser bool) []string {
	args := []string{}
	if noBrowser {
		args = append(args, "--no-browser")
	}
	if mode == StartupModeSignature {
		args = append(args, "--signature")
	}
	return args
}

// process 是一次 QSICK 运行。
type process struct {
	mu   sync.Mutex
	cmd  *exec.Cmd
	stop chan struct{}
	// stopping 防止"按钮停止 + 退出流程 + OnBeforeQuit"重复 taskkill。
	stopping bool
}

// startQSICK 启动 QSICK 并开始跟随它的控制台日志。
//
// 两种安装形态：
//   - 源码安装（主线）：`uv run python -m qsick`，工作目录是安装目录；源码运行不会
//     打开浏览器，所以不需要 `--no-browser`；
//   - 旧的发布包：`QSICK.exe [--no-browser]`，`--no-browser` 按二进制能力探测。
func (l *Launcher) startQSICK() (string, error) {
	// 每次启动（包括重启）都重新读磁盘上的启动模式：用户在设置里改过模式后，
	// 重启沿用同一个模式，不会因为进程里缓存了旧值而变回另一种。
	mode := l.persistedStartupMode()
	if mode == "" {
		return "", ErrStartupModeRequired
	}
	l.mu.Lock()
	dir := l.settings.InstallDir
	l.mu.Unlock()
	if !qsickInstalled(dir) {
		return "", fmt.Errorf("还没安装 QSICK")
	}
	l.proc.mu.Lock()
	if l.proc.cmd != nil {
		l.proc.mu.Unlock()
		return "", fmt.Errorf("QSICK 已经在运行")
	}
	l.proc.mu.Unlock()

	var cmd *exec.Cmd
	if isSourceInstall(dir) {
		// `uv run --no-sync`：依赖已经在"同步依赖"步骤装好，启动时不要再联网。
		cmd = exec.Command(uvPath(), sourceLaunchArgs(mode)...)
		cmd.Dir = dir
		// 源码运行时把 src 放进路径：即使 .venv 里没有以可编辑模式装这个包也能起。
		cmd.Env = append(os.Environ(),
			"PYTHONPATH="+filepath.Join(dir, "src"),
			"QSICK_NO_FETCH_CONSOLE=1",
		)
	} else {
		exe := filepath.Join(dir, qsickExeName())
		// `--no-browser` 是 2026-12-04 才加到打包启动器里的；发布包 M1 没有它，
		// 传过去会被内层 argparse 判成 unknown argument，QSICK 直接退出。
		// 所以按二进制里有没有这个字符串决定要不要带（比"试一次再降级"少起半个进程）。
		args := frozenLaunchArgs(mode, supportsNoBrowser(exe))
		cmd = exec.Command(exe, args...)
		cmd.Dir = dir
	}
	hideWindow(cmd)
	// 源码安装第一次启动时还没有 logs\：不先建目录，OpenFile 会直接失败
	// （报 `open D:\QSICK\logs\console.log: The system cannot find the path specified`）。
	if err := os.MkdirAll(filepath.Join(dir, "logs"), 0o755); err != nil {
		return "", err
	}
	logPath := filepath.Join(dir, "logs", "console.log")
	output, err := os.OpenFile(logPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return "", err
	}
	// QSICK 自己也会把输出重定向到 logs\console.log；这里再接一份到同一个文件，
	// 保证早期（还没重定向时）的输出也不丢。
	cmd.Stdout = output
	cmd.Stderr = output
	if err := cmd.Start(); err != nil {
		output.Close()
		return "", err
	}
	output.Close()
	// 放进"随启动器关闭"的作业对象：启动器崩溃/被强杀时它也会跟着退出。
	assignToJob(cmd.Process.Pid)

	stop := make(chan struct{})
	l.proc.mu.Lock()
	l.proc.cmd = cmd
	l.proc.stop = stop
	l.startedAt = time.Now().Unix()
	l.proc.mu.Unlock()

	l.attachConsole(dir)
	go func() {
		_ = cmd.Wait()
		l.proc.mu.Lock()
		if l.proc.cmd == cmd {
			l.proc.cmd = nil
		}
		l.proc.mu.Unlock()
		close(stop)
		l.progress.logf("QSICK 进程已退出")
	}()
	url := webUIURL(dir)
	l.progress.logf("QSICK 已启动 pid=%d（WebUI %s）", cmd.Process.Pid, url)
	return url, nil
}

// stopQSICK 结束自己拉起的进程树。
//
// 只发一次 taskkill，然后等子进程自己的退出信号（startQSICK 里 Wait 完会 close(stop)），
// 最多等 3 秒。原来用 sleep 轮询 ProcessState，退出流程会平白多等好几秒。
func (l *Launcher) stopQSICK() error {
	l.proc.mu.Lock()
	cmd := l.proc.cmd
	done := l.proc.stop
	already := l.proc.stopping
	l.proc.stopping = true
	l.proc.mu.Unlock()
	if cmd == nil || cmd.Process == nil || already {
		return nil
	}
	l.killTree(cmd)
	if done == nil {
		return nil
	}
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		l.progress.logf("QSICK 没有在 3 秒内退出，留给退出流程兜底")
	}
	return nil
}

// stopOwnedFast 退出启动器时用：发完 taskkill 立刻返回，不阻塞界面。
//
// 真正的保证是 job object（启动器一退出系统就把作业里的进程杀掉），这里只是
// 让正常退出时不用等那几秒。
func (l *Launcher) stopOwnedFast() {
	l.proc.mu.Lock()
	cmd := l.proc.cmd
	already := l.proc.stopping
	l.proc.stopping = true
	l.proc.mu.Unlock()
	if cmd == nil || cmd.Process == nil || already {
		return
	}
	l.progress.logf("启动器退出，停止它拉起的 QSICK pid=%d", cmd.Process.Pid)
	l.killTree(cmd)
}

// killTree 结束整棵进程树（uv 会再拉 python，所以要 /T）。
func (l *Launcher) killTree(cmd *exec.Cmd) {
	if runtime.GOOS == "windows" {
		// taskkill 是控制台程序：不加 hideWindow 每次停止/退出都会闪一个黑框。
		kill := exec.Command("taskkill", "/PID", fmt.Sprint(cmd.Process.Pid), "/T", "/F")
		hideWindow(kill)
		_ = kill.Run()
		return
	}
	_ = cmd.Process.Signal(os.Interrupt)
}

// attachConsole 跟随 logs\console.log，把新行放进控制台环形缓冲。
//
// 用文件而不是管道：QSICK 是窗口程序，自己会把 stdout/stderr 重定向到这个文件，
// 管道拿不到它内部 print 的东西。
func (l *Launcher) attachConsole(dir string) {
	path := filepath.Join(dir, "logs", "console.log")
	go func() {
		var offset int64
		if info, err := os.Stat(path); err == nil {
			offset = info.Size()
		}
		ticker := time.NewTicker(600 * time.Millisecond)
		defer ticker.Stop()
		for range ticker.C {
			if !l.running() {
				return
			}
			file, err := os.Open(path)
			if err != nil {
				continue
			}
			info, err := file.Stat()
			if err != nil || info.Size() <= offset {
				file.Close()
				continue
			}
			if _, err := file.Seek(offset, 0); err == nil {
				buf := make([]byte, info.Size()-offset)
				if n, err := file.Read(buf); err == nil && n > 0 {
					// 只消费完整行：下一次从"最后一个换行之后"继续读，避免把一行
					// 或一个多字节字符从中间切开（那正是控制台出现 ◆ 的原因）。
					lines, rest := takeCompleteLines(buf[:n])
					for _, line := range lines {
						l.progress.logf("%s", line)
					}
					offset += int64(n - len(rest))
				}
			}
			file.Close()
		}
	}()
}

// takeCompleteLines 把一段新增字节切成"完整行"和"还没写完的尾巴"。
//
// 尾巴原样退回（下一轮从它的起点重新读），所以多字节 UTF-8 字符不会被拦腰截断。
func takeCompleteLines(buf []byte) (lines []string, rest []byte) {
	end := bytes.LastIndexByte(buf, '\n')
	if end < 0 {
		return nil, buf
	}
	for _, raw := range bytes.Split(buf[:end], []byte{'\n'}) {
		if len(raw) > 0 {
			lines = append(lines, decodeConsoleLine(raw))
		}
	}
	return lines, buf[end+1:]
}

// decodeConsoleLine 把一行日志解成 UTF-8：正常是 UTF-8，老版本的 GBK 也能读。
func decodeConsoleLine(raw []byte) string {
	if utf8.Valid(raw) {
		return string(raw)
	}
	decoded, err := simplifiedchinese.GBK.NewDecoder().Bytes(raw)
	if err == nil && utf8.Valid(decoded) {
		return string(decoded)
	}
	return cleanUTF8(string(raw))
}

// running 判断是否还有 QSICK 进程。
func (l *Launcher) running() bool {
	l.proc.mu.Lock()
	defer l.proc.mu.Unlock()
	return l.proc.cmd != nil
}

// supportsNoBrowser 判断这份 QSICK 的启动器认不认 `--no-browser`。
//
// 冻结产物里的 launcher 是字节码，常量字符串会原样留在可执行文件里，
// 直接搜字符串就够 —— 比启动一次再根据报错降级省事，也不会闪一个窗口。
func supportsNoBrowser(exe string) bool {
	data, err := os.ReadFile(exe)
	if err != nil {
		return false
	}
	return bytes.Contains(data, []byte("--no-browser"))
}

// webUIURL 读安装目录里的 qsick.json，返回 WebUI 地址。
//
// 端口是可配置的（QSICK 的 webui.port），内嵌 iframe 必须跟着它走；
// 写死 5754 会在用户改端口后嵌到别的进程页面上（实测：5754 被另一个实例占着，
// iframe 打开的是别人的页面，跨源直接空白）。
func webUIURL(dir string) string {
	host, port := "127.0.0.1", 5754
	data, err := os.ReadFile(filepath.Join(dir, "qsick.json"))
	if err == nil {
		var config struct {
			WebUI struct {
				Host string `json:"host"`
				Port int    `json:"port"`
			} `json:"webui"`
		}
		if json.Unmarshal(data, &config) == nil {
			if config.WebUI.Host != "" {
				host = config.WebUI.Host
			}
			if config.WebUI.Port > 0 {
				port = config.WebUI.Port
			}
		}
	}
	return fmt.Sprintf("http://%s:%d/", host, port)
}

// WebUIURL 给界面用：内嵌 iframe 的地址。
func (l *Launcher) WebUIURL() string {
	l.mu.Lock()
	dir := l.settings.InstallDir
	l.mu.Unlock()
	if dir == "" {
		return "http://127.0.0.1:5754/"
	}
	return webUIURL(dir)
}

// WebUIEntryURL 返回 iframe 该加载的入口地址。
//
// 优先走 /login?next=/：已登录时 QSICK 会 303 回首页，没登录时先落到密码页，
// 这样设了密码的安装不会只看到一个 401 空页。老版本没有 /login 时退回首页。
func (l *Launcher) WebUIEntryURL() string {
	base := strings.TrimRight(l.WebUIURL(), "/")
	login := base + "/login?next=/"
	client := &http.Client{
		Timeout: 5 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	response, err := client.Get(login)
	if err != nil {
		// 还没起来：仍然给登录入口，等 QSICK 起来后由页面重新加载。
		return login
	}
	defer response.Body.Close()
	switch response.StatusCode {
	case http.StatusOK, http.StatusFound, http.StatusSeeOther,
		http.StatusUnauthorized, http.StatusForbidden:
		return login
	default:
		return base + "/"
	}
}

// FramePolicy 说明 QSICK WebUI 能不能被 iframe 嵌入。
type FramePolicy struct {
	Blocked bool   `json:"blocked"`
	Reason  string `json:"reason"`
}

// WebUIFramePolicy 检查登录入口的响应头。
//
// 旧版本只发 X-Frame-Options: SAMEORIGIN，或 CSP 的 frame-ancestors 只允许 'self'：
// 这时嵌进去只会看到浏览器的"拒绝访问"错误页，不如直接把原因和"在浏览器打开"给用户。
func (l *Launcher) WebUIFramePolicy() FramePolicy {
	client := &http.Client{
		Timeout: 5 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	response, err := client.Get(l.WebUIEntryURL())
	if err != nil {
		return FramePolicy{}
	}
	defer response.Body.Close()
	if value := response.Header.Get("X-Frame-Options"); value != "" {
		return FramePolicy{Blocked: true, Reason: "X-Frame-Options: " + value}
	}
	csp := response.Header.Get("Content-Security-Policy")
	if csp != "" && strings.Contains(strings.ToLower(csp), "frame-ancestors") {
		lower := strings.ToLower(csp)
		if !strings.Contains(lower, "127.0.0.1") && !strings.Contains(lower, "localhost") &&
			!strings.Contains(lower, "*") {
			return FramePolicy{Blocked: true, Reason: "CSP frame-ancestors 不允许本机页面嵌入"}
		}
	}
	return FramePolicy{}
}

// OpenWebUIInBrowser 用系统浏览器打开登录入口（内嵌被拒时的退路）。
func (l *Launcher) OpenWebUIInBrowser() error {
	return mygo.Shell.OpenExternal(l.WebUIEntryURL())
}

// webUIReachable 探测 WebUI 端口是否有 HTTP 服务在听。
func webUIReachable(rawURL string) bool {
	parse := strings.TrimPrefix(strings.TrimPrefix(rawURL, "http://"), "https://")
	host := strings.SplitN(parse, "/", 2)[0]
	conn, err := net.DialTimeout("tcp", host, 400*time.Millisecond)
	if err != nil {
		return false
	}
	_ = conn.Close()
	return true
}
