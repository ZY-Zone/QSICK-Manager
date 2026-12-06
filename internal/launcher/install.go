package launcher

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// qsickRepoURL 是源码仓库地址。gh-proxy 支持 git smart HTTP，所以同一个地址加前缀
// 就能走代理（实测 ls-remote / clone --depth 1 都通）。
const qsickRepoURL = "https://github.com/ZY-Zone/QSICK--QQ_NT-Bridge.git"

// 安装分两段：拉源码（0.05→0.55）、同步依赖（0.55→0.95）。
const (
	sourceStartItem = "获取源码"
	sourceEndItem   = "同步依赖"
)

// installFromSource 是安装/更新的主路径：git clone（或 fetch+reset）→ uv sync。
// 没有 git 时改走 GitHub main ZIP 解压，再执行同一个 uv sync。
//
// 为什么不再下发布包：用户要的是「源码运行」——这样有 git 时 `git pull` 就能更新，
// 调试时改的是真源码；ZIP 只是无 git 环境的安装兜底，更新检查仍以 git 可用为前提。
func (l *Launcher) installFromSource(ctx context.Context) error {
	l.mu.Lock()
	dir := l.settings.InstallDir
	source := l.settings.QSICKSource
	mirror := l.settings.UVMirror
	l.mu.Unlock()
	if dir == "" {
		return fmt.Errorf("还没有选择安装目录")
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}

	// Git remains the preferred path. Without it, fall back to the GitHub
	// branch archive so a fresh machine can still install and run QSICK.
	if gitAvailable() {
		if err := l.cloneOrUpdate(ctx, dir, source); err != nil {
			l.progress.setError("qsick", err)
			return err
		}
	} else {
		l.progress.logf("没有找到 git，改用 GitHub ZIP 下载源码")
		if err := l.installFromZIP(ctx, dir, source); err != nil {
			l.progress.setError("qsick", err)
			return err
		}
	}

	if err := l.syncDeps(ctx, dir, mirror); err != nil {
		l.progress.setError("qsick", err)
		return err
	}
	if !isSourceInstall(dir) {
		err := fmt.Errorf("源码同步完成，但少了 .venv 或 src\\qsick（见控制台输出）")
		l.progress.setError("qsick", err)
		return err
	}
	l.progress.logf("QSICK 源码已就绪：%s", dir)
	// 装完/更新完要重新检查：否则"更新检查"这一步还挂着上一次的结论。
	l.resetUpdateCheck()
	l.progress.finish("QSICK 源码已就绪")
	return nil
}

// repoURLFor 按下载源返回仓库地址（gh-proxy 只是加前缀，git 协议本身不变）。
func repoURLFor(source string) string {
	if isProxySource(source) {
		return ghProxyPrefixForSource(source) + qsickRepoURL
	}
	return qsickRepoURL
}

// cloneOrUpdate 拉取或更新源码。
func (l *Launcher) cloneOrUpdate(ctx context.Context, dir, source string) error {
	url := repoURLFor(source)
	if fileExists(filepath.Join(dir, ".git", "HEAD")) {
		l.progress.set("qsick", "更新源码", "git fetch", 0.1, 0.15, true)
		l.progress.logf("更新源码：git fetch %s", url)
		if err := l.runGit(ctx, dir, "fetch", "--depth", "1", "origin", "main"); err != nil {
			return err
		}
		if err := l.runGit(ctx, dir, "reset", "--hard", "FETCH_HEAD"); err != nil {
			return err
		}
		l.progress.logf("源码已更新到 origin/main")
		return nil
	}

	// 目录里已有别的东西时不要覆盖：宁可直接报错，也不要把用户的文件冲掉。
	if entries, err := os.ReadDir(dir); err == nil && len(entries) > 0 {
		return fmt.Errorf("安装目录不是空的（%d 项），请换一个空目录", len(entries))
	}

	l.progress.logf("克隆源码：git clone --depth 1 %s", url)
	if err := l.runGit(ctx, filepath.Dir(dir), "clone", "--depth", "1", "--single-branch", "--no-tags",
		"--branch", "main", url, filepath.Base(dir)); err != nil {
		return err
	}
	return nil
}

// gitProgressRe 抓 git 的 "Receiving objects:  37% (…)" / "Resolving deltas:  50%"。
var gitProgressRe = regexp.MustCompile(`(Receiving objects|Resolving deltas|Compressing objects):\s+(\d+)%`)

// runGit 跑一条 git 命令，把 stderr 的进度接到界面上。
//
// git 的进度用 `\r` 反复覆盖同一行，所以不能按行读：这里按 \r 或 \n 切段，
// 认出百分比就更新进度条，其它内容原样进控制台。
func (l *Launcher) runGit(ctx context.Context, workdir string, args ...string) error {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = workdir
	hideWindow(cmd)

	stderr, err := cmd.StderrPipe()
	if err != nil {
		return err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}

	done := make(chan struct{}, 2)
	go func() { l.consumeGitProgress(stderr, args); done <- struct{}{} }()
	go func() { l.consumeLines(stdout); done <- struct{}{} }()
	<-done
	<-done
	if err := cmd.Wait(); err != nil {
		l.progress.logf("git %s 失败：%v", strings.Join(args, " "), err)
		return fmt.Errorf("git %s 失败：%w", args[0], err)
	}
	return nil
}

// consumeGitProgress 解析 git 的百分比并同步到进度条。
func (l *Launcher) consumeGitProgress(reader io.Reader, args []string) {
	step := "获取源码"
	if len(args) > 0 && args[0] == "fetch" {
		step = "更新源码"
	}
	buf := make([]byte, 4096)
	pending := ""
	for {
		n, err := reader.Read(buf)
		if n > 0 {
			pending += string(buf[:n])
			parts := strings.FieldsFunc(pending, func(r rune) bool { return r == '\r' || r == '\n' })
			// 最后一段可能还没写完，留到下一次。
			if len(parts) > 0 {
				pending = parts[len(parts)-1]
			} else {
				pending = ""
			}
			for _, part := range parts {
				text := strings.TrimSpace(part)
				if text == "" {
					continue
				}
				if match := gitProgressRe.FindStringSubmatch(text); match != nil {
					percent, _ := strconv.Atoi(match[2])
					item := 0.05 + float64(percent)/100*0.45
					l.progress.set("qsick", step, match[1]+" "+match[2]+"%", item, 0.15+item*0.4, true)
					continue
				}
				l.progress.logf("%s", text)
			}
		}
		if err != nil {
			break
		}
	}
}

// consumeLines 把 stdout 的每一行放进控制台。
func (l *Launcher) consumeLines(reader io.Reader) {
	buf := make([]byte, 4096)
	pending := ""
	for {
		n, err := reader.Read(buf)
		if n > 0 {
			pending += string(buf[:n])
			lines := strings.Split(pending, "\n")
			pending = lines[len(lines)-1]
			for _, line := range lines[:len(lines)-1] {
				if text := strings.TrimSpace(line); text != "" {
					l.progress.logf("%s", text)
				}
			}
		}
		if err != nil {
			break
		}
	}
	if text := strings.TrimSpace(pending); text != "" {
		l.progress.logf("%s", text)
	}
}

// syncDeps 用 uv sync 建虚拟环境并装依赖。
func (l *Launcher) syncDeps(ctx context.Context, dir, mirror string) error {
	l.progress.set("qsick", "同步依赖", "uv sync", 0.6, 0.6, true)
	l.progress.logf("同步依赖：uv sync（镜像：%s）", mirror)
	cmd := exec.CommandContext(ctx, uvPath(), "sync")
	cmd.Dir = dir
	cmd.Env = os.Environ()
	if index := mirrors[mirror]; index != "" {
		cmd.Env = append(cmd.Env, "UV_DEFAULT_INDEX="+index)
	}
	hideWindow(cmd)

	output, err := cmd.StderrPipe()
	if err != nil {
		return err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	done := make(chan struct{}, 2)
	go func() { l.consumeUVLines(output); done <- struct{}{} }()
	go func() { l.consumeUVLines(stdout); done <- struct{}{} }()
	<-done
	<-done
	if err := cmd.Wait(); err != nil {
		return fmt.Errorf("uv sync 失败：%w", err)
	}
	l.progress.set("qsick", "同步依赖", "完成", 1, 0.95, true)
	return nil
}

// consumeUVLines 读 uv 的输出：每读到一行就刷新一次进度标签，行本身进控制台。
func (l *Launcher) consumeUVLines(reader io.Reader) {
	buf := make([]byte, 4096)
	pending := ""
	for {
		n, err := reader.Read(buf)
		if n > 0 {
			pending += string(buf[:n])
			lines := strings.Split(pending, "\n")
			pending = lines[len(lines)-1]
			for _, line := range lines[:len(lines)-1] {
				text := strings.TrimSpace(strings.TrimPrefix(line, "\r"))
				if text == "" {
					continue
				}
				l.progress.logf("%s", text)
				l.progress.set("qsick", "同步依赖", text, 0.9, 0.85, true)
			}
		}
		if err != nil {
			break
		}
	}
}

// 未使用的辅助：保留 unzip 之类的旧实现会让 vet 报死代码，这里显式说明它们已不在
// 安装路径上（历史发布包形态仍由 qsickInstalled 识别）。
var _ = time.Now
