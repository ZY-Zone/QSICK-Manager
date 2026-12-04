package launcher

import (
	"os"
	"path/filepath"
	"testing"
)

// releaseWith 造一个只带资产名的 release，用来测版本解析。
func releaseWith(tag string, assets ...string) *releaseInfo {
	info := &releaseInfo{TagName: tag}
	for _, name := range assets {
		info.Assets = append(info.Assets, struct {
			Name               string `json:"name"`
			BrowserDownloadURL string `json:"browser_download_url"`
			Size               int64  `json:"size"`
			Digest             string `json:"digest"`
		}{Name: name})
	}
	return info
}

func TestReleaseVersionPrefersAssetName(t *testing.T) {
	// tag 是里程碑名 M1，资产名里才是真正的版本 1.0。
	release := releaseWith("M1", "QSICK-1.0.tar.gz")
	version, tag := releaseVersion(release)
	if version != "1.0" || tag != "M1" {
		t.Fatalf("版本解析不对：version=%q tag=%q", version, tag)
	}

	// 只有 zip 也一样。
	if version, _ := releaseVersion(releaseWith("v2", "QSICK-2.1.3.zip")); version != "2.1.3" {
		t.Fatalf("zip 资产名没解析出来：%q", version)
	}

	// 资产名不带版本时退回 tag。
	if version, tag := releaseVersion(releaseWith("v9", "bundle.tar.gz")); version != "v9" || tag != "v9" {
		t.Fatalf("退回 tag 失败：version=%q tag=%q", version, tag)
	}

	if version, _ := releaseVersion(nil); version != "" {
		t.Fatalf("nil release 应返回空：%q", version)
	}
}

func TestRememberTagSurvivesAndSkipsMain(t *testing.T) {
	dir := t.TempDir()
	rememberTag(dir, "main") // 源码安装不记 tag
	if _, err := os.Stat(filepath.Join(dir, ".qsick-release")); !os.IsNotExist(err) {
		t.Fatal("main 不该写标记文件")
	}
	rememberTag(dir, "M1")
	if got := installedTag(dir); got != "M1" {
		t.Fatalf("标记文件内容不对：%q", got)
	}
	// 换目录时读不到标记，退化成空（界面会按"未知当前版本"处理）。
	if got := installedTag(t.TempDir()); got != "" {
		t.Fatalf("空目录应返回空：%q", got)
	}
}

func TestArchiveSizePrefersLargerFile(t *testing.T) {
	dir := t.TempDir()
	final := filepath.Join(dir, "runtime.download.tar.gz")
	if err := os.WriteFile(final, make([]byte, 100), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := archiveSize(final); got != 100 {
		t.Fatalf("没有 .part 时应读最终文件：%d", got)
	}
	// 下载中的 .part 比最终文件大：进度按 .part 算，避免先涨后掉。
	if err := os.WriteFile(final+".part", make([]byte, 250), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := archiveSize(final); got != 250 {
		t.Fatalf("应优先读 .part：%d", got)
	}
	if got := archiveSize(filepath.Join(dir, "missing")); got != 0 {
		t.Fatalf("不存在的文件应为 0：%d", got)
	}
}

func TestThemeSettingDefaultsAndWhitelist(t *testing.T) {
	// 默认跟随系统；只接受 system/light/dark，其它值（界面传错）回落到 system。
	if got := defaultSettings().Theme; got != ThemeSystem {
		t.Fatalf("默认主题应为 system，实际 %q", got)
	}
	defer redirectSettingsPath(t)()
	l := New()
	settings := l.settings

	settings.Theme = ThemeDark
	if err := l.SaveSettings(settings); err != nil {
		t.Fatal(err)
	}
	if got := l.settings.Theme; got != ThemeDark {
		t.Fatalf("dark 被改写成了 %q", got)
	}

	settings.Theme = "neon"
	if err := l.SaveSettings(settings); err != nil {
		t.Fatal(err)
	}
	if got := l.settings.Theme; got != ThemeSystem {
		t.Fatalf("非法主题应回落 system，实际 %q", got)
	}
}

func TestSaveSettingsKeepsEachGHProxyChannel(t *testing.T) {
	defer redirectSettingsPath(t)()
	l := New()
	settings := l.settings
	for _, source := range []string{SourceGHV4, SourceGHV6, SourceGHMain} {
		settings.QSICKSource = source
		settings.RuntimeSource = source
		if err := l.SaveSettings(settings); err != nil {
			t.Fatal(err)
		}
		if got := l.settings.QSICKSource; got != source {
			t.Fatalf("QSICK 源 %q 被改成了 %q", source, got)
		}
		if got := l.settings.RuntimeSource; got != source {
			t.Fatalf("客户端源 %q 被改成了 %q", source, got)
		}
	}
	// 非法值回落：QSICK 源回 github，客户端源回 gh-v4。
	settings.QSICKSource = "gh-bogus"
	settings.RuntimeSource = "gh-bogus"
	if err := l.SaveSettings(settings); err != nil {
		t.Fatal(err)
	}
	if l.settings.QSICKSource != SourceGitHub || l.settings.RuntimeSource != SourceGHV4 {
		t.Fatalf("非法源没有回落：%q / %q", l.settings.QSICKSource, l.settings.RuntimeSource)
	}
}

func TestSaveSettingsAcceptsGHProxyRuntimeSource(t *testing.T) {
	// 回归：SaveSettings 曾经只放行 server / github，界面上选 gh-proxy 会被静默改回
	// server —— 用户选了代理，实际却走了项目服务器（实测下载 505 MB 的 tar.gz）。
	defer redirectSettingsPath(t)()
	l := New()
	l.settings.InstallDir = t.TempDir()
	settings := l.settings
	settings.RuntimeSource = SourceGHProxy
	if err := l.SaveSettings(settings); err != nil {
		t.Fatal(err)
	}
	if got := l.settings.RuntimeSource; got != SourceGHProxy {
		t.Fatalf("runtime 源被改写成了 %q", got)
	}
}

func TestDefaultRuntimeSourceIsGHProxy(t *testing.T) {
	// 国内直连 GitHub 经常握手就超时，默认值必须是 gh-proxy（v4 通道）。
	if got := defaultSettings().RuntimeSource; got != SourceGHV4 {
		t.Fatalf("默认 runtime 源应为 gh-v4，实际 %q", got)
	}
}

// redirectSettingsPath 把设置文件重定向到临时目录，返回恢复函数。
// 测试里调 SaveSettings/SetDir 不能写用户的真实配置。
func redirectSettingsPath(t *testing.T) func() {
	t.Helper()
	previous := settingsPathHook
	path := filepath.Join(t.TempDir(), "settings.json")
	settingsPathHook = func() (string, error) { return path, nil }
	t.Cleanup(func() { settingsPathHook = previous })
	return func() { settingsPathHook = previous }
}
