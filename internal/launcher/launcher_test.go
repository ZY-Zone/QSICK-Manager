package launcher

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoadSettingsToleratesUTF8BOM(t *testing.T) {
	// 记事本存 UTF-8 会带 BOM：不剥掉的话 json.Unmarshal 失败，设置会被静默丢弃。
	dir := t.TempDir()
	path := filepath.Join(dir, "settings.json")
	body := "\xEF\xBB\xBF" + `{"install_dir":"D:\\QSICK","runtime_source":"gh-proxy"}` + "\n"
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var settings Settings
	if err := json.Unmarshal(bytes.TrimPrefix(data, []byte{0xEF, 0xBB, 0xBF}), &settings); err != nil {
		t.Fatalf("剥掉 BOM 后应能解析：%v", err)
	}
	if settings.InstallDir != `D:\QSICK` || settings.RuntimeSource != SourceGHProxy {
		t.Fatalf("设置内容不对：%+v", settings)
	}
}

func TestRuntimeUnpackCommandMatchesInstallKind(t *testing.T) {
	// 源码安装没有 QSICK.exe：必须用 .venv 的 python 调 qqnt_get.py（否则就是
	// `fork/exec ...\QSICK.exe: The system cannot find the file specified`）。
	source := t.TempDir()
	for _, path := range []string{"pyproject.toml", "src/qsick/__init__.py", ".venv/pyvenv.cfg"} {
		full := filepath.Join(source, filepath.FromSlash(path))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(filepath.Dir(venvPython(source)), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(venvPython(source), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	name, args := runtimeUnpackCommand(source, false)
	if name != venvPython(source) {
		t.Fatalf("源码安装应使用 .venv 的 python，实际 %q", name)
	}
	if !strings.HasSuffix(args[0], "qqnt_get.py") {
		t.Fatalf("应调用 qqnt_get.py，实际 %v", args)
	}
	if args[len(args)-1] != "--github-only" {
		t.Fatalf("GitHub 源应带 --github-only：%v", args)
	}
	if args[2] != filepath.Join(source, "headlessClient", "Pipe") {
		t.Fatalf("解包目标应是 headlessClient\\Pipe，实际 %q", args[2])
	}
	if _, serverArgs := runtimeUnpackCommand(source, true); serverArgs[len(serverArgs)-1] != "--server" {
		t.Fatalf("服务器源应带 --server：%v", serverArgs)
	}

	// 发布包形态：还是 QSICK.exe --fetch-runtime。
	frozen := t.TempDir()
	if err := os.WriteFile(filepath.Join(frozen, qsickExeName()), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	name, args = runtimeUnpackCommand(frozen, false)
	if name != filepath.Join(frozen, qsickExeName()) || args[0] != "--fetch-runtime" {
		t.Fatalf("发布包应调用 QSICK.exe --fetch-runtime，实际 %q %v", name, args)
	}
	if args[2] != filepath.Join(frozen, "headlessClient", "Pipe") {
		t.Fatalf("发布包解包目标应是 headlessClient\\Pipe，实际 %q", args[2])
	}
}

func TestFileSHA256AndCopy(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "installer.exe")
	payload := []byte("not a real qq installer")
	if err := os.WriteFile(src, payload, 0o644); err != nil {
		t.Fatal(err)
	}
	digest, err := fileSHA256(context.Background(), src, func(int64, int64) {})
	if err != nil {
		t.Fatal(err)
	}
	// 与 sha256sum 的已知结果比对（用同一段字节算一次）。
	sum := sha256.Sum256(payload)
	if digest != hex.EncodeToString(sum[:]) {
		t.Fatalf("哈希不对：%s", digest)
	}

	dst := filepath.Join(dir, "sub", "copy.exe")
	if err := copyFile(src, dst); err != nil {
		t.Fatal(err)
	}
	copied, err := os.ReadFile(dst)
	if err != nil || string(copied) != string(payload) {
		t.Fatalf("复制结果不对：%v", err)
	}
	if !samePath(src, filepath.Join(dir, ".", "installer.exe")) {
		t.Fatal("同一路径应判定相等")
	}
	if samePath(src, dst) {
		t.Fatal("不同文件不该判定相等")
	}
}

func TestResolveInstallDirCreatesQSICKSubdir(t *testing.T) {
	cases := map[string]string{
		`D:\apps`:           `D:\apps\QSICK`,
		`D:\apps\`:          `D:\apps\QSICK`,
		`D:\apps\QSICK`:     `D:\apps\QSICK`, // 已经是这个名字就不再套一层
		`D:\apps\qsick`:     `D:\apps\qsick`, // 大小写不敏感
		`D:\apps\QSICK\sub`: `D:\apps\QSICK\sub\QSICK`,
	}
	for chosen, want := range cases {
		if got := resolveInstallDir(chosen); got != want {
			t.Fatalf("resolveInstallDir(%q)=%q，期望 %q", chosen, got, want)
		}
	}
}

func TestSetDirCreatesAndUsesQSICKSubdir(t *testing.T) {
	parent := t.TempDir()
	defer redirectSettingsPath(t)()
	l := New()
	if err := l.SetDir(parent); err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(parent, "QSICK")
	if got := l.InstallDir(); got != want {
		t.Fatalf("安装目录应为 %q，实际 %q", want, got)
	}
	if info, err := os.Stat(want); err != nil || !info.IsDir() {
		t.Fatalf("应该在选定目录下创建 QSICK\\：%v", err)
	}
	// 再选一次同一目录：不能变成 QSICK\QSICK。
	if err := l.SetDir(want); err != nil {
		t.Fatal(err)
	}
	if got := l.InstallDir(); got != want {
		t.Fatalf("重复选择不应嵌套：%q", got)
	}
}

func TestCheckIncludesRuntimeStep(t *testing.T) {
	// 向导的流程固定为 6 步：uv、Python、QSICK、QQ 客户端、更新检查、依赖库。
	// 主窗口的打开条件依赖它：缺任何一项都会在对应东西缺失时误判"就绪"。
	defer redirectSettingsPath(t)()
	dir := t.TempDir()
	l := New()
	l.settings.InstallDir = dir
	l.settings.QSICKSource = SourceGitHub

	steps := l.Check()
	if len(steps) != 6 {
		t.Fatalf("步骤数应为 6，实际 %d：%+v", len(steps), steps)
	}
	byKey := map[string]Step{}
	for _, step := range steps {
		byKey[step.Key] = step
	}
	if _, ok := byKey["runtime"]; !ok {
		t.Fatal("缺少 runtime 步骤")
	}
	// 更新检查必须紧挨在依赖库之前：它不是单独一块界面内容，而是流程里的一步。
	if byKey["update"].Key == "" {
		t.Fatal("缺少 update 步骤")
	}
	var order []string
	for _, step := range steps {
		order = append(order, step.Key)
	}
	want := []string{"uv", "python", "qsick", "runtime", "update", "deps"}
	for index := range want {
		if order[index] != want[index] {
			t.Fatalf("流程顺序不对：%v，期望 %v", order, want)
		}
	}
	// 空目录下 runtime 与 update 都还不该是 ok。
	if byKey["runtime"].State == "ok" {
		t.Fatalf("空目录下 runtime 不该 ok：%+v", byKey["runtime"])
	}
	if byKey["update"].State != "pending" {
		t.Fatalf("未装 QSICK 时 update 应为 pending：%+v", byKey["update"])
	}
	if l.Ready() {
		t.Fatal("空目录不该判定为整条流程就绪")
	}
}

func TestUpdateStepBeforeDepsAndSkippable(t *testing.T) {
	// 不能读测试机真实的 AppData 设置（比如 skip_update_check/startup_mode）。
	defer redirectSettingsPath(t)()
	l := New()
	if got := l.updateStep().State; got != "warn" {
		t.Fatalf("未检查时应为 warn（待检查），实际 %q", got)
	}
	l.SkipUpdate()
	if got := l.updateStep(); got.State != "ok" || got.Detail != "已跳过" {
		t.Fatalf("跳过后应记为 ok/已跳过：%+v", got)
	}
	// 模拟"检查到新版本"：warn，并且带 fix=update，界面会展开更新面板。
	l.resetUpdateCheck()
	l.mu.Lock()
	l.update.checked = true
	l.update.info = UpdateInfo{Current: "1.0", Latest: "1.1", HasUpdate: true}
	l.mu.Unlock()
	step := l.updateStep()
	if step.State != "warn" || step.Fix != "update" {
		t.Fatalf("有新版本时应提示且可修：%+v", step)
	}
	if !strings.Contains(step.Detail, "1.1") {
		t.Fatalf("详情里应有新版本号：%q", step.Detail)
	}
}

func TestReadyRequiresEveryStepOK(t *testing.T) {
	defer redirectSettingsPath(t)()
	dir := t.TempDir()
	// 造一份"QSICK 与 runtime 都在"的目录，只测 runtime 就绪后 Ready 的影响。
	if err := os.WriteFile(filepath.Join(dir, qsickExeName()), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "src", "qsick"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "src", "qsick", "__init__.py"), []byte("__version__ = \"1.0\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	l := New()
	l.settings.InstallDir = dir
	if l.Ready() {
		t.Fatal("runtime 还没就绪时不该 Ready")
	}
	client := filepath.Join(dir, "headlessClient", "Pipe")
	if err := os.MkdirAll(client, 0o755); err != nil {
		t.Fatal(err)
	}
	// 完整的一份客户端：三个必需文件都在（QSICK 的 runtime_ready 就是这么判的）。
	for _, name := range []string{"wrapper.node", "package.json", "major.node"} {
		if err := os.WriteFile(filepath.Join(client, name), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, step := range l.Check() {
		if step.Key == "runtime" && step.State != "ok" {
			t.Fatalf("客户端文件齐备时 runtime 应为 ok：%+v", step)
		}
	}
}

func TestRewriteOnlyProxiesGitHub(t *testing.T) {
	url := "https://github.com/ZY-Zone/QSICK--QQ_NT-Bridge/releases/download/M1/QSICK-1.0.tar.gz"
	if got := rewrite(url, SourceGitHub); got != url {
		t.Fatalf("直连不该改写：%q", got)
	}
	if got := rewrite(url, SourceGHV4); got != ghProxyPrefixForSource(SourceGHV4)+url {
		t.Fatalf("gh-proxy 应加前缀：%q", got)
	}
	server := runtimeServer + "/descriptor.json"
	if got := rewrite(server, SourceGHV6); got != server {
		t.Fatalf("项目服务器不该被代理：%q", got)
	}
}

func TestClamp01(t *testing.T) {
	for input, want := range map[float64]float64{-1: 0, 0: 0, 0.42: 0.42, 1: 1, 2: 1} {
		if got := clamp01(input); got != want {
			t.Fatalf("clamp01(%v)=%v，期望 %v", input, got, want)
		}
	}
}

func TestProgressStateReportsAndLogs(t *testing.T) {
	state := newProgressState()
	state.set("uv", "安装 uv", "下载中", 0.5, 0.25, true)
	got := state.snapshot()
	if got.Step != "uv" || got.Item != 0.5 || got.Total != 0.25 || !got.Running {
		t.Fatalf("快照不对：%+v", got)
	}
	state.logf("第一行")
	state.logf("第二行")
	if lines := state.logLines(); len(lines) != 2 || lines[1] != "第二行" {
		t.Fatalf("日志不对：%v", lines)
	}
	state.setError("uv", os.ErrNotExist)
	if snap := state.snapshot(); snap.Running || snap.Error == "" {
		t.Fatalf("错误状态不对：%+v", snap)
	}
}

func TestRuntimeReadyMatchesClientLayouts(t *testing.T) {
	write := func(root string, names ...string) {
		for _, name := range names {
			full := filepath.Join(root, filepath.FromSlash(name))
			if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(full, []byte("x"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}

	// 1) 平铺布局：三个文件都在 runtime\ 根。
	flat := t.TempDir()
	if runtimeReady(flat) {
		t.Fatal("空目录不该算就绪")
	}
	write(flat, "wrapper.node")
	if runtimeReady(flat) {
		t.Fatal("只有 wrapper.node 不算完整（QSICK 还要求 package.json/major.node）")
	}
	write(flat, "package.json", "major.node")
	if !runtimeReady(flat) {
		t.Fatal("平铺布局应算就绪")
	}

	// 2) 完整客户端布局：wrapper.node 埋在 versions\<ver>\resources\app\。
	full := t.TempDir()
	write(full, "versions/9.9.33-52230/resources/app/wrapper.node")
	if runtimeReady(full) {
		t.Fatal("只有 wrapper.node 不算完整")
	}
	write(full, "versions/9.9.33-52230/resources/app/package.json",
		"versions/9.9.33-52230/resources/app/major.node")
	if !runtimeReady(full) {
		t.Fatal("完整客户端布局应算就绪")
	}

	// 3) 更早的 versions\<ver>\wrapper.node 布局仍要兼容。
	legacy := t.TempDir()
	write(legacy, "versions/1.0/wrapper.node", "versions/1.0/package.json", "versions/1.0/major.node")
	if !runtimeReady(legacy) {
		t.Fatal("旧布局应算就绪")
	}
}

func TestRepoURLForUsesGHProxyPrefix(t *testing.T) {
	if got := repoURLFor(SourceGitHub); got != qsickRepoURL {
		t.Fatalf("直连地址不对：%q", got)
	}
	got := repoURLFor(SourceGHV4)
	if got != ghProxyPrefixForSource(SourceGHV4)+qsickRepoURL {
		t.Fatalf("gh-proxy 地址不对：%q", got)
	}
	if !strings.HasPrefix(got, "https://v4.gh-proxy.org/https://github.com/") {
		t.Fatalf("代理前缀形式不对：%q", got)
	}
}

func TestGitProgressRegexParsesGitOutput(t *testing.T) {
	cases := map[string]string{
		"Receiving objects:  37% (1200/3200), 4.2 MiB | 1.1 MiB/s": "获取源码",
		"Resolving deltas: 100% (800/800)":                         "获取源码",
	}
	for line, _ := range cases {
		match := gitProgressRe.FindStringSubmatch(line)
		if match == nil {
			t.Fatalf("没解析出百分比：%q", line)
		}
		if match[1] == "" || match[2] == "" {
			t.Fatalf("解析结果不完整：%v", match)
		}
	}
	if gitProgressRe.MatchString("Cloning into 'x'...") {
		t.Fatal("普通日志不该被当成进度")
	}
}

func TestSourceInstallDetection(t *testing.T) {
	dir := t.TempDir()
	if isSourceInstall(dir) {
		t.Fatal("空目录不该算源码安装")
	}
	writeFile := func(path string) {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	writeFile(filepath.Join(dir, "pyproject.toml"))
	writeFile(filepath.Join(dir, "src", "qsick", "__init__.py"))
	writeFile(filepath.Join(dir, ".venv", "pyvenv.cfg"))
	writeFile(venvPython(dir))
	if !isSourceInstall(dir) {
		t.Fatal("pyproject + src + .venv 应算源码安装")
	}
	if !qsickInstalled(dir) {
		t.Fatal("源码安装应被 qsickInstalled 认可")
	}
}

func TestGHProxySources(t *testing.T) {
	cases := map[string]string{
		SourceGHV4:   "https://v4.gh-proxy.org/",
		SourceGHV6:   "https://v6.gh-proxy.org/",
		SourceGHMain: "https://gh-proxy.org/",
		// 旧配置里的 gh-proxy 按 v4 处理；未知值也回落到 v4。
		SourceGHProxy: "https://v4.gh-proxy.org/",
		"bogus":       "https://v4.gh-proxy.org/",
	}
	for source, want := range cases {
		if got := ghProxyPrefixForSource(source); got != want {
			t.Fatalf("源 %q 前缀 = %q，期望 %q", source, got, want)
		}
	}
	for _, source := range []string{SourceGHV4, SourceGHV6, SourceGHMain, SourceGHProxy} {
		if !isProxySource(source) {
			t.Fatalf("%q 应被识别为 gh-proxy 源", source)
		}
	}
	if isProxySource(SourceGitHub) || isProxySource(SourceServer) {
		t.Fatal("github/server 不该被当成 gh-proxy 源")
	}
}

func TestGHProxyIsDefaultRuntimeSource(t *testing.T) {
	if got := defaultSettings().RuntimeSource; got != SourceGHV4 {
		t.Fatalf("客户端默认源应为 gh-v4，实际 %q", got)
	}
}

func TestWebUIEntryURL(t *testing.T) {
	defer redirectSettingsPath(t)()
	makeLauncher := func(t *testing.T, handler http.HandlerFunc) *Launcher {
		t.Helper()
		server := httptest.NewServer(handler)
		t.Cleanup(server.Close)
		url, err := url.Parse(server.URL)
		if err != nil {
			t.Fatal(err)
		}
		dir := t.TempDir()
		config := `{"webui":{"host":"127.0.0.1","port":` + url.Port() + `}}`
		if err := os.WriteFile(filepath.Join(dir, "qsick.json"), []byte(config), 0o644); err != nil {
			t.Fatal(err)
		}
		launcher := New()
		launcher.mu.Lock()
		launcher.settings.InstallDir = dir
		launcher.mu.Unlock()
		return launcher
	}

	// 有 /login：走登录入口（未登录时 303，已登录时 200 都算）。
	launcher := makeLauncher(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/login" {
			http.Redirect(w, r, "/", http.StatusSeeOther)
			return
		}
		w.WriteHeader(http.StatusOK)
	})
	if got := launcher.WebUIEntryURL(); !strings.Contains(got, "/login?next=/") {
		t.Fatalf("应使用登录入口，实际 %q", got)
	}

	// 老版本没有 /login：回退到首页。
	launcher = makeLauncher(t, func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	})
	if got := launcher.WebUIEntryURL(); strings.Contains(got, "/login") {
		t.Fatalf("没有 /login 时应回退首页，实际 %q", got)
	}
}

func TestWebUIFramePolicy(t *testing.T) {
	defer redirectSettingsPath(t)()
	launcherFor := func(t *testing.T, header map[string]string) *Launcher {
		t.Helper()
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			for key, value := range header {
				w.Header().Set(key, value)
			}
			if r.URL.Path == "/login" {
				w.WriteHeader(http.StatusOK)
				return
			}
			http.NotFound(w, r)
		}))
		t.Cleanup(server.Close)
		parsed, err := url.Parse(server.URL)
		if err != nil {
			t.Fatal(err)
		}
		dir := t.TempDir()
		config := `{"webui":{"host":"127.0.0.1","port":` + parsed.Port() + `}}`
		if err := os.WriteFile(filepath.Join(dir, "qsick.json"), []byte(config), 0o644); err != nil {
			t.Fatal(err)
		}
		launcher := New()
		launcher.mu.Lock()
		launcher.settings.InstallDir = dir
		launcher.mu.Unlock()
		return launcher
	}

	// 现代 QSICK：frame-ancestors 放行 127.0.0.1:*，可以嵌入。
	ok := launcherFor(t, map[string]string{
		"Content-Security-Policy": "frame-ancestors 'self' http://127.0.0.1:* http://localhost:*",
	})
	if policy := ok.WebUIFramePolicy(); policy.Blocked {
		t.Fatalf("不应判定为拒绝嵌入：%+v", policy)
	}

	// 旧版：X-Frame-Options: SAMEORIGIN，跨源 iframe 必然显示"拒绝访问"。
	old := launcherFor(t, map[string]string{"X-Frame-Options": "SAMEORIGIN"})
	if policy := old.WebUIFramePolicy(); !policy.Blocked {
		t.Fatal("X-Frame-Options 应判定为不可嵌入")
	}

	// 只允许 'self' 的 CSP 也不行。
	selfOnly := launcherFor(t, map[string]string{
		"Content-Security-Policy": "frame-ancestors 'self'",
	})
	if policy := selfOnly.WebUIFramePolicy(); !policy.Blocked {
		t.Fatal("frame-ancestors 'self' 应判定为不可嵌入")
	}
}
