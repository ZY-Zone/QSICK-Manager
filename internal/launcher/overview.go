package launcher

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo"
)

// 概览页要展示的版本/端口信息。

// qsickPorts 是安装目录 qsick.json 里与界面相关的端口。
type qsickPorts struct {
	WebUIHost string
	WebUIPort int
	OneBot    int
}

// readPorts 读 qsick.json 的 webui/onebot 端口（读不到就给默认值）。
func readPorts(dir string) qsickPorts {
	ports := qsickPorts{WebUIHost: "127.0.0.1", WebUIPort: 5754, OneBot: 3097}
	if dir == "" {
		return ports
	}
	data, err := os.ReadFile(filepath.Join(dir, "qsick.json"))
	if err != nil {
		return ports
	}
	var config struct {
		WebUI struct {
			Host string `json:"host"`
			Port int    `json:"port"`
		} `json:"webui"`
		OneBot struct {
			Port int `json:"port"`
		} `json:"onebot"`
	}
	if json.Unmarshal(data, &config) != nil {
		return ports
	}
	if config.WebUI.Host != "" {
		ports.WebUIHost = config.WebUI.Host
	}
	if config.WebUI.Port > 0 {
		ports.WebUIPort = config.WebUI.Port
	}
	if config.OneBot.Port > 0 {
		ports.OneBot = config.OneBot.Port
	}
	return ports
}

// runtimeVersion 返回 runtime\ 里装的 QQNT 版本（取 versions\ 下最大的目录名）。
//
// 完整客户端布局是 runtime\versions\<版本>\resources\app\；平铺布局没有版本目录，
// 就报"应用层平铺"。
func runtimeVersion(dir string) string {
	if dir == "" {
		return ""
	}
	root := filepath.Join(dir, "headlessClient", "Pipe")
	if !runtimeReady(root) {
		return ""
	}
	entries, err := os.ReadDir(filepath.Join(root, "versions"))
	if err != nil {
		return "应用层平铺"
	}
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() {
			names = append(names, entry.Name())
		}
	}
	if len(names) == 0 {
		return "应用层平铺"
	}
	sort.Sort(sort.Reverse(sort.StringSlice(names)))
	return names[0]
}

// gitCommitCache 缓存 git commit：概览每 2.5 秒刷新一次，没必要每次都 spawn git。
var gitCommitCache struct {
	sync.Mutex
	dir string
	at  time.Time
	sha string
}

// gitCommit 返回源码安装的短 commit（发布包形态返回空）。
func (l *Launcher) gitCommit(dir string) string {
	if !isSourceInstall(dir) || !gitAvailable() {
		return ""
	}
	gitCommitCache.Lock()
	defer gitCommitCache.Unlock()
	if gitCommitCache.dir == dir && time.Since(gitCommitCache.at) < 10*time.Second {
		return gitCommitCache.sha
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	sha, err := gitOutput(ctx, dir, "rev-parse", "--short", "HEAD")
	if err != nil {
		sha = ""
	}
	gitCommitCache.dir, gitCommitCache.at, gitCommitCache.sha = dir, time.Now(), sha
	return sha
}

// updateSummary 把更新检查的缓存结果压成概览能显示的几行。
func (l *Launcher) updateSummary() (checked, hasUpdate bool, current, latest string) {
	l.mu.Lock()
	cache := *l.update
	l.mu.Unlock()
	return cache.checked, cache.info.HasUpdate, cache.info.Current, cache.info.Latest
}

// trimHost 去掉端口前的 scheme，概览里只显示 host:port。
func trimHost(raw string) string {
	return strings.TrimPrefix(strings.TrimPrefix(raw, "http://"), "https://")
}

// 项目链接：概览页的两个按钮。
const (
	siteURL  = "http://www.sickcc.online/QSICK/"
	repoURL  = "https://github.com/ZY-Zone/QSICK--QQ_NT-Bridge"
	groupURL = "https://qm.qq.com/q/IDnnkW9eSs"
)

// OpenSite 用系统默认浏览器打开 QSICK 站点。
func (l *Launcher) OpenSite() error { return mygo.Shell.OpenExternal(siteURL) }

// OpenGroup 打开 QSICK 讨论群。
func (l *Launcher) OpenGroup() error { return mygo.Shell.OpenExternal(groupURL) }

// OpenRepository 打开 GitHub 仓库。
func (l *Launcher) OpenRepository() error { return mygo.Shell.OpenExternal(repoURL) }

// SiteURL / RepoURL 给界面显示（悬停提示用）。
func (l *Launcher) SiteURL() string { return siteURL }
func (l *Launcher) RepoURL() string { return repoURL }
