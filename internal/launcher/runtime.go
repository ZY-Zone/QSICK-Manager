package launcher

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/egoist/mygo"
)

// runtimeDescriptor 是项目服务器在基地址上返回的那份 JSON。
//
// 服务器不是按目录列文件，而是给一个描述：归档地址、字节数与 sha256
// （形如 {"archive":"/qq_got/QQNT-9.9.33-52230.tar.gz","size":505833324,…}）。
// 早先按 `files[]` 解析、还去取 `/descriptor.json`，拿到的永远是 404，
// 进度条分母一直是 0。
type runtimeDescriptor struct {
	Archive string `json:"archive"`
	Size    int64  `json:"size"`
	Sha256  string `json:"sha256"`
}

// runtimeInstallerURL 是官方安装包的 GitHub 地址（与 qqnt_get.py 里的一致）。
//
// 走 gh-proxy 时只是给它加前缀，不改变包本身；sha256 校验照旧。
const runtimeInstallerURL = "https://github.com/Rodert/qq-versions/releases/download/" +
	"qq-packages-20260813-1d08f1d4/QQ_9.9.33_260813_x64_01.exe"

// fetchRuntime 拉取 QQNT 客户端。
//
// 三条源，与界面的下拉一致：
//   - gh-proxy：GitHub 安装包经 gh-proxy 的 v4 通道转发（默认，国内可用）
//   - github  ：GitHub 直连
//   - server  ：项目服务器压好的 tar.gz（带 descriptor + sha256，支持 Range 续传）
//
// 解包永远交给 QSICK 自己的 `--fetch-runtime`：7z/tar.gz 展开、sha256、布局调整都在
// 那边做过。GitHub 两条源的安装包由本方法下载——这样进度条拿得到确切的字节数，
// 也不依赖安装目录里那份 qqnt_get.py 是否支持代理（发布包 M1 就不支持）。
func (l *Launcher) fetchRuntime(ctx context.Context) error {
	l.mu.Lock()
	dir := l.settings.InstallDir
	source := l.settings.RuntimeSource
	l.mu.Unlock()
	if !qsickInstalled(dir) {
		return fmt.Errorf("先安装 QSICK，再用它拉取 QQ 客户端")
	}

	if source == SourceServer {
		return l.fetchRuntimeFromServer(ctx, dir)
	}
	return l.fetchRuntimeFromGitHub(ctx, dir, source)
}

// runtimeInstallerName / runtimeInstallerSHA256 与 qqnt_get.py 里的 INSTALLER_NAME /
// EXPECTED_SHA256 保持一致：本地已有安装包时，用它判断"选的是不是正确版本"。
const (
	runtimeInstallerName   = "QQ_9.9.33_260813_x64_01.exe"
	runtimeInstallerSHA256 = "b25c0d3ce9df764074a9118d0ded927e1b2d7ebf60e306112e8df18a040ec492"
)

// ChooseRuntimeInstaller 让用户挑一个已有的 QQNT 安装包，返回路径（取消返回空串）。
//
// 只负责选文件；校验与解压在 UseRuntimeInstaller 里跑——sha256 要扫几百 MB，
// 放在会阻塞界面的调用里不合适。
func (l *Launcher) ChooseRuntimeInstaller() (string, error) {
	paths, err := mygo.Dialog.Open(mygo.OpenDialogOptions{
		Title: "选择已有的 QQNT 安装包",
		// DefaultPath 只是文件名提示：真正的版本校验靠 sha256，文件名挡不住谁。
		DefaultPath: runtimeInstallerName,
		Filters:     []mygo.FileFilter{{Name: "QQNT 安装包", Extensions: []string{"exe"}}},
	})
	if err != nil {
		return "", err
	}
	if len(paths) == 0 {
		return "", nil
	}
	return paths[0], nil
}

// UseRuntimeInstaller 校验给定的安装包并直接解压。
//
// 版本判断用 sha256：文件名谁都能改，哈希对不上就是别的版本。校验通过后把它放到
// 安装目录的标准文件名下（qqnt_get 认这个名字），再交给 `--fetch-runtime` 解包——
// 解包逻辑不复制第二份。
func (l *Launcher) UseRuntimeInstaller(path string) string {
	if l.signatureMode() {
		l.progress.logf("签名模式不需要 QQ 客户端，已跳过已有安装包校验")
		return "skipped"
	}
	l.background("runtime", func(ctx context.Context) error {
		l.mu.Lock()
		dir := l.settings.InstallDir
		l.mu.Unlock()
		if dir == "" {
			return fmt.Errorf("还没有选择安装目录")
		}
		if !qsickInstalled(dir) {
			return fmt.Errorf("先安装 QSICK，再处理 QQ 客户端安装包")
		}
		l.progress.logf("校验已有安装包：%s", path)
		l.progress.set("runtime", "校验安装包", "计算 SHA256", 0.2, 0.2, true)
		digest, err := fileSHA256(ctx, path, func(done, total int64) {
			item := 0.0
			if total > 0 {
				item = float64(done) / float64(total)
			}
			l.progress.set("runtime", "校验安装包",
				fmt.Sprintf("%.0f%%", item*100), item*0.6, 0.2+item*0.5, true)
		})
		if err != nil {
			l.progress.setError("runtime", err)
			return err
		}
		if !strings.EqualFold(digest, runtimeInstallerSHA256) {
			err := fmt.Errorf("所选安装包版本错误：SHA256 不匹配（期望 %s，实际 %s）",
				runtimeInstallerSHA256[:12]+"…", digest[:12]+"…")
			l.progress.setError("runtime", err)
			return err
		}
		l.progress.logf("安装包校验通过（%s）", digest[:12]+"…")

		dest := filepath.Join(dir, runtimeInstallerName)
		if !samePath(path, dest) {
			l.progress.set("runtime", "复制安装包", "放进安装目录", 0.8, 0.8, true)
			if err := copyFile(path, dest); err != nil {
				l.progress.setError("runtime", err)
				return err
			}
			l.progress.logf("安装包已复制到 %s", dest)
		}

		l.progress.set("runtime", "解包 QQ 客户端", "交给 QSICK 解压（7z）", 0.9, 0.9, true)
		if err := l.runRuntimeUnpack(ctx, dir, false); err != nil {
			return err
		}
		l.progress.finish("QQ 客户端已就绪")
		return nil
	})
	return "started"
}

// fileSHA256 流式计算文件哈希，边算边报进度（安装包约 300 MB）。
func fileSHA256(ctx context.Context, path string, report func(done, total int64)) (string, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return "", err
	}
	hash := sha256.New()
	buf := make([]byte, 1<<20)
	var done int64
	for {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		n, readErr := file.Read(buf)
		if n > 0 {
			hash.Write(buf[:n])
			done += int64(n)
			report(done, info.Size())
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			return "", readErr
		}
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}

// copyFile 复制文件（跨盘也能用；目标目录必须存在）。
func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	out, err := os.Create(dst)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

// samePath 判断两个路径是否指向同一个文件（大小写与相对路径差异都算同一个）。
func samePath(a, b string) bool {
	absA, errA := filepath.Abs(a)
	absB, errB := filepath.Abs(b)
	if errA != nil || errB != nil {
		return strings.EqualFold(a, b)
	}
	return strings.EqualFold(filepath.Clean(absA), filepath.Clean(absB))
}

// fetchRuntimeFromGitHub 下载官方安装包（可经 gh-proxy），再让 QSICK 解开。
func (l *Launcher) fetchRuntimeFromGitHub(ctx context.Context, dir, source string) error {
	url := runtimeInstallerURL
	if isProxySource(source) {
		url = ghProxyPrefixForSource(source) + url
	}
	dest := filepath.Join(dir, filepath.Base(runtimeInstallerURL))

	l.progress.logf("下载 QQ 客户端安装包（源：%s）", source)
	total, err := headContentLength(ctx, url)
	if err != nil {
		l.progress.logf("拿不到安装包大小，进度按已下载字节显示：%v", err)
	} else {
		l.progress.logf("安装包大小：%.1f MB", float64(total)/1e6)
	}

	// 已经有了且大小对得上就跳过下载：重复点"下载"不该把几百 MB 再来一遍。
	if info, err := os.Stat(dest); err == nil && total > 0 && info.Size() == total {
		l.progress.logf("安装包已存在（%.1f MB），跳过下载", float64(info.Size())/1e6)
	} else {
		l.progress.set("runtime", "下载 QQ 客户端", "准备下载", 0, 0.1, true)
		if _, err := downloadTo(ctx, url, dest, func(done, have int64) {
			item := 0.0
			detail := fmt.Sprintf("已下载 %.1f MB", float64(done)/1e6)
			if have > 0 {
				item = float64(done) / float64(have)
				detail = fmt.Sprintf("%.1f / %.1f MB", float64(done)/1e6, float64(have)/1e6)
			}
			l.progress.set("runtime", "下载 QQ 客户端", detail, item*0.8, 0.1+item*0.7, true)
		}); err != nil {
			l.progress.setError("runtime", err)
			return err
		}
	}

	l.progress.set("runtime", "解包 QQ 客户端", "交给 QSICK 解压（7z）", 0.85, 0.9, true)
	// 文件在，`--force` 不加：qqnt_get 会复用已下载的安装包，只做校验 + 解包。
	if err := l.runRuntimeUnpack(ctx, dir, false); err != nil {
		return err
	}
	l.progress.finish("QQ 客户端已就绪")
	return nil
}

// fetchRuntimeFromServer 用项目服务器的 tar.gz（QSICK 自带 Range + sha256 + 解包）。
func (l *Launcher) fetchRuntimeFromServer(ctx context.Context, dir string) error {
	archive := filepath.Join(dir, "runtime.download.tar.gz")
	total := int64(0)
	if body, err := fetchBytes(ctx, runtimeServer); err == nil {
		var descriptor runtimeDescriptor
		if json.Unmarshal(body, &descriptor) == nil {
			total = descriptor.Size
		}
	}
	l.progress.logf("下载 QQ 客户端（源：项目服务器，目标 %s）", dir)
	if total > 0 {
		l.progress.logf("归档大小：%.1f MB", float64(total)/1e6)
	}
	l.progress.set("runtime", "下载 QQ 客户端", "启动 QSICK 的下载器", 0, 0.1, true)

	done := make(chan error, 1)
	go func() { done <- l.runRuntimeUnpack(ctx, dir, true) }()

	ticker := time.NewTicker(700 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case err := <-done:
			if err != nil {
				return err
			}
			l.progress.finish("QQ 客户端已就绪")
			return nil
		case <-ticker.C:
			size := archiveSize(archive)
			item := 0.0
			detail := fmt.Sprintf("已下载 %.1f MB", float64(size)/1e6)
			if total > 0 {
				item = float64(size) / float64(total)
				detail = fmt.Sprintf("%.1f / %.1f MB", float64(size)/1e6, float64(total)/1e6)
			}
			l.progress.set("runtime", "下载 QQ 客户端", detail, item, 0.1+item*0.85, true)
		}
	}
}

// runRuntimeUnpack 跑 `QSICK.exe --fetch-runtime …`，等它把 runtime\ 铺好。
// runtimeUnpackCommand 构造"解包 QQ 客户端"的命令。
//
// 源码安装里根本没有 QSICK.exe（那是发布包形态）：直接调安装目录里的 qqnt_get.py。
// 之前这里写死 QSICK.exe，源码安装的用户一选已有安装包就得到
// `fork/exec D:\QSICK\QSICK.exe: The system cannot find the file specified`。
func runtimeUnpackCommand(dir string, server bool) (string, []string) {
	if isSourceInstall(dir) {
		args := []string{
			filepath.Join(dir, "qqnt_get.py"),
			"--dir", filepath.Join(dir, "headlessClient", "Pipe"),
		}
		if server {
			args = append(args, "--server")
		} else {
			args = append(args, "--github-only")
		}
		return venvPython(dir), args
	}
	exe := filepath.Join(dir, qsickExeName())
	args := []string{"--fetch-runtime", "--dir", filepath.Join(dir, "headlessClient", "Pipe")}
	if server {
		args = append(args, "--server")
	} else {
		args = append(args, "--github-only")
	}
	return exe, args
}

// runRuntimeUnpack 跑"下载/解包 runtime"的子进程，等它把 runtime\ 铺好。
func (l *Launcher) runRuntimeUnpack(ctx context.Context, dir string, server bool) error {
	name, args := runtimeUnpackCommand(dir, server)
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = dir
	// QSICK 默认把下载交给一个独立控制台窗口（CREATE_NEW_CONSOLE）。管理端已经有
	// 进度条和控制台面板了，再弹一个窗口只会让人以为启动器又开了个东西。
	// PYTHONPATH 让 qqnt_get 的 --server 分支能 import 到 src\qsick\runtime_fetch。
	cmd.Env = append(os.Environ(),
		"QSICK_NO_FETCH_CONSOLE=1",
		"PYTHONPATH="+filepath.Join(dir, "src"),
		"PYTHONIOENCODING=utf-8",
		"PYTHONUTF8=1",
	)
	hideWindow(cmd)
	if err := cmd.Start(); err != nil {
		l.progress.setError("runtime", err)
		return err
	}
	l.progress.logf("解包进程已启动 pid=%d（%s）", cmd.Process.Pid, filepath.Base(name))
	if err := cmd.Wait(); err != nil {
		l.progress.setError("runtime", fmt.Errorf("解包器退出：%w", err))
		return err
	}
	if !runtimeReady(filepath.Join(dir, "headlessClient", "Pipe")) {
		err := fmt.Errorf("解包器正常退出，但 runtime\\ 仍不完整（见 logs\\console.log）")
		l.progress.setError("runtime", err)
		return err
	}
	l.progress.logf("QQ 客户端就绪：%s", filepath.Join(dir, "headlessClient", "Pipe"))
	return nil
}

// headContentLength 用 HEAD 拿下载大小（HEAD 被拒时退回 Range GET）。
func headContentLength(ctx context.Context, url string) (int64, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodHead, url, nil)
	if err != nil {
		return 0, err
	}
	request.Header.Set("User-Agent", "QSICK-Manager")
	response, err := newHTTPClient().Do(request)
	if err != nil {
		return 0, err
	}
	defer response.Body.Close()
	if response.StatusCode/100 != 2 {
		return 0, fmt.Errorf("HEAD %s: HTTP %d", url, response.StatusCode)
	}
	return response.ContentLength, nil
}

// archiveSize 返回下载中归档的字节数：先看 .part，再看最终文件。
//
// 下载器先写 `.part`，校验通过才改名，所以两个都要看，否则进度条会先涨后掉。
func archiveSize(path string) int64 {
	var size int64
	for _, candidate := range []string{path + ".part", path} {
		if info, err := os.Stat(candidate); err == nil && info.Size() > size {
			size = info.Size()
		}
	}
	return size
}
