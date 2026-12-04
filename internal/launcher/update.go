package launcher

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// UpdateInfo 是"有没有新版本"的结论，给安装向导和主界面共用。
type UpdateInfo struct {
	Current   string `json:"current"`
	Latest    string `json:"latest"`
	Tag       string `json:"tag"`
	HasUpdate bool   `json:"has_update"`
	Error     string `json:"error"`
	// Checked 表示这次真的问过远端；没网/超时时为 false，界面不该当成"已是最新"。
	Checked bool `json:"checked"`
}

// releaseInfo 是 GitHub API 里我们用得到的那几个字段（发布包形态的更新检查仍用它）。
type releaseInfo struct {
	TagName string `json:"tag_name"`
	Assets  []struct {
		Name               string `json:"name"`
		BrowserDownloadURL string `json:"browser_download_url"`
		Size               int64  `json:"size"`
		Digest             string `json:"digest"`
	} `json:"assets"`
}

// updateRe 从发布资产名里取版本号：QSICK-1.0.tar.gz → 1.0。
var updateRe = regexp.MustCompile(`^QSICK-([0-9][0-9A-Za-z.\-]*)\.(?:tar\.gz|zip)$`)

// releaseVersion 返回这份 release 代表的 QSICK 版本。
//
// 资产名里的版本优先于 tag：tag 可以是 M1 这种里程碑名，和包里 `__version__`
// 不是一个体系。
func releaseVersion(release *releaseInfo) (version, tag string) {
	if release == nil {
		return "", ""
	}
	tag = release.TagName
	for _, asset := range release.Assets {
		if match := updateRe.FindStringSubmatch(asset.Name); match != nil {
			return match[1], tag
		}
	}
	return tag, tag
}

// latestRelease 查最新 release；没有 release 时返回错误。
func latestRelease(ctx context.Context, source string) (*releaseInfo, error) {
	body, err := fetchBytes(ctx, rewrite(githubAPI, source))
	if err != nil {
		return nil, err
	}
	var info releaseInfo
	if err := json.Unmarshal(body, &info); err != nil {
		return nil, err
	}
	return &info, nil
}

// UpdateInfo 判断有没有新版本。
//
// 源码安装：比较本地 HEAD 与 origin/main 的 commit（`git ls-remote`，不拉对象）。
// 发布包形态：仍然比较 release 里的版本号。
//
// 网络失败只写进 Error/Checked，不当作错误抛给界面：启动器在离线状态照样要能启动
// QSICK，只是不提示更新。
func (l *Launcher) UpdateInfo() UpdateInfo {
	l.mu.Lock()
	dir := l.settings.InstallDir
	source := l.settings.QSICKSource
	l.mu.Unlock()

	info := UpdateInfo{Current: qsickVersion(dir)}
	if !qsickInstalled(dir) {
		return info
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	if isSourceInstall(dir) {
		local, _ := gitOutput(ctx, dir, "rev-parse", "--short", "HEAD")
		remote, err := gitOutput(ctx, dir, "ls-remote", "origin", "refs/heads/main")
		info.Current = firstNonEmpty(local, info.Current)
		if err != nil {
			info.Error = err.Error()
			return info
		}
		fields := strings.Fields(remote)
		if len(fields) == 0 {
			info.Error = "git ls-remote 没有返回 origin/main"
			return info
		}
		short := fields[0]
		if len(short) > 7 {
			short = short[:7]
		}
		info.Latest, info.Tag, info.Checked = short, "origin/main", true
		info.HasUpdate = local != "" && short != local
		return info
	}

	release, err := latestRelease(ctx, source)
	if err != nil {
		info.Error = err.Error()
		return info
	}
	latest, tag := releaseVersion(release)
	info.Latest, info.Tag, info.Checked = latest, tag, true
	info.HasUpdate = latest != "" && latest != info.Current
	return info
}

// updateStep 把缓存的检查结果变成流程里的一步（固定在"依赖"之前）。
func (l *Launcher) updateStep() Step {
	l.mu.Lock()
	cache := *l.update
	skippedBySetting := l.settings.SkipUpdateCheck
	l.mu.Unlock()

	switch {
	case skippedBySetting:
		// 用户在设置里关掉了更新检查：这一步直接算过，不弹面板、不联网。
		return Step{Key: "update", Label: "更新检查", State: "ok", Detail: "已按设置跳过"}
	case cache.skipped:
		return Step{Key: "update", Label: "更新检查", State: "ok", Detail: "已跳过"}
	case cache.checking:
		// 正在查：不挡路（Soft），也不给 Fix——界面这段时间该把按钮收起来，只留进度。
		return Step{Key: "update", Label: "更新检查", State: "warn", Detail: "检查中…", Soft: true}
	case !cache.checked:
		// 用户要先点「开始检查」：不自动查，也不挡进入主窗口。
		return Step{Key: "update", Label: "更新检查", State: "warn", Detail: "待检查", Fix: "update", Soft: true}
	case cache.info.Error != "":
		// 离线/超时不该把人锁在向导里：标 soft，主窗口照样能进。
		return Step{Key: "update", Label: "更新检查", State: "warn",
			Detail: "检查失败（可重新检查）", Fix: "update", Soft: true}
	case cache.info.HasUpdate:
		current := cache.info.Current
		if current == "" {
			current = "未知"
		}
		// 有新版本是"要用户做个决定"的一步，不标 soft。
		return Step{Key: "update", Label: "更新检查", State: "warn",
			Detail: "有新版本 " + cache.info.Latest + "（当前 " + current + "，可跳过）", Fix: "update"}
	default:
		return Step{Key: "update", Label: "更新检查", State: "ok", Detail: "已是最新"}
	}
}

// CheckUpdate 后台查一次更新并把结果放进缓存。
//
// 真正的网络请求在 goroutine 里：向导每 2 秒轮询 Check()，不能让这一下卡住界面。
func (l *Launcher) CheckUpdate() string {
	l.mu.Lock()
	if l.settings.SkipUpdateCheck {
		l.mu.Unlock()
		return "skipped"
	}
	if l.update.checking {
		l.mu.Unlock()
		return "checking"
	}
	l.update.checking = true
	l.mu.Unlock()

	go func() {
		info := l.UpdateInfo()
		l.mu.Lock()
		l.update.checking = false
		l.update.checked = true
		l.update.info = info
		l.mu.Unlock()
		if info.Error != "" {
			l.progress.logf("更新检查失败：%s", info.Error)
		} else if info.HasUpdate {
			l.progress.logf("更新检查：%s → %s", info.Current, info.Latest)
		} else {
			l.progress.logf("更新检查：已是最新（%s）", firstNonEmpty(info.Current, "未知版本"))
		}
	}()
	return "started"
}

// SkipUpdate 跳过这次更新检查：流程继续，状态记为"已跳过"。
func (l *Launcher) SkipUpdate() string {
	l.mu.Lock()
	l.update.skipped = true
	l.mu.Unlock()
	l.progress.logf("已跳过这次更新检查")
	return "skipped"
}

// resetUpdateCheck 在安装/更新之后清掉缓存，让下一次检查重新开始。
func (l *Launcher) resetUpdateCheck() {
	l.mu.Lock()
	l.update = &updateCache{}
	l.mu.Unlock()
}

// gitOutput 跑一条只读 git 命令并返回输出（失败时带 stderr 的说明）。
func gitOutput(ctx context.Context, dir string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	hideWindow(cmd)
	out, err := cmd.Output()
	if err != nil {
		if exit, ok := err.(*exec.ExitError); ok && len(exit.Stderr) > 0 {
			return "", fmt.Errorf("git %s：%s", args[0], strings.TrimSpace(string(exit.Stderr)))
		}
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}

// installedTag 读安装时记下的 release tag（源码安装返回空）。
func installedTag(dir string) string {
	data, err := os.ReadFile(filepath.Join(dir, ".qsick-release"))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(data))
}

// rememberTag 记下这次装的是哪个 release（发布包形态用；源码安装不写）。
func rememberTag(dir, tag string) {
	if tag == "" || tag == "main" {
		return
	}
	_ = os.WriteFile(filepath.Join(dir, ".qsick-release"), []byte(tag+"\n"), 0o644)
}
