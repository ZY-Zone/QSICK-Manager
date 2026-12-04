package launcher

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/egoist/mygo"
)

// ManagerUpdateInfo 是启动器自身更新卡的状态。
//
// 它与 QSICK 的 UpdateInfo 分开：QSICK 比较源码 HEAD / release 版本，启动器比较
// 正在运行的 QSICK-Manager.exe 与最新 release 中同名资产的 SHA-256。
type ManagerUpdateInfo struct {
	CurrentSHA256  string `json:"current_sha256"`
	LatestSHA256   string `json:"latest_sha256"`
	Tag            string `json:"tag"`
	Checked        bool   `json:"checked"`
	Checking       bool   `json:"checking"`
	HasUpdate      bool   `json:"has_update"`
	Downloading    bool   `json:"downloading"`
	DownloadedPath string `json:"downloaded_path"`
	Error          string `json:"error"`
}

// managerUpdateCache 是上述状态的内部缓存；下载 URL 不交给界面。
type managerUpdateCache struct {
	checked     bool
	checking    bool
	hasUpdate   bool
	downloading bool
	latest      string
	tag         string
	assetURL    string
	downloaded  string
	err         string
}

const managerUpdateAsset = "QSICK-Manager.exe"

// managerSelfHash 计算正在运行的 exe 的 SHA-256。文件不在运行目录时也能工作，
// 因为 os.Executable 返回的是进程实际映像路径，而不是工作目录。
func (l *Launcher) managerSelfHash() (string, error) {
	l.managerHashOnce.Do(func() {
		path, err := os.Executable()
		if err != nil {
			l.managerHashErr = fmt.Errorf("读取启动器路径失败：%w", err)
			return
		}
		file, err := os.Open(path)
		if err != nil {
			l.managerHashErr = fmt.Errorf("读取启动器文件失败：%w", err)
			return
		}
		defer file.Close()
		hash := sha256.New()
		if _, err := io.Copy(hash, file); err != nil {
			l.managerHashErr = fmt.Errorf("计算启动器 SHA-256 失败：%w", err)
			return
		}
		l.managerHash = hex.EncodeToString(hash.Sum(nil))
	})
	return l.managerHash, l.managerHashErr
}

func (l *Launcher) managerUpdateInfo() ManagerUpdateInfo {
	current, hashErr := l.managerSelfHash()
	l.mu.Lock()
	cache := l.managerUpdate
	l.mu.Unlock()
	out := ManagerUpdateInfo{
		CurrentSHA256:  strings.ToLower(current),
		LatestSHA256:   strings.ToLower(cache.latest),
		Tag:            cache.tag,
		Checked:        cache.checked,
		Checking:       cache.checking,
		HasUpdate:      cache.hasUpdate,
		Downloading:    cache.downloading,
		DownloadedPath: cache.downloaded,
		Error:          cache.err,
	}
	if hashErr != nil && out.Error == "" {
		out.Error = hashErr.Error()
	}
	return out
}

// CheckManagerUpdate 匿名查询最新 release 的 QSICK-Manager.exe。
//
// 不读取设置里的 GitHub token / 镜像源：这是启动器自身更新，固定直连 GitHub API，
// 下载阶段才使用硬编码的 gh-proxy v4。资产 digest 由 GitHub API 返回；旧接口若不返回
// digest，则把资产下载到临时目录后计算（只用于检查，不展示、不保留）。
func (l *Launcher) CheckManagerUpdate() string {
	l.mu.Lock()
	if l.managerUpdate.checking {
		l.mu.Unlock()
		return "checking"
	}
	l.managerUpdate.checking = true
	l.managerUpdate.err = ""
	l.mu.Unlock()

	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		latest, tag, assetURL, err := fetchManagerRelease(ctx)
		current, hashErr := l.managerSelfHash()
		if hashErr != nil && err == nil {
			err = hashErr
		}
		if err == nil {
			latest, err = resolveManagerReleaseHash(ctx, latest, assetURL)
		}
		l.mu.Lock()
		l.managerUpdate.checking = false
		l.managerUpdate.checked = err == nil
		l.managerUpdate.latest = latest
		l.managerUpdate.tag = tag
		l.managerUpdate.assetURL = assetURL
		l.managerUpdate.hasUpdate = err == nil && latest != "" && !strings.EqualFold(latest, current)
		if err != nil {
			l.managerUpdate.err = err.Error()
		}
		l.mu.Unlock()
		if err != nil {
			l.progress.logf("检查启动器更新失败：%v", err)
		} else {
			l.progress.logf("启动器最新版本：%s", tag)
		}
	}()
	return "started"
}

func fetchManagerRelease(ctx context.Context) (latest, tag, assetURL string, err error) {
	release, err := latestRelease(ctx, SourceGitHub)
	if err != nil {
		return "", "", "", err
	}
	for _, asset := range release.Assets {
		if asset.Name != managerUpdateAsset {
			continue
		}
		digest := normalizeManagerDigest(asset.Digest)
		return digest, release.TagName, asset.BrowserDownloadURL, nil
	}
	return "", "", "", fmt.Errorf("release %s 中没有 %s", release.TagName, managerUpdateAsset)
}

func resolveManagerReleaseHash(ctx context.Context, digest, assetURL string) (string, error) {
	if normalized := normalizeManagerDigest(digest); normalized != "" {
		return normalized, nil
	}
	// 某些 GitHub API 响应可能没有 digest：下载到临时文件后计算，但不把临时文件
	// 交给下载历史，也不打开资源管理器。
	tmp, err := os.CreateTemp("", "qsick-manager-digest-*.exe")
	if err != nil {
		return "", err
	}
	name := tmp.Name()
	tmp.Close()
	defer os.Remove(name)
	if _, err := downloadToWithSegments(ctx, rewrite(assetURL, SourceGHV4), name, 6,
		func(done, total int64) {}); err != nil {
		return "", err
	}
	return managerFileSHA256(name)
}

func normalizeManagerDigest(value string) string {
	text := strings.ToLower(strings.TrimSpace(value))
	text = strings.TrimPrefix(text, "sha256:")
	if len(text) != 64 {
		return ""
	}
	if _, err := hex.DecodeString(text); err != nil {
		return ""
	}
	return text
}

func managerFileSHA256(path string) (string, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer file.Close()
	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil {
		return "", err
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}

// DownloadManagerUpdate 下载最新启动器到默认下载目录，完成后在 Explorer 中选中。
//
// 下载方式固定：gh-proxy v4 + 6 段并行，不读取设置里的源/线程，也没有界面开关。
func (l *Launcher) DownloadManagerUpdate() string {
	l.mu.Lock()
	if l.managerUpdate.downloading {
		l.mu.Unlock()
		return "downloading"
	}
	if !l.managerUpdate.checked || l.managerUpdate.assetURL == "" {
		l.mu.Unlock()
		return "not-checked"
	}
	url := l.managerUpdate.assetURL
	l.managerUpdate.downloading = true
	l.managerUpdate.err = ""
	l.mu.Unlock()

	go func() {
		dir, err := l.downloadDir()
		if err != nil {
			l.finishManagerDownload("", err)
			return
		}
		target := uniqueDownloadPath(dir, managerUpdateAsset)
		proxyURL := rewrite(url, SourceGHV4)
		l.progress.set("manager-update", "下载启动器", "连接 gh-proxy", 0, 0, true)
		l.progress.logf("下载启动器：gh-proxy v4，6 线程")
		l.downloads.begin(proxyURL, target)
		_, err = downloadToWithSegments(context.Background(), proxyURL, target, 6,
			func(done, total int64) {
				l.progress.set("manager-update", "下载启动器", "", float64(done), float64(total), true)
			})
		l.downloads.finish(proxyURL, target, err)
		if err != nil {
			l.finishManagerDownload("", err)
			return
		}
		l.finishManagerDownload(target, nil)
		mygo.Shell.ShowItemInFolder(target)
	}()
	return "started"
}

func (l *Launcher) finishManagerDownload(path string, err error) {
	l.mu.Lock()
	l.managerUpdate.downloading = false
	if err == nil {
		l.managerUpdate.downloaded = path
		l.managerUpdate.err = ""
	} else {
		l.managerUpdate.err = err.Error()
	}
	l.mu.Unlock()
	if err != nil {
		l.progress.setError("manager-update", err)
		l.progress.logf("下载启动器失败：%v", err)
	} else {
		l.progress.finish("启动器已下载")
	}
}
